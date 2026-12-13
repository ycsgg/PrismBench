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

// --- Deliverable CRUD (Attempt-Scoped) ---

func (s *Store) CreateDeliverable(ctx context.Context, d *domain.Deliverable) error {
	if d == nil {
		return fmt.Errorf("deliverable is nil")
	}
	if d.ID == "" {
		d.ID = "dlv_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	}
	if d.CreatedAt.IsZero() {
		d.CreatedAt = time.Now().UTC()
	}
	if d.AttemptID == "" && d.TrialID != "" {
		var activeID string
		if err := s.db.QueryRowContext(ctx, `SELECT active_attempt_id FROM trials WHERE id = ?`, d.TrialID).Scan(&activeID); err == nil {
			d.AttemptID = activeID
		}
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO deliverables (
	id, trial_id, attempt_id, job_id, name, kind, path, mime, size_bytes, preview_url, inline_text, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	attempt_id  = excluded.attempt_id,
	name        = excluded.name,
	kind        = excluded.kind,
	path        = excluded.path,
	mime        = excluded.mime,
	size_bytes  = excluded.size_bytes,
	preview_url = excluded.preview_url,
	inline_text = excluded.inline_text
`,
		d.ID, d.TrialID, d.AttemptID, d.JobID, d.Name, d.Kind, d.Path, d.MIME, d.SizeBytes, d.PreviewURL, d.InlineText,
		d.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

// ListDeliverablesByTrial returns deliverables for trialID.
// When attemptID is empty, it defaults to filtering by the trial's active_attempt_id
// (matching legacy rows with empty attempt_id as well).
func (s *Store) ListDeliverablesByTrial(ctx context.Context, trialID, attemptID string) ([]domain.Deliverable, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if strings.TrimSpace(attemptID) == "" {
		rows, err = s.db.QueryContext(ctx, `
SELECT d.id, d.trial_id, d.attempt_id, d.job_id, d.name, d.kind, d.path, d.mime, d.size_bytes, d.preview_url, d.inline_text, d.created_at
FROM deliverables d
JOIN trials t ON t.id = d.trial_id
WHERE d.trial_id = ? AND (d.attempt_id = '' OR d.attempt_id = t.active_attempt_id)
ORDER BY d.created_at ASC, d.id ASC
`, trialID)
	} else {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, trial_id, attempt_id, job_id, name, kind, path, mime, size_bytes, preview_url, inline_text, created_at
FROM deliverables
WHERE trial_id = ? AND attempt_id = ?
ORDER BY created_at ASC, id ASC
`, trialID, attemptID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanDeliverables(rows)
}

// ListDeliverablesByJob returns deliverables for jobID filtered to each trial's active_attempt_id.
func (s *Store) ListDeliverablesByJob(ctx context.Context, jobID string) ([]domain.Deliverable, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT d.id, d.trial_id, d.attempt_id, d.job_id, d.name, d.kind, d.path, d.mime, d.size_bytes, d.preview_url, d.inline_text, d.created_at
FROM deliverables d
JOIN trials t ON t.id = d.trial_id
WHERE d.job_id = ? AND (d.attempt_id = '' OR d.attempt_id = t.active_attempt_id)
ORDER BY d.trial_id ASC, d.created_at ASC, d.id ASC
`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanDeliverables(rows)
}

func scanDeliverables(rows *sql.Rows) ([]domain.Deliverable, error) {
	out := []domain.Deliverable{}
	for rows.Next() {
		var d domain.Deliverable
		var createdAt string
		if err := rows.Scan(
			&d.ID, &d.TrialID, &d.AttemptID, &d.JobID, &d.Name, &d.Kind, &d.Path, &d.MIME,
			&d.SizeBytes, &d.PreviewURL, &d.InlineText, &createdAt,
		); err != nil {
			return nil, err
		}
		if t, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
			d.CreatedAt = t
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// --- Observation CRUD (Attempt-Scoped) ---

func (s *Store) CreateObservation(ctx context.Context, o *domain.Observation) error {
	if o == nil {
		return fmt.Errorf("observation is nil")
	}
	if o.ID == "" {
		o.ID = "obs_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	}
	if o.CreatedAt.IsZero() {
		o.CreatedAt = time.Now().UTC()
	}
	if o.AttemptID == "" && o.TrialID != "" {
		var activeID string
		if err := s.db.QueryRowContext(ctx, `SELECT active_attempt_id FROM trials WHERE id = ?`, o.TrialID).Scan(&activeID); err == nil {
			o.AttemptID = activeID
		}
	}
	var passed sql.NullInt64
	if o.Passed != nil {
		if *o.Passed {
			passed = sql.NullInt64{Int64: 1, Valid: true}
		} else {
			passed = sql.NullInt64{Int64: 0, Valid: true}
		}
	}
	var score sql.NullFloat64
	if o.Score != nil {
		score = sql.NullFloat64{Float64: *o.Score, Valid: true}
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO observations (
	id, trial_id, attempt_id, job_id, source, judge_id, evaluator_id, input_scope, passed, score, metrics_json, milestones_json, rationale, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
		o.ID, o.TrialID, o.AttemptID, o.JobID, o.Source, o.JudgeID, o.EvaluatorID, o.InputScope, passed, score,
		mustJSON(o.Metrics, "{}"), mustJSON(o.Milestones, "[]"), o.Rationale, o.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

// ListObservationsByTrial returns observations for trialID.
// When attemptID is empty, it defaults to filtering by the trial's active_attempt_id
// (matching legacy rows with empty attempt_id as well).
func (s *Store) ListObservationsByTrial(ctx context.Context, trialID, attemptID string) ([]domain.Observation, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if strings.TrimSpace(attemptID) == "" {
		rows, err = s.db.QueryContext(ctx, `
SELECT o.id, o.trial_id, o.attempt_id, o.job_id, o.source, o.judge_id, o.evaluator_id, o.input_scope, o.passed, o.score, o.metrics_json, o.milestones_json, o.rationale, o.created_at
FROM observations o
JOIN trials t ON t.id = o.trial_id
WHERE o.trial_id = ? AND (o.attempt_id = '' OR o.attempt_id = t.active_attempt_id)
ORDER BY o.created_at ASC, o.id ASC
`, trialID)
	} else {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, trial_id, attempt_id, job_id, source, judge_id, evaluator_id, input_scope, passed, score, metrics_json, milestones_json, rationale, created_at
FROM observations
WHERE trial_id = ? AND attempt_id = ?
ORDER BY created_at ASC, id ASC
`, trialID, attemptID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanObservations(rows)
}

// ListObservationsByJob returns observations for jobID filtered to each trial's active_attempt_id.
func (s *Store) ListObservationsByJob(ctx context.Context, jobID string) ([]domain.Observation, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT o.id, o.trial_id, o.attempt_id, o.job_id, o.source, o.judge_id, o.evaluator_id, o.input_scope, o.passed, o.score, o.metrics_json, o.milestones_json, o.rationale, o.created_at
FROM observations o
JOIN trials t ON t.id = o.trial_id
WHERE o.job_id = ? AND (o.attempt_id = '' OR o.attempt_id = t.active_attempt_id)
ORDER BY o.trial_id ASC, o.created_at ASC, o.id ASC
`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanObservations(rows)
}

func scanObservations(rows *sql.Rows) ([]domain.Observation, error) {
	out := []domain.Observation{}
	for rows.Next() {
		var o domain.Observation
		var passed sql.NullInt64
		var score sql.NullFloat64
		var metricsJSON, milestonesJSON, createdAt string
		if err := rows.Scan(
			&o.ID, &o.TrialID, &o.AttemptID, &o.JobID, &o.Source, &o.JudgeID, &o.EvaluatorID, &o.InputScope,
			&passed, &score, &metricsJSON, &milestonesJSON, &o.Rationale, &createdAt,
		); err != nil {
			return nil, err
		}
		if passed.Valid {
			b := passed.Int64 != 0
			o.Passed = &b
		}
		if score.Valid {
			v := score.Float64
			o.Score = &v
		}
		_ = json.Unmarshal([]byte(metricsJSON), &o.Metrics)
		if len(o.Metrics) == 0 {
			o.Metrics = nil
		}
		_ = json.Unmarshal([]byte(milestonesJSON), &o.Milestones)
		if len(o.Milestones) == 0 {
			o.Milestones = nil
		}
		if t, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
			o.CreatedAt = t
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// --- Comparison CRUD ---

func (s *Store) CreateComparison(ctx context.Context, c *domain.Comparison) error {
	if c == nil {
		return fmt.Errorf("comparison is nil")
	}
	if c.ID == "" {
		c.ID = "cmp_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	blind := 0
	if c.Blind {
		blind = 1
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO comparisons (
	id, job_id, task_id, mode, judge_kind, judge_id, blind,
	trial_a_id, trial_b_id, winner, ranking_json, rubric, rationale, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
		c.ID, c.JobID, c.TaskID, c.Mode, c.JudgeKind, c.JudgeID, blind,
		c.TrialAID, c.TrialBID, c.Winner, mustJSON(c.Ranking, "[]"),
		c.Rubric, c.Rationale, c.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) ListComparisonsByJob(ctx context.Context, jobID string) ([]domain.Comparison, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, job_id, task_id, mode, judge_kind, judge_id, blind,
	trial_a_id, trial_b_id, winner, ranking_json, rubric, rationale, created_at
FROM comparisons WHERE job_id = ? ORDER BY created_at ASC, id ASC
`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.Comparison{}
	for rows.Next() {
		var c domain.Comparison
		var blind int
		var rankingJSON, createdAt string
		if err := rows.Scan(
			&c.ID, &c.JobID, &c.TaskID, &c.Mode, &c.JudgeKind, &c.JudgeID, &blind,
			&c.TrialAID, &c.TrialBID, &c.Winner, &rankingJSON, &c.Rubric, &c.Rationale, &createdAt,
		); err != nil {
			return nil, err
		}
		c.Blind = blind != 0
		_ = json.Unmarshal([]byte(rankingJSON), &c.Ranking)
		if len(c.Ranking) == 0 {
			c.Ranking = nil
		}
		if t, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
			c.CreatedAt = t
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CountComparisonsForTrial returns the total number of pairwise and ranking Arena comparisons
// in jobID that include trialID.
func (s *Store) CountComparisonsForTrial(ctx context.Context, jobID, trialID string) (int, error) {
	comparisons, err := s.ListComparisonsByJob(ctx, jobID)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, c := range comparisons {
		if c.Mode == "ranking" {
			for _, id := range c.Ranking {
				if id == trialID {
					count++
					break
				}
			}
		} else if c.TrialAID == trialID || c.TrialBID == trialID {
			count++
		}
	}
	return count, nil
}
