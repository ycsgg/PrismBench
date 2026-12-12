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
	DefaultAnalyticsSandboxImage        = "prismbench/analytics-sandbox:local"
	fallbackAnalyticsSandboxImage       = "python:3.12-slim"
	defaultAnalyticsSandboxIdleTimeout  = 30 * time.Minute
	defaultAnalyticsSandboxStartTimeout = 60 * time.Second
	defaultAnalyticsSandboxInspectWait  = 8 * time.Second
	defaultAnalyticsSandboxRemoveWait   = 20 * time.Second
	defaultAnalyticsPythonTimeout       = 45 * time.Second
	maxAnalyticsPythonTimeout           = 120 * time.Second
	maxSandboxStreamBytes               = 64 * 1024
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
	sandboxKey    string
	baseName      string
	containerName string
	idleTimeout   time.Duration
	startTimeout  time.Duration

	mu            sync.Mutex
	resolvedImage string
	running       bool
	touchedDocker bool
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
	sandboxKey := hex.EncodeToString(sum[:4])
	baseName := "prismbench-analytics-" + sandboxKey

	img := strings.TrimSpace(os.Getenv("PRISM_ANALYTICS_SANDBOX_IMAGE"))
	if img == "" {
		img = DefaultAnalyticsSandboxImage
	}

	return &AnalyticsSandbox{
		store:         st,
		snapshotDir:   snapDir,
		ownsTempDir:   ownsTmp,
		image:         img,
		sandboxKey:    sandboxKey,
		baseName:      baseName,
		containerName: baseName,
		idleTimeout:   defaultAnalyticsSandboxIdleTimeout,
		startTimeout:  defaultAnalyticsSandboxStartTimeout,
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
	touchedDocker := sb.touchedDocker
	sb.running = false
	name := sb.containerName
	sandboxKey := sb.sandboxKey
	ownsTmp := sb.ownsTempDir
	snapDir := sb.snapshotDir
	sb.mu.Unlock()

	if sb.execOverride == nil && (wasRunning || touchedDocker) {
		if wasRunning && name != "" {
			ctx, cancel := context.WithTimeout(context.Background(), defaultAnalyticsSandboxRemoveWait)
			_ = exec.CommandContext(ctx, "docker", "rm", "-f", name).Run()
			cancel()
		}
		if sandboxKey != "" {
			reapLabeledSandboxContainers(sandboxKey)
		}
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

		// 2. Insert jobs, trials, metrics, milestones, observations & arena comparisons
		jobStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO jobs (
				id, name, status, total_trials, completed_trials, passed_trials, failed_trials,
				evaluated_trials, binary_trials,
				total_cost, total_cost_usd, currency, created_at, started_at, completed_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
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

		metricStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO trial_metrics (
				trial_id, job_id, evaluator_id, metric_name, kind,
				bool_val, num_val, text_val, unit, direction, baseline, is_gate
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer metricStmt.Close()

		milestoneStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO trial_milestones (
				trial_id, job_id, milestone_id, label, grp, ord,
				achieved, value, max_value, achieved_at_ms
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer milestoneStmt.Close()

		obsStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO trial_observations (
				id, trial_id, job_id, source, evaluator_id, judge_id, input_scope,
				passed, score, rationale, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer obsStmt.Close()

		cmpStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO arena_comparisons (
				id, job_id, task_id, mode, judge_kind, judge_id,
				trial_a_id, trial_b_id, winner, ranking_json, rubric, rationale, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer cmpStmt.Close()

		for _, j := range jobs {
			jobCost := j.TotalCostNative
			if jobCost <= 0 {
				jobCost = j.TotalCostUSD
			}
			if _, err := jobStmt.ExecContext(ctx,
				j.ID, j.Name, string(j.Status),
				j.TotalTrials, j.CompletedTrials, j.PassedTrials, j.FailedTrials,
				j.EvaluatedTrials, j.BinaryTrials,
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

				var passedVal any
				var scoreVal any
				rewardStatus := ""
				if tr.Reward != nil {
					if ps := tr.Reward.PassedState(); ps != nil {
						if *ps {
							passedVal = 1
						} else {
							passedVal = 0
						}
					}
					rewardStatus = tr.Reward.Status
					if !strings.EqualFold(strings.TrimSpace(rewardStatus), "pending_evaluation") {
						scoreVal = tr.Reward.Score
					}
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
					tr.ID, tr.JobID, j.Name, string(tr.Status), outcome, passedVal, scoreVal, rewardStatus, termReason,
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

				if tr.Reward != nil {
					if len(tr.Reward.Metrics) > 0 {
						metricNames := make([]string, 0, len(tr.Reward.Metrics))
						for mk := range tr.Reward.Metrics {
							metricNames = append(metricNames, mk)
						}
						sort.Strings(metricNames)
						for _, mk := range metricNames {
							mv := tr.Reward.Metrics[mk]
							kind := strings.ToLower(strings.TrimSpace(mv.Kind))
							if kind == "" {
								switch {
								case mv.Bool != nil:
									kind = "bool"
								case mv.Number != nil:
									kind = "number"
								case mv.Text != "":
									kind = "text"
								}
							}
							var boolVal any
							if mv.Bool != nil {
								if *mv.Bool {
									boolVal = 1
								} else {
									boolVal = 0
								}
							}
							var numVal any
							if mv.Number != nil {
								numVal = *mv.Number
							}
							var textVal any
							if mv.Text != "" {
								textVal = mv.Text
							}
							var baselineVal any
							if mv.Baseline != nil {
								baselineVal = *mv.Baseline
							}
							isGateInt := 0
							if mv.IsGate {
								isGateInt = 1
							}
							if _, err := metricStmt.ExecContext(ctx,
								tr.ID, tr.JobID, mv.EvaluatorID, mk, kind,
								boolVal, numVal, textVal, mv.Unit, mv.Direction, baselineVal, isGateInt,
							); err != nil {
								return err
							}
						}
					}

					for _, ms := range tr.Reward.Milestones {
						achievedInt := 0
						if ms.Achieved {
							achievedInt = 1
						}
						var valAny, maxAny, atMSAny any
						if ms.Value != nil {
							valAny = *ms.Value
						}
						if ms.MaxValue != nil {
							maxAny = *ms.MaxValue
						}
						if ms.AchievedAtMS != nil {
							atMSAny = *ms.AchievedAtMS
						}
						if _, err := milestoneStmt.ExecContext(ctx,
							tr.ID, tr.JobID, ms.ID, ms.Label, ms.Group, ms.Order,
							achievedInt, valAny, maxAny, atMSAny,
						); err != nil {
							return err
						}
					}
				}
			}

			if observations, oErr := sb.store.ListObservationsByJob(ctx, j.ID); oErr == nil {
				for _, o := range observations {
					var oPassed any
					if o.Passed != nil {
						if *o.Passed {
							oPassed = 1
						} else {
							oPassed = 0
						}
					}
					var oScore any
					if o.Score != nil {
						oScore = *o.Score
					}
					if _, err := obsStmt.ExecContext(ctx,
						o.ID, o.TrialID, o.JobID, o.Source, o.EvaluatorID, o.JudgeID, o.InputScope,
						oPassed, oScore, o.Rationale, formatNullableTime(o.CreatedAt),
					); err != nil {
						return err
					}
				}
			}

			if comparisons, cErr := sb.store.ListComparisonsByJob(ctx, j.ID); cErr == nil {
				for _, c := range comparisons {
					ranking := c.Ranking
					if ranking == nil {
						ranking = []string{}
					}
					rankingJSON, _ := json.Marshal(ranking)
					if _, err := cmpStmt.ExecContext(ctx,
						c.ID, c.JobID, c.TaskID, c.Mode, c.JudgeKind, c.JudgeID,
						c.TrialAID, c.TrialBID, c.Winner, string(rankingJSON), c.Rubric, c.Rationale,
						formatNullableTime(c.CreatedAt),
					); err != nil {
						return err
					}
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
			// If docker exec itself failed because the container vanished or stopped,
			// mark the sandbox as not running so the next invocation recovers cleanly.
			lowErr := strings.ToLower(out.Stderr)
			if strings.Contains(lowErr, "no such container") || strings.Contains(lowErr, "is not running") {
				sb.mu.Lock()
				if sb.containerName == containerName {
					sb.running = false
				}
				sb.mu.Unlock()
			}
			return out, nil
		}
		sb.mu.Lock()
		if sb.containerName == containerName {
			sb.running = false
		}
		sb.mu.Unlock()
		return out, fmt.Errorf("docker exec python sandbox: %w", runErr)
	}
	return out, nil
}

type sandboxContainerInspection struct {
	exists    bool
	running   bool
	image     string
	dataMount string
}

func inspectSandboxContainer(ctx context.Context, name string) sandboxContainerInspection {
	if strings.TrimSpace(name) == "" {
		return sandboxContainerInspection{}
	}
	probeCtx, cancel := context.WithTimeout(ctx, defaultAnalyticsSandboxInspectWait)
	defer cancel()
	const tpl = `{{.State.Running}}|{{.Config.Image}}|{{range .Mounts}}{{if eq .Destination "/data"}}{{.Source}}{{end}}{{end}}`
	out, err := exec.CommandContext(probeCtx, "docker", "inspect", "-f", tpl, name).Output()
	if err != nil {
		return sandboxContainerInspection{}
	}
	parts := strings.SplitN(strings.TrimSpace(string(out)), "|", 3)
	if len(parts) < 3 {
		return sandboxContainerInspection{exists: true}
	}
	return sandboxContainerInspection{
		exists:    true,
		running:   parts[0] == "true",
		image:     strings.TrimSpace(parts[1]),
		dataMount: strings.TrimSpace(parts[2]),
	}
}

func isSandboxContainerCompatible(info sandboxContainerInspection, absSnap string) bool {
	if !info.exists || !info.running {
		return false
	}
	if info.dataMount == "" {
		return false
	}
	return filepath.Clean(info.dataMount) == filepath.Clean(absSnap)
}

func removeSandboxContainer(ctx context.Context, name string) error {
	if strings.TrimSpace(name) == "" {
		return nil
	}
	rmCtx, cancel := context.WithTimeout(ctx, defaultAnalyticsSandboxRemoveWait)
	defer cancel()
	out, err := exec.CommandContext(rmCtx, "docker", "rm", "-f", name).CombinedOutput()
	if err == nil {
		return nil
	}
	low := strings.ToLower(string(out))
	if strings.Contains(low, "no such container") {
		return nil
	}
	return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
}

// scheduleDetachedSandboxCleanup removes a container whose `docker run` timed out or was
// canceled on the CLI side while dockerd may still be finishing creation/start.
func scheduleDetachedSandboxCleanup(name string) {
	if strings.TrimSpace(name) == "" {
		return
	}
	go func() {
		for _, delay := range []time.Duration{0, 3 * time.Second, 8 * time.Second} {
			if delay > 0 {
				time.Sleep(delay)
			}
			ctx, cancel := context.WithTimeout(context.Background(), defaultAnalyticsSandboxRemoveWait)
			info := inspectSandboxContainer(ctx, name)
			if !info.exists {
				cancel()
				return
			}
			// Do not kill a container if it was adopted/is running cleanly? We only call
			// this for containers we are abandoning (timed out / rotated away from).
			err := removeSandboxContainer(ctx, name)
			cancel()
			if err == nil {
				return
			}
		}
	}()
}

func reapLabeledSandboxContainers(sandboxKey string) {
	if strings.TrimSpace(sandboxKey) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), defaultAnalyticsSandboxRemoveWait)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "ps", "-aq",
		"--filter", "label=prismbench.role=analytics_sandbox",
		"--filter", "label=prismbench.sandbox_key="+sandboxKey,
	).Output()
	if err != nil {
		return
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return
	}
	args := append([]string{"rm", "-f"}, ids...)
	_ = exec.CommandContext(ctx, "docker", args...).Run()
}

func (sb *AnalyticsSandbox) markRunningLocked(img string) {
	sb.running = true
	if img != "" {
		sb.resolvedImage = img
	}
	sb.lastUsed = time.Now()
	if !sb.reaperStarted {
		sb.reaperStarted = true
		go sb.idleReaperLoop()
	}
}

func (sb *AnalyticsSandbox) ensureContainerLocked(ctx context.Context) (coldStart bool, img string, err error) {
	sb.touchedDocker = true
	absSnap, err := filepath.Abs(sb.snapshotDir)
	if err != nil {
		absSnap = sb.snapshotDir
	}

	// Always probe the current container name first (even when sb.running == false, e.g.
	// after a hot-reload or if a previous timed-out CLI call finished starting in dockerd).
	info := inspectSandboxContainer(ctx, sb.containerName)
	if isSandboxContainerCompatible(info, absSnap) {
		sb.markRunningLocked(nonEmptyOr(info.image, sb.resolvedImage))
		return false, sb.resolvedImage, nil
	}
	sb.running = false

	// Clean any stale/broken container occupying sb.containerName. If dockerd refuses removal
	// (e.g. a previous start is still wedged inside dockerd), rotate to a fresh container name
	// so the assistant is never permanently blocked on a name conflict.
	if info.exists {
		if rmErr := removeSandboxContainer(ctx, sb.containerName); rmErr != nil {
			log.Printf("assistant analytics sandbox: failed to remove stale container %s (%v); rotating container name", sb.containerName, rmErr)
			scheduleDetachedSandboxCleanup(sb.containerName)
			sb.containerName = sb.baseName + "-" + shortRandHex(4)
		}
	}

	// Pick best locally available image
	img = sb.resolveImageLocked(ctx)
	startTimeout := sb.startTimeout
	if startTimeout <= 0 {
		startTimeout = defaultAnalyticsSandboxStartTimeout
	}

	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			return false, img, fmt.Errorf("start analytics sandbox container (%s): %w", img, ctx.Err())
		}
		targetName := sb.containerName
		runCtx, runCancel := context.WithTimeout(ctx, startTimeout)
		args := []string{
			"run", "-d",
			"--name", targetName,
			"--label", "prismbench.managed=true",
			"--label", "prismbench.role=analytics_sandbox",
			"--label", "prismbench.sandbox_key=" + sb.sandboxKey,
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
		timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded)
		runCancel()

		if runErr == nil {
			sb.markRunningLocked(img)
			return true, img, nil
		}

		outStr := strings.TrimSpace(string(out))
		lowOut := strings.ToLower(outStr)

		// Name conflict: check if the conflicting container actually just became healthy
		// (adopt it!), otherwise schedule cleanup on the stuck name and retry once with a fresh name.
		if strings.Contains(lowOut, "already in use") || strings.Contains(lowOut, "conflict") {
			if existing := inspectSandboxContainer(ctx, targetName); isSandboxContainerCompatible(existing, absSnap) {
				sb.markRunningLocked(nonEmptyOr(existing.image, img))
				return false, sb.resolvedImage, nil
			}
			scheduleDetachedSandboxCleanup(targetName)
			if attempt == 0 {
				sb.containerName = sb.baseName + "-" + shortRandHex(4)
				log.Printf("assistant analytics sandbox: container name %s busy/conflicting, retrying with %s", targetName, sb.containerName)
				continue
			}
		}

		// Timeout or cancellation: docker CLI was killed while dockerd may still finish
		// creating the container in the background. Clean it up asynchronously and rotate
		// away from the potentially wedged name so subsequent retries never hit name conflicts.
		if timedOut || ctx.Err() != nil {
			scheduleDetachedSandboxCleanup(targetName)
			sb.containerName = sb.baseName + "-" + shortRandHex(4)
			if timedOut {
				return false, img, fmt.Errorf("start analytics sandbox container (%s) timed out after %s (host Docker I/O slow)", img, startTimeout)
			}
		}
		return false, img, fmt.Errorf("start analytics sandbox container (%s): %w — %s", img, runErr, outStr)
	}
	return false, img, fmt.Errorf("start analytics sandbox container (%s): exhausted retries", img)
}

func (sb *AnalyticsSandbox) resolveImageLocked(ctx context.Context) string {
	if sb.resolvedImage != "" {
		return sb.resolvedImage
	}
	check := func(candidate string) bool {
		cctx, cancel := context.WithTimeout(ctx, defaultAnalyticsSandboxInspectWait)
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
				ctx, cancel := context.WithTimeout(context.Background(), defaultAnalyticsSandboxRemoveWait)
				_ = removeSandboxContainer(ctx, name)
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
		if tr.Reward != nil {
			rs := strings.ToLower(strings.TrimSpace(tr.Reward.Status))
			switch rs {
			case "pass":
				return "passed"
			case "pending_evaluation":
				return "pending_evaluation"
			case "evaluated":
				return "evaluated"
			case "timeout":
				return "wall_timeout"
			}
			if ps := tr.Reward.PassedState(); ps != nil && *ps {
				return "passed"
			}
		}
		if tr.Runtime != nil && tr.Runtime.TerminationReason == domain.TerminationWallTimeout {
			return "wall_timeout"
		}
		if tr.Runtime != nil && strings.Contains(strings.ToLower(tr.Runtime.TerminationReason), "budget") {
			return "budget_tripped"
		}
		if tr.Reward == nil {
			return "pending_evaluation"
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
	evaluated_trials INTEGER,
	binary_trials INTEGER,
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

CREATE TABLE trial_metrics (
	trial_id TEXT,
	job_id TEXT,
	evaluator_id TEXT,
	metric_name TEXT,
	kind TEXT,
	bool_val INTEGER,
	num_val REAL,
	text_val TEXT,
	unit TEXT,
	direction TEXT,
	baseline REAL,
	is_gate INTEGER
);

CREATE TABLE trial_milestones (
	trial_id TEXT,
	job_id TEXT,
	milestone_id TEXT,
	label TEXT,
	grp TEXT,
	ord INTEGER,
	achieved INTEGER,
	value REAL,
	max_value REAL,
	achieved_at_ms INTEGER
);

CREATE TABLE trial_observations (
	id TEXT PRIMARY KEY,
	trial_id TEXT,
	job_id TEXT,
	source TEXT,
	evaluator_id TEXT,
	judge_id TEXT,
	input_scope TEXT,
	passed INTEGER,
	score REAL,
	rationale TEXT,
	created_at TEXT
);

CREATE TABLE arena_comparisons (
	id TEXT PRIMARY KEY,
	job_id TEXT,
	task_id TEXT,
	mode TEXT,
	judge_kind TEXT,
	judge_id TEXT,
	trial_a_id TEXT,
	trial_b_id TEXT,
	winner TEXT,
	ranking_json TEXT,
	rubric TEXT,
	rationale TEXT,
	created_at TEXT
);

CREATE INDEX idx_trials_job_id ON trials(job_id);
CREATE INDEX idx_trials_benchmark ON trials(benchmark);
CREATE INDEX idx_trials_model_harness ON trials(model, harness);
CREATE INDEX idx_trial_metrics_job_name ON trial_metrics(job_id, metric_name);
CREATE INDEX idx_trial_metrics_trial_id ON trial_metrics(trial_id);
CREATE INDEX idx_trial_milestones_job_id ON trial_milestones(job_id);
CREATE INDEX idx_trial_milestones_trial_id ON trial_milestones(trial_id);
CREATE INDEX idx_trial_observations_job_id ON trial_observations(job_id);
CREATE INDEX idx_trial_observations_trial_id ON trial_observations(trial_id);
CREATE INDEX idx_arena_comparisons_job_id ON arena_comparisons(job_id);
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


def _map_nullable_bool(series):
    """Map SQLite nullable 0/1 integer column to True/False/NaN without turning NULL into True."""
    return series.map({1: True, 0: False, 1.0: True, 0.0: False})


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
    """Load flattened trials table as DataFrame with parsed benchmark_tags, harness_params, axes, and nullable bool passed."""
    if job_ids:
        placeholders = ",".join("?" for _ in job_ids)
        df = query_sql(f"SELECT * FROM trials WHERE job_id IN ({placeholders})", tuple(job_ids))
    else:
        df = query_sql("SELECT * FROM trials")
    if hasattr(df, "assign") and len(df) > 0:
        df["passed"] = _map_nullable_bool(df["passed"])
        df["benchmark_tags"] = df["benchmark_tags_json"].apply(lambda s: json.loads(s) if s else [])
        df["harness_params"] = df["harness_params_json"].apply(lambda s: json.loads(s) if s else {})
        df["axes"] = df["axes_json"].apply(lambda s: json.loads(s) if s else {})
    elif hasattr(df, "assign"):
        df["passed"] = df["passed"].astype("object")
        df["benchmark_tags"] = []
        df["harness_params"] = []
        df["axes"] = []
    return df


def load_metrics(job_ids=None):
    """Load normalized trial_metrics table (bool_val, num_val, text_val, unit, direction, baseline, is_gate)."""
    if job_ids:
        placeholders = ",".join("?" for _ in job_ids)
        df = query_sql(f"SELECT * FROM trial_metrics WHERE job_id IN ({placeholders})", tuple(job_ids))
    else:
        df = query_sql("SELECT * FROM trial_metrics")
    if hasattr(df, "assign") and len(df) > 0:
        df["bool_val"] = _map_nullable_bool(df["bool_val"])
        df["is_gate"] = df["is_gate"].astype(bool)
    elif hasattr(df, "assign"):
        df["bool_val"] = df["bool_val"].astype("object")
        df["is_gate"] = df["is_gate"].astype(bool)
    return df


def load_milestones(job_ids=None):
    """Load normalized trial_milestones table (milestone_id, label, grp, ord, achieved, value, max_value, achieved_at_ms)."""
    if job_ids:
        placeholders = ",".join("?" for _ in job_ids)
        df = query_sql(f"SELECT * FROM trial_milestones WHERE job_id IN ({placeholders})", tuple(job_ids))
    else:
        df = query_sql("SELECT * FROM trial_milestones")
    if hasattr(df, "assign"):
        df["achieved"] = df["achieved"].astype(bool)
    return df


def load_observations(job_ids=None):
    """Load trial_observations ledger (script, llm, human judgments with nullable passed & score)."""
    if job_ids:
        placeholders = ",".join("?" for _ in job_ids)
        df = query_sql(f"SELECT * FROM trial_observations WHERE job_id IN ({placeholders})", tuple(job_ids))
    else:
        df = query_sql("SELECT * FROM trial_observations")
    if hasattr(df, "assign") and len(df) > 0:
        df["passed"] = _map_nullable_bool(df["passed"])
    elif hasattr(df, "assign"):
        df["passed"] = df["passed"].astype("object")
    return df


def load_comparisons(job_ids=None):
    """Load arena_comparisons table with parsed 'ranking' list."""
    if job_ids:
        placeholders = ",".join("?" for _ in job_ids)
        df = query_sql(f"SELECT * FROM arena_comparisons WHERE job_id IN ({placeholders})", tuple(job_ids))
    else:
        df = query_sql("SELECT * FROM arena_comparisons")
    if hasattr(df, "assign") and len(df) > 0:
        df["ranking"] = df["ranking_json"].apply(lambda s: json.loads(s) if s else [])
    elif hasattr(df, "assign"):
        df["ranking"] = []
    return df
`
