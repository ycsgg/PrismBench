package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/store"
)

// RetryFailedOptions configures POST /api/v1/jobs/{id}/retry-failed.
type RetryFailedOptions struct {
	TrialIDs       []string
	IncludeTimeout bool
}

type retryFailedRequest struct {
	TrialIDs       []string `json:"trial_ids,omitempty"`
	IncludeTimeout bool     `json:"include_timeout,omitempty"`
}

type updateJobConcurrencyRequest struct {
	Concurrency *int `json:"concurrency"`
}

// --- Control-Plane Desired-State Operations (thin SQLite writes + Reconciler.Poke) ---

// UpdateJobConcurrency updates a job's live concurrency limit without interrupting running attempts.
func (s *Server) UpdateJobConcurrency(ctx context.Context, jobID string, concurrency int) (*domain.Job, error) {
	if concurrency < 0 {
		concurrency = 0
	}
	job, err := s.store.SetJobConcurrency(ctx, jobID, concurrency)
	if err != nil || job == nil {
		return job, err
	}
	s.bus.Publish(jobID, "job.updated", *job)
	if s.reconciler != nil {
		s.reconciler.Poke()
	}
	return job, nil
}

// PauseJob sets a non-terminal job's desired_state to paused and pokes the Reconciler.
func (s *Server) PauseJob(ctx context.Context, jobID string) (*domain.Job, error) {
	job, err := s.store.GetJob(ctx, jobID)
	if err != nil || job == nil {
		return job, err
	}
	if isTerminalJobStatus(job.Status) {
		return nil, fmt.Errorf("job %q is %s: %w", jobID, job.Status, ErrJobNotActive)
	}
	updated, err := s.store.SetJobDesiredState(ctx, jobID, domain.JobDesiredPaused)
	if err != nil || updated == nil {
		return updated, err
	}
	s.bus.Publish(jobID, "job.updated", *updated)
	if s.reconciler != nil {
		s.reconciler.Poke()
	}
	return updated, nil
}

// ResumeJob sets a non-terminal job's desired_state back to active and pokes the Reconciler.
func (s *Server) ResumeJob(ctx context.Context, jobID string) (*domain.Job, error) {
	job, err := s.store.GetJob(ctx, jobID)
	if err != nil || job == nil {
		return job, err
	}
	if isTerminalJobStatus(job.Status) {
		return nil, fmt.Errorf("job %q is %s: %w", jobID, job.Status, ErrJobNotActive)
	}
	updated, err := s.store.SetJobDesiredState(ctx, jobID, domain.JobDesiredActive)
	if err != nil || updated == nil {
		return updated, err
	}
	s.bus.Publish(jobID, "job.updated", *updated)
	if s.reconciler != nil {
		s.reconciler.Poke()
	}
	return updated, nil
}

// CancelJob sets a job's desired_state to cancelled and pokes the Reconciler.
func (s *Server) CancelJob(ctx context.Context, jobID string) (*domain.Job, error) {
	job, err := s.store.GetJob(ctx, jobID)
	if err != nil || job == nil {
		return job, err
	}
	if isTerminalJobStatus(job.Status) {
		return job, nil
	}
	updated, err := s.store.SetJobDesiredState(ctx, jobID, domain.JobDesiredCancelled)
	if err != nil || updated == nil {
		return updated, err
	}
	s.bus.Publish(jobID, "job.updated", *updated)
	if s.reconciler != nil {
		s.reconciler.Poke()
	}
	return updated, nil
}

// PauseTrial sets a single non-terminal trial's desired_state to pause.
func (s *Server) PauseTrial(ctx context.Context, trialID string) (*domain.Trial, error) {
	trial, err := s.store.GetTrial(ctx, trialID)
	if err != nil || trial == nil {
		return trial, err
	}
	if isTerminalTrialStatus(trial.Status) {
		return nil, fmt.Errorf("trial %q is %s: %w", trialID, trial.Status, ErrTrialTerminal)
	}
	job, err := s.store.GetJob(ctx, trial.JobID)
	if err != nil {
		return nil, err
	}
	if job == nil || isTerminalJobStatus(job.Status) || job.DesiredState == domain.JobDesiredCancelled {
		return nil, fmt.Errorf("job %q is not active: %w", trial.JobID, ErrJobNotActive)
	}
	updated, err := s.store.SetTrialDesiredState(ctx, trialID, domain.TrialDesiredPause)
	if err != nil || updated == nil {
		return updated, err
	}
	s.bus.Publish(updated.JobID, "trial.updated", *updated)
	if s.reconciler != nil {
		s.reconciler.Poke()
	}
	return updated, nil
}

// ResumeTrial sets a single non-terminal trial's desired_state back to run.
func (s *Server) ResumeTrial(ctx context.Context, trialID string) (*domain.Trial, error) {
	trial, err := s.store.GetTrial(ctx, trialID)
	if err != nil || trial == nil {
		return trial, err
	}
	if isTerminalTrialStatus(trial.Status) {
		return nil, fmt.Errorf("trial %q is %s: %w", trialID, trial.Status, ErrTrialTerminal)
	}
	job, err := s.store.GetJob(ctx, trial.JobID)
	if err != nil {
		return nil, err
	}
	if job == nil || isTerminalJobStatus(job.Status) || job.DesiredState == domain.JobDesiredCancelled {
		return nil, fmt.Errorf("job %q is not active: %w", trial.JobID, ErrJobNotActive)
	}
	if job.DesiredState == domain.JobDesiredPaused {
		return nil, fmt.Errorf("job %q is paused; resume the job first: %w", job.ID, ErrJobPaused)
	}
	updated, err := s.store.SetTrialDesiredState(ctx, trialID, domain.TrialDesiredRun)
	if err != nil || updated == nil {
		return updated, err
	}
	s.bus.Publish(updated.JobID, "trial.updated", *updated)
	if s.reconciler != nil {
		s.reconciler.Poke()
	}
	return updated, nil
}

// CancelTrial sets a single trial's desired_state to cancel without affecting sibling trials.
func (s *Server) CancelTrial(ctx context.Context, trialID string) (*domain.Trial, error) {
	trial, err := s.store.GetTrial(ctx, trialID)
	if err != nil || trial == nil {
		return trial, err
	}
	if isTerminalTrialStatus(trial.Status) {
		return trial, nil
	}
	updated, err := s.store.SetTrialDesiredState(ctx, trialID, domain.TrialDesiredCancel)
	if err != nil || updated == nil {
		return updated, err
	}
	if s.leases != nil {
		s.leases.ReleaseTrialLeases(trialID)
	}
	s.bus.Publish(updated.JobID, "trial.updated", *updated)
	if s.reconciler != nil {
		s.reconciler.Poke()
	}
	return updated, nil
}

// RetryTrial atomically creates Attempt N+1 for a single terminal trial (keeping prior attempts intact)
// and pokes the Reconciler to dispatch it.
func (s *Server) RetryTrial(ctx context.Context, trialID string) (*domain.Job, *domain.Trial, error) {
	att, err := s.store.CreateRetryAttempt(ctx, trialID, domain.AttemptTriggerManualRetry)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, fmt.Errorf("trial %q: %w", trialID, ErrNotFound)
		}
		if errors.Is(err, store.ErrTrialActive) {
			return nil, nil, fmt.Errorf("trial %q is not terminal: %w", trialID, ErrTrialActive)
		}
		return nil, nil, err
	}
	trial, err := s.store.GetTrial(ctx, trialID)
	if err != nil {
		return nil, nil, err
	}
	job, err := s.store.GetJob(ctx, att.JobID)
	if err != nil {
		return nil, trial, err
	}
	if trial != nil {
		s.bus.Publish(att.JobID, "trial.updated", *trial)
	}
	if job != nil {
		s.bus.Publish(att.JobID, "job.updated", *job)
	}
	if s.reconciler != nil {
		s.reconciler.Poke()
	}
	return job, trial, nil
}

// RetryFailedTrials atomically creates new pending Attempts for failed/cancelled (or explicitly
// selected / timed-out) terminal trials in a finished job and pokes the Reconciler.
func (s *Server) RetryFailedTrials(ctx context.Context, jobID string, opts RetryFailedOptions) (*domain.Job, []string, error) {
	job, err := s.store.GetJob(ctx, jobID)
	if err != nil {
		return nil, nil, err
	}
	if job == nil {
		return nil, nil, fmt.Errorf("job %q: %w", jobID, ErrNotFound)
	}
	if !isTerminalJobStatus(job.Status) {
		return nil, nil, fmt.Errorf("job %q is already %s: %w", jobID, job.Status, ErrTrialActive)
	}

	allTrials, err := s.store.ListTrialsByJob(ctx, jobID)
	if err != nil {
		return nil, nil, err
	}

	var targetIDs []string
	if len(opts.TrialIDs) > 0 {
		byID := make(map[string]domain.Trial, len(allTrials))
		for _, tr := range allTrials {
			byID[tr.ID] = tr
		}
		seen := make(map[string]bool, len(opts.TrialIDs))
		for _, rawID := range opts.TrialIDs {
			tid := strings.TrimSpace(rawID)
			if tid == "" || seen[tid] {
				continue
			}
			seen[tid] = true
			tr, ok := byID[tid]
			if !ok {
				return nil, nil, fmt.Errorf("trial %q does not belong to job %q: %w", tid, jobID, ErrBadRequest)
			}
			if !isTerminalTrialStatus(tr.Status) {
				return nil, nil, fmt.Errorf("trial %q is still active (%s): %w", tid, tr.Status, ErrTrialActive)
			}
			targetIDs = append(targetIDs, tr.ID)
		}
	} else {
		for _, tr := range allTrials {
			if tr.Status == domain.StatusFailed || tr.Status == domain.StatusCancelled {
				targetIDs = append(targetIDs, tr.ID)
				continue
			}
			if opts.IncludeTimeout && tr.Status == domain.StatusCompleted &&
				((tr.Runtime != nil && tr.Runtime.TerminationReason == domain.TerminationWallTimeout) ||
					(tr.Reward != nil && strings.EqualFold(strings.TrimSpace(tr.Reward.Status), "timeout"))) {
				targetIDs = append(targetIDs, tr.ID)
			}
		}
	}
	if len(targetIDs) == 0 {
		return nil, nil, fmt.Errorf("no eligible trials to retry: %w", ErrBadRequest)
	}

	created, err := s.store.BatchCreateRetryAttempts(ctx, jobID, domain.AttemptTriggerManualRetry, targetIDs)
	if err != nil {
		return nil, nil, err
	}
	if len(created) == 0 {
		return nil, nil, fmt.Errorf("no eligible trials to retry: %w", ErrBadRequest)
	}

	retriedIDs := make([]string, 0, len(created))
	for _, att := range created {
		retriedIDs = append(retriedIDs, att.TrialID)
		if tr, tErr := s.store.GetTrial(ctx, att.TrialID); tErr == nil && tr != nil {
			s.bus.Publish(jobID, "trial.updated", *tr)
		}
	}
	refreshed, err := s.store.GetJob(ctx, jobID)
	if err != nil {
		return nil, nil, err
	}
	if refreshed != nil {
		s.bus.Publish(jobID, "job.updated", *refreshed)
	}
	if s.reconciler != nil {
		s.reconciler.Poke()
	}
	return refreshed, retriedIDs, nil
}

// --- HTTP Handlers ---

// handleUpdateJobConcurrency handles PATCH /api/v1/jobs/{id}/concurrency.
func (s *Server) handleUpdateJobConcurrency(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(r.PathValue("id"))
	if jobID == "" {
		writeError(w, http.StatusBadRequest, "job id is required")
		return
	}
	var req updateJobConcurrencyRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "read request body: "+err.Error())
		return
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	if req.Concurrency == nil || *req.Concurrency < 0 {
		writeError(w, http.StatusBadRequest, "concurrency must be an integer >= 0 (0 = unlimited)")
		return
	}
	job, err := s.UpdateJobConcurrency(r.Context(), jobID, *req.Concurrency)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("job %q not found", jobID))
		return
	}
	writeJSON(w, http.StatusOK, job)
}

// handlePauseJob handles POST /api/v1/jobs/{id}/pause.
func (s *Server) handlePauseJob(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(r.PathValue("id"))
	if jobID == "" {
		writeError(w, http.StatusBadRequest, "job id is required")
		return
	}
	job, err := s.PauseJob(r.Context(), jobID)
	if err != nil {
		if errors.Is(err, ErrJobNotActive) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("job %q not found", jobID))
		return
	}
	writeJSON(w, http.StatusOK, job)
}

// handleResumeJob handles POST /api/v1/jobs/{id}/resume.
func (s *Server) handleResumeJob(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(r.PathValue("id"))
	if jobID == "" {
		writeError(w, http.StatusBadRequest, "job id is required")
		return
	}
	job, err := s.ResumeJob(r.Context(), jobID)
	if err != nil {
		if errors.Is(err, ErrJobNotActive) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("job %q not found", jobID))
		return
	}
	writeJSON(w, http.StatusOK, job)
}

// handlePauseTrial handles POST /api/v1/trials/{id}/pause.
func (s *Server) handlePauseTrial(w http.ResponseWriter, r *http.Request) {
	trialID := strings.TrimSpace(r.PathValue("id"))
	if trialID == "" {
		writeError(w, http.StatusBadRequest, "trial id is required")
		return
	}
	trial, err := s.PauseTrial(r.Context(), trialID)
	if err != nil {
		if errors.Is(err, ErrJobNotActive) || errors.Is(err, ErrTrialTerminal) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if trial == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("trial %q not found", trialID))
		return
	}
	writeJSON(w, http.StatusOK, trial)
}

// handleResumeTrial handles POST /api/v1/trials/{id}/resume.
func (s *Server) handleResumeTrial(w http.ResponseWriter, r *http.Request) {
	trialID := strings.TrimSpace(r.PathValue("id"))
	if trialID == "" {
		writeError(w, http.StatusBadRequest, "trial id is required")
		return
	}
	trial, err := s.ResumeTrial(r.Context(), trialID)
	if err != nil {
		if errors.Is(err, ErrJobNotActive) || errors.Is(err, ErrJobPaused) || errors.Is(err, ErrTrialTerminal) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if trial == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("trial %q not found", trialID))
		return
	}
	writeJSON(w, http.StatusOK, trial)
}

// handleCancelTrial handles POST /api/v1/trials/{id}/cancel.
func (s *Server) handleCancelTrial(w http.ResponseWriter, r *http.Request) {
	trialID := strings.TrimSpace(r.PathValue("id"))
	if trialID == "" {
		writeError(w, http.StatusBadRequest, "trial id is required")
		return
	}
	trial, err := s.CancelTrial(r.Context(), trialID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if trial == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("trial %q not found", trialID))
		return
	}
	writeJSON(w, http.StatusOK, trial)
}

// handleRetryTrial handles POST /api/v1/trials/{id}/retry.
func (s *Server) handleRetryTrial(w http.ResponseWriter, r *http.Request) {
	trialID := strings.TrimSpace(r.PathValue("id"))
	if trialID == "" {
		writeError(w, http.StatusBadRequest, "trial id is required")
		return
	}
	job, trial, err := s.RetryTrial(r.Context(), trialID)
	if err != nil {
		if errors.Is(err, ErrTrialActive) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if trial == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("trial %q not found", trialID))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"job":   job,
		"trial": trial,
	})
}

// handleRetryFailedTrials handles POST /api/v1/jobs/{id}/retry-failed.
func (s *Server) handleRetryFailedTrials(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(r.PathValue("id"))
	if jobID == "" {
		writeError(w, http.StatusBadRequest, "job id is required")
		return
	}

	var req retryFailedRequest
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeError(w, http.StatusBadRequest, "read request body: "+err.Error())
			return
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
				return
			}
		}
	}

	refreshed, retriedIDs, err := s.RetryFailedTrials(r.Context(), jobID, RetryFailedOptions{
		TrialIDs:       req.TrialIDs,
		IncludeTimeout: req.IncludeTimeout,
	})
	if err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, ErrTrialActive):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, ErrBadRequest):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"job":               refreshed,
		"retried_trial_ids": retriedIDs,
	})
}

// handleDeleteJob handles DELETE /api/v1/jobs/{id}.
// Rejects non-terminal jobs with 409 unless ?force=true is supplied.
// When ?force=true: drain-before-delete (SetJobDesiredState(cancelled) -> Poke -> WaitJobTerminal(10s)
// -> synchronous ReapJobNow for any remaining attempts/containers -> DeleteJob -> RemoveJobDir).
func (s *Server) handleDeleteJob(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(r.PathValue("id"))
	if jobID == "" {
		writeError(w, http.StatusBadRequest, "job id is required")
		return
	}

	job, err := s.store.GetJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("job %q not found", jobID))
		return
	}

	forceVal := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("force")))
	force := forceVal == "true" || forceVal == "1"
	isRunning := !isTerminalJobStatus(job.Status) || (s.reconciler != nil && s.reconciler.IsJobActive(jobID))

	if isRunning && !force {
		writeError(w, http.StatusConflict, "job is still running; cancel first or pass ?force=true")
		return
	}
	if isRunning && force {
		if _, err := s.CancelJob(r.Context(), jobID); err != nil {
			writeError(w, http.StatusInternalServerError, "cancel job before delete: "+err.Error())
			return
		}
		if s.reconciler != nil {
			waitCtx, waitCancel := context.WithTimeout(r.Context(), 10*time.Second)
			terminal := s.reconciler.WaitJobTerminal(waitCtx, jobID)
			waitCancel()
			if !terminal {
				reapCtx, reapCancel := context.WithTimeout(context.Background(), 20*time.Second)
				_ = s.reconciler.ReapJobNow(reapCtx, jobID)
				reapCancel()
			}
		}
	}

	deleted, err := s.store.DeleteJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, fmt.Sprintf("job %q not found", jobID))
		return
	}

	if s.liveSync != nil {
		s.liveSync.CancelJob(jobID)
	}
	if s.artifacts != nil {
		_ = s.artifacts.RemoveJobDir(jobID)
		_ = os.RemoveAll(filepath.Join(filepath.Dir(s.artifacts.RootDir()), "jobs", jobID))
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"deleted": true,
		"id":      jobID,
	})
}

// handleSyncAssets handles POST /api/v1/assets/sync.
func (s *Server) handleSyncAssets(w http.ResponseWriter, r *http.Request) {
	summary, err := store.SyncWorkspaceAssets(r.Context(), s.store, s.workspaceDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if summary == nil {
		summary = &store.SyncSummary{}
	}
	warnings := summary.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"assets_loaded": summary.AssetsLoaded,
		"tasks_loaded":  summary.TasksLoaded,
		"warnings":      warnings,
	})
}

func isTerminalJobStatus(status string) bool {
	return status == domain.StatusCompleted || status == domain.StatusFailed || status == domain.StatusCancelled
}

func isTerminalTrialStatus(status string) bool {
	return status == domain.StatusCompleted || status == domain.StatusFailed || status == domain.StatusCancelled
}
