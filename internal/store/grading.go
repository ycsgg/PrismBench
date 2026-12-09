package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/prismbench/prismbench/internal/domain"
)

// --- Deliverable CRUD ---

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
	_, err := s.db.ExecContext(ctx, `
INSERT INTO deliverables (
	id, trial_id, job_id, name, kind, path, mime, size_bytes, preview_url, inline_text, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	name        = excluded.name,
	kind        = excluded.kind,
	path        = excluded.path,
	mime        = excluded.mime,
	size_bytes  = excluded.size_bytes,
	preview_url = excluded.preview_url,
	inline_text = excluded.inline_text
`,
		d.ID, d.TrialID, d.JobID, d.Name, d.Kind, d.Path, d.MIME, d.SizeBytes, d.PreviewURL, d.InlineText,
		d.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) ListDeliverablesByTrial(ctx context.Context, trialID string) ([]domain.Deliverable, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, trial_id, job_id, name, kind, path, mime, size_bytes, preview_url, inline_text, created_at
FROM deliverables WHERE trial_id = ? ORDER BY created_at ASC, id ASC
`, trialID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanDeliverables(rows)
}

func (s *Store) ListDeliverablesByJob(ctx context.Context, jobID string) ([]domain.Deliverable, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, trial_id, job_id, name, kind, path, mime, size_bytes, preview_url, inline_text, created_at
FROM deliverables WHERE job_id = ? ORDER BY trial_id ASC, created_at ASC, id ASC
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
			&d.ID, &d.TrialID, &d.JobID, &d.Name, &d.Kind, &d.Path, &d.MIME,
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

// --- Observation CRUD ---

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
	id, trial_id, job_id, source, judge_id, passed, score, metrics_json, rationale, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
		o.ID, o.TrialID, o.JobID, o.Source, o.JudgeID, passed, score,
		mustJSON(o.Metrics, "{}"), o.Rationale, o.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) ListObservationsByTrial(ctx context.Context, trialID string) ([]domain.Observation, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, trial_id, job_id, source, judge_id, passed, score, metrics_json, rationale, created_at
FROM observations WHERE trial_id = ? ORDER BY created_at ASC, id ASC
`, trialID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanObservations(rows)
}

func (s *Store) ListObservationsByJob(ctx context.Context, jobID string) ([]domain.Observation, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, trial_id, job_id, source, judge_id, passed, score, metrics_json, rationale, created_at
FROM observations WHERE job_id = ? ORDER BY trial_id ASC, created_at ASC, id ASC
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
		var metricsJSON, createdAt string
		if err := rows.Scan(
			&o.ID, &o.TrialID, &o.JobID, &o.Source, &o.JudgeID,
			&passed, &score, &metricsJSON, &o.Rationale, &createdAt,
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

// ComputeArenaLeaderboard calculates Elo ratings (initial 1500, K=32) and W/L/T stats
// per treatment group_key across all chronological comparisons in a job.
// Ranking comparisons [t1, t2, t3] expand into pairwise wins (t1>t2), (t1>t3), (t2>t3).
func (s *Store) ComputeArenaLeaderboard(ctx context.Context, jobID string) (*domain.ArenaLeaderboard, error) {
	job, err := s.GetJob(ctx, jobID)
	if err != nil || job == nil {
		return nil, err
	}
	trials, err := s.ListTrialsByJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	comparisons, err := s.ListComparisonsByJob(ctx, jobID)
	if err != nil {
		return nil, err
	}

	type groupStats struct {
		groupKey string
		axes     map[string]string
		elo      float64
		wins     int
		losses   int
		ties     int
		bothBad  int
		matches  int
	}

	trialByID := make(map[string]domain.Trial, len(trials))
	groups := map[string]*groupStats{}
	for _, tr := range trials {
		trialByID[tr.ID] = tr
		if _, ok := groups[tr.GroupKey]; !ok {
			gAxes := map[string]string{}
			hasNonBench := false
			for k := range tr.Axes {
				if k != domain.AssetKindBenchmark {
					hasNonBench = true
					break
				}
			}
			for k, v := range tr.Axes {
				if hasNonBench && k == domain.AssetKindBenchmark {
					continue
				}
				gAxes[k] = v
			}
			groups[tr.GroupKey] = &groupStats{
				groupKey: tr.GroupKey,
				axes:     gAxes,
				elo:      1500.0,
			}
		}
	}

	const kFactor = 32.0
	applyPair := func(gA, gB *groupStats, outcome string) {
		if gA == nil || gB == nil || gA.groupKey == gB.groupKey {
			return
		}
		gA.matches++
		gB.matches++
		expA := 1.0 / (1.0 + math.Pow(10, (gB.elo-gA.elo)/400.0))
		expB := 1.0 - expA

		switch outcome {
		case "a":
			gA.wins++
			gB.losses++
			gA.elo += kFactor * (1.0 - expA)
			gB.elo += kFactor * (0.0 - expB)
		case "b":
			gA.losses++
			gB.wins++
			gA.elo += kFactor * (0.0 - expA)
			gB.elo += kFactor * (1.0 - expB)
		case "tie":
			gA.ties++
			gB.ties++
			gA.elo += kFactor * (0.5 - expA)
			gB.elo += kFactor * (0.5 - expB)
		case "both_bad":
			gA.bothBad++
			gB.bothBad++
			gA.elo += kFactor * (0.5 - expA)
			gB.elo += kFactor * (0.5 - expB)
		}
	}

	for _, cmp := range comparisons {
		switch cmp.Mode {
		case "ranking":
			for i := 0; i < len(cmp.Ranking); i++ {
				trI, okI := trialByID[cmp.Ranking[i]]
				if !okI {
					continue
				}
				for j := i + 1; j < len(cmp.Ranking); j++ {
					trJ, okJ := trialByID[cmp.Ranking[j]]
					if !okJ {
						continue
					}
					applyPair(groups[trI.GroupKey], groups[trJ.GroupKey], "a")
				}
			}
		default: // pairwise
			trA, okA := trialByID[cmp.TrialAID]
			trB, okB := trialByID[cmp.TrialBID]
			if !okA || !okB {
				continue
			}
			applyPair(groups[trA.GroupKey], groups[trB.GroupKey], strings.ToLower(strings.TrimSpace(cmp.Winner)))
		}
	}

	entries := make([]domain.ArenaLeaderboardEntry, 0, len(groups))
	for _, g := range groups {
		winRate := 0.0
		if g.matches > 0 {
			winRate = (float64(g.wins) + 0.5*float64(g.ties)) / float64(g.matches)
		}
		entries = append(entries, domain.ArenaLeaderboardEntry{
			GroupKey: g.groupKey,
			Axes:     g.axes,
			Elo:      round2(g.elo),
			Wins:     g.wins,
			Losses:   g.losses,
			Ties:     g.ties,
			BothBad:  g.bothBad,
			Matches:  g.matches,
			WinRate:  round4(winRate),
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Elo != entries[j].Elo {
			return entries[i].Elo > entries[j].Elo
		}
		if entries[i].Wins != entries[j].Wins {
			return entries[i].Wins > entries[j].Wins
		}
		return entries[i].GroupKey < entries[j].GroupKey
	})
	for i := range entries {
		entries[i].Rank = i + 1
	}

	return &domain.ArenaLeaderboard{
		JobID:            jobID,
		TotalComparisons: len(comparisons),
		Entries:          entries,
	}, nil
}
