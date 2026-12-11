package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/store"
	_ "modernc.org/sqlite"
)

const (
	DefaultAnalyticsSandboxImage       = "prismbench/analytics-sandbox:local"
	fallbackAnalyticsSandboxImage      = "python:3.12-slim"
	defaultAnalyticsSandboxIdleTimeout = 10 * time.Minute
	defaultAnalyticsPythonTimeout      = 20 * time.Second
	maxAnalyticsPythonTimeout          = 45 * time.Second
	maxSandboxStreamBytes              = 64 * 1024
)

// sandboxExecOutput holds bounded output from a single Python sandbox execution.
type sandboxExecOutput struct {
	ExitCode        int    `json:"exit_code"`
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	StdoutTruncated bool   `json:"stdout_truncated,omitempty"`
	StderrTruncated bool   `json:"stderr_truncated,omitempty"`
	DurationMS      int64  `json:"duration_ms"`
	TimedOut        bool   `json:"timed_out,omitempty"`
	Image           string `json:"image,omitempty"`
	ColdStart       bool   `json:"cold_start,omitempty"`
}

// AnalyticsSandbox manages a lazy-started, idle-auto-stopped, read-only, network-isolated
// Docker container mounted against a sanitized SQLite analytics snapshot.
type AnalyticsSandbox struct {
	store         *store.Store
	snapshotDir   string
	ownsTempDir   bool
	image         string
	containerName string
	idleTimeout   time.Duration

	mu            sync.Mutex
	resolvedImage string
	running       bool
	inFlight      int
	lastUsed      time.Time
	reaperStarted bool
	closed        bool
	stopCh        chan struct{}

	// Optional hook for unit testing without Docker.
	execOverride func(ctx context.Context, snapshotDir, code string, jobIDs []string, timeout time.Duration) (sandboxExecOutput, error)
}

func newAnalyticsSandbox(st *store.Store, dataDir string) *AnalyticsSandbox {
	var snapDir string
	ownsTmp := false
	if strings.TrimSpace(dataDir) != "" {
		absData, err := filepath.Abs(dataDir)
		if err != nil {
			absData = dataDir
		}
		snapDir = filepath.Join(absData, "assistant-sandbox", "data")
	} else {
		tmp, err := os.MkdirTemp("", "prismbench-analytics-sandbox-*")
		if err != nil {
			tmp = filepath.Join(os.TempDir(), "prismbench-analytics-"+shortRandHex(6))
		}
		snapDir = filepath.Join(tmp, "data")
		ownsTmp = true
	}

	sum := sha256.Sum256([]byte(snapDir))
	containerName := "prismbench-analytics-" + hex.EncodeToString(sum[:4])

	img := strings.TrimSpace(os.Getenv("PRISM_ANALYTICS_SANDBOX_IMAGE"))
	if img == "" {
		img = DefaultAnalyticsSandboxImage
	}

	return &AnalyticsSandbox{
		store:         st,
		snapshotDir:   snapDir,
		ownsTempDir:   ownsTmp,
		image:         img,
		containerName: containerName,
		idleTimeout:   defaultAnalyticsSandboxIdleTimeout,
		stopCh:        make(chan struct{}),
	}
}

// Close stops and removes the sandbox container (if running) and cleans up owned temp dirs.
func (sb *AnalyticsSandbox) Close() {
	if sb == nil {
		return
	}
	sb.mu.Lock()
	if sb.closed {
		sb.mu.Unlock()
		return
	}
	sb.closed = true
	close(sb.stopCh)
	wasRunning := sb.running
	sb.running = false
	name := sb.containerName
	ownsTmp := sb.ownsTempDir
	snapDir := sb.snapshotDir
	sb.mu.Unlock()

	if wasRunning && sb.execOverride == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = exec.CommandContext(ctx, "docker", "rm", "-f", name).Run()
	}
	if ownsTmp && snapDir != "" {
		_ = os.RemoveAll(filepath.Dir(snapDir))
	}
}

// RefreshSnapshot exports a clean, sanitized, flattened SQLite snapshot (analytics.db)
// plus the prism.py helper module into snapshotDir using atomic rename.
// Sensitive data (model api_key, upstream credentials, assistant chat logs) is never exported.
func (sb *AnalyticsSandbox) RefreshSnapshot(ctx context.Context) (string, error) {
	if sb.store == nil {
		return "", errors.New("store is unavailable")
	}
	if err := os.MkdirAll(sb.snapshotDir, 0o755); err != nil {
		return "", fmt.Errorf("create snapshot dir: %w", err)
	}

	// Ensure prism.py helper is up-to-date
	helperPath := filepath.Join(sb.snapshotDir, "prism.py")
	tmpHelper := filepath.Join(sb.snapshotDir, ".prism.py."+shortRandHex(6)+".tmp")
	if err := os.WriteFile(tmpHelper, []byte(prismSandboxHelperPy), 0o644); err != nil {
		return "", fmt.Errorf("write prism.py: %w", err)
	}
	if err := os.Rename(tmpHelper, helperPath); err != nil {
		_ = os.Remove(tmpHelper)
		return "", fmt.Errorf("install prism.py: %w", err)
	}

	// Load sanitized domain data from main store
	jobs, err := sb.store.ListJobs(ctx)
	if err != nil {
		return "", fmt.Errorf("list jobs: %w", err)
	}
	benchAssets, err := sb.store.ListAssets(ctx, domain.AssetKindBenchmark)
	if err != nil {
		return "", fmt.Errorf("list benchmarks: %w", err)
	}

	benchTagsByID := make(map[string][]string, len(benchAssets))
	for _, a := range benchAssets {
		benchTagsByID[a.ID] = a.Tags
	}

	tmpDB := filepath.Join(sb.snapshotDir, ".analytics.db."+shortRandHex(6)+".tmp")
	finalDB := filepath.Join(sb.snapshotDir, "analytics.db")
	cleanupTmp := func() {
		_ = os.Remove(tmpDB)
		_ = os.Remove(tmpDB + "-wal")
		_ = os.Remove(tmpDB + "-shm")
		_ = os.Remove(tmpDB + "-journal")
	}

	db, err := sql.Open("sqlite", tmpDB)
	if err != nil {
		return "", fmt.Errorf("open snapshot sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	if err := func() error {
		defer db.Close()

		for _, pragma := range []string{
			"PRAGMA journal_mode=DELETE;",
			"PRAGMA synchronous=OFF;",
			"PRAGMA temp_store=MEMORY;",
		} {
			if _, err := db.ExecContext(ctx, pragma); err != nil {
				return err
			}
		}

		if _, err := db.ExecContext(ctx, snapshotSchemaSQL); err != nil {
			return fmt.Errorf("create snapshot schema: %w", err)
		}

		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()

		// 1. Insert benchmarks
		benchStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO benchmarks (id, name, tags_json, tags_csv, description)
			VALUES (?, ?, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer benchStmt.Close()
		for _, a := range benchAssets {
			tags := a.Tags
			if tags == nil {
				tags = []string{}
			}
			tagsJSON, _ := json.Marshal(tags)
			if _, err := benchStmt.ExecContext(ctx, a.ID, a.Name, string(tagsJSON), strings.Join(tags, ","), a.Description); err != nil {
				return err
			}
		}

		// 2. Insert jobs & trials
		jobStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO jobs (
				id, name, status, total_trials, completed_trials, passed_trials, failed_trials,
				total_cost, total_cost_usd, currency, created_at, started_at, completed_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer jobStmt.Close()

		trialStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO trials (
				id, job_id, job_name, status, outcome, passed, score, reward_status, termination_reason,
				benchmark, benchmark_tags_json, benchmark_tags_csv,
				model, harness, toolset, mcp, prompt, context, net_profile,
				harness_params_json, axes_json,
				cost, cost_usd, cost_native, currency,
				turns, tool_calls, input_tokens, output_tokens, cached_tokens, total_tokens, cache_hit_rate,
				duration_ms, duration_sec, ttft_ms, tps, repeat_index,
				created_at, started_at, completed_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer trialStmt.Close()

		for _, j := range jobs {
			jobCost := j.TotalCostNative
			if jobCost <= 0 {
				jobCost = j.TotalCostUSD
			}
			if _, err := jobStmt.ExecContext(ctx,
				j.ID, j.Name, string(j.Status),
				j.TotalTrials, j.CompletedTrials, j.PassedTrials, j.FailedTrials,
				jobCost, j.TotalCostUSD, j.Currency,
				formatNullableTime(j.CreatedAt),
				formatNullableTimePtr(j.StartedAt),
				formatNullableTimePtr(j.FinishedAt),
			); err != nil {
				return err
			}

			trials, err := sb.store.ListTrialsByJob(ctx, j.ID)
			if err != nil {
				return fmt.Errorf("list trials for %s: %w", j.ID, err)
			}
			for _, tr := range trials {
				// Canonicalize unordered toolset/mcp lists so "a+b" == "b+a"
				axes := make(map[string]string, len(tr.Axes))
				for k, v := range tr.Axes {
					if k == domain.AssetKindToolset || k == domain.AssetKindMCP {
						axes[k] = canonicalizeUnorderedAxisSet(v)
					} else {
						axes[k] = v
					}
				}
				axesJSON, _ := json.Marshal(axes)

				harnessParams := map[string]string{}
				for k, v := range axes {
					if strings.HasPrefix(k, "harness_param.") {
						harnessParams[strings.TrimPrefix(k, "harness_param.")] = v
					}
				}
				hpJSON, _ := json.Marshal(harnessParams)

				benchID := strings.TrimSpace(axes[domain.AssetKindBenchmark])
				bTags := benchTagsByID[benchID]
				if bTags == nil {
					bTags = []string{}
				}
				bTagsJSON, _ := json.Marshal(bTags)

				passedInt := 0
				var score float64
				rewardStatus := ""
				if tr.Reward != nil {
					if tr.Reward.Passed {
						passedInt = 1
					}
					score = tr.Reward.Score
					rewardStatus = tr.Reward.Status
				}
				termReason := ""
				if tr.Runtime != nil {
					termReason = tr.Runtime.TerminationReason
				}

				effCost := trialEffectiveCost(tr)
				totalTok := tr.InputTokens + tr.OutputTokens
				cacheRate := 0.0
				if tr.InputTokens > 0 {
					cacheRate = float64(tr.CachedTokens) / float64(tr.InputTokens)
				}
				durSec := float64(tr.DurationMS) / 1000.0
				outcome := classifyTrialOutcome(tr)

				if _, err := trialStmt.ExecContext(ctx,
					tr.ID, tr.JobID, j.Name, string(tr.Status), outcome, passedInt, score, rewardStatus, termReason,
					benchID, string(bTagsJSON), strings.Join(bTags, ","),
					axes[domain.AssetKindModel],
					axes[domain.AssetKindHarness],
					axes[domain.AssetKindToolset],
					axes[domain.AssetKindMCP],
					axes[domain.AssetKindPrompt],
					axes[domain.AssetKindContext],
					axes[domain.AssetKindNetProfile],
					string(hpJSON), string(axesJSON),
					effCost, tr.CostUSD, tr.CostNative, tr.Currency,
					tr.Turns, tr.ToolCalls, tr.InputTokens, tr.OutputTokens, tr.CachedTokens, totalTok, cacheRate,
					tr.DurationMS, durSec, tr.AvgTTFTMS, tr.TPS, tr.RepeatIndex,
					formatNullableTime(j.CreatedAt),
					formatNullableTimePtr(tr.StartedAt),
					formatNullableTimePtr(tr.FinishedAt),
				); err != nil {
					return err
				}
			}
		}

		return tx.Commit()
	}(); err != nil {
		cleanupTmp()
		return "", err
	}

	if err := os.Chmod(tmpDB, 0o644); err != nil {
		cleanupTmp()
		return "", err
	}
	if err := os.Rename(tmpDB, finalDB); err != nil {
		cleanupTmp()
		return "", fmt.Errorf("atomic rename snapshot db: %w", err)
	}
	return finalDB, nil
}

// RunPython refreshes the sanitized read-only snapshot, ensures the persistent sandbox
// container is warm, and executes `code` in an ephemeral python3 child process inside it.
func (sb *AnalyticsSandbox) RunPython(ctx context.Context, code string, pinnedJobIDs []string, timeout time.Duration) (sandboxExecOutput, error) {
	if strings.TrimSpace(code) == "" {
		return sandboxExecOutput{}, errors.New("python code is required")
	}
	if timeout <= 0 {
		timeout = defaultAnalyticsPythonTimeout
	}
	if timeout > maxAnalyticsPythonTimeout {
		timeout = maxAnalyticsPythonTimeout
	}

	sb.mu.Lock()
	if sb.closed {
		sb.mu.Unlock()
		return sandboxExecOutput{}, errors.New("analytics sandbox is closed")
	}
	sb.inFlight++
	sb.lastUsed = time.Now()
	if _, err := sb.RefreshSnapshot(ctx); err != nil {
		sb.inFlight--
		sb.mu.Unlock()
		return sandboxExecOutput{}, fmt.Errorf("refresh analytics snapshot: %w", err)
	}

	if sb.execOverride != nil {
		fn := sb.execOverride
		snapDir := sb.snapshotDir
		sb.mu.Unlock()
		defer func() {
			sb.mu.Lock()
			sb.inFlight--
			sb.lastUsed = time.Now()
			sb.mu.Unlock()
		}()
		return fn(ctx, snapDir, code, pinnedJobIDs, timeout)
	}

	coldStart, img, err := sb.ensureContainerLocked(ctx)
	if err != nil {
		sb.inFlight--
		sb.mu.Unlock()
		return sandboxExecOutput{}, err
	}
	containerName := sb.containerName
	sb.mu.Unlock()

	defer func() {
		sb.mu.Lock()
		sb.inFlight--
		sb.lastUsed = time.Now()
		sb.mu.Unlock()
	}()

	pinnedJSON, _ := json.Marshal(dedupeTrimmedStrings(pinnedJobIDs))
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(
		execCtx,
		"docker", "exec", "-i",
		"-e", "PYTHONPATH=/data",
		"-e", "PRISM_PINNED_JOB_IDS="+string(pinnedJSON),
		containerName,
		"python3", "-",
	)
	cmd.Stdin = strings.NewReader(code)

	stdoutBuf := newBoundedBuffer(maxSandboxStreamBytes)
	stderrBuf := newBoundedBuffer(maxSandboxStreamBytes)
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	start := time.Now()
	runErr := cmd.Run()
	elapsedMS := time.Since(start).Milliseconds()

	out := sandboxExecOutput{
		Stdout:          stdoutBuf.String(),
		Stderr:          stderrBuf.String(),
		StdoutTruncated: stdoutBuf.truncated,
		StderrTruncated: stderrBuf.truncated,
		DurationMS:      elapsedMS,
		Image:           img,
		ColdStart:       coldStart,
	}

	if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
		out.TimedOut = true
		out.ExitCode = 124
		if out.Stderr != "" {
			out.Stderr += "\n"
		}
		out.Stderr += fmt.Sprintf("execution timed out after %s", timeout)
		return out, nil
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			out.ExitCode = exitErr.ExitCode()
			return out, nil
		}
		return out, fmt.Errorf("docker exec python sandbox: %w", runErr)
	}
	return out, nil
}

func (sb *AnalyticsSandbox) ensureContainerLocked(ctx context.Context) (coldStart bool, img string, err error) {
	if sb.running {
		// Quick health probe in case container was externally removed
		probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		out, probeErr := exec.CommandContext(probeCtx, "docker", "inspect", "-f", "{{.State.Running}}", sb.containerName).Output()
		cancel()
		if probeErr == nil && strings.TrimSpace(string(out)) == "true" {
			return false, sb.resolvedImage, nil
		}
		sb.running = false
	}

	// Clean any stale container with same name
	rmCtx, rmCancel := context.WithTimeout(ctx, 5*time.Second)
	_ = exec.CommandContext(rmCtx, "docker", "rm", "-f", sb.containerName).Run()
	rmCancel()

	// Pick best locally available image
	img = sb.resolveImageLocked(ctx)
	absSnap, err := filepath.Abs(sb.snapshotDir)
	if err != nil {
		absSnap = sb.snapshotDir
	}

	runCtx, runCancel := context.WithTimeout(ctx, 15*time.Second)
	defer runCancel()

	args := []string{
		"run", "-d",
		"--name", sb.containerName,
		"--label", "prismbench.managed=true",
		"--label", "prismbench.role=analytics_sandbox",
		"--network", "none",
		"--read-only",
		"--tmpfs", "/tmp:rw,noexec,nosuid,size=64m",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--pids-limit", "64",
		"--memory", "512m",
		"--cpus", "2",
		"-v", absSnap + ":/data:ro",
		img,
		"sleep", "infinity",
	}
	out, runErr := exec.CommandContext(runCtx, "docker", args...).CombinedOutput()
	if runErr != nil {
		return false, img, fmt.Errorf("start analytics sandbox container (%s): %w — %s", img, runErr, strings.TrimSpace(string(out)))
	}

	sb.running = true
	sb.resolvedImage = img
	sb.lastUsed = time.Now()
	if !sb.reaperStarted {
		sb.reaperStarted = true
		go sb.idleReaperLoop()
	}
	return true, img, nil
}

func (sb *AnalyticsSandbox) resolveImageLocked(ctx context.Context) string {
	if sb.resolvedImage != "" {
		return sb.resolvedImage
	}
	check := func(candidate string) bool {
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		return exec.CommandContext(cctx, "docker", "image", "inspect", candidate).Run() == nil
	}
	if check(sb.image) {
		return sb.image
	}
	if sb.image != fallbackAnalyticsSandboxImage && check(fallbackAnalyticsSandboxImage) {
		log.Printf("assistant analytics sandbox: %s not found locally, falling back to %s", sb.image, fallbackAnalyticsSandboxImage)
		return fallbackAnalyticsSandboxImage
	}
	return sb.image
}

func (sb *AnalyticsSandbox) idleReaperLoop() {
	interval := sb.idleTimeout / 4
	if interval < 5*time.Second {
		interval = 5 * time.Second
	}
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-sb.stopCh:
			return
		case <-ticker.C:
			sb.mu.Lock()
			shouldStop := sb.running && sb.inFlight == 0 && time.Since(sb.lastUsed) >= sb.idleTimeout
			name := sb.containerName
			if shouldStop {
				sb.running = false
			}
			sb.mu.Unlock()

			if shouldStop {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = exec.CommandContext(ctx, "docker", "rm", "-f", name).Run()
				cancel()
			}
		}
	}
}

type boundedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func newBoundedBuffer(limit int) *boundedBuffer {
	return &boundedBuffer{limit: limit}
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	remain := b.limit - b.buf.Len()
	if remain <= 0 {
		b.truncated = true
		return origLen, nil
	}
	if len(p) > remain {
		b.buf.Write(p[:remain])
		b.truncated = true
		return origLen, nil
	}
	b.buf.Write(p)
	return origLen, nil
}

func (b *boundedBuffer) String() string {
	return b.buf.String()
}

func formatNullableTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func formatNullableTimePtr(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func classifyTrialOutcome(tr domain.Trial) string {
	switch tr.Status {
	case domain.StatusCompleted:
		if tr.Reward != nil && tr.Reward.Passed {
			return "passed"
		}
		if tr.Runtime != nil && tr.Runtime.TerminationReason == domain.TerminationWallTimeout {
			return "wall_timeout"
		}
		if tr.Reward != nil && strings.EqualFold(strings.TrimSpace(tr.Reward.Status), "timeout") {
			return "wall_timeout"
		}
		if tr.Runtime != nil && strings.Contains(strings.ToLower(tr.Runtime.TerminationReason), "budget") {
			return "budget_tripped"
		}
		return "failed_grade"
	case domain.StatusCancelled:
		return "cancelled"
	case domain.StatusFailed:
		if tr.Runtime != nil && tr.Runtime.TerminationReason == domain.TerminationWallTimeout {
			return "wall_timeout"
		}
		return "runtime_error"
	default:
		return "in_progress"
	}
}

func trialEffectiveCost(tr domain.Trial) float64 {
	if tr.CostNative > 0 {
		return tr.CostNative
	}
	return tr.CostUSD
}

// Keep deterministic sorting for benchmark tags if needed.
func sortStringsCopy(in []string) []string {
	out := make([]string, len(in))
	copy(out, in)
	sort.Strings(out)
	return out
}

const snapshotSchemaSQL = `
CREATE TABLE jobs (
	id TEXT PRIMARY KEY,
	name TEXT,
	status TEXT,
	total_trials INTEGER,
	completed_trials INTEGER,
	passed_trials INTEGER,
	failed_trials INTEGER,
	total_cost REAL,
	total_cost_usd REAL,
	currency TEXT,
	created_at TEXT,
	started_at TEXT,
	completed_at TEXT
);

CREATE TABLE benchmarks (
	id TEXT PRIMARY KEY,
	name TEXT,
	tags_json TEXT,
	tags_csv TEXT,
	description TEXT
);

CREATE TABLE trials (
	id TEXT PRIMARY KEY,
	job_id TEXT,
	job_name TEXT,
	status TEXT,
	outcome TEXT,
	passed INTEGER,
	score REAL,
	reward_status TEXT,
	termination_reason TEXT,
	benchmark TEXT,
	benchmark_tags_json TEXT,
	benchmark_tags_csv TEXT,
	model TEXT,
	harness TEXT,
	toolset TEXT,
	mcp TEXT,
	prompt TEXT,
	context TEXT,
	net_profile TEXT,
	harness_params_json TEXT,
	axes_json TEXT,
	cost REAL,
	cost_usd REAL,
	cost_native REAL,
	currency TEXT,
	turns INTEGER,
	tool_calls INTEGER,
	input_tokens INTEGER,
	output_tokens INTEGER,
	cached_tokens INTEGER,
	total_tokens INTEGER,
	cache_hit_rate REAL,
	duration_ms INTEGER,
	duration_sec REAL,
	ttft_ms REAL,
	tps REAL,
	repeat_index INTEGER,
	created_at TEXT,
	started_at TEXT,
	completed_at TEXT
);

CREATE INDEX idx_trials_job_id ON trials(job_id);
CREATE INDEX idx_trials_benchmark ON trials(benchmark);
CREATE INDEX idx_trials_model_harness ON trials(model, harness);
`

const prismSandboxHelperPy = `"""PrismBench read-only analytics snapshot helper (auto-mounted at /data/prism.py)."""
import json
import os
import sqlite3

DB_PATH = "/data/analytics.db"

try:
    PINNED_JOB_IDS = json.loads(os.environ.get("PRISM_PINNED_JOB_IDS", "[]"))
except Exception:
    PINNED_JOB_IDS = []


def connect():
    """Open a strictly read-only immutable SQLite connection to /data/analytics.db."""
    return sqlite3.connect(f"file:{DB_PATH}?mode=ro&immutable=1", uri=True)


def query_sql(sql, params=()):
    """Execute a read-only SQL query and return a pandas DataFrame (or list of dicts if pandas unavailable)."""
    with connect() as conn:
        try:
            import pandas as pd
            return pd.read_sql_query(sql, conn, params=params)
        except ImportError:
            conn.row_factory = sqlite3.Row
            return [dict(r) for r in conn.execute(sql, params).fetchall()]


def load_jobs(job_ids=None):
    """Load jobs table as DataFrame; optionally filter by job_ids."""
    if job_ids:
        placeholders = ",".join("?" for _ in job_ids)
        return query_sql(f"SELECT * FROM jobs WHERE id IN ({placeholders}) ORDER BY created_at DESC", tuple(job_ids))
    return query_sql("SELECT * FROM jobs ORDER BY created_at DESC")


def load_benchmarks():
    """Load benchmarks table as DataFrame with parsed 'tags' list."""
    df = query_sql("SELECT * FROM benchmarks ORDER BY id")
    if hasattr(df, "assign"):
        df["tags"] = df["tags_json"].apply(lambda s: json.loads(s) if s else [])
    return df


def load_trials(job_ids=None):
    """Load flattened trials table as DataFrame with parsed benchmark_tags, harness_params, axes, and bool passed."""
    if job_ids:
        placeholders = ",".join("?" for _ in job_ids)
        df = query_sql(f"SELECT * FROM trials WHERE job_id IN ({placeholders})", tuple(job_ids))
    else:
        df = query_sql("SELECT * FROM trials")
    if hasattr(df, "assign") and len(df) > 0:
        df["passed"] = df["passed"].astype(bool)
        df["benchmark_tags"] = df["benchmark_tags_json"].apply(lambda s: json.loads(s) if s else [])
        df["harness_params"] = df["harness_params_json"].apply(lambda s: json.loads(s) if s else {})
        df["axes"] = df["axes_json"].apply(lambda s: json.loads(s) if s else {})
    elif hasattr(df, "assign"):
        df["passed"] = df["passed"].astype(bool)
        df["benchmark_tags"] = []
        df["harness_params"] = []
        df["axes"] = []
    return df
`
