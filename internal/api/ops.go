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

type resumeFailedRequest struct {
	TrialIDs []string `json:"trial_ids,omitempty"`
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

// ResumeTrial resumes a paused trial, OR reopens a failed/cancelled trial's active attempt
// for cold-swap continuation from its preserved workspace and harness-state directory
// (keeping full fresh Retry separate via RetryTrial).
func (s *Server) ResumeTrial(ctx context.Context, trialID string) (*domain.Trial, error) {
	trial, err := s.store.GetTrial(ctx, trialID)
	if err != nil || trial == nil {
		return trial, err
	}
	job, err := s.store.GetJob(ctx, trial.JobID)
	if err != nil {
		return nil, err
	}
	if job == nil {
		return nil, fmt.Errorf("job %q is not active: %w", trial.JobID, ErrJobNotActive)
	}

	// Failed or cancelled trial -> reopen active attempt as cold-swapped paused slice so
	// Reconciler resumes from preserved workspace + harness-state without starting from turn 0.
	if trial.Status == domain.StatusFailed || trial.Status == domain.StatusCancelled {
		if job.DesiredState == domain.JobDesiredPaused {
			return nil, fmt.Errorf("job %q is paused; resume the job first: %w", job.ID, ErrJobPaused)
		}
		if err := s.validateAttemptResumable(ctx, job, trial); err != nil {
			return nil, err
		}
		if _, err := s.store.ReopenAttemptForResume(ctx, trialID); err != nil {
			switch {
			case errors.Is(err, store.ErrTrialActive):
				return nil, fmt.Errorf("trial %q: %w", trialID, ErrTrialActive)
			case errors.Is(err, store.ErrInvalidTransition):
				return nil, fmt.Errorf("trial %q is %s: %w", trialID, trial.Status, ErrTrialTerminal)
			case errors.Is(err, store.ErrNotFound):
				return nil, fmt.Errorf("trial %q: %w", trialID, ErrNotFound)
			default:
				return nil, err
			}
		}
		updated, err := s.store.GetTrial(ctx, trialID)
		if err != nil {
			return nil, err
		}
		if updated != nil {
			s.bus.Publish(updated.JobID, "trial.updated", *updated)
		}
		if refreshedJob, jErr := s.store.GetJob(ctx, job.ID); jErr == nil && refreshedJob != nil {
			s.bus.Publish(job.ID, "job.updated", *refreshedJob)
		}
		if s.reconciler != nil {
			s.reconciler.Poke()
		}
		return updated, nil
	}

	if isTerminalTrialStatus(trial.Status) {
		return nil, fmt.Errorf("trial %q is %s: %w", trialID, trial.Status, ErrTrialTerminal)
	}
	if isTerminalJobStatus(job.Status) || job.DesiredState == domain.JobDesiredCancelled {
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

func (s *Server) validateAttemptResumable(ctx context.Context, job *domain.Job, trial *domain.Trial) error {
	if job == nil || trial == nil {
		return fmt.Errorf("invalid trial for resume: %w", ErrBadRequest)
	}
	if job.Mode != "docker" {
		return nil
	}
	if harnessID := strings.TrimSpace(trial.Axes["harness"]); harnessID != "" {
		asset, err := s.store.GetAsset(ctx, domain.AssetKindHarness, harnessID)
		if err != nil {
			return fmt.Errorf("load harness %q: %w", harnessID, err)
		}
		if asset != nil && !harnessSpecSupportsColdResume(asset.Spec) {
			return fmt.Errorf("harness %q does not support session resume; use Retry for a fresh attempt: %w", harnessID, ErrBadRequest)
		}
	}
	attDir := ""
	if s.artifacts != nil && trial.ActiveAttemptID != "" {
		attDir = s.artifacts.AttemptDir(job.ID, trial.ActiveAttemptID)
	}
	if attDir == "" {
		attDir = trial.ArtifactDir
	}
	if attDir == "" {
		return fmt.Errorf("no preserved attempt directory for trial %q; use Retry for a fresh attempt: %w", trial.ID, ErrBadRequest)
	}
	hasWorkspace := dirExists(filepath.Join(attDir, "workspace"))
	hasHarnessState := dirExists(filepath.Join(attDir, "harness-state"))
	if !hasWorkspace && !hasHarnessState {
		return fmt.Errorf("no preserved workspace or harness-state for attempt %q; use Retry for a fresh attempt: %w", trial.ActiveAttemptID, ErrBadRequest)
	}
	return nil
}

func harnessSpecSupportsColdResume(spec map[string]any) bool {
	if len(spec) == 0 {
		return false
	}
	for _, key := range []string{"resume_cmd", "layer_resume_cmd"} {
		switch v := spec[key].(type) {
		case []any:
			if len(v) > 0 {
				return true
			}
		case []string:
			if len(v) > 0 {
				return true
			}
		}
	}
	return false
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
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

// ResumeFailedTrials reopens all resumable failed/cancelled trials in jobID (working both
// when the job is finished and while sibling trials are still running) so they continue
// from their preserved workspace and harness-state instead of starting over from turn 0.
func (s *Server) ResumeFailedTrials(ctx context.Context, jobID string, trialIDs []string) (*domain.Job, []string, []string, error) {
	job, err := s.store.GetJob(ctx, jobID)
	if err != nil {
		return nil, nil, nil, err
	}
	if job == nil {
		return nil, nil, nil, fmt.Errorf("job %q: %w", jobID, ErrNotFound)
	}
	if job.DesiredState == domain.JobDesiredPaused {
		return nil, nil, nil, fmt.Errorf("job %q is paused; resume the job first: %w", jobID, ErrJobPaused)
	}

	allTrials, err := s.store.ListTrialsByJob(ctx, jobID)
	if err != nil {
		return nil, nil, nil, err
	}

	var candidates []domain.Trial
	if len(trialIDs) > 0 {
		byID := make(map[string]domain.Trial, len(allTrials))
		for _, tr := range allTrials {
			byID[tr.ID] = tr
		}
		seen := make(map[string]bool, len(trialIDs))
		for _, rawID := range trialIDs {
			tid := strings.TrimSpace(rawID)
			if tid == "" || seen[tid] {
				continue
			}
			seen[tid] = true
			tr, ok := byID[tid]
			if !ok {
				return nil, nil, nil, fmt.Errorf("trial %q does not belong to job %q: %w", tid, jobID, ErrBadRequest)
			}
			if tr.Status != domain.StatusFailed && tr.Status != domain.StatusCancelled {
				return nil, nil, nil, fmt.Errorf("trial %q (status=%s) cannot be resumed: %w", tid, tr.Status, ErrBadRequest)
			}
			candidates = append(candidates, tr)
		}
	} else {
		for _, tr := range allTrials {
			if tr.Status == domain.StatusFailed || tr.Status == domain.StatusCancelled {
				candidates = append(candidates, tr)
			}
		}
	}
	if len(candidates) == 0 {
		return nil, nil, nil, fmt.Errorf("no failed or cancelled trials to resume: %w", ErrBadRequest)
	}

	eligibleIDs := make([]string, 0, len(candidates))
	skippedIDs := make([]string, 0)
	for i := range candidates {
		if err := s.validateAttemptResumable(ctx, job, &candidates[i]); err != nil {
			skippedIDs = append(skippedIDs, candidates[i].ID)
			continue
		}
		eligibleIDs = append(eligibleIDs, candidates[i].ID)
	}
	if len(eligibleIDs) == 0 {
		return nil, nil, skippedIDs, fmt.Errorf("no failed or cancelled trials have resumable session state; use Retry for fresh attempts: %w", ErrBadRequest)
	}

	reopened, err := s.store.BatchReopenAttemptsForResume(ctx, jobID, eligibleIDs)
	if err != nil {
		return nil, nil, skippedIDs, err
	}
	if len(reopened) == 0 {
		return nil, nil, skippedIDs, fmt.Errorf("no eligible trials to resume: %w", ErrBadRequest)
	}

	resumedIDs := make([]string, 0, len(reopened))
	for _, att := range reopened {
		resumedIDs = append(resumedIDs, att.TrialID)
		if tr, tErr := s.store.GetTrial(ctx, att.TrialID); tErr == nil && tr != nil {
			s.bus.Publish(jobID, "trial.updated", *tr)
		}
	}
	refreshed, err := s.store.GetJob(ctx, jobID)
	if err != nil {
		return nil, nil, skippedIDs, err
	}
	if refreshed != nil {
		s.bus.Publish(jobID, "job.updated", *refreshed)
	}
	if s.reconciler != nil {
		s.reconciler.Poke()
	}
	return refreshed, resumedIDs, skippedIDs, nil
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
		if errors.Is(err, ErrBadRequest) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if errors.Is(err, ErrJobNotActive) || errors.Is(err, ErrJobPaused) || errors.Is(err, ErrTrialTerminal) || errors.Is(err, ErrTrialActive) {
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

// handleResumeFailedTrials handles POST /api/v1/jobs/{id}/resume-failed.
func (s *Server) handleResumeFailedTrials(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(r.PathValue("id"))
	if jobID == "" {
		writeError(w, http.StatusBadRequest, "job id is required")
		return
	}

	var req resumeFailedRequest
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

	refreshed, resumedIDs, skippedIDs, err := s.ResumeFailedTrials(r.Context(), jobID, req.TrialIDs)
	if err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, ErrJobPaused), errors.Is(err, ErrTrialActive):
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
		"resumed_trial_ids": resumedIDs,
		"skipped_trial_ids": skippedIDs,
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
				reapCtx, reapCancel := context.WithTimeout(context.Background(), 60*time.Second)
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
