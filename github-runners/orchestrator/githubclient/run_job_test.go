// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package githubclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cloudeng.io/webapi/operations"
	gogithub "github.com/google/go-github/v89/github"
)

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestEnsureJobCompletedAlreadyCompleted(t *testing.T) {
	ctx := context.Background()
	rt := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/actions/jobs/100") {
			job := gogithub.WorkflowJob{
				ID:         new(int64(100)),
				Status:     new("completed"),
				Conclusion: new("success"),
			}
			data, _ := json.Marshal(job)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(data)),
				Header:     make(http.Header),
			}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("not found"))}, nil
	})

	httpClient := &http.Client{Transport: rt}
	rc := NewRepoClients()
	rc.AddClient("cloudengio", "test-repo", operations.WithHTTPClient(httpClient))

	err := rc.EnsureJobCompletedOrCanceled(ctx, "cloudengio/test-repo", 1, 100, "build")
	if err != nil {
		t.Fatalf("expected nil error for completed job, got: %v", err)
	}
}

func TestEnsureJobCompletedCancelsAndVerifies(t *testing.T) {
	ctx := context.Background()
	var canceled atomic.Bool
	var cancelCalled atomic.Bool

	rt := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/actions/jobs/200") {
			status := "in_progress"
			conclusion := ""
			if canceled.Load() {
				status = "completed"
				conclusion = "cancelled"
			}
			job := gogithub.WorkflowJob{
				ID:         new(int64(200)),
				Status:     new(status),
				Conclusion: new(conclusion),
			}
			data, _ := json.Marshal(job)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(data)),
				Header:     make(http.Header),
			}, nil
		}
		if strings.Contains(r.URL.Path, "/actions/runs/2/cancel") && r.Method == http.MethodPost {
			cancelCalled.Store(true)
			canceled.Store(true)
			return &http.Response{
				StatusCode: http.StatusAccepted,
				Body:       io.NopCloser(strings.NewReader("{}")),
				Header:     make(http.Header),
			}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("not found"))}, nil
	})

	httpClient := &http.Client{Transport: rt}
	rc := NewRepoClients()
	rc.AddClient("cloudengio", "test-repo", operations.WithHTTPClient(httpClient))

	err := rc.EnsureJobCompletedOrCanceled(ctx, "cloudengio/test-repo", 2, 200, "test")
	if err != nil {
		t.Fatalf("expected nil error after cancellation and verification, got: %v", err)
	}
	if !cancelCalled.Load() {
		t.Error("expected cancel to be called on github run")
	}
}

func TestJobStartedMismatchDetection(t *testing.T) {
	status := newStatusTracker(time.Minute)

	var logBuf bytes.Buffer
	wi := &WorkflowInstance{
		Name:            "runner-test-01",
		RunStdoutStderr: &logBuf,
		Event: &gogithub.WorkflowJobEvent{
			Sender: &gogithub.User{
				Login: new("expected-actor"),
			},
			Repo: &gogithub.Repository{
				FullName: new("cloudengio/test-repo"),
				Owner: &gogithub.User{
					Login: new("cloudengio"),
				},
			},
			WorkflowJob: &gogithub.WorkflowJob{
				ID:           new(int64(500)),
				RunID:        new(int64(1000)),
				RunAttempt:   new(int64(1)),
				Name:         new("expected-job-display-name"),
				WorkflowName: new("expected-workflow"),
				HeadSHA:      new("0123456789abcdef0123456789abcdef01234567"),
				HeadBranch:   new("main"),
			},
		},
	}
	status.upsert(wi.Name, func(rec *WorkflowSnapshot) {
		rec.State = WorkflowRunning
	})

	// jobStarted has different Job name (which should NOT trigger mismatch),
	// but mismatched RunID, RunAttempt, Repo, Owner, Actor, Workflow, SHA, Ref
	jobStarted := &JobStartedInfo{
		RunID:           2000,
		RunAttempt:      2,
		Job:             "build", // $GITHUB_JOB YAML ID differs from display name, should NOT trigger mismatch
		Workflow:        "different-workflow",
		Repository:      "otherorg/other-repo",
		RepositoryOwner: "otherorg",
		Actor:           "other-actor",
		SHA:             "fedcba9876543210fedcba9876543210fedcba98",
		Ref:             "refs/heads/feature",
	}

	wi.reattributeIfMismatched(context.Background(), jobStarted, status)

	rec, ok := status.get(wi.Name)
	if !ok {
		t.Fatal("workflow record not found")
	}
	if rec.Result != "" {
		t.Errorf("expected empty Result after re-attribution, got %q", rec.Result)
	}
	if rec.Err != "" {
		t.Errorf("expected empty Err after re-attribution, got %q", rec.Err)
	}
	if rec.RunID != jobStarted.RunID {
		t.Errorf("expected RunID %d, got %d", jobStarted.RunID, rec.RunID)
	}
	if rec.RepoFullName != jobStarted.Repository {
		t.Errorf("expected RepoFullName %q, got %q", jobStarted.Repository, rec.RepoFullName)
	}
	if rec.WorkflowName != jobStarted.Workflow {
		t.Errorf("expected WorkflowName %q, got %q", jobStarted.Workflow, rec.WorkflowName)
	}
	if rec.JobID != 0 || rec.JobURL != "" {
		t.Errorf("expected stale JobID and JobURL to be cleared, got %d, %q", rec.JobID, rec.JobURL)
	}

	// Once the in_progress webhook has named the job in the run that was
	// actually started, the record refers to that job.
	wi.setAssignedJob(githubJob{Repo: "otherorg/other-repo", RunID: 2000, JobID: 600, Name: "build"})
	wi.reattributeIfMismatched(context.Background(), jobStarted, status)
	rec, _ = status.get(wi.Name)
	if rec.JobID != 600 {
		t.Errorf("expected JobID 600 from the in_progress event, got %d", rec.JobID)
	}
	if want := "https://github.com/otherorg/other-repo/actions/runs/2000/job/600"; rec.JobURL != want {
		t.Errorf("expected JobURL %q, got %q", want, rec.JobURL)
	}
}

func TestEnsureJobCompletedFoundByNameWhenJobIDZero(t *testing.T) {
	ctx := context.Background()
	rt := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/actions/runs/3/jobs") {
			jobsList := gogithub.Jobs{
				TotalCount: new(1),
				Jobs: []*gogithub.WorkflowJob{
					{
						ID:         new(int64(300)),
						Name:       new("Run macOS Tests (arm64)"),
						Status:     new("completed"),
						Conclusion: new("success"),
						RunID:      new(int64(3)),
					},
				},
			}
			data, _ := json.Marshal(jobsList)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(data)),
				Header:     make(http.Header),
			}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("not found"))}, nil
	})

	httpClient := &http.Client{Transport: rt}
	rc := NewRepoClients()
	rc.AddClient("cloudengio", "test-repo", operations.WithHTTPClient(httpClient))

	// Look up by display name with jobID = 0 succeeds:
	err := rc.EnsureJobCompletedOrCanceled(ctx, "cloudengio/test-repo", 3, 0, "Run macOS Tests (arm64)")
	if err != nil {
		t.Fatalf("expected nil error when matching display name with jobID 0, got: %v", err)
	}

	// Looking up by YAML ID "test-macos" (which does not match display name) fails:
	err = rc.EnsureJobCompletedOrCanceled(ctx, "cloudengio/test-repo", 3, 0, "test-macos")
	if err == nil {
		t.Fatal("expected error when searching by mismatched YAML ID, got nil")
	}
}

// fakeActions is a fake of the GitHub Actions API for one repository: jobs
// belong to runs, canceling a run completes its jobs, unless they are listed
// in stuck, and reruns are recorded.
type fakeActions struct {
	mu        sync.Mutex
	jobs      map[int64]*gogithub.WorkflowJob
	stuck     map[int64]bool
	canceled  []int64
	reran     []int64
	rerunCode int
}

func newFakeActions(jobs ...*gogithub.WorkflowJob) *fakeActions {
	f := &fakeActions{jobs: map[int64]*gogithub.WorkflowJob{}, stuck: map[int64]bool{}, rerunCode: http.StatusCreated}
	for _, j := range jobs {
		j.Status = new("in_progress")
		f.jobs[j.GetID()] = j
	}
	return f
}

func (f *fakeActions) calls() (canceled, reran []int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.canceled), slices.Clone(f.reran)
}

func (f *fakeActions) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(code int, v any) (*http.Response, error) {
		data, _ := json.Marshal(v)
		return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(data)), Header: make(http.Header)}, nil
	}
	var id int64
	switch {
	case r.Method == http.MethodGet && scan(r.URL.Path, "/repos/cloudengio/test-repo/actions/jobs/%d", &id):
		if j, ok := f.jobs[id]; ok {
			return reply(http.StatusOK, j)
		}
	case r.Method == http.MethodGet && scan(r.URL.Path, "/repos/cloudengio/test-repo/actions/runs/%d/jobs", &id):
		var jobs []*gogithub.WorkflowJob
		for _, j := range f.jobs {
			if j.GetRunID() == id {
				jobs = append(jobs, j)
			}
		}
		return reply(http.StatusOK, gogithub.Jobs{TotalCount: new(len(jobs)), Jobs: jobs})
	case r.Method == http.MethodPost && scan(r.URL.Path, "/repos/cloudengio/test-repo/actions/runs/%d/cancel", &id):
		f.canceled = append(f.canceled, id)
		for _, j := range f.jobs {
			if j.GetRunID() == id && !f.stuck[j.GetID()] {
				j.Status = new("completed")
			}
		}
		return reply(http.StatusAccepted, struct{}{})
	case r.Method == http.MethodPost && scan(r.URL.Path, "/repos/cloudengio/test-repo/actions/jobs/%d/rerun", &id):
		if f.rerunCode == http.StatusCreated {
			f.reran = append(f.reran, id)
		}
		return reply(f.rerunCode, struct{}{})
	}
	return reply(http.StatusNotFound, struct{}{})
}

func scan(path, format string, id *int64) bool {
	n, err := fmt.Sscanf(path, format, id)
	return err == nil && n == 1 && fmt.Sprintf(format, *id) == path
}

// cancelAndRerunSetup returns a handler with one live instance, w1, queued for
// job 500 in run 1000, which also has job 501, and a fake for the GitHub API.
func cancelAndRerunSetup(t *testing.T, extraJobs ...*gogithub.WorkflowJob) (*WorkflowEventHandler, *WorkflowInstance, *fakeActions) {
	t.Helper()
	jobs := append([]*gogithub.WorkflowJob{
		{ID: new(int64(500)), RunID: new(int64(1000)), Name: new("test-job")},
		{ID: new(int64(501)), RunID: new(int64(1000)), Name: new("sibling")},
	}, extraJobs...)
	fake := newFakeActions(jobs...)
	rc := NewRepoClients()
	rc.AddClient("cloudengio", "test-repo", operations.WithHTTPClient(&http.Client{Transport: fake}))

	status := newStatusTracker(0)
	mgr := newWorkflowInstanceManager(nil)
	inst := &WorkflowInstance{
		Name:         "w1",
		RunnerConfig: &RunnerConfig{VMPoolName: "pool"},
		Event: &gogithub.WorkflowJobEvent{
			Repo: &gogithub.Repository{FullName: new("cloudengio/test-repo")},
			WorkflowJob: &gogithub.WorkflowJob{
				ID:    new(int64(500)),
				RunID: new(int64(1000)),
				Name:  new("test-job"),
			},
		},
	}
	mgr.instances[inst.Name] = inst
	status.upsert(inst.Name, func(rec *WorkflowSnapshot) {
		rec.State = WorkflowRunning
		rec.RepoFullName = "cloudengio/test-repo"
		rec.RunID = 1000
		rec.JobID = 500
	})
	return &WorkflowEventHandler{clients: rc, status: status, workflowManager: mgr}, inst, fake
}

func TestCancelAndRerun(t *testing.T) {
	ctx := context.Background()

	t.Run("queued job", func(t *testing.T) {
		h, inst, fake := cancelAndRerunSetup(t)
		if err := h.CancelAndRerun(ctx, "missing"); !errors.Is(err, ErrWorkflowNotRunning) {
			t.Fatalf("expected ErrWorkflowNotRunning, got %v", err)
		}
		if err := h.CancelAndRerun(ctx, inst.Name); err != nil {
			t.Fatalf("CancelAndRerun failed: %v", err)
		}
		canceled, reran := fake.calls()
		if !slices.Equal(canceled, []int64{1000}) || !slices.Equal(reran, []int64{500}) {
			t.Errorf("canceled %v, reran %v: want [1000], [500]", canceled, reran)
		}
		rec, _ := h.status.get(inst.Name)
		if rec.State != WorkflowCanceled || rec.Err != "canceled and rerun requested" {
			t.Errorf("got state %q, err %q", rec.State, rec.Err)
		}
	})

	t.Run("job named by in_progress event", func(t *testing.T) {
		// GitHub gave w1's runner job 600 in run 2000 instead of job 500.
		h, inst, fake := cancelAndRerunSetup(t,
			&gogithub.WorkflowJob{ID: new(int64(600)), RunID: new(int64(2000)), Name: new("other-job")})
		h.handleInProgressEvent(ctx, &gogithub.WorkflowJobEvent{
			Action: new("in_progress"),
			Repo:   &gogithub.Repository{FullName: new("cloudengio/test-repo")},
			WorkflowJob: &gogithub.WorkflowJob{
				ID: new(int64(600)), RunID: new(int64(2000)), Name: new("other-job"), RunnerName: new(inst.Name),
			},
		})
		rec, _ := h.status.get(inst.Name)
		if rec.RunID != 2000 || rec.JobID != 600 || rec.JobName != "other-job" {
			t.Errorf("record not updated from in_progress event: %+v", rec)
		}
		// A later JobStarted for run 2000 agrees with the in_progress event.
		inst.setJobStarted(&JobStartedInfo{RunID: 2000})
		if err := h.CancelAndRerun(ctx, inst.Name); err != nil {
			t.Fatalf("CancelAndRerun failed: %v", err)
		}
		canceled, reran := fake.calls()
		if !slices.Equal(canceled, []int64{2000}) || !slices.Equal(reran, []int64{600}) {
			t.Errorf("canceled %v, reran %v: want [2000], [600]", canceled, reran)
		}
	})

	t.Run("different job not known", func(t *testing.T) {
		h, inst, fake := cancelAndRerunSetup(t)
		inst.setJobStarted(&JobStartedInfo{RunID: 2000, Repository: "cloudengio/test-repo"})
		for _, op := range []func(context.Context, string) error{h.CancelAndRerun, h.Cancel} {
			if err := op(ctx, inst.Name); err == nil || !strings.Contains(err.Error(), "which job is not known") {
				t.Errorf("got %v, want an error saying the job is not known", err)
			}
		}
		if canceled, reran := fake.calls(); len(canceled)+len(reran) != 0 {
			t.Errorf("GitHub was called: canceled %v, reran %v", canceled, reran)
		}
		if rec, _ := h.status.get(inst.Name); rec.State != WorkflowRunning {
			t.Errorf("state changed to %q", rec.State)
		}
	})

	t.Run("rerun fails", func(t *testing.T) {
		h, inst, fake := cancelAndRerunSetup(t)
		fake.rerunCode = http.StatusForbidden
		err := h.CancelAndRerun(ctx, inst.Name)
		if err == nil || !strings.Contains(err.Error(), "failed to rerun GitHub job 500") {
			t.Fatalf("got %v, want a rerun failure", err)
		}
		rec, _ := h.status.get(inst.Name)
		if rec.State != WorkflowCanceled || !strings.HasPrefix(rec.Err, "canceled; rerun failed: ") {
			t.Errorf("got state %q, err %q", rec.State, rec.Err)
		}
	})

	t.Run("run does not complete", func(t *testing.T) {
		h, inst, fake := cancelAndRerunSetup(t)
		fake.stuck[501] = true
		ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		defer cancel()
		err := h.CancelAndRerun(ctx, inst.Name)
		if err == nil || !strings.Contains(err.Error(), "did not complete") || !strings.Contains(err.Error(), "sibling (in_progress)") {
			t.Fatalf("got %v, want the run's pending job reported", err)
		}
		if _, reran := fake.calls(); len(reran) != 0 {
			t.Errorf("reran %v before the run completed", reran)
		}
		if rec, _ := h.status.get(inst.Name); !strings.HasPrefix(rec.Err, "canceled; rerun failed: ") {
			t.Errorf("got err %q", rec.Err)
		}
	})
}
