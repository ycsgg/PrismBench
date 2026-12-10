package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	_ "modernc.org/sqlite"
)

// Store manages PrismBench metadata (assets, jobs, trials, indexed metrics) in SQLite.
type Store struct {
	db     *sql.DB
	dbPath string
}

// OpenSQLite opens (or creates) a SQLite database at dbPath in WAL mode and applies schema migrations.
func OpenSQLite(dbPath string) (*Store, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("create sqlite parent dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", dbPath, err)
	}
	// Single connection eliminates intra-process SQLITE_BUSY write contention in Go.
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA busy_timeout=5000;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("apply pragma %q: %w", p, err)
		}
	}

	s := &Store{db: db, dbPath: dbPath}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying SQLite database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Path returns the filesystem path of the SQLite database.
func (s *Store) Path() string {
	return s.dbPath
}

func (s *Store) migrate() error {
	ddl := `
CREATE TABLE IF NOT EXISTS assets (
	kind        TEXT NOT NULL,
	id          TEXT NOT NULL,
	name        TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	tags_json   TEXT NOT NULL DEFAULT '[]',
	spec_json   TEXT NOT NULL DEFAULT '{}',
	extra_json  TEXT NOT NULL DEFAULT '{}',
	source_path TEXT NOT NULL DEFAULT '',
	sha256      TEXT NOT NULL DEFAULT '',
	updated_at  TEXT NOT NULL,
	PRIMARY KEY (kind, id)
);
CREATE INDEX IF NOT EXISTS idx_assets_kind ON assets(kind);

CREATE TABLE IF NOT EXISTS jobs (
	id                  TEXT PRIMARY KEY,
	name                TEXT NOT NULL,
	description         TEXT NOT NULL DEFAULT '',
	status              TEXT NOT NULL,
	mode                TEXT NOT NULL DEFAULT 'dry_run',
	manifest_digest     TEXT NOT NULL DEFAULT '',
	experiment_yaml     TEXT NOT NULL DEFAULT '',
	manifest_json       TEXT NOT NULL DEFAULT '{}',
	total_trials        INTEGER NOT NULL DEFAULT 0,
	completed_trials    INTEGER NOT NULL DEFAULT 0,
	passed_trials       INTEGER NOT NULL DEFAULT 0,
	failed_trials       INTEGER NOT NULL DEFAULT 0,
	total_cost_native   REAL NOT NULL DEFAULT 0,
	currency            TEXT NOT NULL DEFAULT '',
	total_cost_usd      REAL NOT NULL DEFAULT 0,
	total_input_tokens  INTEGER NOT NULL DEFAULT 0,
	total_output_tokens INTEGER NOT NULL DEFAULT 0,
	created_at          TEXT NOT NULL,
	started_at          TEXT,
	finished_at         TEXT,
	error               TEXT NOT NULL DEFAULT '',
	extra_json          TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS idx_jobs_created_at ON jobs(created_at DESC);

CREATE TABLE IF NOT EXISTS trials (
	id                    TEXT PRIMARY KEY,
	job_id                TEXT NOT NULL,
	lock_trial_id         TEXT NOT NULL DEFAULT '',
	group_key             TEXT NOT NULL DEFAULT '',
	repeat_index          INTEGER NOT NULL DEFAULT 0,
	status                TEXT NOT NULL,
	axes_json             TEXT NOT NULL DEFAULT '{}',
	mounted_json          TEXT NOT NULL DEFAULT '{}',
	model_slots_json      TEXT NOT NULL DEFAULT '{}',
	digests_json          TEXT NOT NULL DEFAULT '{}',
	budget_json           TEXT NOT NULL DEFAULT '{}',
	reward_json           TEXT,
	passed                INTEGER NOT NULL DEFAULT 0,
	score                 REAL NOT NULL DEFAULT 0,
	turns                 INTEGER NOT NULL DEFAULT 0,
	input_tokens          INTEGER NOT NULL DEFAULT 0,
	output_tokens         INTEGER NOT NULL DEFAULT 0,
	cached_tokens         INTEGER NOT NULL DEFAULT 0,
	cost_native           REAL NOT NULL DEFAULT 0,
	currency              TEXT NOT NULL DEFAULT '',
	cost_usd              REAL NOT NULL DEFAULT 0,
	duration_ms           INTEGER NOT NULL DEFAULT 0,
	avg_ttft_ms           REAL NOT NULL DEFAULT 0,
	tps                   REAL NOT NULL DEFAULT 0,
	tool_calls            INTEGER NOT NULL DEFAULT 0,
	net_requests          INTEGER NOT NULL DEFAULT 0,
	post_search_abandoned INTEGER NOT NULL DEFAULT 0,
	artifact_dir          TEXT NOT NULL DEFAULT '',
	started_at            TEXT,
	finished_at           TEXT,
	error                 TEXT NOT NULL DEFAULT '',
	extra_json            TEXT NOT NULL DEFAULT '{}',
	FOREIGN KEY (job_id) REFERENCES jobs(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_trials_job_id ON trials(job_id);
CREATE INDEX IF NOT EXISTS idx_trials_group_key ON trials(job_id, group_key);

CREATE TABLE IF NOT EXISTS deliverables (
	id          TEXT PRIMARY KEY,
	trial_id    TEXT NOT NULL,
	job_id      TEXT NOT NULL,
	name        TEXT NOT NULL,
	kind        TEXT NOT NULL DEFAULT 'file',
	path        TEXT NOT NULL DEFAULT '',
	mime        TEXT NOT NULL DEFAULT '',
	size_bytes  INTEGER NOT NULL DEFAULT 0,
	preview_url TEXT NOT NULL DEFAULT '',
	inline_text TEXT NOT NULL DEFAULT '',
	created_at  TEXT NOT NULL,
	FOREIGN KEY (trial_id) REFERENCES trials(id) ON DELETE CASCADE,
	FOREIGN KEY (job_id) REFERENCES jobs(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_deliverables_trial_id ON deliverables(trial_id);
CREATE INDEX IF NOT EXISTS idx_deliverables_job_id ON deliverables(job_id);

CREATE TABLE IF NOT EXISTS observations (
	id           TEXT PRIMARY KEY,
	trial_id     TEXT NOT NULL,
	job_id       TEXT NOT NULL,
	source       TEXT NOT NULL DEFAULT 'script',
	judge_id     TEXT NOT NULL DEFAULT '',
	passed       INTEGER,
	score        REAL,
	metrics_json TEXT NOT NULL DEFAULT '{}',
	rationale    TEXT NOT NULL DEFAULT '',
	created_at   TEXT NOT NULL,
	FOREIGN KEY (trial_id) REFERENCES trials(id) ON DELETE CASCADE,
	FOREIGN KEY (job_id) REFERENCES jobs(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_observations_trial_id ON observations(trial_id);
CREATE INDEX IF NOT EXISTS idx_observations_job_id ON observations(job_id);

CREATE TABLE IF NOT EXISTS comparisons (
	id           TEXT PRIMARY KEY,
	job_id       TEXT NOT NULL,
	task_id      TEXT NOT NULL DEFAULT '',
	mode         TEXT NOT NULL DEFAULT 'pairwise',
	judge_kind   TEXT NOT NULL DEFAULT 'human',
	judge_id     TEXT NOT NULL DEFAULT '',
	blind        INTEGER NOT NULL DEFAULT 1,
	trial_a_id   TEXT NOT NULL DEFAULT '',
	trial_b_id   TEXT NOT NULL DEFAULT '',
	winner       TEXT NOT NULL DEFAULT '',
	ranking_json TEXT NOT NULL DEFAULT '[]',
	rubric       TEXT NOT NULL DEFAULT '',
	rationale    TEXT NOT NULL DEFAULT '',
	created_at   TEXT NOT NULL,
	FOREIGN KEY (job_id) REFERENCES jobs(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_comparisons_job_id ON comparisons(job_id);

CREATE TABLE IF NOT EXISTS benchmark_groups (
	id           TEXT PRIMARY KEY,
	name         TEXT NOT NULL,
	description  TEXT NOT NULL DEFAULT '',
	task_ids_json TEXT NOT NULL DEFAULT '[]',
	created_at   TEXT NOT NULL,
	updated_at   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_benchmark_groups_updated_at ON benchmark_groups(updated_at DESC, name ASC);
`
	if _, err := s.db.Exec(ddl); err != nil {
		return fmt.Errorf("migrate sqlite schema: %w", err)
	}
	// Backfill newer columns on existing databases if upgrading in place.
	_, _ = s.db.Exec(`ALTER TABLE jobs ADD COLUMN total_cost_native REAL NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE jobs ADD COLUMN currency TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE trials ADD COLUMN mounted_json TEXT NOT NULL DEFAULT '{}'`)
	_, _ = s.db.Exec(`ALTER TABLE trials ADD COLUMN model_slots_json TEXT NOT NULL DEFAULT '{}'`)
	_, _ = s.db.Exec(`ALTER TABLE trials ADD COLUMN cost_native REAL NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE trials ADD COLUMN currency TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE trials ADD COLUMN avg_ttft_ms REAL NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE trials ADD COLUMN tps REAL NOT NULL DEFAULT 0`)
	return nil
}

// --- Asset Operations (implements compiler.AssetResolver) ---

func (s *Store) UpsertAsset(ctx context.Context, asset *domain.Asset) error {
	if asset == nil {
		return fmt.Errorf("asset is nil")
	}
	if strings.TrimSpace(asset.Kind) == "" || strings.TrimSpace(asset.ID) == "" {
		return fmt.Errorf("asset kind and id are required")
	}
	if asset.Name == "" {
		asset.Name = asset.ID
	}
	if asset.UpdatedAt.IsZero() {
		asset.UpdatedAt = time.Now().UTC()
	}
	if asset.SHA256 == "" {
		d, err := asset.ComputeDigest()
		if err != nil {
			return fmt.Errorf("compute asset digest: %w", err)
		}
		asset.SHA256 = d
	}

	tagsJSON := mustJSON(asset.Tags, "[]")
	specJSON := mustJSON(asset.Spec, "{}")
	extraJSON := mustJSON(asset.Extra, "{}")

	_, err := s.db.ExecContext(ctx, `
INSERT INTO assets (kind, id, name, description, tags_json, spec_json, extra_json, source_path, sha256, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(kind, id) DO UPDATE SET
	name        = excluded.name,
	description = excluded.description,
	tags_json   = excluded.tags_json,
	spec_json   = excluded.spec_json,
	extra_json  = excluded.extra_json,
	source_path = excluded.source_path,
	sha256      = excluded.sha256,
	updated_at  = excluded.updated_at
`, asset.Kind, asset.ID, asset.Name, asset.Description, tagsJSON, specJSON, extraJSON, asset.SourcePath, asset.SHA256, asset.UpdatedAt.UTC().Format(time.RFC3339Nano))
	return err
}

func (s *Store) GetAsset(ctx context.Context, kind, id string) (*domain.Asset, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT kind, id, name, description, tags_json, spec_json, extra_json, source_path, sha256, updated_at
FROM assets WHERE kind = ? AND id = ?
`, kind, id)
	a, err := scanAsset(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return a, err
}

func (s *Store) ListAssets(ctx context.Context, kind string) ([]domain.Asset, error) {
	var rows *sql.Rows
	var err error
	if kind != "" {
		rows, err = s.db.QueryContext(ctx, `
SELECT kind, id, name, description, tags_json, spec_json, extra_json, source_path, sha256, updated_at
FROM assets WHERE kind = ? ORDER BY kind ASC, id ASC
`, kind)
	} else {
		rows, err = s.db.QueryContext(ctx, `
SELECT kind, id, name, description, tags_json, spec_json, extra_json, source_path, sha256, updated_at
FROM assets ORDER BY kind ASC, id ASC
`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.Asset{}
	for rows.Next() {
		a, err := scanAsset(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

func (s *Store) DeleteAsset(ctx context.Context, kind, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM assets WHERE kind = ? AND id = ?`, kind, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) CountAssets(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM assets`).Scan(&n)
	return n, err
}

// --- Job Operations ---

func (s *Store) CreateJob(ctx context.Context, job *domain.Job, trials []domain.Trial) error {
	if job == nil || job.ID == "" {
		return fmt.Errorf("job id is required")
	}
	if job.CreatedAt.IsZero() {
		job.CreatedAt = time.Now().UTC()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
INSERT INTO jobs (
	id, name, description, status, mode, manifest_digest, experiment_yaml, manifest_json,
	total_trials, completed_trials, passed_trials, failed_trials,
	total_cost_native, currency, total_cost_usd, total_input_tokens, total_output_tokens,
	created_at, started_at, finished_at, error, extra_json
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
		job.ID, job.Name, job.Description, job.Status, job.Mode, job.ManifestDigest, job.ExperimentYAML,
		mustJSON(job.Manifest, "{}"),
		job.TotalTrials, job.CompletedTrials, job.PassedTrials, job.FailedTrials,
		job.TotalCostNative, job.Currency, job.TotalCostUSD, job.TotalInputTokens, job.TotalOutputTokens,
		job.CreatedAt.UTC().Format(time.RFC3339Nano),
		formatNullableTime(job.StartedAt), formatNullableTime(job.FinishedAt),
		job.Error, mustJSON(job.Extra, "{}"),
	)
	if err != nil {
		return fmt.Errorf("insert job: %w", err)
	}

	for i := range trials {
		tr := &trials[i]
		if err := insertTrialTx(ctx, tx, tr); err != nil {
			return fmt.Errorf("insert trial %s: %w", tr.ID, err)
		}
	}

	return tx.Commit()
}

func insertTrialTx(ctx context.Context, tx *sql.Tx, tr *domain.Trial) error {
	var rewardJSON sql.NullString
	var passed int
	var score float64
	if tr.Reward != nil {
		rewardJSON = sql.NullString{String: mustJSON(tr.Reward, "{}"), Valid: true}
		if tr.Reward.Passed {
			passed = 1
		}
		score = tr.Reward.Score
	}
	abandoned := 0
	if tr.PostSearchAbandoned {
		abandoned = 1
	}

	_, err := tx.ExecContext(ctx, `
INSERT INTO trials (
	id, job_id, lock_trial_id, group_key, repeat_index, status,
	axes_json, mounted_json, model_slots_json, digests_json, budget_json, reward_json,
	passed, score, turns, input_tokens, output_tokens, cached_tokens,
	cost_native, currency, cost_usd, duration_ms, avg_ttft_ms, tps, tool_calls, net_requests, post_search_abandoned,
	artifact_dir, started_at, finished_at, error, extra_json
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
		tr.ID, tr.JobID, tr.LockTrialID, tr.GroupKey, tr.RepeatIndex, tr.Status,
		mustJSON(tr.Axes, "{}"), mustJSON(tr.Mounted, "{}"), mustJSON(tr.ModelSlots, "{}"), mustJSON(tr.ResolvedDigests, "{}"), mustJSON(tr.Budget, "{}"), rewardJSON,
		passed, score, tr.Turns, tr.InputTokens, tr.OutputTokens, tr.CachedTokens,
		tr.CostNative, tr.Currency, tr.CostUSD, tr.DurationMS, tr.AvgTTFTMS, tr.TPS, tr.ToolCalls, tr.NetRequests, abandoned,
		tr.ArtifactDir, formatNullableTime(tr.StartedAt), formatNullableTime(tr.FinishedAt),
		tr.Error, mustJSON(tr.Extra, "{}"),
	)
	return err
}

func (s *Store) UpdateJob(ctx context.Context, job *domain.Job) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE jobs SET
	status              = ?,
	total_trials        = ?,
	completed_trials    = ?,
	passed_trials       = ?,
	failed_trials       = ?,
	total_cost_native   = ?,
	currency            = ?,
	total_cost_usd      = ?,
	total_input_tokens  = ?,
	total_output_tokens = ?,
	started_at          = ?,
	finished_at         = ?,
	error               = ?,
	extra_json          = ?
WHERE id = ?
`,
		job.Status, job.TotalTrials, job.CompletedTrials, job.PassedTrials, job.FailedTrials,
		job.TotalCostNative, job.Currency, job.TotalCostUSD, job.TotalInputTokens, job.TotalOutputTokens,
		formatNullableTime(job.StartedAt), formatNullableTime(job.FinishedAt),
		job.Error, mustJSON(job.Extra, "{}"), job.ID,
	)
	return err
}

func (s *Store) GetJob(ctx context.Context, id string) (*domain.Job, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, name, description, status, mode, manifest_digest, experiment_yaml, manifest_json,
	total_trials, completed_trials, passed_trials, failed_trials,
	total_cost_native, currency, total_cost_usd, total_input_tokens, total_output_tokens,
	created_at, started_at, finished_at, error, extra_json
FROM jobs WHERE id = ?
`, id)
	j, err := scanJob(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return j, err
}

func (s *Store) ListJobs(ctx context.Context) ([]domain.Job, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, description, status, mode, manifest_digest, experiment_yaml, manifest_json,
	total_trials, completed_trials, passed_trials, failed_trials,
	total_cost_native, currency, total_cost_usd, total_input_tokens, total_output_tokens,
	created_at, started_at, finished_at, error, extra_json
FROM jobs ORDER BY created_at DESC
`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		// Keep list payload lean by omitting full manifest/yaml on list view
		j.Manifest = nil
		j.ExperimentYAML = ""
		out = append(out, *j)
	}
	return out, rows.Err()
}

// DeleteJob removes a job and all dependent rows (comparisons, observations,
// deliverables, trials, and jobs) inside a single SQLite transaction.
func (s *Store) DeleteJob(ctx context.Context, jobID string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	for _, stmt := range []string{
		`DELETE FROM comparisons WHERE job_id = ?`,
		`DELETE FROM observations WHERE job_id = ?`,
		`DELETE FROM deliverables WHERE job_id = ?`,
		`DELETE FROM trials WHERE job_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, jobID); err != nil {
			return false, fmt.Errorf("delete job dependents (%s): %w", stmt, err)
		}
	}

	res, err := tx.ExecContext(ctx, `DELETE FROM jobs WHERE id = ?`, jobID)
	if err != nil {
		return false, fmt.Errorf("delete job %q: %w", jobID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n > 0, nil
}

// --- Trial Operations ---

func (s *Store) UpdateTrial(ctx context.Context, tr *domain.Trial) error {
	var rewardJSON sql.NullString
	var passed int
	var score float64
	if tr.Reward != nil {
		rewardJSON = sql.NullString{String: mustJSON(tr.Reward, "{}"), Valid: true}
		if tr.Reward.Passed {
			passed = 1
		}
		score = tr.Reward.Score
	}
	abandoned := 0
	if tr.PostSearchAbandoned {
		abandoned = 1
	}

	_, err := s.db.ExecContext(ctx, `
UPDATE trials SET
	status                = ?,
	reward_json           = ?,
	passed                = ?,
	score                 = ?,
	turns                 = ?,
	input_tokens          = ?,
	output_tokens         = ?,
	cached_tokens         = ?,
	cost_native           = ?,
	currency              = ?,
	cost_usd              = ?,
	duration_ms           = ?,
	avg_ttft_ms           = ?,
	tps                   = ?,
	tool_calls            = ?,
	net_requests          = ?,
	post_search_abandoned = ?,
	artifact_dir          = ?,
	started_at            = ?,
	finished_at           = ?,
	error                 = ?,
	extra_json            = ?
WHERE id = ?
`,
		tr.Status, rewardJSON, passed, score,
		tr.Turns, tr.InputTokens, tr.OutputTokens, tr.CachedTokens,
		tr.CostNative, tr.Currency, tr.CostUSD, tr.DurationMS, tr.AvgTTFTMS, tr.TPS, tr.ToolCalls, tr.NetRequests, abandoned,
		tr.ArtifactDir, formatNullableTime(tr.StartedAt), formatNullableTime(tr.FinishedAt),
		tr.Error, mustJSON(tr.Extra, "{}"), tr.ID,
	)
	return err
}

func (s *Store) GetTrial(ctx context.Context, id string) (*domain.Trial, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, job_id, lock_trial_id, group_key, repeat_index, status,
	axes_json, mounted_json, model_slots_json, digests_json, budget_json, reward_json,
	turns, input_tokens, output_tokens, cached_tokens,
	cost_native, currency, cost_usd, duration_ms, avg_ttft_ms, tps, tool_calls, net_requests, post_search_abandoned,
	artifact_dir, started_at, finished_at, error, extra_json
FROM trials WHERE id = ?
`, id)
	tr, err := scanTrial(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return tr, err
}

// ResetTrialForRetry resets a single trial back to pending and clears execution
// metrics, reward, timestamps, errors, and dependent deliverables/observations so
// it can be cleanly re-executed without affecting sibling trials.
func (s *Store) ResetTrialForRetry(ctx context.Context, trialID string) (*domain.Trial, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM deliverables WHERE trial_id = ?`, trialID); err != nil {
		return nil, fmt.Errorf("clear deliverables for trial %q: %w", trialID, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM observations WHERE trial_id = ?`, trialID); err != nil {
		return nil, fmt.Errorf("clear observations for trial %q: %w", trialID, err)
	}

	// Read existing extra_json so we clear runtime preemption keys while preserving static user keys.
	var rawExtra sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT extra_json FROM trials WHERE id = ?`, trialID).Scan(&rawExtra); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("read extra_json for trial %q: %w", trialID, err)
	}
	cleanedExtraJSON := "{}"
	if rawExtra.Valid && strings.TrimSpace(rawExtra.String) != "" {
		extraMap := map[string]any{}
		if json.Unmarshal([]byte(rawExtra.String), &extraMap) == nil {
			for _, k := range []string{
				"pause_count", "cold_swap_count", "paused_reason",
				"swap_mode", "frozen_memory_mb", "slice_started_at", "mode_b_checkpoint_image",
				"auto_retry_count",
			} {
				delete(extraMap, k)
			}
			if b, mErr := json.Marshal(extraMap); mErr == nil {
				cleanedExtraJSON = string(b)
			}
		}
	}

	res, err := tx.ExecContext(ctx, `
UPDATE trials SET
	status                = ?,
	reward_json           = NULL,
	passed                = 0,
	score                 = 0,
	turns                 = 0,
	input_tokens          = 0,
	output_tokens         = 0,
	cached_tokens         = 0,
	cost_native           = 0,
	currency              = '',
	cost_usd              = 0,
	duration_ms           = 0,
	avg_ttft_ms           = 0,
	tps                   = 0,
	tool_calls            = 0,
	net_requests          = 0,
	post_search_abandoned = 0,
	started_at            = NULL,
	finished_at           = NULL,
	error                 = '',
	extra_json            = ?
WHERE id = ?
`, domain.StatusPending, cleanedExtraJSON, trialID)
	if err != nil {
		return nil, fmt.Errorf("reset trial %q: %w", trialID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetTrial(ctx, trialID)
}

// SetJobStatusIfIn atomically transitions a job's status only when its current status is in allowedCurrent,
// preventing stale read-modify-write clobbering of concurrently updated counters or terminal states.
func (s *Store) SetJobStatusIfIn(ctx context.Context, jobID, newStatus string, allowedCurrent ...string) (*domain.Job, bool, error) {
	if len(allowedCurrent) == 0 {
		job, err := s.GetJob(ctx, jobID)
		return job, false, err
	}
	placeholders := make([]string, len(allowedCurrent))
	args := make([]any, 0, len(allowedCurrent)+2)
	args = append(args, newStatus, jobID)
	for i, st := range allowedCurrent {
		placeholders[i] = "?"
		args = append(args, st)
	}
	query := fmt.Sprintf(`UPDATE jobs SET status = ? WHERE id = ? AND status IN (%s)`, strings.Join(placeholders, ", "))
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, false, fmt.Errorf("conditional update job %q status: %w", jobID, err)
	}
	n, _ := res.RowsAffected()
	job, err := s.GetJob(ctx, jobID)
	return job, n > 0, err
}

func (s *Store) ListTrialsByJob(ctx context.Context, jobID string) ([]domain.Trial, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, job_id, lock_trial_id, group_key, repeat_index, status,
	axes_json, mounted_json, model_slots_json, digests_json, budget_json, reward_json,
	turns, input_tokens, output_tokens, cached_tokens,
	cost_native, currency, cost_usd, duration_ms, avg_ttft_ms, tps, tool_calls, net_requests, post_search_abandoned,
	artifact_dir, started_at, finished_at, error, extra_json
FROM trials WHERE job_id = ? ORDER BY group_key ASC, repeat_index ASC, id ASC
`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.Trial{}
	for rows.Next() {
		tr, err := scanTrial(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *tr)
	}
	return out, rows.Err()
}

// RecalculateJobSummary refreshes aggregated counters on the Job row from its Trials.
func (s *Store) RecalculateJobSummary(ctx context.Context, jobID string) (*domain.Job, error) {
	job, err := s.GetJob(ctx, jobID)
	if err != nil || job == nil {
		return job, err
	}
	trials, err := s.ListTrialsByJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	var completed, passed, failed, inTok, outTok int
	var totalCostNative, totalCostUSD float64
	jobCurrency := ""
	for _, tr := range trials {
		switch tr.Status {
		case domain.StatusCompleted:
			completed++
			if tr.Reward != nil && tr.Reward.Passed {
				passed++
			}
		case domain.StatusFailed:
			completed++
			failed++
		case domain.StatusCancelled:
			completed++
		}
		cn, cur := effectiveTrialCost(tr)
		totalCostNative += cn
		jobCurrency = mergeCurrency(jobCurrency, cur)
		if cur == "USD" {
			totalCostUSD += cn
		}
		inTok += tr.InputTokens
		outTok += tr.OutputTokens
	}
	job.TotalTrials = len(trials)
	job.CompletedTrials = completed
	job.PassedTrials = passed
	job.FailedTrials = failed
	job.TotalCostNative = round4(totalCostNative)
	job.Currency = jobCurrency
	job.TotalCostUSD = round4(totalCostUSD)
	job.TotalInputTokens = inTok
	job.TotalOutputTokens = outTok
	if err := s.UpdateJob(ctx, job); err != nil {
		return nil, err
	}
	return job, nil
}

// ComputeAblation aggregates trial metrics by treatment group (or custom groupByAxes).
func (s *Store) ComputeAblation(ctx context.Context, jobID string, groupByAxes []string) (*domain.AblationReport, error) {
	job, err := s.GetJob(ctx, jobID)
	if err != nil || job == nil {
		return nil, err
	}
	trials, err := s.ListTrialsByJob(ctx, jobID)
	if err != nil {
		return nil, err
	}

	var axesOrder []string
	if job.Manifest != nil && len(job.Manifest.AxesOrder) > 0 {
		axesOrder = job.Manifest.AxesOrder
	}

	type cellStat struct {
		completed int
		passed    int
	}
	type acc struct {
		groupKey        string
		axes            map[string]string
		total           int
		completed       int
		passed          int
		scoreSum        float64
		costNativeSum   float64
		currency        string
		costUSDSum      float64
		inTokSum        int
		outTokSum       int
		turnsSum        int
		durSum          int64
		durations       []float64
		costs           []float64
		ttftSum         float64
		ttftCount       int
		tpsSum          float64
		tpsCount        int
		toolSum         int
		netSum          int
		searchTrials    int
		abandonedTrials int
		taskCells       map[string]*cellStat
		byRepeat        map[int]*cellStat
		maxRepeat       int
	}

	buckets := map[string]*acc{}
	var overall domain.AblationSummary
	var overallTurns, overallSearch, overallAbandoned int
	overallTaskCells := map[string]*cellStat{}
	overallByRepeat := map[int]*cellStat{}
	configuredRepeats := 1
	if job.Manifest != nil && job.Manifest.Repeats > 1 {
		configuredRepeats = job.Manifest.Repeats
	}
	overallMaxRepeat := configuredRepeats

	for _, tr := range trials {
		gKey := tr.GroupKey
		gAxes := map[string]string{}
		if len(groupByAxes) > 0 {
			var parts []string
			for _, ax := range groupByAxes {
				v := tr.Axes[ax]
				gAxes[ax] = v
				parts = append(parts, ax+"="+v)
			}
			gKey = strings.Join(parts, "|")
		} else {
			hasNonBenchmark := false
			for k := range tr.Axes {
				if k != domain.AssetKindBenchmark {
					hasNonBenchmark = true
					break
				}
			}
			for k, v := range tr.Axes {
				if hasNonBenchmark && k == domain.AssetKindBenchmark {
					continue
				}
				gAxes[k] = v
			}
		}

		b, ok := buckets[gKey]
		if !ok {
			b = &acc{
				groupKey:  gKey,
				axes:      gAxes,
				taskCells: map[string]*cellStat{},
				byRepeat:  map[int]*cellStat{},
				maxRepeat: configuredRepeats,
			}
			buckets[gKey] = b
		}
		b.total++
		overall.TotalTrials++

		repIdx := tr.RepeatIndex
		if repIdx <= 0 {
			repIdx = 1
		}
		if repIdx > b.maxRepeat {
			b.maxRepeat = repIdx
		}
		if repIdx > overallMaxRepeat {
			overallMaxRepeat = repIdx
		}

		cellKey := tr.GroupKey + "|" + tr.Axes[domain.AssetKindBenchmark]
		tc := b.taskCells[cellKey]
		if tc == nil {
			tc = &cellStat{}
			b.taskCells[cellKey] = tc
		}
		otc := overallTaskCells[cellKey]
		if otc == nil {
			otc = &cellStat{}
			overallTaskCells[cellKey] = otc
		}
		rc := b.byRepeat[repIdx]
		if rc == nil {
			rc = &cellStat{}
			b.byRepeat[repIdx] = rc
		}
		orc := overallByRepeat[repIdx]
		if orc == nil {
			orc = &cellStat{}
			overallByRepeat[repIdx] = orc
		}

		isDone := tr.Status == domain.StatusCompleted || tr.Status == domain.StatusFailed || tr.Status == domain.StatusCancelled
		if isDone {
			b.completed++
			overall.CompletedTrials++
			tc.completed++
			otc.completed++
			rc.completed++
			orc.completed++
			b.durations = append(b.durations, float64(tr.DurationMS))
		}
		if tr.Reward != nil {
			b.scoreSum += tr.Reward.Score
			if tr.Reward.Passed {
				b.passed++
				overall.PassedTrials++
				tc.passed++
				otc.passed++
				rc.passed++
				orc.passed++
			}
		}
		cn, cur := effectiveTrialCost(tr)
		if isDone {
			b.costs = append(b.costs, cn)
		}
		b.costNativeSum += cn
		b.currency = mergeCurrency(b.currency, cur)
		if cur == "USD" {
			b.costUSDSum += cn
		}
		b.inTokSum += tr.InputTokens
		b.outTokSum += tr.OutputTokens
		b.turnsSum += tr.Turns
		b.durSum += tr.DurationMS
		if tr.AvgTTFTMS > 0 {
			b.ttftSum += tr.AvgTTFTMS
			b.ttftCount++
		}
		if tr.TPS > 0 {
			b.tpsSum += tr.TPS
			b.tpsCount++
		}
		b.toolSum += tr.ToolCalls
		b.netSum += tr.NetRequests
		if tr.NetRequests > 0 {
			b.searchTrials++
			overallSearch++
		}
		if tr.PostSearchAbandoned {
			b.abandonedTrials++
			overallAbandoned++
		}

		overall.TotalCostNative += cn
		overall.Currency = mergeCurrency(overall.Currency, cur)
		if cur == "USD" {
			overall.TotalCostUSD += cn
		}
		overall.TotalTokens += tr.InputTokens + tr.OutputTokens
		overallTurns += tr.Turns
	}

	computePassAtK := func(cells map[string]*cellStat, targetK int) *float64 {
		if targetK <= 1 {
			return nil
		}
		var sum float64
		count := 0
		for _, c := range cells {
			if c.completed <= 0 {
				continue
			}
			k := targetK
			if c.completed < k {
				k = c.completed
			}
			sum += unbiasedPassAtK(c.completed, c.passed, k)
			count++
		}
		if count == 0 {
			return nil
		}
		v := round4(sum / float64(count))
		return &v
	}

	computeRepeatPassStdDev := func(byRep map[int]*cellStat) *float64 {
		if len(byRep) <= 1 {
			return nil
		}
		var rates []float64
		for _, c := range byRep {
			if c.completed > 0 {
				rates = append(rates, float64(c.passed)/float64(c.completed))
			}
		}
		if len(rates) <= 1 {
			return nil
		}
		v := round4(popStdDev(rates))
		return &v
	}

	keys := make([]string, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	groups := make([]domain.AblationGroup, 0, len(keys))
	for _, k := range keys {
		b := buckets[k]
		denom := float64(maxInt(b.completed, 1))
		passRate := 0.0
		if b.completed > 0 {
			passRate = float64(b.passed) / float64(b.completed)
		}
		abandonRate := 0.0
		if b.searchTrials > 0 {
			abandonRate = float64(b.abandonedTrials) / float64(b.searchTrials)
		}
		avgTTFT := 0.0
		if b.ttftCount > 0 {
			avgTTFT = round2(b.ttftSum / float64(b.ttftCount))
		}
		avgTPS := 0.0
		if b.tpsCount > 0 {
			avgTPS = round2(b.tpsSum / float64(b.tpsCount))
		}
		effRepeats := b.maxRepeat
		for _, tc := range b.taskCells {
			if tc.completed > effRepeats {
				effRepeats = tc.completed
			}
		}
		durStd := 0.0
		if len(b.durations) > 1 {
			durStd = round2(popStdDev(b.durations))
		}
		costStd := 0.0
		if len(b.costs) > 1 {
			costStd = round4(popStdDev(b.costs))
		}
		groups = append(groups, domain.AblationGroup{
			GroupKey:                  b.groupKey,
			Axes:                      b.axes,
			TotalTrials:               b.total,
			CompletedTrials:           b.completed,
			PassedTrials:              b.passed,
			PassRate:                  round4(passRate),
			Repeats:                   effRepeats,
			UniqueTasks:               len(b.taskCells),
			PassAtK:                   computePassAtK(b.taskCells, effRepeats),
			PassRateStdDev:            computeRepeatPassStdDev(b.byRepeat),
			AvgScore:                  round4(b.scoreSum / denom),
			AvgCostNative:             round4(b.costNativeSum / denom),
			CostStdDevNative:          costStd,
			TotalCostNative:           round4(b.costNativeSum),
			Currency:                  b.currency,
			AvgCostUSD:                round4(b.costUSDSum / denom),
			TotalCostUSD:              round4(b.costUSDSum),
			AvgInputTokens:            round2(float64(b.inTokSum) / denom),
			AvgOutputTokens:           round2(float64(b.outTokSum) / denom),
			AvgTurns:                  round2(float64(b.turnsSum) / denom),
			AvgDurationMS:             round2(float64(b.durSum) / denom),
			DurationStdDevMS:          durStd,
			AvgTTFTMS:                 avgTTFT,
			AvgTPS:                    avgTPS,
			AvgToolCalls:              round2(float64(b.toolSum) / denom),
			AvgNetRequests:            round2(float64(b.netSum) / denom),
			PostSearchAbandonmentRate: round4(abandonRate),
		})
	}

	if overall.CompletedTrials > 0 {
		overall.PassRate = round4(float64(overall.PassedTrials) / float64(overall.CompletedTrials))
		overall.AvgTurns = round2(float64(overallTurns) / float64(overall.CompletedTrials))
	}
	for _, tc := range overallTaskCells {
		if tc.completed > overallMaxRepeat {
			overallMaxRepeat = tc.completed
		}
	}
	overall.Repeats = overallMaxRepeat
	overall.PassAtK = computePassAtK(overallTaskCells, overallMaxRepeat)
	overall.PassRateStdDev = computeRepeatPassStdDev(overallByRepeat)
	if overallSearch > 0 {
		overall.PostSearchAbandonmentRate = round4(float64(overallAbandoned) / float64(overallSearch))
	}
	overall.TotalCostNative = round4(overall.TotalCostNative)
	overall.TotalCostUSD = round4(overall.TotalCostUSD)

	// Populate Arena Elo / WinRate / ArenaMatches on AblationGroup when comparisons exist
	if len(groupByAxes) == 0 {
		if lb, lbErr := s.ComputeArenaLeaderboard(ctx, jobID); lbErr == nil && lb != nil && lb.TotalComparisons > 0 {
			byGroup := make(map[string]domain.ArenaLeaderboardEntry, len(lb.Entries))
			for _, e := range lb.Entries {
				byGroup[e.GroupKey] = e
			}
			for i := range groups {
				if e, ok := byGroup[groups[i].GroupKey]; ok && e.Matches > 0 {
					elo := e.Elo
					wr := e.WinRate
					groups[i].Elo = &elo
					groups[i].WinRate = &wr
					groups[i].ArenaMatches = e.Matches
				}
			}
		}
	}

	return &domain.AblationReport{
		JobID:     job.ID,
		JobName:   job.Name,
		Status:    job.Status,
		AxesOrder: axesOrder,
		Groups:    groups,
		Overall:   overall,
	}, nil
}

// RecoverySummary reports interrupted jobs and zombie trials recovered during prismd startup.
type RecoverySummary struct {
	RecoveredJobs   []string `json:"recovered_jobs"`
	RecoveredTrials int      `json:"recovered_trials"`
}

// RecoverInterruptedRuns marks any jobs/trials left in running/grading/pending state from a
// previous prismd crash or ungraceful restart as failed so they don't remain stuck forever,
// allowing the user to resume them cleanly via POST /api/v1/jobs/{id}/retry-failed.
func (s *Store) RecoverInterruptedRuns(ctx context.Context) (*RecoverySummary, error) {
	summary := &RecoverySummary{RecoveredJobs: []string{}}
	affected := map[string]bool{}

	// 1. Find all jobs stuck in running/pending/paused
	jRows, err := s.db.QueryContext(ctx, `SELECT id FROM jobs WHERE status IN (?, ?, ?)`, domain.StatusRunning, domain.StatusPending, domain.StatusPaused)
	if err != nil {
		return nil, fmt.Errorf("query interrupted jobs: %w", err)
	}
	for jRows.Next() {
		var id string
		if err := jRows.Scan(&id); err == nil && id != "" {
			affected[id] = true
		}
	}
	_ = jRows.Close()

	// 2. Also find any job owning trials stuck in running/grading/paused
	tRows, err := s.db.QueryContext(ctx, `SELECT DISTINCT job_id FROM trials WHERE status IN (?, ?, ?)`, domain.StatusRunning, domain.StatusGrading, domain.StatusPaused)
	if err != nil {
		return nil, fmt.Errorf("query interrupted trials: %w", err)
	}
	for tRows.Next() {
		var jid string
		if err := tRows.Scan(&jid); err == nil && jid != "" {
			affected[jid] = true
		}
	}
	_ = tRows.Close()

	if len(affected) == 0 {
		return summary, nil
	}

	jobIDs := make([]string, 0, len(affected))
	for jid := range affected {
		jobIDs = append(jobIDs, jid)
	}
	sort.Strings(jobIDs)

	now := time.Now().UTC()
	for _, jid := range jobIDs {
		trials, err := s.ListTrialsByJob(ctx, jid)
		if err != nil {
			return summary, err
		}
		for i := range trials {
			tr := trials[i]
			if tr.Status == domain.StatusRunning || tr.Status == domain.StatusGrading || tr.Status == domain.StatusPending || tr.Status == domain.StatusPaused {
				tr.Status = domain.StatusFailed
				tr.FinishedAt = &now
				if tr.Error == "" {
					tr.Error = "interrupted by prismd restart (zombie recovery)"
				}
				if err := s.UpdateTrial(ctx, &tr); err != nil {
					return summary, err
				}
				summary.RecoveredTrials++
			}
		}
		job, err := s.RecalculateJobSummary(ctx, jid)
		if err != nil {
			return summary, err
		}
		if job != nil {
			job.Status = domain.StatusFailed
			job.FinishedAt = &now
			if job.Error == "" {
				job.Error = "interrupted by prismd restart; use retry-failed to resume"
			}
			if err := s.UpdateJob(ctx, job); err != nil {
				return summary, err
			}
		}
		summary.RecoveredJobs = append(summary.RecoveredJobs, jid)
	}
	return summary, nil
}

// unbiasedPassAtK computes Chen et al. (2021) unbiased Pass@k = 1 - C(n-c, k)/C(n, k).
func unbiasedPassAtK(n, c, k int) float64 {
	if n <= 0 || c <= 0 || k <= 0 {
		return 0.0
	}
	if n-c < k {
		return 1.0
	}
	prod := 1.0
	for i := 0; i < k; i++ {
		prod *= float64(n-c-i) / float64(n-i)
	}
	res := 1.0 - prod
	if res < 0 {
		return 0
	}
	if res > 1 {
		return 1
	}
	return res
}

func popStdDev(vals []float64) float64 {
	if len(vals) <= 1 {
		return 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	mean := sum / float64(len(vals))
	var sq float64
	for _, v := range vals {
		d := v - mean
		sq += d * d
	}
	return math.Sqrt(sq / float64(len(vals)))
}

// --- SQL Row Scanners & Helpers ---

type rowScanner interface {
	Scan(dest ...any) error
}

func scanAsset(r rowScanner) (*domain.Asset, error) {
	var a domain.Asset
	var tagsJSON, specJSON, extraJSON, updatedAt string
	if err := r.Scan(
		&a.Kind, &a.ID, &a.Name, &a.Description,
		&tagsJSON, &specJSON, &extraJSON,
		&a.SourcePath, &a.SHA256, &updatedAt,
	); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(tagsJSON), &a.Tags)
	_ = json.Unmarshal([]byte(specJSON), &a.Spec)
	_ = json.Unmarshal([]byte(extraJSON), &a.Extra)
	if len(a.Extra) == 0 {
		a.Extra = nil
	}
	if t, err := time.Parse(time.RFC3339Nano, updatedAt); err == nil {
		a.UpdatedAt = t
	}
	return &a, nil
}

func scanJob(r rowScanner) (*domain.Job, error) {
	var j domain.Job
	var manifestJSON, createdAt, extraJSON string
	var startedAt, finishedAt sql.NullString
	if err := r.Scan(
		&j.ID, &j.Name, &j.Description, &j.Status, &j.Mode, &j.ManifestDigest,
		&j.ExperimentYAML, &manifestJSON,
		&j.TotalTrials, &j.CompletedTrials, &j.PassedTrials, &j.FailedTrials,
		&j.TotalCostNative, &j.Currency, &j.TotalCostUSD, &j.TotalInputTokens, &j.TotalOutputTokens,
		&createdAt, &startedAt, &finishedAt, &j.Error, &extraJSON,
	); err != nil {
		return nil, err
	}
	if manifestJSON != "" && manifestJSON != "{}" && manifestJSON != "null" {
		var m domain.ManifestLock
		if err := json.Unmarshal([]byte(manifestJSON), &m); err == nil {
			j.Manifest = &m
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
		j.CreatedAt = t
	}
	j.StartedAt = parseNullableTime(startedAt)
	j.FinishedAt = parseNullableTime(finishedAt)
	_ = json.Unmarshal([]byte(extraJSON), &j.Extra)
	if len(j.Extra) == 0 {
		j.Extra = nil
	}
	return &j, nil
}

func scanTrial(r rowScanner) (*domain.Trial, error) {
	var tr domain.Trial
	var axesJSON, mountedJSON, modelSlotsJSON, digestsJSON, budgetJSON, extraJSON string
	var rewardJSON, startedAt, finishedAt sql.NullString
	var abandoned int
	if err := r.Scan(
		&tr.ID, &tr.JobID, &tr.LockTrialID, &tr.GroupKey, &tr.RepeatIndex, &tr.Status,
		&axesJSON, &mountedJSON, &modelSlotsJSON, &digestsJSON, &budgetJSON, &rewardJSON,
		&tr.Turns, &tr.InputTokens, &tr.OutputTokens, &tr.CachedTokens,
		&tr.CostNative, &tr.Currency, &tr.CostUSD, &tr.DurationMS, &tr.AvgTTFTMS, &tr.TPS, &tr.ToolCalls, &tr.NetRequests, &abandoned,
		&tr.ArtifactDir, &startedAt, &finishedAt, &tr.Error, &extraJSON,
	); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(axesJSON), &tr.Axes)
	_ = json.Unmarshal([]byte(mountedJSON), &tr.Mounted)
	if len(tr.Mounted) == 0 {
		tr.Mounted = nil
	}
	_ = json.Unmarshal([]byte(modelSlotsJSON), &tr.ModelSlots)
	if len(tr.ModelSlots) == 0 {
		tr.ModelSlots = nil
	}
	_ = json.Unmarshal([]byte(digestsJSON), &tr.ResolvedDigests)
	_ = json.Unmarshal([]byte(budgetJSON), &tr.Budget)
	if rewardJSON.Valid && rewardJSON.String != "" && rewardJSON.String != "null" {
		var rw domain.Reward
		if err := json.Unmarshal([]byte(rewardJSON.String), &rw); err == nil {
			tr.Reward = &rw
		}
	}
	tr.PostSearchAbandoned = abandoned != 0
	tr.StartedAt = parseNullableTime(startedAt)
	tr.FinishedAt = parseNullableTime(finishedAt)
	_ = json.Unmarshal([]byte(extraJSON), &tr.Extra)
	if len(tr.Extra) == 0 {
		tr.Extra = nil
	}
	return &tr, nil
}

func mustJSON(v any, fallback string) string {
	if v == nil {
		return fallback
	}
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return fallback
	}
	return string(b)
}

func formatNullableTime(t *time.Time) sql.NullString {
	if t == nil || t.IsZero() {
		return sql.NullString{}
	}
	return sql.NullString{String: t.UTC().Format(time.RFC3339Nano), Valid: true}
}

func parseNullableTime(ns sql.NullString) *time.Time {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, ns.String)
	if err != nil {
		return nil
	}
	return &t
}

func effectiveTrialCost(tr domain.Trial) (float64, string) {
	cn := tr.CostNative
	cur := strings.ToUpper(strings.TrimSpace(tr.Currency))
	if cn == 0 && tr.CostUSD > 0 {
		cn = tr.CostUSD
		if cur == "" {
			cur = "USD"
		}
	}
	return cn, cur
}

func mergeCurrency(existing, next string) string {
	n := strings.ToUpper(strings.TrimSpace(next))
	if n == "" {
		return existing
	}
	if existing == "" {
		return n
	}
	if existing != n {
		return "MIXED"
	}
	return existing
}

func round4(v float64) float64 { return math.Round(v*10000) / 10000 }
func round2(v float64) float64 { return math.Round(v*100) / 100 }
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
