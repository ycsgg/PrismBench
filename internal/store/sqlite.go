package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	_ "modernc.org/sqlite"
)

const currentSchemaVersion = 5

var (
	// ErrNotFound is returned when a requested entity does not exist.
	ErrNotFound = errors.New("not found")
	// ErrTrialActive is returned by CreateRetryAttempt when a trial's active attempt is not terminal.
	ErrTrialActive = errors.New("trial active attempt is not terminal")
	// ErrInvalidTransition is returned when an attempt state transition violates lifecycle invariants.
	ErrInvalidTransition = errors.New("invalid attempt state transition")
)

// Store manages PrismBench metadata (assets, jobs, trials, attempts, slices, grading) in SQLite.
// In v2, prismd is the sole SQLite writer (SetMaxOpenConns(1), WAL, busy_timeout=15000, foreign_keys=ON).
type Store struct {
	db     *sql.DB
	dbPath string
}

// OpenSQLite opens (or creates) a SQLite database at dbPath in WAL mode and applies v2 schema migration.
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
		"PRAGMA busy_timeout=15000;",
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

// preservedTablesDDL defines tables preserved intact across v1 -> v2 clean migration.
const preservedTablesDDL = `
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

CREATE TABLE IF NOT EXISTS benchmark_groups (
	id            TEXT PRIMARY KEY,
	name          TEXT NOT NULL,
	description   TEXT NOT NULL DEFAULT '',
	task_ids_json TEXT NOT NULL DEFAULT '[]',
	created_at    TEXT NOT NULL,
	updated_at    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_benchmark_groups_updated_at ON benchmark_groups(updated_at DESC, name ASC);

CREATE TABLE IF NOT EXISTS assistant_sessions (
	id                   TEXT PRIMARY KEY,
	title                TEXT NOT NULL,
	model_id             TEXT NOT NULL DEFAULT '',
	context_job_ids_json TEXT NOT NULL DEFAULT '[]',
	created_at           TEXT NOT NULL,
	updated_at           TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_assistant_sessions_updated_at ON assistant_sessions(updated_at DESC);

CREATE TABLE IF NOT EXISTS assistant_messages (
	id              TEXT PRIMARY KEY,
	session_id      TEXT NOT NULL,
	seq             INTEGER NOT NULL,
	role            TEXT NOT NULL,
	content         TEXT NOT NULL DEFAULT '',
	reasoning       TEXT NOT NULL DEFAULT '',
	tool_calls_json TEXT NOT NULL DEFAULT '[]',
	tool_call_id    TEXT NOT NULL DEFAULT '',
	tool_name       TEXT NOT NULL DEFAULT '',
	tool_ok         INTEGER NOT NULL DEFAULT 1,
	meta_json       TEXT NOT NULL DEFAULT '{}',
	created_at      TEXT NOT NULL,
	FOREIGN KEY (session_id) REFERENCES assistant_sessions(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_assistant_messages_session_seq ON assistant_messages(session_id, seq ASC);
`

// executionTablesV2DDL defines the v2 desired-state + immutable-attempt + slice execution tables.
const executionTablesV2DDL = `
CREATE TABLE IF NOT EXISTS jobs (
	id              TEXT PRIMARY KEY,
	name            TEXT NOT NULL,
	description     TEXT NOT NULL DEFAULT '',
	mode            TEXT NOT NULL DEFAULT 'dry_run',
	desired_state   TEXT NOT NULL DEFAULT 'active',
	concurrency     INTEGER NOT NULL DEFAULT 0,
	manifest_digest TEXT NOT NULL DEFAULT '',
	experiment_yaml TEXT NOT NULL DEFAULT '',
	manifest_json   TEXT NOT NULL DEFAULT '{}',
	abort_reason    TEXT NOT NULL DEFAULT '',
	extra_json      TEXT NOT NULL DEFAULT '{}',
	created_at      TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_jobs_created_at ON jobs(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_jobs_desired_state ON jobs(desired_state);

CREATE TABLE IF NOT EXISTS trials (
	id                TEXT PRIMARY KEY,
	job_id            TEXT NOT NULL,
	lock_trial_id     TEXT NOT NULL DEFAULT '',
	group_key         TEXT NOT NULL DEFAULT '',
	repeat_index      INTEGER NOT NULL DEFAULT 0,
	desired_state     TEXT NOT NULL DEFAULT 'run',
	active_attempt_id TEXT NOT NULL,
	axes_json         TEXT NOT NULL DEFAULT '{}',
	mounted_json      TEXT NOT NULL DEFAULT '{}',
	model_slots_json  TEXT NOT NULL DEFAULT '{}',
	digests_json      TEXT NOT NULL DEFAULT '{}',
	budget_json       TEXT NOT NULL DEFAULT '{}',
	resources_json    TEXT NOT NULL DEFAULT '{}',
	extra_json        TEXT NOT NULL DEFAULT '{}',
	FOREIGN KEY (job_id) REFERENCES jobs(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_trials_job_id ON trials(job_id);
CREATE INDEX IF NOT EXISTS idx_trials_group_key ON trials(job_id, group_key);

CREATE TABLE IF NOT EXISTS attempts (
	id                 TEXT PRIMARY KEY,
	trial_id           TEXT NOT NULL,
	job_id             TEXT NOT NULL,
	attempt_no         INTEGER NOT NULL,
	trigger            TEXT NOT NULL DEFAULT 'initial',
	state              TEXT NOT NULL DEFAULT 'pending',
	slice_no           INTEGER NOT NULL DEFAULT 0,
	shim_pid           INTEGER NOT NULL DEFAULT 0,
	shim_sock          TEXT NOT NULL DEFAULT '',
	starting_since     TEXT,
	swap_mode          TEXT NOT NULL DEFAULT '',
	paused_reason      TEXT NOT NULL DEFAULT '',
	frozen_memory_mb   INTEGER NOT NULL DEFAULT 0,
	checkpoint_image   TEXT NOT NULL DEFAULT '',
	turns              INTEGER NOT NULL DEFAULT 0,
	input_tokens       INTEGER NOT NULL DEFAULT 0,
	output_tokens      INTEGER NOT NULL DEFAULT 0,
	cached_tokens      INTEGER NOT NULL DEFAULT 0,
	cost_native        REAL NOT NULL DEFAULT 0,
	currency           TEXT NOT NULL DEFAULT '',
	cost_usd           REAL NOT NULL DEFAULT 0,
	avg_ttft_ms        REAL NOT NULL DEFAULT 0,
	tps                REAL NOT NULL DEFAULT 0,
	tool_calls         INTEGER NOT NULL DEFAULT 0,
	net_requests       INTEGER NOT NULL DEFAULT 0,
	last_event_seq       INTEGER NOT NULL DEFAULT 0,
	reward_json          TEXT,
	live_milestones_json TEXT NOT NULL DEFAULT '',
	termination_reason   TEXT NOT NULL DEFAULT '',
	error              TEXT NOT NULL DEFAULT '',
	artifact_dir       TEXT NOT NULL DEFAULT '',
	created_at         TEXT NOT NULL,
	started_at         TEXT,
	finished_at        TEXT,
	FOREIGN KEY (trial_id) REFERENCES trials(id) ON DELETE CASCADE,
	FOREIGN KEY (job_id) REFERENCES jobs(id) ON DELETE CASCADE,
	UNIQUE (trial_id, attempt_no)
);
CREATE INDEX IF NOT EXISTS idx_attempts_trial_id ON attempts(trial_id, attempt_no ASC);
CREATE INDEX IF NOT EXISTS idx_attempts_job_state ON attempts(job_id, state);

CREATE TABLE IF NOT EXISTS attempt_slices (
	slice_id     TEXT PRIMARY KEY,
	attempt_id   TEXT NOT NULL,
	slice_no     INTEGER NOT NULL,
	started_at   TEXT NOT NULL,
	ended_at     TEXT,
	pause_reason TEXT NOT NULL DEFAULT '',
	swap_mode    TEXT NOT NULL DEFAULT '',
	FOREIGN KEY (attempt_id) REFERENCES attempts(id) ON DELETE CASCADE,
	UNIQUE (attempt_id, slice_no)
);
CREATE INDEX IF NOT EXISTS idx_attempt_slices_attempt ON attempt_slices(attempt_id, slice_no ASC);

CREATE TABLE IF NOT EXISTS deliverables (
	id          TEXT PRIMARY KEY,
	trial_id    TEXT NOT NULL,
	attempt_id  TEXT NOT NULL DEFAULT '',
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
CREATE INDEX IF NOT EXISTS idx_deliverables_attempt_id ON deliverables(attempt_id);
CREATE INDEX IF NOT EXISTS idx_deliverables_job_id ON deliverables(job_id);

CREATE TABLE IF NOT EXISTS observations (
	id              TEXT PRIMARY KEY,
	trial_id        TEXT NOT NULL,
	attempt_id      TEXT NOT NULL DEFAULT '',
	job_id          TEXT NOT NULL,
	source          TEXT NOT NULL DEFAULT 'script',
	judge_id        TEXT NOT NULL DEFAULT '',
	evaluator_id    TEXT NOT NULL DEFAULT '',
	input_scope     TEXT NOT NULL DEFAULT '',
	passed          INTEGER,
	score           REAL,
	metrics_json    TEXT NOT NULL DEFAULT '{}',
	milestones_json TEXT NOT NULL DEFAULT '[]',
	rationale       TEXT NOT NULL DEFAULT '',
	created_at      TEXT NOT NULL,
	FOREIGN KEY (trial_id) REFERENCES trials(id) ON DELETE CASCADE,
	FOREIGN KEY (job_id) REFERENCES jobs(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_observations_trial_id ON observations(trial_id);
CREATE INDEX IF NOT EXISTS idx_observations_attempt_id ON observations(attempt_id);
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
`

func (s *Store) migrate() error {
	var curVersion int
	if err := s.db.QueryRow(`PRAGMA user_version;`).Scan(&curVersion); err != nil {
		return fmt.Errorf("read sqlite user_version: %w", err)
	}

	if curVersion >= currentSchemaVersion {
		if _, err := s.db.Exec(preservedTablesDDL + executionTablesV2DDL); err != nil {
			return fmt.Errorf("verify v2 sqlite schema: %w", err)
		}
		if err := s.ensureTableColumn("attempts", "live_milestones_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
		return nil
	}

	// Detect legacy execution tables (either 0 < user_version < 5, or pre-versioned v0 DB that already has a jobs table).
	hasLegacyJobs := false
	if curVersion > 0 {
		hasLegacyJobs = true
	} else {
		var name string
		err := s.db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='jobs'`).Scan(&name)
		if err == nil && name == "jobs" {
			hasLegacyJobs = true
		}
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin v2 migration tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if hasLegacyJobs {
		log.Printf("[store] migrating legacy v1 SQLite database (user_version=%d) to v2 (user_version=%d): dropping legacy execution tables while preserving assets, benchmark_groups, assistant_sessions, assistant_messages", curVersion, currentSchemaVersion)
		dropStmts := []string{
			`DROP TABLE IF EXISTS comparisons;`,
			`DROP TABLE IF EXISTS observations;`,
			`DROP TABLE IF EXISTS deliverables;`,
			`DROP TABLE IF EXISTS attempt_slices;`,
			`DROP TABLE IF EXISTS attempts;`,
			`DROP TABLE IF EXISTS trials;`,
			`DROP TABLE IF EXISTS jobs;`,
		}
		for _, stmt := range dropStmts {
			if _, err := tx.Exec(stmt); err != nil {
				return fmt.Errorf("drop legacy table (%s): %w", stmt, err)
			}
		}
	}

	if _, err := tx.Exec(preservedTablesDDL); err != nil {
		return fmt.Errorf("create preserved tables: %w", err)
	}
	if _, err := tx.Exec(executionTablesV2DDL); err != nil {
		return fmt.Errorf("create v2 execution tables: %w", err)
	}
	if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d;`, currentSchemaVersion)); err != nil {
		return fmt.Errorf("set sqlite user_version=%d: %w", currentSchemaVersion, err)
	}

	return tx.Commit()
}

// ensureTableColumn idempotently adds column to table when absent, preserving existing data.
func (s *Store) ensureTableColumn(table, column, colDef string) error {
	rows, err := s.db.Query(fmt.Sprintf(`PRAGMA table_info(%s);`, table))
	if err != nil {
		return fmt.Errorf("inspect table_info(%s): %w", table, err)
	}
	exists := false
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan table_info(%s): %w", table, err)
		}
		if strings.EqualFold(name, column) {
			exists = true
			break
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if exists {
		return nil
	}
	if _, err := s.db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s;`, table, column, colDef)); err != nil {
		return fmt.Errorf("add column %s.%s: %w", table, column, err)
	}
	return nil
}

// SchemaVersion returns the current SQLite PRAGMA user_version.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var v int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version;`).Scan(&v); err != nil {
		return 0, err
	}
	return v, nil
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

// --- Job Operations (Desired State + Projections) ---

// CreateJob atomically creates a Job, all of its Trial matrix cells, and Attempt #1 for every Trial.
// Every trial is guaranteed to have a non-empty ActiveAttemptID after CreateJob succeeds.
func (s *Store) CreateJob(ctx context.Context, job *domain.Job, trials []domain.Trial) error {
	if job == nil || job.ID == "" {
		return fmt.Errorf("job id is required")
	}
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

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := insertJobTx(ctx, tx, job); err != nil {
		return err
	}

	for i := range trials {
		tr := &trials[i]
		if tr.JobID == "" {
			tr.JobID = job.ID
		}
		if err := insertTrialWithInitialAttemptTx(ctx, tx, tr, domain.AttemptTriggerInitial, job.CreatedAt); err != nil {
			return fmt.Errorf("insert trial %s: %w", tr.ID, err)
		}
	}

	return tx.Commit()
}

func insertJobTx(ctx context.Context, tx *sql.Tx, job *domain.Job) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO jobs (
	id, name, description, mode, desired_state, concurrency,
	manifest_digest, experiment_yaml, manifest_json, abort_reason, extra_json, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
		job.ID, job.Name, job.Description, job.Mode, string(job.DesiredState), job.Concurrency,
		job.ManifestDigest, job.ExperimentYAML, mustJSON(job.Manifest, "{}"),
		job.AbortReason, mustJSON(job.Extra, "{}"),
		job.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("insert job: %w", err)
	}
	return nil
}

func insertTrialWithInitialAttemptTx(ctx context.Context, tx *sql.Tx, tr *domain.Trial, trigger string, defaultNow time.Time) error {
	if tr.DesiredState == "" {
		switch tr.Status {
		case domain.StatusPaused:
			tr.DesiredState = domain.TrialDesiredPause
		case domain.StatusCancelled:
			tr.DesiredState = domain.TrialDesiredCancel
		default:
			tr.DesiredState = domain.TrialDesiredRun
		}
	}
	if tr.ActiveAttemptID == "" {
		tr.ActiveAttemptID = NewAttemptID()
	}
	if tr.AttemptNo <= 0 {
		tr.AttemptNo = 1
	}

	if err := insertTrialRowTx(ctx, tx, tr); err != nil {
		return err
	}

	state := domain.AttemptState(tr.Status)
	if state == "" {
		state = domain.AttemptStatePending
	}
	att := &domain.Attempt{
		ID:             tr.ActiveAttemptID,
		TrialID:        tr.ID,
		JobID:          tr.JobID,
		AttemptNo:      tr.AttemptNo,
		Trigger:        trigger,
		State:          state,
		Turns:          tr.Turns,
		InputTokens:    tr.InputTokens,
		OutputTokens:   tr.OutputTokens,
		CachedTokens:   tr.CachedTokens,
		CostNative:     tr.CostNative,
		Currency:       tr.Currency,
		CostUSD:        tr.CostUSD,
		AvgTTFTMS:      tr.AvgTTFTMS,
		TPS:            tr.TPS,
		ToolCalls:      tr.ToolCalls,
		NetRequests:    tr.NetRequests,
		Reward:         tr.Reward,
		LiveMilestones: tr.LiveMilestones,
		Error:          tr.Error,
		ArtifactDir:    tr.ArtifactDir,
		CreatedAt:      defaultNow,
		StartedAt:      tr.StartedAt,
		FinishedAt:     tr.FinishedAt,
	}
	if tr.Runtime != nil {
		att.SwapMode = tr.Runtime.SwapMode
		att.PausedReason = tr.Runtime.PausedReason
		att.FrozenMemoryMB = tr.Runtime.FrozenMemoryMB
		att.CheckpointImage = tr.Runtime.ModeBCheckpointImage
		att.TerminationReason = tr.Runtime.TerminationReason
		for idx, iv := range tr.Runtime.ActiveSlices {
			slNo := idx + 1
			sl := domain.AttemptSlice{
				SliceID:   NewSliceID(att.ID, slNo),
				AttemptID: att.ID,
				SliceNo:   slNo,
				StartedAt: iv.Start.UTC(),
				EndedAt:   iv.End,
			}
			if idx < tr.Runtime.PauseCount {
				sl.PauseReason = tr.Runtime.PausedReason
				if sl.PauseReason == "" {
					sl.PauseReason = "time_slice"
				}
			}
			if idx < tr.Runtime.ColdSwapCount {
				sl.SwapMode = "cold_swap"
			}
			att.Slices = append(att.Slices, sl)
		}
		att.SliceNo = len(att.Slices)
	}
	// If no explicit slices were supplied but DurationMS > 0 (e.g. imported/seeded trials),
	// synthesize a single closed slice so attempt_slices stays the single source of truth.
	if len(att.Slices) == 0 && tr.DurationMS > 0 {
		start := defaultNow.UTC()
		if tr.StartedAt != nil && !tr.StartedAt.IsZero() {
			start = tr.StartedAt.UTC()
		}
		end := start.Add(time.Duration(tr.DurationMS) * time.Millisecond)
		att.Slices = []domain.AttemptSlice{{
			SliceID:   NewSliceID(att.ID, 1),
			AttemptID: att.ID,
			SliceNo:   1,
			StartedAt: start,
			EndedAt:   &end,
		}}
		att.SliceNo = 1
	}

	return insertAttemptTx(ctx, tx, att)
}

func insertTrialRowTx(ctx context.Context, tx *sql.Tx, tr *domain.Trial) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO trials (
	id, job_id, lock_trial_id, group_key, repeat_index, desired_state, active_attempt_id,
	axes_json, mounted_json, model_slots_json, digests_json, budget_json, resources_json, extra_json
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
		tr.ID, tr.JobID, tr.LockTrialID, tr.GroupKey, tr.RepeatIndex,
		string(tr.DesiredState), tr.ActiveAttemptID,
		mustJSON(tr.Axes, "{}"), mustJSON(tr.Mounted, "{}"),
		mustJSON(tr.ModelSlots, "{}"), mustJSON(tr.ResolvedDigests, "{}"),
		mustJSON(tr.Budget, "{}"), mustJSON(tr.Resources, "{}"),
		mustJSON(tr.Extra, "{}"),
	)
	return err
}

// GetJob returns a projected Job derived deterministically from its row and active trial attempts.
func (s *Store) GetJob(ctx context.Context, id string) (*domain.Job, error) {
	raw, err := s.getRawJob(ctx, id)
	if err != nil || raw == nil {
		return nil, err
	}
	trials, err := s.ListTrialsByJob(ctx, id)
	if err != nil {
		return nil, err
	}
	proj := ProjectJob(*raw, trials)
	return &proj, nil
}

func (s *Store) getRawJob(ctx context.Context, id string) (*domain.Job, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, name, description, mode, desired_state, concurrency,
	manifest_digest, experiment_yaml, manifest_json, abort_reason, extra_json, created_at
FROM jobs WHERE id = ?
`, id)
	j, err := scanRawJob(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return j, err
}

// ListJobs returns all jobs ordered by created_at DESC with projected status and summary counters.
// Manifest and ExperimentYAML are omitted on list view to keep payloads lean.
func (s *Store) ListJobs(ctx context.Context) ([]domain.Job, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, description, mode, desired_state, concurrency,
	manifest_digest, experiment_yaml, manifest_json, abort_reason, extra_json, created_at
FROM jobs ORDER BY created_at DESC
`)
	if err != nil {
		return nil, err
	}
	var rawJobs []domain.Job
	for rows.Next() {
		j, err := scanRawJob(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		rawJobs = append(rawJobs, *j)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	if len(rawJobs) == 0 {
		return []domain.Job{}, nil
	}

	trialsByJob, err := s.listAllProjectedTrialsByJob(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]domain.Job, 0, len(rawJobs))
	for _, raw := range rawJobs {
		proj := ProjectJob(raw, trialsByJob[raw.ID])
		proj.Manifest = nil
		proj.ExperimentYAML = ""
		out = append(out, proj)
	}
	return out, nil
}

// ListJobsNeedingReconcile returns full projected Jobs (with Manifest hydrated) that either:
//  1. Have at least one trial whose active attempt is not in a terminal state, OR
//  2. Have desired_state='active' with AutoRetryErrors enabled and at least one failed trial
//     still eligible for automatic retry (auto_retry_count < max_error_retries).
func (s *Store) ListJobsNeedingReconcile(ctx context.Context) ([]domain.Job, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, description, mode, desired_state, concurrency,
	manifest_digest, experiment_yaml, manifest_json, abort_reason, extra_json, created_at
FROM jobs
WHERE EXISTS (
	SELECT 1 FROM trials t
	JOIN attempts a ON a.id = t.active_attempt_id
	WHERE t.job_id = jobs.id AND a.state NOT IN ('completed', 'failed', 'cancelled')
) OR (
	jobs.desired_state = 'active' AND EXISTS (
		SELECT 1 FROM trials t
		JOIN attempts a ON a.id = t.active_attempt_id
		WHERE t.job_id = jobs.id AND a.state = 'failed'
	)
)
ORDER BY created_at ASC
`)
	if err != nil {
		return nil, err
	}
	var candidates []domain.Job
	for rows.Next() {
		j, err := scanRawJob(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		candidates = append(candidates, *j)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	out := []domain.Job{}
	for _, raw := range candidates {
		trials, err := s.ListTrialsByJob(ctx, raw.ID)
		if err != nil {
			return nil, err
		}
		hasNonTerminal := false
		hasRetryableFailed := false
		maxRetries := 0
		if raw.DesiredState == domain.JobDesiredActive && raw.Manifest != nil && raw.Manifest.Preemption.AutoRetryErrors {
			maxRetries = raw.Manifest.Preemption.MaxErrorRetries
			if maxRetries <= 0 {
				maxRetries = 1
			}
		}
		for _, tr := range trials {
			st := domain.AttemptState(tr.Status)
			if !st.IsTerminal() {
				hasNonTerminal = true
				break
			}
			if maxRetries > 0 && tr.Status == domain.StatusFailed {
				autoRetries := 0
				if tr.Runtime != nil {
					autoRetries = tr.Runtime.AutoRetryCount
				}
				if autoRetries < maxRetries {
					hasRetryableFailed = true
				}
			}
		}
		if hasNonTerminal || hasRetryableFailed {
			out = append(out, ProjectJob(raw, trials))
		}
	}
	return out, nil
}

// SetJobDesiredState updates a Job's desired_state and returns the freshly projected Job.
func (s *Store) SetJobDesiredState(ctx context.Context, jobID string, state domain.JobDesiredState) (*domain.Job, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE jobs SET desired_state = ? WHERE id = ?`, string(state), jobID)
	if err != nil {
		return nil, fmt.Errorf("set job %q desired_state=%q: %w", jobID, state, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, nil
	}
	return s.GetJob(ctx, jobID)
}

// SetJobConcurrency updates a Job's live concurrency limit without mutating manifest_json
// and returns the freshly projected Job (with Manifest.Concurrency hydrated).
func (s *Store) SetJobConcurrency(ctx context.Context, jobID string, concurrency int) (*domain.Job, error) {
	if concurrency < 0 {
		concurrency = 0
	}
	res, err := s.db.ExecContext(ctx, `UPDATE jobs SET concurrency = ? WHERE id = ?`, concurrency, jobID)
	if err != nil {
		return nil, fmt.Errorf("set job %q concurrency=%d: %w", jobID, concurrency, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, nil
	}
	return s.GetJob(ctx, jobID)
}

// SetJobAbortReason atomically records an abort reason (e.g. "job_budget_exceeded") and,
// when reason is non-empty, transitions desired_state to cancelled.
func (s *Store) SetJobAbortReason(ctx context.Context, jobID, reason string) (*domain.Job, error) {
	var (
		res sql.Result
		err error
	)
	if strings.TrimSpace(reason) != "" {
		res, err = s.db.ExecContext(ctx, `UPDATE jobs SET desired_state = ?, abort_reason = ? WHERE id = ?`,
			string(domain.JobDesiredCancelled), reason, jobID)
	} else {
		res, err = s.db.ExecContext(ctx, `UPDATE jobs SET abort_reason = '' WHERE id = ?`, jobID)
	}
	if err != nil {
		return nil, fmt.Errorf("set job %q abort_reason: %w", jobID, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, nil
	}
	return s.GetJob(ctx, jobID)
}

// SetTrialDesiredState updates a Trial's desired_state ('run' | 'pause' | 'cancel')
// and returns the freshly projected Trial.
func (s *Store) SetTrialDesiredState(ctx context.Context, trialID string, state domain.TrialDesiredState) (*domain.Trial, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE trials SET desired_state = ? WHERE id = ?`, string(state), trialID)
	if err != nil {
		return nil, fmt.Errorf("set trial %q desired_state=%q: %w", trialID, state, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, nil
	}
	return s.GetTrial(ctx, trialID)
}

// DeleteJob removes a job and all dependent rows (comparisons, observations,
// deliverables, attempt_slices, attempts, trials, and jobs) inside a single SQLite transaction.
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
		`DELETE FROM attempt_slices WHERE attempt_id IN (SELECT id FROM attempts WHERE job_id = ?)`,
		`DELETE FROM attempts WHERE job_id = ?`,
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

// --- Trial Queries (Projected from Active Attempt + Slices) ---

// GetTrial returns a projected Trial joined with its active Attempt and AttemptSlices.
func (s *Store) GetTrial(ctx context.Context, id string) (*domain.Trial, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, job_id, lock_trial_id, group_key, repeat_index, desired_state, active_attempt_id,
	axes_json, mounted_json, model_slots_json, digests_json, budget_json, resources_json, extra_json
FROM trials WHERE id = ?
`, id)
	raw, err := scanRawTrial(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var active *domain.Attempt
	var slices []domain.AttemptSlice
	if raw.ActiveAttemptID != "" {
		active, err = s.GetAttempt(ctx, raw.ActiveAttemptID)
		if err != nil {
			return nil, err
		}
		if active != nil {
			slices = active.Slices
		}
	}
	autoRetries, err := s.countAutoRetriesForTrial(ctx, raw.ID)
	if err != nil {
		return nil, err
	}
	proj := ProjectTrial(*raw, active, slices, autoRetries, time.Now().UTC())
	return &proj, nil
}

// ListTrialsByJob returns all projected Trials for a Job ordered by group_key, repeat_index, id.
func (s *Store) ListTrialsByJob(ctx context.Context, jobID string) ([]domain.Trial, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, job_id, lock_trial_id, group_key, repeat_index, desired_state, active_attempt_id,
	axes_json, mounted_json, model_slots_json, digests_json, budget_json, resources_json, extra_json
FROM trials WHERE job_id = ? ORDER BY group_key ASC, repeat_index ASC, id ASC
`, jobID)
	if err != nil {
		return nil, err
	}
	var rawTrials []domain.Trial
	for rows.Next() {
		tr, err := scanRawTrial(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		rawTrials = append(rawTrials, *tr)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	if len(rawTrials) == 0 {
		return []domain.Trial{}, nil
	}

	attemptsByID, autoRetriesByTrial, err := s.loadActiveAttemptsAndAutoRetriesByJob(ctx, jobID)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	out := make([]domain.Trial, 0, len(rawTrials))
	for _, raw := range rawTrials {
		att := attemptsByID[raw.ActiveAttemptID]
		var slices []domain.AttemptSlice
		if att != nil {
			slices = att.Slices
		}
		out = append(out, ProjectTrial(raw, att, slices, autoRetriesByTrial[raw.ID], now))
	}
	return out, nil
}

func (s *Store) listAllProjectedTrialsByJob(ctx context.Context) (map[string][]domain.Trial, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, job_id, lock_trial_id, group_key, repeat_index, desired_state, active_attempt_id,
	axes_json, mounted_json, model_slots_json, digests_json, budget_json, resources_json, extra_json
FROM trials ORDER BY job_id ASC, group_key ASC, repeat_index ASC, id ASC
`)
	if err != nil {
		return nil, err
	}
	var rawTrials []domain.Trial
	for rows.Next() {
		tr, err := scanRawTrial(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		rawTrials = append(rawTrials, *tr)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	if len(rawTrials) == 0 {
		return map[string][]domain.Trial{}, nil
	}

	attemptsByID, autoRetriesByTrial, err := s.loadAllActiveAttemptsAndAutoRetries(ctx)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	byJob := make(map[string][]domain.Trial)
	for _, raw := range rawTrials {
		att := attemptsByID[raw.ActiveAttemptID]
		var slices []domain.AttemptSlice
		if att != nil {
			slices = att.Slices
		}
		byJob[raw.JobID] = append(byJob[raw.JobID], ProjectTrial(raw, att, slices, autoRetriesByTrial[raw.ID], now))
	}
	return byJob, nil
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

func scanRawJob(r rowScanner) (*domain.Job, error) {
	var j domain.Job
	var desiredState, manifestJSON, extraJSON, createdAt string
	if err := r.Scan(
		&j.ID, &j.Name, &j.Description, &j.Mode, &desiredState, &j.Concurrency,
		&j.ManifestDigest, &j.ExperimentYAML, &manifestJSON, &j.AbortReason, &extraJSON, &createdAt,
	); err != nil {
		return nil, err
	}
	j.DesiredState = domain.JobDesiredState(desiredState)
	if j.DesiredState == "" {
		j.DesiredState = domain.JobDesiredActive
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
	_ = json.Unmarshal([]byte(extraJSON), &j.Extra)
	if len(j.Extra) == 0 {
		j.Extra = nil
	}
	return &j, nil
}

func scanRawTrial(r rowScanner) (*domain.Trial, error) {
	var tr domain.Trial
	var desiredState string
	var axesJSON, mountedJSON, modelSlotsJSON, digestsJSON, budgetJSON, resourcesJSON, extraJSON string
	if err := r.Scan(
		&tr.ID, &tr.JobID, &tr.LockTrialID, &tr.GroupKey, &tr.RepeatIndex,
		&desiredState, &tr.ActiveAttemptID,
		&axesJSON, &mountedJSON, &modelSlotsJSON, &digestsJSON, &budgetJSON, &resourcesJSON, &extraJSON,
	); err != nil {
		return nil, err
	}
	tr.DesiredState = domain.TrialDesiredState(desiredState)
	if tr.DesiredState == "" {
		tr.DesiredState = domain.TrialDesiredRun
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
	_ = json.Unmarshal([]byte(resourcesJSON), &tr.Resources)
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
