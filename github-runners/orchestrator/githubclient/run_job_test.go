// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package githubclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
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
	if rec.JobID != 0 {
		t.Errorf("expected stale JobID to be cleared, got %d", rec.JobID)
	}
	wantURL := "https://github.com/otherorg/other-repo/actions/runs/2000"
	if rec.JobURL != wantURL {
		t.Errorf("expected JobURL %q, got %q", wantURL, rec.JobURL)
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

func TestCancelAndRerun(t *testing.T) {
	ctx := context.Background()
	var canceled, reran bool
	rt := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/actions/jobs/500"):
			status := "in_progress"
			if canceled {
				status = "completed"
			}
			data, _ := json.Marshal(gogithub.WorkflowJob{
				ID:     new(int64(500)),
				RunID:  new(int64(1000)),
				Name:   new("test-job"),
				Status: new(status),
			})
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(data)),
				Header:     make(http.Header),
			}, nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/actions/runs/1000/cancel"):
			canceled = true
			return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/actions/jobs/500/rerun"):
			if !canceled {
				return &http.Response{StatusCode: http.StatusConflict, Body: io.NopCloser(strings.NewReader("not canceled"))}, nil
			}
			reran = true
			return &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("not found"))}, nil
		}
	})

	rc := NewRepoClients()
	rc.AddClient("cloudengio", "test-repo", operations.WithHTTPClient(&http.Client{Transport: rt}))

	status := newStatusTracker(0)
	mgr := newWorkflowInstanceManager(nil)
	inst := &WorkflowInstance{
		Name: "w1",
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

	h := &WorkflowEventHandler{
		clients:         rc,
		status:          status,
		workflowManager: mgr,
	}

	if err := h.CancelAndRerun(ctx, "missing"); !errors.Is(err, ErrWorkflowNotRunning) {
		t.Fatalf("expected ErrWorkflowNotRunning, got %v", err)
	}

	if err := h.CancelAndRerun(ctx, inst.Name); err != nil {
		t.Fatalf("CancelAndRerun failed: %v", err)
	}
	if !canceled {
		t.Error("expected CancelWorkflowRun to be called")
	}
	if !reran {
		t.Error("expected RerunWorkflowJob to be called")
	}
	rec, ok := status.get(inst.Name)
	if !ok || rec.State != WorkflowCanceled {
		t.Errorf("expected state %q, got %+v", WorkflowCanceled, rec)
	}
}

// Suppress unused import warnings if any
var _ sync.Mutex
