package store

import (
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

// ComputeAttemptDurationMS computes exact billable duration in milliseconds from explicit
// attempt_slices: closed slices contribute (ended_at - started_at); an open slice contributes
// live (now - started_at) ONLY while the attempt is in state "running".
func ComputeAttemptDurationMS(state domain.AttemptState, slices []domain.AttemptSlice, now time.Time) int64 {
	var total int64
	for _, sl := range slices {
		if sl.StartedAt.IsZero() {
			continue
		}
		if sl.EndedAt != nil && !sl.EndedAt.IsZero() {
			ms := sl.EndedAt.Sub(sl.StartedAt).Milliseconds()
			if ms > 0 {
				total += ms
			}
			continue
		}
		if state == domain.AttemptStateRunning && !now.IsZero() {
			ms := now.Sub(sl.StartedAt).Milliseconds()
			if ms > 0 {
				total += ms
			}
		}
	}
	return total
}

// ProjectTrial deterministically projects a Trial matrix cell joined with its active Attempt,
// its explicit AttemptSlices, and its auto-retry count into a wire-compatible domain.Trial.
func ProjectTrial(raw domain.Trial, active *domain.Attempt, slices []domain.AttemptSlice, autoRetryCount int, now time.Time) domain.Trial {
	tr := raw
	if tr.DesiredState == "" {
		tr.DesiredState = domain.TrialDesiredRun
	}
	if active == nil {
		if tr.Status == "" {
			tr.Status = domain.StatusPending
		}
		return tr
	}

	tr.ActiveAttemptID = active.ID
	tr.AttemptNo = active.AttemptNo
	tr.Status = active.State.TrialStatus()
	tr.Turns = active.Turns
	tr.InputTokens = active.InputTokens
	tr.OutputTokens = active.OutputTokens
	tr.CachedTokens = active.CachedTokens
	tr.CostNative = active.CostNative
	tr.Currency = active.Currency
	tr.CostUSD = active.CostUSD
	tr.AvgTTFTMS = active.AvgTTFTMS
	tr.TPS = active.TPS
	tr.ToolCalls = active.ToolCalls
	tr.NetRequests = active.NetRequests
	tr.Reward = active.Reward
	if len(active.LiveMilestones) > 0 {
		tr.LiveMilestones = domain.CloneMilestones(active.LiveMilestones)
	}
	tr.Error = active.Error
	tr.ArtifactDir = active.ArtifactDir
	tr.StartedAt = active.StartedAt
	tr.FinishedAt = active.FinishedAt
	tr.DurationMS = ComputeAttemptDurationMS(active.State, slices, now)

	var (
		pauseCount     int
		coldSwapCount  int
		sliceStartedAt string
		activeSlices   []domain.TimeInterval
	)
	if len(slices) > 0 {
		activeSlices = make([]domain.TimeInterval, 0, len(slices))
		for _, sl := range slices {
			if sl.PauseReason != "" {
				pauseCount++
			}
			if sl.SwapMode == "cold_swap" {
				coldSwapCount++
			}
			if sl.EndedAt == nil && !sl.StartedAt.IsZero() {
				sliceStartedAt = sl.StartedAt.UTC().Format(time.RFC3339Nano)
			}
			iv := domain.TimeInterval{Start: sl.StartedAt}
			if sl.EndedAt != nil {
				endCopy := *sl.EndedAt
				iv.End = &endCopy
			}
			activeSlices = append(activeSlices, iv)
		}
	}

	rt := &domain.TrialRuntimeState{
		PauseCount:           pauseCount,
		ColdSwapCount:        coldSwapCount,
		SwapMode:             active.SwapMode,
		PausedReason:         active.PausedReason,
		FrozenMemoryMB:       active.FrozenMemoryMB,
		SliceStartedAt:       sliceStartedAt,
		ModeBCheckpointImage: active.CheckpointImage,
		AutoRetryCount:       autoRetryCount,
		TerminationReason:    active.TerminationReason,
		ActiveSlices:         activeSlices,
	}
	if !rt.IsZero() {
		tr.Runtime = rt
	} else {
		tr.Runtime = nil
	}

	return tr
}

// ProjectJob deterministically derives a Job's lifecycle status, summary counters, cost/token
// totals, and started_at/finished_at timestamps purely from its desired-state row and projected trials.
func ProjectJob(raw domain.Job, trials []domain.Trial) domain.Job {
	job := raw
	if job.DesiredState == "" {
		job.DesiredState = domain.JobDesiredActive
	}
	if job.Manifest != nil {
		mCopy := *job.Manifest
		mCopy.Concurrency = job.Concurrency
		job.Manifest = &mCopy
	}

	var (
		nActive, nPaused, nPending, nFailed, nDone   int
		completed, passed, failed, evaluated, binary int
		inTok, outTok                                int
		totalCostNative, totalCostUSD                float64
		jobCurrency                                  string
		minStartedAt                                 *time.Time
		maxFinishedAt                                *time.Time
	)

	for _, tr := range trials {
		switch tr.Status {
		case domain.StatusRunning, domain.StatusGrading, string(domain.AttemptStateStarting):
			nActive++
		case domain.StatusPaused:
			nPaused++
		case domain.StatusPending, "":
			nPending++
		case domain.StatusCompleted:
			nDone++
			completed++
			if tr.Reward != nil {
				if ps := tr.Reward.PassedState(); ps != nil {
					binary++
					evaluated++
					if *ps {
						passed++
					}
				} else if strings.EqualFold(strings.TrimSpace(tr.Reward.Status), "evaluated") {
					evaluated++
				}
			}
		case domain.StatusFailed:
			nDone++
			nFailed++
			completed++
			failed++
		case domain.StatusCancelled:
			nDone++
			completed++
		default:
			nPending++
		}

		cn, cur := effectiveTrialCost(tr)
		totalCostNative += cn
		jobCurrency = mergeCurrency(jobCurrency, cur)
		if cur == "USD" {
			totalCostUSD += cn
		}
		inTok += tr.InputTokens
		outTok += tr.OutputTokens

		if tr.StartedAt != nil && !tr.StartedAt.IsZero() {
			if minStartedAt == nil || tr.StartedAt.Before(*minStartedAt) {
				t := *tr.StartedAt
				minStartedAt = &t
			}
		}
		if tr.FinishedAt != nil && !tr.FinishedAt.IsZero() {
			if maxFinishedAt == nil || tr.FinishedAt.After(*maxFinishedAt) {
				t := *tr.FinishedAt
				maxFinishedAt = &t
			}
		}
	}

	total := len(trials)
	var status string
	if total == 0 {
		if job.DesiredState == domain.JobDesiredCancelled {
			status = domain.StatusCancelled
		} else {
			status = domain.StatusCompleted
		}
	} else if nActive > 0 {
		status = domain.StatusRunning
	} else if nPaused > 0 || nPending > 0 {
		switch {
		case job.DesiredState == domain.JobDesiredPaused:
			status = domain.StatusPaused
		case job.DesiredState == domain.JobDesiredCancelled:
			status = domain.StatusRunning
		case nPending == 0 && nPaused > 0:
			status = domain.StatusPaused
		case nDone > 0 || nPaused > 0:
			status = domain.StatusRunning
		default:
			status = domain.StatusPending
		}
	} else {
		if job.DesiredState == domain.JobDesiredCancelled || strings.TrimSpace(job.AbortReason) != "" {
			status = domain.StatusCancelled
		} else if nFailed > 0 && nFailed == total {
			status = domain.StatusFailed
		} else {
			status = domain.StatusCompleted
		}
	}

	job.Status = status
	job.TotalTrials = total
	job.CompletedTrials = completed
	job.PassedTrials = passed
	job.FailedTrials = failed
	job.EvaluatedTrials = evaluated
	job.BinaryTrials = binary
	job.TotalCostNative = round4(totalCostNative)
	job.Currency = jobCurrency
	job.TotalCostUSD = round4(totalCostUSD)
	job.TotalInputTokens = inTok
	job.TotalOutputTokens = outTok
	job.StartedAt = minStartedAt
	if status == domain.StatusCompleted || status == domain.StatusFailed || status == domain.StatusCancelled {
		job.FinishedAt = maxFinishedAt
	} else {
		job.FinishedAt = nil
	}
	if strings.TrimSpace(job.AbortReason) != "" {
		job.Error = job.AbortReason
	} else {
		job.Error = ""
	}

	return job
}
