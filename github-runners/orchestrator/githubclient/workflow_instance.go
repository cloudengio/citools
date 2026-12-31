// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package githubclient

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cloudeng.io/errors"
	"cloudeng.io/logging/ctxlog"
	"cloudeng.io/sync/errgroup"
	"cloudeng.io/vms/vmspool"
	"github.com/cloudengio/citools/runners/macos/orchestrator/internal"
	"github.com/cloudengio/citools/runners/macos/orchestrator/vmsclient"
	gogithub "github.com/google/go-github/v89/github"
)

// WorkflowInstance represents a single instance of a workflow executed on a VM.
type WorkflowInstance struct {
	Name                        string
	RunStdoutStderr, DiagStdout io.Writer
	LogName, DiagName           string
	JobStarted                  *JobStartedInfo
	JobStartedRaw               []byte
	RunnerConfig                *RunnerConfig
	PoolConfig                  *vmsclient.PoolConfig
	Event                       *gogithub.WorkflowJobEvent
	RepoURL                     string
	vm                          *vmspool.VM
	token                       *gogithub.RegistrationToken
	logFile, diagLogs           *os.File
	vmMu                        sync.Mutex
	logsExtracted               bool
	vmStopped                   bool

	// jobMu guards JobStarted against readers on other goroutines, such as web
	// UI requests, and assigned.
	jobMu    sync.Mutex
	assigned *githubJob
}

// githubJob identifies a workflow job on GitHub.
type githubJob struct {
	Repo  string
	RunID int64
	JobID int64
	Name  string
}

func jobFromEvent(event *gogithub.WorkflowJobEvent) githubJob {
	return githubJob{
		Repo:  event.GetRepo().GetFullName(),
		RunID: event.GetWorkflowJob().GetRunID(),
		JobID: event.GetWorkflowJob().GetID(),
		Name:  event.GetWorkflowJob().GetName(),
	}
}

// setAssignedJob records the job that GitHub reports, via its in_progress
// webhook, as running on this instance's runner.
func (wi *WorkflowInstance) setAssignedJob(job githubJob) {
	wi.jobMu.Lock()
	defer wi.jobMu.Unlock()
	wi.assigned = &job
}

// assignedJob returns the job recorded by setAssignedJob, if any.
func (wi *WorkflowInstance) assignedJob() (githubJob, bool) {
	wi.jobMu.Lock()
	defer wi.jobMu.Unlock()
	if wi.assigned == nil {
		return githubJob{}, false
	}
	return *wi.assigned, true
}

func (wi *WorkflowInstance) setJobStarted(js *JobStartedInfo) {
	wi.jobMu.Lock()
	defer wi.jobMu.Unlock()
	wi.JobStarted = js
}

// jobStartedInfo returns JobStarted; use it from goroutines other than the
// one running the job.
func (wi *WorkflowInstance) jobStartedInfo() *JobStartedInfo {
	wi.jobMu.Lock()
	defer wi.jobMu.Unlock()
	return wi.JobStarted
}

// githubJob returns the job that this instance's runner is running: the one
// reported by the in_progress webhook if it has arrived, else the one it was
// queued for. It fails if the runner is known to have run a different job
// than it was queued for, but which one is not known.
func (wi *WorkflowInstance) githubJob() (githubJob, error) {
	if job, ok := wi.assignedJob(); ok {
		return job, nil
	}
	job := jobFromEvent(wi.Event)
	if js := wi.jobStartedInfo(); js != nil && js.RunID != 0 && js.RunID != job.RunID {
		return job, fmt.Errorf("workflow %q ran a job in run %d rather than the one it was queued for in run %d, and which job is not known: use GitHub to cancel or rerun it", wi.Name, js.RunID, job.RunID)
	}
	return job, nil
}

var runnerNameId atomic.Int64

func newWorkflowInstance(ctx context.Context, lm *internal.LogFileManager, runnerConfig *RunnerConfig, poolConfig *vmsclient.PoolConfig, event *gogithub.WorkflowJobEvent) *WorkflowInstance {
	timestamp := time.Now().Format("20060102-150405")
	runnerName := fmt.Sprintf("%s-%s-%04d", strings.TrimSuffix(runnerConfig.NamePrefix, "-"), timestamp, runnerNameId.Add(1))
	wfi := &WorkflowInstance{
		Name:         runnerName,
		Event:        event,
		RunnerConfig: runnerConfig,
		PoolConfig:   poolConfig,
	}
	logFile, diagLogs, err := lm.CreateTempFilesForJob(runnerName)
	if err != nil {
		ctxlog.Error(ctx, "failed to create temp log files", "err", err)
		wfi.RunStdoutStderr = os.Stdout
		wfi.DiagStdout = io.Discard // don't write tar output to stderr, as it will be captured in the job log file
		wfi.LogName = "stdout/stderr"
		wfi.DiagName = "stdout/stderr"
		wfi.RepoURL = event.GetRepo().GetHTMLURL()
		return wfi
	}
	wfi.RunStdoutStderr = io.MultiWriter(logFile, os.Stdout)
	wfi.DiagStdout = diagLogs
	wfi.logFile = logFile
	wfi.diagLogs = diagLogs
	wfi.LogName = logFile.Name()
	wfi.DiagName = diagLogs.Name()
	wfi.RepoURL = event.GetRepo().GetHTMLURL()
	return wfi
}

// GetVM implements vmspool.CompletedVM, returning the VM associated with this
// workflow instance, or nil if it never acquired one.
func (wi *WorkflowInstance) GetVM() *vmspool.VM {
	return wi.vm
}

// GetLogger implements vmspool.CompletedVM, returning a logger enriched with workflow instance details.
func (wi *WorkflowInstance) GetLogger(logger *slog.Logger) *slog.Logger {
	logger = LoggerWithEvent(logger, wi.Event)
	logger = LoggerWithWorkflowInstance(logger, wi)
	return logger
}

// AcquireVMAndToken acquires a VM and github registration token concurrently.
func (wi *WorkflowInstance) AcquireVMAndToken(ctx context.Context, pools *vmsclient.Pools, repoClients *RepoClients) error {
	var g errgroup.T

	poolName := wi.RunnerConfig.VMPoolName
	var token *gogithub.RegistrationToken
	var vm *vmspool.VM
	g.Go(func() error {
		var err error
		repoFullName := wi.Event.GetRepo().GetFullName()
		token, err = repoClients.GetTokenFullName(ctx, repoFullName)
		if err != nil {
			return fmt.Errorf("failed to get registration token for %s: %w", repoFullName, err)
		}
		return nil
	})

	g.Go(func() error {
		var err error
		vm, err = pools.Acquire(ctx, poolName)
		if err != nil {
			return fmt.Errorf("failed to acquire VM from pool %s: %w", poolName, err)
		}
		return nil
	})

	if err := g.Wait(); err != nil {
		if vm != nil {
			vm.Delete(ctx) //nolint:errcheck // best effort cleanup of a VM that was never used.
		}
		return err
	}
	wi.vm = vm
	wi.token = token
	return nil

}

func (wi *WorkflowInstance) Close(ctx context.Context) {
	if wi.logFile != nil {
		if err := wi.logFile.Close(); err != nil {
			ctxlog.Error(ctx, "failed to close log file", "file", wi.logFile.Name(), "err", err)
		}
	}
	if wi.diagLogs != nil {
		if err := wi.diagLogs.Close(); err != nil {
			ctxlog.Error(ctx, "failed to close diag log file", "file", wi.diagLogs.Name(), "err", err)
		}
	}
}

// ExtractLogs extracts job-started info and diagnostic logs from the VM.
// It is guaranteed to run at most once, and always before the VM is stopped.
func (wi *WorkflowInstance) ExtractLogs(ctx context.Context) error {
	wi.vmMu.Lock()
	defer wi.vmMu.Unlock()
	if wi.logsExtracted || wi.vmStopped || wi.vm == nil {
		return nil
	}
	wi.logsExtracted = true

	if wi.PoolConfig == nil || wi.RunnerConfig == nil {
		return nil
	}
	shr := newSelfHostedRunner(wi, wi.RepoURL, "")

	jobStarted, rawData, jsErr := shr.readJobStarted(ctx, wi.vm)
	if jsErr != nil {
		ctxlog.Warn(ctx, "failed to read job-started info from VM", "vm", wi.vm.ID(), "error", jsErr)
	} else {
		ctxlog.Info(ctx, "read job-started info from VM",
			"vm", wi.vm.ID(),
			"run_id", jobStarted.RunID,
			"job", jobStarted.Job,
			"workflow", jobStarted.Workflow,
			"repo", jobStarted.Repository,
		)
		wi.setJobStarted(jobStarted)
		wi.JobStartedRaw = rawData
	}

	if wi.DiagStdout != nil {
		stderr := bytes.NewBuffer(make([]byte, 0, 1024))
		if err := shr.extractLogs(ctx, wi.vm, wi.DiagStdout, stderr); err != nil {
			ctxlog.Error(ctx, "failed to extract _diag directory", "vm", wi.vm.ID(), "error", err, "stderr", stderr.String())
			return err
		}
	}
	return nil
}

// StopAndReleaseVM ensures diagnostic logs are extracted before the VM is stopped,
// and then stops and releases the VM. It guarantees StopAndRelease is called at most once,
// and never concurrently with log extraction.
func (wi *WorkflowInstance) StopAndReleaseVM(ctx context.Context, timeout time.Duration) (error, error) {
	_ = wi.ExtractLogs(ctx)

	wi.vmMu.Lock()
	defer wi.vmMu.Unlock()
	if wi.vmStopped || wi.vm == nil {
		return nil, nil
	}
	wi.vmStopped = true

	ctxlog.Info(ctx, "stopping vm", "vm", wi.vm.ID())
	return wi.vm.StopAndRelease(ctx, timeout)
}

// RunJob runs the job on the instance's VM and returns the local outcome (nil on
// success). The VM has finished running by the time this returns. It examines
// the jobStarted data reported by the VM's start hook, compares it with the
// workflow instance values (reporting errors to logs and UI if they differ), and
// ensures that the job status on GitHub is completed or canceled.
// The job is parked in the completion queue of the pool its VM came from, see
// vmspool.VM.CompletionQueue, so the queue is not a parameter: the VM is.
func (wi *WorkflowInstance) RunJob(ctx context.Context, clients *RepoClients, status *statusTracker) error {
	if wi.vm == nil || wi.token == nil {
		ctxlog.Error(ctx, "VM or token not initialized for workflow instance", "workflow_instance", wi.Name)
		return fmt.Errorf("VM or token not initialized for workflow instance %s", wi.Name)
	}
	shr := newSelfHostedRunner(wi, wi.RepoURL, wi.token.GetToken())
	jobStarted, runErr := shr.runQueuedJob(ctx, wi)

	var errs errors.M
	errs.Append(runErr)

	// a) Compare jobStarted values with values in wi based on guaranteed identical fields:
	// Run ID, Run Attempt, Repository Name, Repository Owner, Triggering Actor,
	// and Workflow Name. If they differ (e.g. a runner picked up a different queued
	// job due to GitHub's job-dispatch race), re-attribute the snapshot to the
	// actual job rather than failing the run.
	wi.reattributeIfMismatched(ctx, jobStarted, status)

	// b) Regardless of any error from runQueuedJob, ensure record status on GitHub is completed or canceled
	if clients != nil {
		targetRepo := ""
		if jobStarted != nil && jobStarted.Repository != "" {
			targetRepo = jobStarted.Repository
		} else if wi.Event != nil && wi.Event.GetRepo() != nil {
			targetRepo = wi.Event.GetRepo().GetFullName()
		}

		targetRunID := int64(0)
		if jobStarted != nil && jobStarted.RunID != 0 {
			targetRunID = jobStarted.RunID
		} else if wi.Event != nil && wi.Event.GetWorkflowJob() != nil {
			targetRunID = wi.Event.GetWorkflowJob().GetRunID()
		}

		targetJobName := ""
		if wi.Event != nil && wi.Event.GetWorkflowJob() != nil && wi.Event.GetWorkflowJob().GetName() != "" {
			targetJobName = wi.Event.GetWorkflowJob().GetName()
		} else if jobStarted != nil && jobStarted.Job != "" {
			targetJobName = jobStarted.Job
		}

		targetJobID := int64(0)
		if wi.Event != nil && wi.Event.GetWorkflowJob() != nil {
			if jobStarted == nil || jobStarted.RunID == 0 || jobStarted.RunID == wi.Event.GetWorkflowJob().GetRunID() {
				targetJobID = wi.Event.GetWorkflowJob().GetID()
			}
		}

		if targetRepo != "" && (targetRunID != 0 || targetJobID != 0) {
			if ghErr := clients.EnsureJobCompletedOrCanceled(ctx, targetRepo, targetRunID, targetJobID, targetJobName); ghErr != nil {
				ctxlog.Error(ctx, "failed to ensure job completed or canceled on GitHub",
					"workflow_instance", wi.Name,
					"repo", targetRepo,
					"run_id", targetRunID,
					"job_id", targetJobID,
					"error", ghErr,
				)
				if wi.RunStdoutStderr != nil {
					fmt.Fprintf(wi.RunStdoutStderr, "\nERROR: failed to ensure job completed/canceled on GitHub: %v\n", ghErr) //nolint:errcheck
				}
				if status != nil {
					status.upsert(wi.Name, func(rec *WorkflowSnapshot) {
						if rec.Err == "" {
							rec.Err = ghErr.Error()
						}
					})
				}
				errs.Append(ghErr)
			}
		}
	}

	return errs.Err()
}

func newWorkflowInstanceManager(lm *internal.LogFileManager) *workflowInstanceManager {
	return &workflowInstanceManager{
		lm:        lm,
		instances: make(map[string]*WorkflowInstance),
	}
}

type workflowInstanceManager struct {
	mu        sync.Mutex
	lm        *internal.LogFileManager
	instances map[string]*WorkflowInstance
}

func (m *workflowInstanceManager) newInstance(ctx context.Context, runnerConfig *RunnerConfig, poolConfig *vmsclient.PoolConfig, event *gogithub.WorkflowJobEvent) *WorkflowInstance {
	instance := newWorkflowInstance(ctx, m.lm, runnerConfig, poolConfig, event)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.instances[instance.Name] = instance
	return instance
}

func (m *workflowInstanceManager) getInstance(name string) (*WorkflowInstance, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	instance, ok := m.instances[name]
	return instance, ok
}

func (m *workflowInstanceManager) deleteInstance(ctx context.Context, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	inst, ok := m.instances[name]
	if ok {
		inst.Close(ctx)
	}
	delete(m.instances, name)
}

// reattributeIfMismatched compares jobStarted reported by the runner's start
// hook against wi.Event. If GitHub dispatched a different queued job to the
// runner, it logs a warning and updates the status snapshot to reflect the
// actual run rather than failing the job.
func (wi *WorkflowInstance) reattributeIfMismatched(ctx context.Context, jobStarted *JobStartedInfo, status *statusTracker) {
	if jobStarted == nil {
		return
	}
	ev := wi.Event
	expectedRunID := ev.GetWorkflowJob().GetRunID()
	expectedRepo := ev.GetRepo().GetFullName()
	expectedWorkflow := ev.GetWorkflowJob().GetWorkflowName()
	// Each check compares a $GITHUB_* value reported by the runner with the
	// corresponding field of the queued event; empty or zero values are not
	// compared.
	checks := []struct {
		name               string
		assigned, expected string
		fold               bool
	}{
		{"run_id", fmtID(jobStarted.RunID), fmtID(expectedRunID), false},
		{"run_attempt", fmtID(jobStarted.RunAttempt), fmtID(ev.GetWorkflowJob().GetRunAttempt()), false},
		{"repository", jobStarted.Repository, expectedRepo, true},
		{"repository_owner", jobStarted.RepositoryOwner, ev.GetRepo().GetOwner().GetLogin(), true},
		{"actor", jobStarted.Actor, ev.GetSender().GetLogin(), true},
		{"workflow", jobStarted.Workflow, expectedWorkflow, false},
	}
	var diffs []string
	for _, c := range checks {
		if c.assigned == "" || c.expected == "" {
			continue
		}
		if c.assigned == c.expected || (c.fold && strings.EqualFold(c.assigned, c.expected)) {
			continue
		}
		diffs = append(diffs, fmt.Sprintf("%s mismatch: assigned=%q expected=%q", c.name, c.assigned, c.expected))
	}

	if len(diffs) == 0 {
		return
	}

	diffMsg := fmt.Sprintf("assigned workflow run differs from queued event (re-attributing): %s", strings.Join(diffs, "; "))
	ctxlog.Warn(ctx, diffMsg, "workflow_instance", wi.Name,
		"assigned_run_id", jobStarted.RunID, "expected_run_id", expectedRunID,
		"assigned_repo", jobStarted.Repository, "expected_repo", expectedRepo)
	if wi.RunStdoutStderr != nil {
		fmt.Fprintf(wi.RunStdoutStderr, "\nWARN: %s\n", diffMsg) //nolint:errcheck
	}
	if status != nil {
		status.upsert(wi.Name, func(rec *WorkflowSnapshot) {
			repo := rec.RepoFullName
			if jobStarted.Repository != "" && !strings.EqualFold(jobStarted.Repository, expectedRepo) {
				rec.RepoFullName = jobStarted.Repository
				rec.RepoURL = "https://github.com/" + jobStarted.Repository
				repo = jobStarted.Repository
			}
			if jobStarted.RunID != 0 && jobStarted.RunID != expectedRunID {
				// The job is known only if the in_progress webhook for this
				// runner reported one in the same run.
				rec.RunID = jobStarted.RunID
				rec.JobID, rec.JobURL = 0, ""
				if job, ok := wi.assignedJob(); ok && job.RunID == jobStarted.RunID {
					rec.JobID = job.JobID
					rec.JobURL = jobURL(repo, job.RunID, job.JobID)
				}
			}
			if jobStarted.Workflow != "" && jobStarted.Workflow != expectedWorkflow {
				rec.WorkflowName = jobStarted.Workflow
			}
		})
	}
}

// jobURL returns the GitHub web URL for a job, or "" if any part is unknown.
func jobURL(repo string, runID, jobID int64) string {
	if repo == "" || runID == 0 || jobID == 0 {
		return ""
	}
	return fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", repo, runID, jobID)
}

// fmtID formats a GitHub ID for comparison, with zero, meaning unknown, as "".
func fmtID(id int64) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}
