package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/prismbench/prismbench/internal/domain"
)

// ImportedJobBundle holds all SQLite entities restored from an exported job archive.
type ImportedJobBundle struct {
	Job          *domain.Job
	Trials       []domain.Trial
	Attempts     []domain.Attempt // optional: if supplied for a trial, inserted verbatim instead of synthesizing Attempt #1
	Deliverables []domain.Deliverable
	Observations []domain.Observation
	Comparisons  []domain.Comparison
}

// ExistingTrialIDs returns the subset of trialIDs that already exist in SQLite.
func (s *Store) ExistingTrialIDs(ctx context.Context, trialIDs []string) (map[string]bool, error) {
	out := make(map[string]bool)
	if len(trialIDs) == 0 {
		return out, nil
	}
	const chunkSize = 200
	for start := 0; start < len(trialIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(trialIDs) {
			end = len(trialIDs)
		}
		chunk := trialIDs[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args[i] = id
		}
		query := fmt.Sprintf(`SELECT id FROM trials WHERE id IN (%s)`, strings.Join(placeholders, ", "))
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("check existing trial ids: %w", err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err == nil && id != "" {
				out[id] = true
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

// ImportJobBundle atomically inserts an imported job along with its trials, attempts,
// slices, deliverables, observations, and comparisons inside a single SQLite transaction.
func (s *Store) ImportJobBundle(ctx context.Context, bundle *ImportedJobBundle) error {
	if bundle == nil || bundle.Job == nil || bundle.Job.ID == "" {
		return fmt.Errorf("imported job with non-empty id is required")
	}
	job := bundle.Job
	if job.CreatedAt.IsZero() {
		job.CreatedAt = time.Now().UTC()
	}
	if job.Mode == "" {
		job.Mode = "dry_run"
	}
	if job.DesiredState == "" {
		switch job.Status {
		case domain.StatusPaused:
			job.DesiredState = domain.JobDesiredPaused
		case domain.StatusCancelled:
			job.DesiredState = domain.JobDesiredCancelled
		default:
			job.DesiredState = domain.JobDesiredActive
		}
	}
	if job.Concurrency == 0 && job.Manifest != nil && job.Manifest.Concurrency > 0 {
		job.Concurrency = job.Manifest.Concurrency
	}
	if job.AbortReason == "" && job.DesiredState == domain.JobDesiredCancelled && job.Error != "" {
		job.AbortReason = job.Error
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := insertJobTx(ctx, tx, job); err != nil {
		return fmt.Errorf("insert imported job: %w", err)
	}

	attemptsByTrial := make(map[string][]domain.Attempt)
	for i := range bundle.Attempts {
		att := bundle.Attempts[i]
		if att.JobID == "" {
			att.JobID = job.ID
		}
		attemptsByTrial[att.TrialID] = append(attemptsByTrial[att.TrialID], att)
	}

	activeAttemptByTrial := make(map[string]string, len(bundle.Trials))
	for i := range bundle.Trials {
		tr := &bundle.Trials[i]
		if tr.JobID == "" {
			tr.JobID = job.ID
		}
		explicitAttempts := attemptsByTrial[tr.ID]
		if len(explicitAttempts) > 0 {
			if tr.DesiredState == "" {
				tr.DesiredState = domain.TrialDesiredRun
			}
			if tr.ActiveAttemptID == "" {
				// Pick highest attempt_no as active attempt.
				best := explicitAttempts[0]
				for _, cand := range explicitAttempts[1:] {
					if cand.AttemptNo > best.AttemptNo {
						best = cand
					}
				}
				tr.ActiveAttemptID = best.ID
				tr.AttemptNo = best.AttemptNo
			}
			if err := insertTrialRowTx(ctx, tx, tr); err != nil {
				return fmt.Errorf("insert imported trial %s: %w", tr.ID, err)
			}
			for j := range explicitAttempts {
				att := &explicitAttempts[j]
				if att.Trigger == "" {
					att.Trigger = domain.AttemptTriggerImport
				}
				if err := insertAttemptTx(ctx, tx, att); err != nil {
					return fmt.Errorf("insert imported attempt %s: %w", att.ID, err)
				}
			}
		} else {
			if err := insertTrialWithInitialAttemptTx(ctx, tx, tr, domain.AttemptTriggerImport, job.CreatedAt); err != nil {
				return fmt.Errorf("insert imported trial %s: %w", tr.ID, err)
			}
		}
		activeAttemptByTrial[tr.ID] = tr.ActiveAttemptID
	}

	for i := range bundle.Deliverables {
		d := &bundle.Deliverables[i]
		if d.AttemptID == "" {
			d.AttemptID = activeAttemptByTrial[d.TrialID]
		}
		if err := insertDeliverableTx(ctx, tx, d); err != nil {
			return fmt.Errorf("insert imported deliverable %s: %w", d.ID, err)
		}
	}

	for i := range bundle.Observations {
		o := &bundle.Observations[i]
		if o.AttemptID == "" {
			o.AttemptID = activeAttemptByTrial[o.TrialID]
		}
		if err := insertObservationTx(ctx, tx, o); err != nil {
			return fmt.Errorf("insert imported observation %s: %w", o.ID, err)
		}
	}

	for i := range bundle.Comparisons {
		c := &bundle.Comparisons[i]
		if err := insertComparisonTx(ctx, tx, c); err != nil {
			return fmt.Errorf("insert imported comparison %s: %w", c.ID, err)
		}
	}

	return tx.Commit()
}

func insertDeliverableTx(ctx context.Context, tx *sql.Tx, d *domain.Deliverable) error {
	if d.ID == "" {
		d.ID = "dlv_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	}
	if d.CreatedAt.IsZero() {
		d.CreatedAt = time.Now().UTC()
	}
	_, err := tx.ExecContext(ctx, `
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

func insertObservationTx(ctx context.Context, tx *sql.Tx, o *domain.Observation) error {
	if o.ID == "" {
		o.ID = "obs_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	}
	if o.CreatedAt.IsZero() {
		o.CreatedAt = time.Now().UTC()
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
	_, err := tx.ExecContext(ctx, `
INSERT INTO observations (
	id, trial_id, attempt_id, job_id, source, judge_id, evaluator_id, input_scope, passed, score, metrics_json, milestones_json, rationale, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
		o.ID, o.TrialID, o.AttemptID, o.JobID, o.Source, o.JudgeID, o.EvaluatorID, o.InputScope, passed, score,
		mustJSON(o.Metrics, "{}"), mustJSON(o.Milestones, "[]"), o.Rationale, o.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func insertComparisonTx(ctx context.Context, tx *sql.Tx, c *domain.Comparison) error {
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
	_, err := tx.ExecContext(ctx, `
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
