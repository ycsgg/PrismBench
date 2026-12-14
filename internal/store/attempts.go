package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/prismbench/prismbench/internal/domain"
)

// NewAttemptID generates a short unique attempt identifier (`att_<8hex>`) safe for Unix domain socket paths.
func NewAttemptID() string {
	return "att_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
}

// NewSliceID generates the canonical deterministic primary key for an attempt slice (`slc_<attempt_id>_<slice_no>`).
func NewSliceID(attemptID string, sliceNo int) string {
	return fmt.Sprintf("slc_%s_%d", attemptID, sliceNo)
}

// AttemptProgress carries live execution telemetry and runtime state committed by the Reconciler.
type AttemptProgress struct {
	State           domain.AttemptState
	ShimPID         int
	SwapMode        string
	PausedReason    string
	FrozenMemoryMB  int
	CheckpointImage string
	Turns           int
	InputTokens     int
	OutputTokens    int
	CachedTokens    int
	CostNative      float64
	Currency        string
	CostUSD         float64
	AvgTTFTMS       float64
	TPS             float64
	ToolCalls       int
	NetRequests     int
	LastEventSeq    int64
	LiveMilestones  []domain.MilestoneResult
	StartedAt       *time.Time
	Slices          []domain.AttemptSlice
}

// AttemptFinalization carries terminal attempt telemetry, reward, slices, deliverables, and observations
// committed atomically by the Reconciler when an attempt finishes.
type AttemptFinalization struct {
	State             domain.AttemptState
	Turns             int
	InputTokens       int
	OutputTokens      int
	CachedTokens      int
	CostNative        float64
	Currency          string
	CostUSD           float64
	AvgTTFTMS         float64
	TPS               float64
	ToolCalls         int
	NetRequests       int
	LastEventSeq      int64
	Reward            *domain.Reward
	LiveMilestones    []domain.MilestoneResult
	TerminationReason string
	Error             string
	StartedAt         *time.Time
	FinishedAt        time.Time
	Slices            []domain.AttemptSlice
	Deliverables      []domain.Deliverable
	Observations      []domain.Observation
}

// CreateAttempt inserts a new Attempt row (and any pre-populated Slices) into SQLite.
func (s *Store) CreateAttempt(ctx context.Context, att *domain.Attempt) error {
	if att == nil {
		return fmt.Errorf("attempt is nil")
	}
	if att.TrialID == "" || att.JobID == "" {
		return fmt.Errorf("attempt trial_id and job_id are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := insertAttemptTx(ctx, tx, att); err != nil {
		return err
	}
	return tx.Commit()
}

func insertAttemptTx(ctx context.Context, tx *sql.Tx, att *domain.Attempt) error {
	if att.ID == "" {
		att.ID = NewAttemptID()
	}
	if att.AttemptNo <= 0 {
		att.AttemptNo = 1
	}
	if att.Trigger == "" {
		att.Trigger = domain.AttemptTriggerInitial
	}
	if att.State == "" {
		att.State = domain.AttemptStatePending
	}
	if att.CreatedAt.IsZero() {
		att.CreatedAt = time.Now().UTC()
	}
	var rewardJSON sql.NullString
	if att.Reward != nil {
		rewardJSON = sql.NullString{String: mustJSON(att.Reward, "{}"), Valid: true}
	}
	liveMilestonesJSON := ""
	if len(att.LiveMilestones) > 0 {
		liveMilestonesJSON = mustJSON(att.LiveMilestones, "")
	}

	_, err := tx.ExecContext(ctx, `
INSERT INTO attempts (
	id, trial_id, job_id, attempt_no, trigger, state, slice_no,
	shim_pid, shim_sock, starting_since, swap_mode, paused_reason, frozen_memory_mb, checkpoint_image,
	turns, input_tokens, output_tokens, cached_tokens, cost_native, currency, cost_usd,
	avg_ttft_ms, tps, tool_calls, net_requests, last_event_seq,
	reward_json, live_milestones_json, termination_reason, error, artifact_dir, created_at, started_at, finished_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
		att.ID, att.TrialID, att.JobID, att.AttemptNo, att.Trigger, string(att.State), att.SliceNo,
		att.ShimPID, att.ShimSock, formatNullableTime(att.StartingSince),
		att.SwapMode, att.PausedReason, att.FrozenMemoryMB, att.CheckpointImage,
		att.Turns, att.InputTokens, att.OutputTokens, att.CachedTokens,
		att.CostNative, att.Currency, att.CostUSD,
		att.AvgTTFTMS, att.TPS, att.ToolCalls, att.NetRequests, att.LastEventSeq,
		rewardJSON, liveMilestonesJSON, att.TerminationReason, att.Error, att.ArtifactDir,
		att.CreatedAt.UTC().Format(time.RFC3339Nano),
		formatNullableTime(att.StartedAt), formatNullableTime(att.FinishedAt),
	)
	if err != nil {
		return fmt.Errorf("insert attempt %s: %w", att.ID, err)
	}

	for i := range att.Slices {
		sl := &att.Slices[i]
		if sl.AttemptID == "" {
			sl.AttemptID = att.ID
		}
		if sl.SliceNo <= 0 {
			sl.SliceNo = i + 1
		}
		if sl.SliceID == "" {
			sl.SliceID = NewSliceID(att.ID, sl.SliceNo)
		}
		if err := upsertAttemptSliceTx(ctx, tx, sl); err != nil {
			return err
		}
	}
	return nil
}

// CreateRetryAttempt atomically creates a brand-new Attempt (attempt_no + 1, state='pending')
// for trialID ONLY when the trial's active attempt is terminal.
// Prior attempts, their slices, deliverables, and observations remain 100% intact.
// Stale Arena comparisons referencing trialID are cleared, and a cancelled parent job is reactivated.
func (s *Store) CreateRetryAttempt(ctx context.Context, trialID, trigger string) (*domain.Attempt, error) {
	if trigger == "" {
		trigger = domain.AttemptTriggerManualRetry
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	att, err := createRetryAttemptTx(ctx, tx, "", trialID, trigger)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return att, nil
}

// BatchCreateRetryAttempts atomically creates retry attempts for multiple terminal trials in jobID.
// If trialIDs is empty, all terminal failed/cancelled trials in jobID are retried.
// Explicit trialIDs not belonging to jobID and non-terminal trials are skipped rather than aborting the batch.
func (s *Store) BatchCreateRetryAttempts(ctx context.Context, jobID, trigger string, trialIDs []string) ([]domain.Attempt, error) {
	if trigger == "" {
		trigger = domain.AttemptTriggerManualRetry
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	targetIDs := trialIDs
	if len(targetIDs) == 0 {
		rows, err := tx.QueryContext(ctx, `
SELECT t.id FROM trials t
JOIN attempts a ON a.id = t.active_attempt_id
WHERE t.job_id = ? AND a.state IN ('failed', 'cancelled')
ORDER BY t.group_key ASC, t.repeat_index ASC, t.id ASC
`, jobID)
		if err != nil {
			return nil, fmt.Errorf("query retryable trials for job %q: %w", jobID, err)
		}
		for rows.Next() {
			var tid string
			if err := rows.Scan(&tid); err != nil {
				_ = rows.Close()
				return nil, err
			}
			targetIDs = append(targetIDs, tid)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}

	created := make([]domain.Attempt, 0, len(targetIDs))
	for _, tid := range targetIDs {
		att, err := createRetryAttemptTx(ctx, tx, jobID, tid, trigger)
		if err == ErrTrialActive || err == ErrNotFound {
			continue
		}
		if err != nil {
			return nil, err
		}
		created = append(created, *att)
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return created, nil
}

func createRetryAttemptTx(ctx context.Context, tx *sql.Tx, expectedJobID, trialID, trigger string) (*domain.Attempt, error) {
	var jobID, activeAttemptID string
	err := tx.QueryRowContext(ctx, `SELECT job_id, active_attempt_id FROM trials WHERE id = ?`, trialID).Scan(&jobID, &activeAttemptID)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read trial %q for retry: %w", trialID, err)
	}
	if expectedJobID != "" && jobID != expectedJobID {
		return nil, ErrNotFound
	}

	var curStateStr string
	var curAttemptNo int
	err = tx.QueryRowContext(ctx, `SELECT state, attempt_no FROM attempts WHERE id = ?`, activeAttemptID).Scan(&curStateStr, &curAttemptNo)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read active attempt %q for retry: %w", activeAttemptID, err)
	}

	curState := domain.AttemptState(curStateStr)
	if !curState.IsTerminal() {
		return nil, ErrTrialActive
	}

	// Ensure attempt_no is strictly monotonic across all attempts for this trial.
	var maxAttemptNo int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(attempt_no), 0) FROM attempts WHERE trial_id = ?`, trialID).Scan(&maxAttemptNo); err != nil {
		return nil, fmt.Errorf("read max attempt_no for trial %q: %w", trialID, err)
	}
	if maxAttemptNo > curAttemptNo {
		curAttemptNo = maxAttemptNo
	}

	newAtt := &domain.Attempt{
		ID:        NewAttemptID(),
		TrialID:   trialID,
		JobID:     jobID,
		AttemptNo: curAttemptNo + 1,
		Trigger:   trigger,
		State:     domain.AttemptStatePending,
		CreatedAt: time.Now().UTC(),
	}
	if err := insertAttemptTx(ctx, tx, newAtt); err != nil {
		return nil, err
	}

	if _, err := tx.ExecContext(ctx, `
UPDATE trials SET active_attempt_id = ?, desired_state = ? WHERE id = ?
`, newAtt.ID, string(domain.TrialDesiredRun), trialID); err != nil {
		return nil, fmt.Errorf("point trial %q to attempt %q: %w", trialID, newAtt.ID, err)
	}

	// Clear stale Arena comparisons referencing this trial (pairwise + ranking).
	if err := clearComparisonsForTrialTx(ctx, tx, trialID); err != nil {
		return nil, err
	}

	// Reactivate cancelled parent job so reconciler dispatches the newly created pending attempt.
	if _, err := tx.ExecContext(ctx, `
UPDATE jobs SET desired_state = ?, abort_reason = '' WHERE id = ? AND desired_state = ?
`, string(domain.JobDesiredActive), jobID, string(domain.JobDesiredCancelled)); err != nil {
		return nil, fmt.Errorf("reactivate job %q on retry: %w", jobID, err)
	}

	return newAtt, nil
}

// ReopenAttemptForResume atomically transitions a failed or cancelled trial's active attempt
// back to state='paused' (swap_mode='cold_swap') so the Reconciler resumes the next slice
// (`SliceNo + 1`, `Resume: true`) from the preserved workspace and harness-state directory
// without losing prior turns, traces, or slices.
func (s *Store) ReopenAttemptForResume(ctx context.Context, trialID string) (*domain.Attempt, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	attID, err := reopenAttemptForResumeTx(ctx, tx, "", trialID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetAttempt(ctx, attID)
}

// BatchReopenAttemptsForResume atomically reopens multiple failed/cancelled trials in jobID
// for cold-swap resume. Non-eligible trials are skipped rather than aborting the batch.
func (s *Store) BatchReopenAttemptsForResume(ctx context.Context, jobID string, trialIDs []string) ([]domain.Attempt, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	targetIDs := trialIDs
	if len(targetIDs) == 0 {
		rows, err := tx.QueryContext(ctx, `
SELECT t.id FROM trials t
JOIN attempts a ON a.id = t.active_attempt_id
WHERE t.job_id = ? AND a.state IN ('failed', 'cancelled')
ORDER BY t.group_key ASC, t.repeat_index ASC, t.id ASC
`, jobID)
		if err != nil {
			return nil, fmt.Errorf("query resumable failed trials for job %q: %w", jobID, err)
		}
		for rows.Next() {
			var tid string
			if err := rows.Scan(&tid); err != nil {
				_ = rows.Close()
				return nil, err
			}
			targetIDs = append(targetIDs, tid)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}

	reopenedIDs := make([]string, 0, len(targetIDs))
	for _, tid := range targetIDs {
		attID, err := reopenAttemptForResumeTx(ctx, tx, jobID, tid)
		if err == ErrTrialActive || err == ErrNotFound || err == ErrInvalidTransition {
			continue
		}
		if err != nil {
			return nil, err
		}
		reopenedIDs = append(reopenedIDs, attID)
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	reopened := make([]domain.Attempt, 0, len(reopenedIDs))
	for _, attID := range reopenedIDs {
		if att, err := s.GetAttempt(ctx, attID); err == nil && att != nil {
			reopened = append(reopened, *att)
		}
	}
	return reopened, nil
}

func reopenAttemptForResumeTx(ctx context.Context, tx *sql.Tx, expectedJobID, trialID string) (string, error) {
	var jobID, activeAttemptID string
	err := tx.QueryRowContext(ctx, `SELECT job_id, active_attempt_id FROM trials WHERE id = ?`, trialID).Scan(&jobID, &activeAttemptID)
	if err == sql.ErrNoRows {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read trial %q for resume: %w", trialID, err)
	}
	if expectedJobID != "" && jobID != expectedJobID {
		return "", ErrNotFound
	}

	var curStateStr string
	var finishedAt sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT state, finished_at FROM attempts WHERE id = ?`, activeAttemptID).Scan(&curStateStr, &finishedAt)
	if err == sql.ErrNoRows {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read active attempt %q for resume: %w", activeAttemptID, err)
	}

	curState := domain.AttemptState(curStateStr)
	if !curState.IsTerminal() {
		return "", ErrTrialActive
	}
	if curState != domain.AttemptStateFailed && curState != domain.AttemptStateCancelled {
		return "", ErrInvalidTransition
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	closeTS := nowStr
	if finishedAt.Valid && strings.TrimSpace(finishedAt.String) != "" {
		closeTS = finishedAt.String
	}

	// Ensure any open slice is closed and the latest slice carries swap_mode='cold_swap'
	// so buildAttemptSpec computes ResumeCount >= 1 cleanly on resume.
	if _, err := tx.ExecContext(ctx, `
UPDATE attempt_slices
SET ended_at = ?, pause_reason = CASE WHEN pause_reason = '' THEN 'resume_failed' ELSE pause_reason END,
    swap_mode = 'cold_swap'
WHERE attempt_id = ? AND ended_at IS NULL
`, closeTS, activeAttemptID); err != nil {
		return "", fmt.Errorf("close open slices for resume %q: %w", activeAttemptID, err)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE attempt_slices
SET swap_mode = 'cold_swap'
WHERE slice_id = (
    SELECT slice_id FROM attempt_slices WHERE attempt_id = ? ORDER BY slice_no DESC LIMIT 1
) AND swap_mode = ''
`, activeAttemptID); err != nil {
		return "", fmt.Errorf("tag latest slice cold_swap for resume %q: %w", activeAttemptID, err)
	}

	if _, err := tx.ExecContext(ctx, `
UPDATE attempts
SET state = 'paused',
    swap_mode = 'cold_swap',
    paused_reason = 'resume_failed',
    error = '',
    termination_reason = '',
    finished_at = NULL,
    shim_pid = 0,
    shim_sock = '',
    starting_since = NULL
WHERE id = ?
`, activeAttemptID); err != nil {
		return "", fmt.Errorf("reopen attempt %q for resume: %w", activeAttemptID, err)
	}

	if _, err := tx.ExecContext(ctx, `UPDATE trials SET desired_state = ? WHERE id = ?`, string(domain.TrialDesiredRun), trialID); err != nil {
		return "", fmt.Errorf("set trial %q desired_state=run for resume: %w", trialID, err)
	}

	if err := clearComparisonsForTrialTx(ctx, tx, trialID); err != nil {
		return "", err
	}

	if _, err := tx.ExecContext(ctx, `
UPDATE jobs SET desired_state = ?, abort_reason = '' WHERE id = ? AND desired_state = ?
`, string(domain.JobDesiredActive), jobID, string(domain.JobDesiredCancelled)); err != nil {
		return "", fmt.Errorf("reactivate job %q on resume: %w", jobID, err)
	}

	return activeAttemptID, nil
}

func clearComparisonsForTrialTx(ctx context.Context, tx *sql.Tx, trialID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM comparisons WHERE trial_a_id = ? OR trial_b_id = ?`, trialID, trialID); err != nil {
		return fmt.Errorf("clear pairwise comparisons for trial %q: %w", trialID, err)
	}
	rankRows, err := tx.QueryContext(ctx, `SELECT id, ranking_json FROM comparisons WHERE mode = 'ranking' AND ranking_json LIKE ?`, "%"+trialID+"%")
	if err != nil {
		return fmt.Errorf("query ranking comparisons for trial %q: %w", trialID, err)
	}
	var staleRankIDs []string
	for rankRows.Next() {
		var cmpID, rankingJSON string
		if sErr := rankRows.Scan(&cmpID, &rankingJSON); sErr != nil {
			_ = rankRows.Close()
			return fmt.Errorf("scan ranking comparison for trial %q: %w", trialID, sErr)
		}
		var ids []string
		if json.Unmarshal([]byte(rankingJSON), &ids) == nil {
			for _, id := range ids {
				if id == trialID {
					staleRankIDs = append(staleRankIDs, cmpID)
					break
				}
			}
		}
	}
	if err := rankRows.Err(); err != nil {
		_ = rankRows.Close()
		return err
	}
	_ = rankRows.Close()
	for _, cmpID := range staleRankIDs {
		if _, err := tx.ExecContext(ctx, `DELETE FROM comparisons WHERE id = ?`, cmpID); err != nil {
			return fmt.Errorf("clear ranking comparison %q for trial %q: %w", cmpID, trialID, err)
		}
	}
	return nil
}

// ClaimAttemptStarting atomically fences dispatch of a pending or cold-paused attempt:
// increments slice_no, clears shim_pid, records shim_sock & starting_since, sets artifact_dir,
// and transitions state -> "starting".
func (s *Store) ClaimAttemptStarting(ctx context.Context, attemptID, artifactDir, shimSock string) (*domain.Attempt, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `
UPDATE attempts SET
	state            = ?,
	slice_no         = slice_no + 1,
	shim_pid         = 0,
	shim_sock        = ?,
	starting_since   = ?,
	artifact_dir     = CASE WHEN ? != '' THEN ? ELSE artifact_dir END,
	swap_mode        = '',
	paused_reason    = '',
	frozen_memory_mb = 0
WHERE id = ? AND state IN (?, ?)
`,
		string(domain.AttemptStateStarting), shimSock, now.Format(time.RFC3339Nano),
		artifactDir, artifactDir,
		attemptID, string(domain.AttemptStatePending), string(domain.AttemptStatePaused),
	)
	if err != nil {
		return nil, fmt.Errorf("claim attempt %q starting: %w", attemptID, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		existing, gErr := s.GetAttempt(ctx, attemptID)
		if gErr != nil {
			return nil, gErr
		}
		if existing == nil {
			return nil, ErrNotFound
		}
		return nil, ErrInvalidTransition
	}
	return s.GetAttempt(ctx, attemptID)
}

// SetAttemptShimPID records the spawned prism-shim OS PID on an attempt.
func (s *Store) SetAttemptShimPID(ctx context.Context, attemptID string, pid int) error {
	res, err := s.db.ExecContext(ctx, `UPDATE attempts SET shim_pid = ? WHERE id = ?`, pid, attemptID)
	if err != nil {
		return fmt.Errorf("set attempt %q shim_pid=%d: %w", attemptID, pid, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateAttemptProgress commits live state, runtime metadata, telemetry metrics, and optional slices
// for a non-terminal attempt inside a single transaction.
func (s *Store) UpdateAttemptProgress(ctx context.Context, attemptID string, p AttemptProgress) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	liveMilestonesJSON := ""
	if len(p.LiveMilestones) > 0 {
		liveMilestonesJSON = mustJSON(p.LiveMilestones, "")
	}

	res, err := tx.ExecContext(ctx, `
UPDATE attempts SET
	state                = CASE WHEN ? != '' THEN ? ELSE state END,
	shim_pid             = CASE WHEN ? > 0 THEN ? ELSE shim_pid END,
	swap_mode            = ?,
	paused_reason        = ?,
	frozen_memory_mb     = ?,
	checkpoint_image     = CASE WHEN ? != '' THEN ? ELSE checkpoint_image END,
	turns                = ?,
	input_tokens         = ?,
	output_tokens        = ?,
	cached_tokens        = ?,
	cost_native          = ?,
	currency             = ?,
	cost_usd             = ?,
	avg_ttft_ms          = ?,
	tps                  = ?,
	tool_calls           = ?,
	net_requests         = ?,
	last_event_seq       = ?,
	live_milestones_json = CASE WHEN ? != '' THEN ? ELSE live_milestones_json END,
	started_at           = COALESCE(started_at, ?)
WHERE id = ? AND state NOT IN ('completed', 'failed', 'cancelled')
`,
		string(p.State), string(p.State),
		p.ShimPID, p.ShimPID,
		p.SwapMode, p.PausedReason, p.FrozenMemoryMB,
		p.CheckpointImage, p.CheckpointImage,
		p.Turns, p.InputTokens, p.OutputTokens, p.CachedTokens,
		p.CostNative, p.Currency, p.CostUSD,
		p.AvgTTFTMS, p.TPS, p.ToolCalls, p.NetRequests, p.LastEventSeq,
		liveMilestonesJSON, liveMilestonesJSON,
		formatNullableTime(p.StartedAt),
		attemptID,
	)
	if err != nil {
		return fmt.Errorf("update attempt %q progress: %w", attemptID, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		var exists int
		if qErr := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attempts WHERE id = ?`, attemptID).Scan(&exists); qErr != nil {
			return qErr
		}
		if exists == 0 {
			return ErrNotFound
		}
		return ErrInvalidTransition
	}

	for i := range p.Slices {
		sl := p.Slices[i]
		if sl.AttemptID == "" {
			sl.AttemptID = attemptID
		}
		if sl.SliceID == "" {
			sl.SliceID = NewSliceID(attemptID, sl.SliceNo)
		}
		if err := upsertAttemptSliceTx(ctx, tx, &sl); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// OpenAttemptSlice inserts an open billable execution slice (ended_at = NULL) for attemptID.
func (s *Store) OpenAttemptSlice(ctx context.Context, attemptID string, sliceNo int, startedAt time.Time) (*domain.AttemptSlice, error) {
	if sliceNo <= 0 {
		return nil, fmt.Errorf("slice_no must be > 0")
	}
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}
	sl := &domain.AttemptSlice{
		SliceID:   NewSliceID(attemptID, sliceNo),
		AttemptID: attemptID,
		SliceNo:   sliceNo,
		StartedAt: startedAt.UTC(),
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO attempt_slices (slice_id, attempt_id, slice_no, started_at, ended_at, pause_reason, swap_mode)
VALUES (?, ?, ?, ?, NULL, '', '')
ON CONFLICT(attempt_id, slice_no) DO NOTHING
`, sl.SliceID, sl.AttemptID, sl.SliceNo, sl.StartedAt.Format(time.RFC3339Nano))
	if err != nil {
		return nil, fmt.Errorf("open slice %d for attempt %q: %w", sliceNo, attemptID, err)
	}
	return sl, nil
}

// CloseAttemptSlice closes a specific slice (when sliceNo > 0) or all currently open slices
// (when sliceNo <= 0) for attemptID, recording optional pauseReason and swapMode.
func (s *Store) CloseAttemptSlice(ctx context.Context, attemptID string, sliceNo int, endedAt time.Time, pauseReason, swapMode string) error {
	if endedAt.IsZero() {
		endedAt = time.Now().UTC()
	}
	endStr := endedAt.UTC().Format(time.RFC3339Nano)
	var err error
	if sliceNo > 0 {
		_, err = s.db.ExecContext(ctx, `
UPDATE attempt_slices SET
	ended_at     = COALESCE(ended_at, ?),
	pause_reason = CASE WHEN ? != '' THEN ? ELSE pause_reason END,
	swap_mode    = CASE WHEN ? != '' THEN ? ELSE swap_mode END
WHERE attempt_id = ? AND slice_no = ?
`, endStr, pauseReason, pauseReason, swapMode, swapMode, attemptID, sliceNo)
	} else {
		_, err = s.db.ExecContext(ctx, `
UPDATE attempt_slices SET
	ended_at     = ?,
	pause_reason = CASE WHEN ? != '' THEN ? ELSE pause_reason END,
	swap_mode    = CASE WHEN ? != '' THEN ? ELSE swap_mode END
WHERE attempt_id = ? AND ended_at IS NULL
`, endStr, pauseReason, pauseReason, swapMode, swapMode, attemptID)
	}
	if err != nil {
		return fmt.Errorf("close slice %d for attempt %q: %w", sliceNo, attemptID, err)
	}
	return nil
}

// FinalizeAttempt atomically transitions a non-terminal Attempt to a terminal state
// ("completed" | "failed" | "cancelled"), closes any open slice, upserts provided slices,
// and persists Deliverables and Observations bound to attemptID in a single transaction.
func (s *Store) FinalizeAttempt(ctx context.Context, attemptID string, fin AttemptFinalization) (*domain.Attempt, error) {
	if !fin.State.IsTerminal() {
		return nil, fmt.Errorf("finalize state %q is not terminal: %w", fin.State, ErrInvalidTransition)
	}
	if fin.FinishedAt.IsZero() {
		fin.FinishedAt = time.Now().UTC()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var trialID, jobID, curStateStr string
	err = tx.QueryRowContext(ctx, `SELECT trial_id, job_id, state FROM attempts WHERE id = ?`, attemptID).Scan(&trialID, &jobID, &curStateStr)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read attempt %q for finalize: %w", attemptID, err)
	}
	if domain.AttemptState(curStateStr).IsTerminal() {
		return nil, ErrInvalidTransition
	}

	var rewardJSON sql.NullString
	if fin.Reward != nil {
		rewardJSON = sql.NullString{String: mustJSON(fin.Reward, "{}"), Valid: true}
	}
	liveMilestonesJSON := ""
	if len(fin.LiveMilestones) > 0 {
		liveMilestonesJSON = mustJSON(fin.LiveMilestones, "")
	}

	_, err = tx.ExecContext(ctx, `
UPDATE attempts SET
	state                = ?,
	shim_pid             = 0,
	swap_mode            = '',
	paused_reason        = '',
	frozen_memory_mb     = 0,
	turns                = ?,
	input_tokens         = ?,
	output_tokens        = ?,
	cached_tokens        = ?,
	cost_native          = ?,
	currency             = ?,
	cost_usd             = ?,
	avg_ttft_ms          = ?,
	tps                  = ?,
	tool_calls           = ?,
	net_requests         = ?,
	last_event_seq       = ?,
	reward_json          = COALESCE(?, reward_json),
	live_milestones_json = CASE WHEN ? != '' THEN ? ELSE live_milestones_json END,
	termination_reason   = ?,
	error                = ?,
	started_at           = COALESCE(started_at, ?),
	finished_at          = ?
WHERE id = ?
`,
		string(fin.State),
		fin.Turns, fin.InputTokens, fin.OutputTokens, fin.CachedTokens,
		fin.CostNative, fin.Currency, fin.CostUSD,
		fin.AvgTTFTMS, fin.TPS, fin.ToolCalls, fin.NetRequests, fin.LastEventSeq,
		rewardJSON, liveMilestonesJSON, liveMilestonesJSON, fin.TerminationReason, fin.Error,
		formatNullableTime(fin.StartedAt),
		fin.FinishedAt.UTC().Format(time.RFC3339Nano),
		attemptID,
	)
	if err != nil {
		return nil, fmt.Errorf("finalize attempt %q: %w", attemptID, err)
	}

	for i := range fin.Slices {
		sl := fin.Slices[i]
		if sl.AttemptID == "" {
			sl.AttemptID = attemptID
		}
		if sl.SliceID == "" {
			sl.SliceID = NewSliceID(attemptID, sl.SliceNo)
		}
		if err := upsertAttemptSliceTx(ctx, tx, &sl); err != nil {
			return nil, err
		}
	}

	// Ensure no open slice remains after finalization.
	if _, err := tx.ExecContext(ctx, `
UPDATE attempt_slices SET ended_at = ? WHERE attempt_id = ? AND ended_at IS NULL
`, fin.FinishedAt.UTC().Format(time.RFC3339Nano), attemptID); err != nil {
		return nil, fmt.Errorf("close open slices on finalize %q: %w", attemptID, err)
	}

	for i := range fin.Deliverables {
		d := fin.Deliverables[i]
		d.AttemptID = attemptID
		if d.TrialID == "" {
			d.TrialID = trialID
		}
		if d.JobID == "" {
			d.JobID = jobID
		}
		if err := insertDeliverableTx(ctx, tx, &d); err != nil {
			return nil, fmt.Errorf("insert finalize deliverable: %w", err)
		}
	}

	for i := range fin.Observations {
		o := fin.Observations[i]
		o.AttemptID = attemptID
		if o.TrialID == "" {
			o.TrialID = trialID
		}
		if o.JobID == "" {
			o.JobID = jobID
		}
		if err := insertObservationTx(ctx, tx, &o); err != nil {
			return nil, fmt.Errorf("insert finalize observation: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetAttempt(ctx, attemptID)
}

// SetAttemptReward updates ONLY attempts.reward_json (used by post-hoc LLM judge / human review / Arena recomputation).
func (s *Store) SetAttemptReward(ctx context.Context, attemptID string, reward *domain.Reward) error {
	var rewardJSON sql.NullString
	if reward != nil {
		rewardJSON = sql.NullString{String: mustJSON(reward, "{}"), Valid: true}
	}
	res, err := s.db.ExecContext(ctx, `UPDATE attempts SET reward_json = ? WHERE id = ?`, rewardJSON, attemptID)
	if err != nil {
		return fmt.Errorf("set attempt %q reward: %w", attemptID, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetAttempt loads a single Attempt by ID along with its Slices and computed DurationMS.
func (s *Store) GetAttempt(ctx context.Context, attemptID string) (*domain.Attempt, error) {
	row := s.db.QueryRowContext(ctx, attemptSelectCols+` FROM attempts WHERE id = ?`, attemptID)
	att, err := scanAttempt(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	slices, err := s.ListSlicesByAttempt(ctx, attemptID)
	if err != nil {
		return nil, err
	}
	att.Slices = slices
	att.DurationMS = ComputeAttemptDurationMS(att.State, slices, time.Now().UTC())
	return att, nil
}

// ListAttemptsByTrial returns all Attempts for trialID ordered by attempt_no ASC, hydrated with Slices and DurationMS.
func (s *Store) ListAttemptsByTrial(ctx context.Context, trialID string) ([]domain.Attempt, error) {
	rows, err := s.db.QueryContext(ctx, attemptSelectCols+` FROM attempts WHERE trial_id = ? ORDER BY attempt_no ASC`, trialID)
	if err != nil {
		return nil, err
	}
	return s.collectAttemptsWithSlices(ctx, rows)
}

// ListAttemptsByJob returns all Attempts for jobID ordered by trial_id ASC, attempt_no ASC, hydrated with Slices and DurationMS.
func (s *Store) ListAttemptsByJob(ctx context.Context, jobID string) ([]domain.Attempt, error) {
	rows, err := s.db.QueryContext(ctx, attemptSelectCols+` FROM attempts WHERE job_id = ? ORDER BY trial_id ASC, attempt_no ASC`, jobID)
	if err != nil {
		return nil, err
	}
	return s.collectAttemptsWithSlices(ctx, rows)
}

// ListActiveAttempts returns all non-pending, non-terminal active Attempts (starting|running|paused|grading)
// that are currently pointed to by trials.active_attempt_id.
func (s *Store) ListActiveAttempts(ctx context.Context) ([]domain.Attempt, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT a.id, a.trial_id, a.job_id, a.attempt_no, a.trigger, a.state, a.slice_no,
	a.shim_pid, a.shim_sock, a.starting_since, a.swap_mode, a.paused_reason, a.frozen_memory_mb, a.checkpoint_image,
	a.turns, a.input_tokens, a.output_tokens, a.cached_tokens, a.cost_native, a.currency, a.cost_usd,
	a.avg_ttft_ms, a.tps, a.tool_calls, a.net_requests, a.last_event_seq,
	a.reward_json, a.live_milestones_json, a.termination_reason, a.error, a.artifact_dir, a.created_at, a.started_at, a.finished_at
FROM attempts a
JOIN trials t ON t.active_attempt_id = a.id
WHERE a.state IN ('starting', 'running', 'paused', 'grading')
ORDER BY a.created_at ASC, a.id ASC
`)
	if err != nil {
		return nil, err
	}
	return s.collectAttemptsWithSlices(ctx, rows)
}

// ListActiveAttemptsByJob returns active Attempts (pointed to by trials.active_attempt_id) for jobID.
func (s *Store) ListActiveAttemptsByJob(ctx context.Context, jobID string) ([]domain.Attempt, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT a.id, a.trial_id, a.job_id, a.attempt_no, a.trigger, a.state, a.slice_no,
	a.shim_pid, a.shim_sock, a.starting_since, a.swap_mode, a.paused_reason, a.frozen_memory_mb, a.checkpoint_image,
	a.turns, a.input_tokens, a.output_tokens, a.cached_tokens, a.cost_native, a.currency, a.cost_usd,
	a.avg_ttft_ms, a.tps, a.tool_calls, a.net_requests, a.last_event_seq,
	a.reward_json, a.live_milestones_json, a.termination_reason, a.error, a.artifact_dir, a.created_at, a.started_at, a.finished_at
FROM attempts a
JOIN trials t ON t.active_attempt_id = a.id
WHERE a.job_id = ?
ORDER BY t.group_key ASC, t.repeat_index ASC, t.id ASC
`, jobID)
	if err != nil {
		return nil, err
	}
	return s.collectAttemptsWithSlices(ctx, rows)
}

// ListSlicesByAttempt returns all explicit execution slices for attemptID ordered by slice_no ASC.
func (s *Store) ListSlicesByAttempt(ctx context.Context, attemptID string) ([]domain.AttemptSlice, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT slice_id, attempt_id, slice_no, started_at, ended_at, pause_reason, swap_mode
FROM attempt_slices WHERE attempt_id = ? ORDER BY slice_no ASC
`, attemptID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.AttemptSlice{}
	for rows.Next() {
		sl, err := scanAttemptSlice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sl)
	}
	return out, rows.Err()
}

// --- Internal Helpers ---

const attemptSelectCols = `
SELECT id, trial_id, job_id, attempt_no, trigger, state, slice_no,
	shim_pid, shim_sock, starting_since, swap_mode, paused_reason, frozen_memory_mb, checkpoint_image,
	turns, input_tokens, output_tokens, cached_tokens, cost_native, currency, cost_usd,
	avg_ttft_ms, tps, tool_calls, net_requests, last_event_seq,
	reward_json, live_milestones_json, termination_reason, error, artifact_dir, created_at, started_at, finished_at`

func upsertAttemptSliceTx(ctx context.Context, tx *sql.Tx, sl *domain.AttemptSlice) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO attempt_slices (slice_id, attempt_id, slice_no, started_at, ended_at, pause_reason, swap_mode)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(attempt_id, slice_no) DO UPDATE SET
	started_at   = excluded.started_at,
	ended_at     = COALESCE(excluded.ended_at, attempt_slices.ended_at),
	pause_reason = CASE WHEN excluded.pause_reason != '' THEN excluded.pause_reason ELSE attempt_slices.pause_reason END,
	swap_mode    = CASE WHEN excluded.swap_mode != '' THEN excluded.swap_mode ELSE attempt_slices.swap_mode END
`,
		sl.SliceID, sl.AttemptID, sl.SliceNo,
		sl.StartedAt.UTC().Format(time.RFC3339Nano),
		formatNullableTime(sl.EndedAt),
		sl.PauseReason, sl.SwapMode,
	)
	if err != nil {
		return fmt.Errorf("upsert slice %s: %w", sl.SliceID, err)
	}
	return nil
}

func (s *Store) collectAttemptsWithSlices(ctx context.Context, rows *sql.Rows) ([]domain.Attempt, error) {
	var attempts []domain.Attempt
	for rows.Next() {
		att, err := scanAttempt(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		attempts = append(attempts, *att)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	if len(attempts) == 0 {
		return []domain.Attempt{}, nil
	}

	ids := make([]string, len(attempts))
	for i := range attempts {
		ids[i] = attempts[i].ID
	}
	slicesByAtt, err := s.loadSlicesByAttemptIDs(ctx, ids)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	for i := range attempts {
		attempts[i].Slices = slicesByAtt[attempts[i].ID]
		attempts[i].DurationMS = ComputeAttemptDurationMS(attempts[i].State, attempts[i].Slices, now)
	}
	return attempts, nil
}

func (s *Store) loadSlicesByAttemptIDs(ctx context.Context, attemptIDs []string) (map[string][]domain.AttemptSlice, error) {
	out := make(map[string][]domain.AttemptSlice, len(attemptIDs))
	if len(attemptIDs) == 0 {
		return out, nil
	}
	const chunkSize = 200
	for start := 0; start < len(attemptIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(attemptIDs) {
			end = len(attemptIDs)
		}
		chunk := attemptIDs[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args[i] = id
		}
		q := fmt.Sprintf(`
SELECT slice_id, attempt_id, slice_no, started_at, ended_at, pause_reason, swap_mode
FROM attempt_slices
WHERE attempt_id IN (%s)
ORDER BY attempt_id ASC, slice_no ASC
`, strings.Join(placeholders, ", "))
		rows, err := s.db.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, fmt.Errorf("load slices by attempt ids: %w", err)
		}
		for rows.Next() {
			sl, err := scanAttemptSlice(rows)
			if err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[sl.AttemptID] = append(out[sl.AttemptID], sl)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

func (s *Store) loadActiveAttemptsAndAutoRetriesByJob(ctx context.Context, jobID string) (map[string]*domain.Attempt, map[string]int, error) {
	activeList, err := s.ListActiveAttemptsByJob(ctx, jobID)
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[string]*domain.Attempt, len(activeList))
	for i := range activeList {
		att := activeList[i]
		byID[att.ID] = &att
	}

	autoRetries := make(map[string]int)
	rows, err := s.db.QueryContext(ctx, `
SELECT trial_id, COUNT(*) FROM attempts
WHERE job_id = ? AND trigger = ?
GROUP BY trial_id
`, jobID, domain.AttemptTriggerAutoRetry)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var tid string
		var cnt int
		if err := rows.Scan(&tid, &cnt); err != nil {
			return nil, nil, err
		}
		autoRetries[tid] = cnt
	}
	return byID, autoRetries, rows.Err()
}

func (s *Store) loadAllActiveAttemptsAndAutoRetries(ctx context.Context) (map[string]*domain.Attempt, map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT a.id, a.trial_id, a.job_id, a.attempt_no, a.trigger, a.state, a.slice_no,
	a.shim_pid, a.shim_sock, a.starting_since, a.swap_mode, a.paused_reason, a.frozen_memory_mb, a.checkpoint_image,
	a.turns, a.input_tokens, a.output_tokens, a.cached_tokens, a.cost_native, a.currency, a.cost_usd,
	a.avg_ttft_ms, a.tps, a.tool_calls, a.net_requests, a.last_event_seq,
	a.reward_json, a.live_milestones_json, a.termination_reason, a.error, a.artifact_dir, a.created_at, a.started_at, a.finished_at
FROM attempts a
JOIN trials t ON t.active_attempt_id = a.id
`)
	if err != nil {
		return nil, nil, err
	}
	activeList, err := s.collectAttemptsWithSlices(ctx, rows)
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[string]*domain.Attempt, len(activeList))
	for i := range activeList {
		att := activeList[i]
		byID[att.ID] = &att
	}

	autoRetries := make(map[string]int)
	rRows, err := s.db.QueryContext(ctx, `
SELECT trial_id, COUNT(*) FROM attempts
WHERE trigger = ?
GROUP BY trial_id
`, domain.AttemptTriggerAutoRetry)
	if err != nil {
		return nil, nil, err
	}
	defer rRows.Close()
	for rRows.Next() {
		var tid string
		var cnt int
		if err := rRows.Scan(&tid, &cnt); err != nil {
			return nil, nil, err
		}
		autoRetries[tid] = cnt
	}
	return byID, autoRetries, rRows.Err()
}

func (s *Store) countAutoRetriesForTrial(ctx context.Context, trialID string) (int, error) {
	var cnt int
	err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM attempts WHERE trial_id = ? AND trigger = ?
`, trialID, domain.AttemptTriggerAutoRetry).Scan(&cnt)
	return cnt, err
}

func scanAttempt(r rowScanner) (*domain.Attempt, error) {
	var att domain.Attempt
	var stateStr, liveMilestonesJSON, createdAt string
	var startingSince, rewardJSON, startedAt, finishedAt sql.NullString
	if err := r.Scan(
		&att.ID, &att.TrialID, &att.JobID, &att.AttemptNo, &att.Trigger, &stateStr, &att.SliceNo,
		&att.ShimPID, &att.ShimSock, &startingSince, &att.SwapMode, &att.PausedReason, &att.FrozenMemoryMB, &att.CheckpointImage,
		&att.Turns, &att.InputTokens, &att.OutputTokens, &att.CachedTokens, &att.CostNative, &att.Currency, &att.CostUSD,
		&att.AvgTTFTMS, &att.TPS, &att.ToolCalls, &att.NetRequests, &att.LastEventSeq,
		&rewardJSON, &liveMilestonesJSON, &att.TerminationReason, &att.Error, &att.ArtifactDir, &createdAt, &startedAt, &finishedAt,
	); err != nil {
		return nil, err
	}
	att.State = domain.AttemptState(stateStr)
	att.StartingSince = parseNullableTime(startingSince)
	att.StartedAt = parseNullableTime(startedAt)
	att.FinishedAt = parseNullableTime(finishedAt)
	if t, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
		att.CreatedAt = t
	}
	if rewardJSON.Valid && rewardJSON.String != "" && rewardJSON.String != "null" {
		var rw domain.Reward
		if err := json.Unmarshal([]byte(rewardJSON.String), &rw); err == nil {
			att.Reward = &rw
		}
	}
	if liveMilestonesJSON != "" && liveMilestonesJSON != "null" {
		var ms []domain.MilestoneResult
		if err := json.Unmarshal([]byte(liveMilestonesJSON), &ms); err == nil && len(ms) > 0 {
			att.LiveMilestones = ms
		}
	}
	return &att, nil
}

func scanAttemptSlice(r rowScanner) (domain.AttemptSlice, error) {
	var sl domain.AttemptSlice
	var startedAt string
	var endedAt sql.NullString
	if err := r.Scan(
		&sl.SliceID, &sl.AttemptID, &sl.SliceNo, &startedAt, &endedAt, &sl.PauseReason, &sl.SwapMode,
	); err != nil {
		return sl, err
	}
	if t, err := time.Parse(time.RFC3339Nano, startedAt); err == nil {
		sl.StartedAt = t
	}
	sl.EndedAt = parseNullableTime(endedAt)
	return sl, nil
}
