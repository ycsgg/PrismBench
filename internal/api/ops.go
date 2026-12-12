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

type retryFailedRequest struct {
	TrialIDs       []string `json:"trial_ids,omitempty"`
	IncludeTimeout bool     `json:"include_timeout,omitempty"`
}

type updateJobConcurrencyRequest struct {
	Concurrency *int `json:"concurrency"`
}

// handleUpdateJobConcurrency handles PATCH /api/v1/jobs/{id}/concurrency.
// Dynamically adjusts a job's concurrency limit (0 = unlimited, >0 = max concurrent trials)
// without interrupting already-running trials.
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
	job, err := s.scheduler.UpdateJobConcurrency(r.Context(), jobID, *req.Concurrency)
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
// Cooperatively pauses all running trials (cold-swap if supported, else hot-freeze)
// and halts dispatch of pending trials until resumed.
func (s *Server) handlePauseJob(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(r.PathValue("id"))
	if jobID == "" {
		writeError(w, http.StatusBadRequest, "job id is required")
		return
	}
	job, err := s.scheduler.PauseJob(r.Context(), jobID)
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
// Resumes a paused job, re-queueing cold-swapped trials with resume hints and unpausing hot-frozen trials.
func (s *Server) handleResumeJob(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(r.PathValue("id"))
	if jobID == "" {
		writeError(w, http.StatusBadRequest, "job id is required")
		return
	}
	job, err := s.scheduler.ResumeJob(r.Context(), jobID)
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
	trial, err := s.scheduler.PauseTrial(r.Context(), trialID)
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
	trial, err := s.scheduler.ResumeTrial(r.Context(), trialID)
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
// Cancels only the target trial's context, marks it cancelled, recalculates job
// summary, and leaves all sibling trials running untouched.
func (s *Server) handleCancelTrial(w http.ResponseWriter, r *http.Request) {
	trialID := strings.TrimSpace(r.PathValue("id"))
	if trialID == "" {
		writeError(w, http.StatusBadRequest, "trial id is required")
		return
	}

	trial, err := s.scheduler.CancelTrial(r.Context(), trialID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if trial == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("trial %q not found", trialID))
		return
	}
	if s.leases != nil {
		s.leases.ReleaseTrialLeases(trialID)
	}
	writeJSON(w, http.StatusOK, trial)
}

// handleRetryTrial handles POST /api/v1/trials/{id}/retry.
// Resets a single terminal trial (completed, failed, or cancelled) and re-schedules it,
// whether its parent job is terminal or still running/paused.
func (s *Server) handleRetryTrial(w http.ResponseWriter, r *http.Request) {
	trialID := strings.TrimSpace(r.PathValue("id"))
	if trialID == "" {
		writeError(w, http.StatusBadRequest, "trial id is required")
		return
	}
	job, trial, err := s.scheduler.RetryTrial(r.Context(), trialID)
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
// Resets failed/cancelled (or explicitly selected / timed-out) trials back to pending
// while keeping already-completed sibling trials intact, then re-enqueues only those trials.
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

	job, err := s.store.GetJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("job %q not found", jobID))
		return
	}
	if job.Status == domain.StatusRunning || job.Status == domain.StatusPending || job.Status == domain.StatusPaused || s.scheduler.IsJobActive(jobID) {
		writeError(w, http.StatusConflict, fmt.Sprintf("job %q is already running or paused", jobID))
		return
	}

	allTrials, err := s.store.ListTrialsByJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var targets []domain.Trial
	if len(req.TrialIDs) > 0 {
		byID := make(map[string]domain.Trial, len(allTrials))
		for _, tr := range allTrials {
			byID[tr.ID] = tr
		}
		seen := make(map[string]bool, len(req.TrialIDs))
		for _, rawID := range req.TrialIDs {
			tid := strings.TrimSpace(rawID)
			if tid == "" || seen[tid] {
				continue
			}
			seen[tid] = true
			tr, ok := byID[tid]
			if !ok {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("trial %q does not belong to job %q", tid, jobID))
				return
			}
			targets = append(targets, tr)
		}
	} else {
		for _, tr := range allTrials {
			if tr.Status == domain.StatusFailed || tr.Status == domain.StatusCancelled {
				targets = append(targets, tr)
				continue
			}
			if req.IncludeTimeout && tr.Status == domain.StatusCompleted &&
				((tr.Runtime != nil && tr.Runtime.TerminationReason == domain.TerminationWallTimeout) ||
					(tr.Reward != nil && strings.EqualFold(strings.TrimSpace(tr.Reward.Status), "timeout"))) {
				targets = append(targets, tr)
			}
		}
	}

	if len(targets) == 0 {
		writeError(w, http.StatusBadRequest, "no eligible trials to retry")
		return
	}

	retriedTrials := make([]domain.Trial, 0, len(targets))
	retriedIDs := make([]string, 0, len(targets))
	for _, tr := range targets {
		resetTrial, err := s.store.ResetTrialForRetry(r.Context(), tr.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "reset trial "+tr.ID+": "+err.Error())
			return
		}
		if resetTrial == nil {
			continue
		}
		if s.artifacts != nil {
			if rmErr := s.artifacts.RemoveTrialDir(jobID, resetTrial.ID); rmErr != nil {
				writeError(w, http.StatusInternalServerError, "clean previous trial dir "+resetTrial.ID+": "+rmErr.Error())
				return
			}
		}
		s.bus.Publish(jobID, "trial.updated", *resetTrial)
		retriedTrials = append(retriedTrials, *resetTrial)
		retriedIDs = append(retriedIDs, resetTrial.ID)
	}

	if len(retriedTrials) == 0 {
		writeError(w, http.StatusBadRequest, "no eligible trials to retry")
		return
	}

	refreshed, err := s.store.RecalculateJobSummary(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if refreshed == nil {
		refreshed = job
	}
	refreshed.Error = ""
	refreshed.FinishedAt = nil
	refreshed.Status = domain.StatusRunning
	if err := s.store.UpdateJob(r.Context(), refreshed); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.bus.Publish(jobID, "job.updated", *refreshed)

	s.scheduler.Enqueue(refreshed, retriedTrials)

	writeJSON(w, http.StatusOK, map[string]any{
		"job":               refreshed,
		"retried_trial_ids": retriedIDs,
	})
}

// handleDeleteJob handles DELETE /api/v1/jobs/{id}.
// Rejects running jobs with 409 unless ?force=true is supplied (which cancels first).
// Deletes all dependent SQLite rows in a transaction and removes the on-disk run directory.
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
	isRunning := job.Status == domain.StatusRunning || job.Status == domain.StatusPending || job.Status == domain.StatusPaused || s.scheduler.IsJobActive(jobID)

	if isRunning && !force {
		writeError(w, http.StatusConflict, "job is still running; cancel first or pass ?force=true")
		return
	}
	if isRunning && force {
		if _, err := s.scheduler.CancelJob(r.Context(), jobID); err != nil {
			writeError(w, http.StatusInternalServerError, "cancel job before delete: "+err.Error())
			return
		}
		waitCtx, waitCancel := context.WithTimeout(r.Context(), 10*time.Second)
		s.scheduler.WaitJob(waitCtx, jobID)
		waitCancel()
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
// Hot-syncs declarative workspace assets (adapters/ and benchmark tasks) into SQLite.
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
