package store

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

// ArtifactStore manages immutable lockfiles, per-attempt event logs, state/spec snapshots,
// and reward files on disk using the v2 per-attempt layout:
//
//	<rootDir>/
//	  <job_id>/
//	    experiment.yaml
//	    manifest.lock.json
//	    attempts/
//	      <attempt_id>/
//	        events.jsonl
//	        state.<slice_no>.json
//	        spec.json
//	        reward.json
//	        workspace/
//	        deliverables/
type ArtifactStore struct {
	rootDir string
	mu      sync.Mutex
}

// NewArtifactStore creates an ArtifactStore rooted at rootDir (typically "<dataDir>/runs").
func NewArtifactStore(rootDir string) (*ArtifactStore, error) {
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		return nil, fmt.Errorf("create artifact root %q: %w", rootDir, err)
	}
	return &ArtifactStore{rootDir: rootDir}, nil
}

// RootDir returns the root directory of the artifact store.
func (a *ArtifactStore) RootDir() string {
	return a.rootDir
}

// JobDir returns the directory for a given job.
func (a *ArtifactStore) JobDir(jobID string) string {
	return filepath.Join(a.rootDir, jobID)
}

// AttemptDir returns the per-attempt artifact directory: <rootDir>/<jobID>/attempts/<attemptID>.
func (a *ArtifactStore) AttemptDir(jobID, attemptID string) string {
	return filepath.Join(a.rootDir, jobID, "attempts", attemptID)
}

// EventsPath returns the unified flat TraceEvent JSONL log path for an attempt.
func (a *ArtifactStore) EventsPath(jobID, attemptID string) string {
	return filepath.Join(a.AttemptDir(jobID, attemptID), "events.jsonl")
}

// SliceStatePath returns the immutable per-slice state snapshot path for an attempt
// (<attemptDir>/state.<slice_no>.json).
func (a *ArtifactStore) SliceStatePath(jobID, attemptID string, sliceNo int) string {
	return filepath.Join(a.AttemptDir(jobID, attemptID), fmt.Sprintf("state.%d.json", sliceNo))
}

// SpecPath returns the self-contained shim spec path for an attempt (<attemptDir>/spec.json).
func (a *ArtifactStore) SpecPath(jobID, attemptID string) string {
	return filepath.Join(a.AttemptDir(jobID, attemptID), "spec.json")
}

// RewardPath returns the reward snapshot path for an attempt (<attemptDir>/reward.json).
func (a *ArtifactStore) RewardPath(jobID, attemptID string) string {
	return filepath.Join(a.AttemptDir(jobID, attemptID), "reward.json")
}

// WorkspaceDir returns the workspace directory for an attempt (<attemptDir>/workspace).
func (a *ArtifactStore) WorkspaceDir(jobID, attemptID string) string {
	return filepath.Join(a.AttemptDir(jobID, attemptID), "workspace")
}

// DeliverablesDir returns the deliverables directory for an attempt (<attemptDir>/deliverables).
func (a *ArtifactStore) DeliverablesDir(jobID, attemptID string) string {
	return filepath.Join(a.AttemptDir(jobID, attemptID), "deliverables")
}

// RemoveAttemptDir completely removes an attempt's artifact directory (workspace, harness-state,
// logs, events, etc.), falling back to a scoped ephemeral Docker cleanup on Linux if root-owned
// container files prevent direct host removal.
func (a *ArtifactStore) RemoveAttemptDir(jobID, attemptID string) error {
	return a.removeManagedDir(a.AttemptDir(jobID, attemptID))
}

// RemoveJobDir completely removes a job's artifact directory under rootDir.
func (a *ArtifactStore) RemoveJobDir(jobID string) error {
	return a.removeManagedDir(a.JobDir(jobID))
}

func (a *ArtifactStore) removeManagedDir(dir string) error {
	if a == nil || strings.TrimSpace(dir) == "" {
		return nil
	}
	if _, statErr := os.Stat(dir); os.IsNotExist(statErr) {
		return nil
	}
	err := os.RemoveAll(dir)
	if err == nil {
		return nil
	}
	if _, statErr := os.Stat(dir); os.IsNotExist(statErr) {
		return nil
	}

	// Containment guard before invoking Docker root cleanup: target must be strictly inside rootDir.
	absRoot, rErr := filepath.Abs(a.rootDir)
	absDir, dErr := filepath.Abs(dir)
	if rErr != nil || dErr != nil {
		return fmt.Errorf("remove artifact dir %q: %w", dir, err)
	}
	rel, relErr := filepath.Rel(absRoot, absDir)
	if relErr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("refusing container cleanup outside artifact root %q: %w", dir, err)
	}

	if dockerErr := cleanDirViaDocker(absDir); dockerErr == nil {
		if retryErr := os.RemoveAll(absDir); retryErr == nil {
			return nil
		}
		if _, statErr := os.Stat(absDir); os.IsNotExist(statErr) {
			return nil
		}
	}
	return fmt.Errorf("remove artifact dir %q (likely root-owned container files): %w", dir, err)
}

var cleanupHelperImages = []string{
	"alpine:3.20",
	"alpine:latest",
	"busybox:latest",
	"debian:bookworm-slim",
	"ubuntu:latest",
	"prismbench/ctf-scoreboard:local",
}

func cleanDirViaDocker(absDir string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	helper := ""
	for _, img := range cleanupHelperImages {
		if exec.CommandContext(ctx, "docker", "image", "inspect", img).Run() == nil {
			helper = img
			break
		}
	}
	if helper == "" {
		return fmt.Errorf("no local docker helper image available for root-owned artifact cleanup")
	}
	cmd := exec.CommandContext(ctx, "docker", "run", "--rm",
		"-v", absDir+":/cleanup",
		"--entrypoint", "sh",
		helper, "-c", "rm -rf /cleanup/* /cleanup/.[!.]* /cleanup/..?*")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker cleanup %s: %w (%s)", absDir, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// AppendComparisonJSONL appends a single Arena comparison record to
// `<dataDir>/jobs/<jobID>/comparisons.jsonl` for durable audit & export.
func (a *ArtifactStore) AppendComparisonJSONL(jobID string, cmp domain.Comparison) error {
	dataDir := filepath.Dir(a.rootDir)
	dir := filepath.Join(dataDir, "jobs", jobID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, "comparisons.jsonl")
	line, err := json.Marshal(cmp)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	a.mu.Lock()
	defer a.mu.Unlock()

	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(line)
	return err
}

// WriteJobArtifacts persists experiment.yaml (if present) and manifest.lock.json for a job.
func (a *ArtifactStore) WriteJobArtifacts(jobID string, experimentYAML string, manifest *domain.ManifestLock) error {
	dir := a.JobDir(jobID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if experimentYAML != "" {
		if err := os.WriteFile(filepath.Join(dir, "experiment.yaml"), []byte(experimentYAML), 0o644); err != nil {
			return err
		}
	}
	if manifest != nil {
		b, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "manifest.lock.json"), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// ReadManifestLock reads manifest.lock.json for a job.
func (a *ArtifactStore) ReadManifestLock(jobID string) (*domain.ManifestLock, error) {
	b, err := os.ReadFile(filepath.Join(a.JobDir(jobID), "manifest.lock.json"))
	if err != nil {
		return nil, err
	}
	var m domain.ManifestLock
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// WriteReward atomically writes reward.json into the attempt's artifact directory.
func (a *ArtifactStore) WriteReward(jobID, attemptID string, reward *domain.Reward) error {
	if reward == nil {
		return nil
	}
	dir := a.AttemptDir(jobID, attemptID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(reward, "", "  ")
	if err != nil {
		return err
	}
	target := filepath.Join(dir, "reward.json")
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

// ReadReward reads reward.json from an attempt's artifact directory.
func (a *ArtifactStore) ReadReward(jobID, attemptID string) (*domain.Reward, error) {
	b, err := os.ReadFile(a.RewardPath(jobID, attemptID))
	if err != nil {
		return nil, err
	}
	var rw domain.Reward
	if err := json.Unmarshal(b, &rw); err != nil {
		return nil, err
	}
	return &rw, nil
}

// ReadAttemptEvents reads flat domain.TraceEvent entries with Seq > afterSeq from
// `<rootDir>/<jobID>/attempts/<attemptID>/events.jsonl` using a lossless reader safe for >200KB lines.
// Returns an empty slice (nil error) if events.jsonl does not exist yet.
func (a *ArtifactStore) ReadAttemptEvents(jobID, attemptID string, afterSeq int64) ([]domain.TraceEvent, error) {
	return ReadAttemptEventsFromPath(a.EventsPath(jobID, attemptID), afterSeq)
}

// ReadAttemptEventsFromPath reads all flat domain.TraceEvent lines with Seq > afterSeq
// from the given events.jsonl path using an unbounded line reader (safe for >200KB payloads).
func ReadAttemptEventsFromPath(path string, afterSeq int64) ([]domain.TraceEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []domain.TraceEvent{}, nil
		}
		return nil, err
	}
	defer f.Close()

	out := []domain.TraceEvent{}
	reader := bufio.NewReaderSize(f, 256*1024)
	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var ev domain.TraceEvent
			if uErr := json.Unmarshal(trimmed, &ev); uErr == nil {
				if afterSeq <= 0 || ev.Seq > afterSeq {
					out = append(out, ev)
				}
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return out, readErr
		}
	}
	return out, nil
}

// ReadAttemptEventsFromOffset incrementally reads complete newline-terminated TraceEvent lines
// starting at byte offset in path. It only advances nextOffset past complete '\n'-terminated
// lines so partially flushed concurrent writes from prism-shim are never skipped or corrupted.
func ReadAttemptEventsFromOffset(path string, offset int64) ([]domain.TraceEvent, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []domain.TraceEvent{}, offset, nil
		}
		return nil, offset, err
	}
	defer f.Close()

	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, offset, err
		}
	}

	out := []domain.TraceEvent{}
	nextOffset := offset
	reader := bufio.NewReaderSize(f, 256*1024)
	for {
		line, readErr := reader.ReadBytes('\n')
		if readErr != nil {
			if readErr == io.EOF {
				// Do NOT advance nextOffset past an incomplete trailing line without '\n'.
				break
			}
			return out, nextOffset, readErr
		}
		nextOffset += int64(len(line))
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var ev domain.TraceEvent
		if uErr := json.Unmarshal(trimmed, &ev); uErr == nil {
			out = append(out, ev)
		}
	}
	return out, nextOffset, nil
}

// ExportATIF converts a Trial and its chronological telemetry into a
// Harbor-compatible ATIF (Agent Trajectory Interchange Format) trajectory.json document.
func ExportATIF(trial *domain.Trial, traces []domain.TraceEvent) *domain.ATIFTrajectory {
	steps := make([]domain.ATIFStep, 0, len(traces))
	for i, ev := range traces {
		step := domain.ATIFStep{
			StepID:    i + 1,
			Timestamp: ev.TS,
			Stream:    ev.Stream,
		}
		switch ev.Stream {
		case domain.StreamLLM:
			step.Source = "agent"
			if msg, ok := ev.Response["text"].(string); ok && msg != "" {
				step.Message = msg
			} else if msg, ok := ev.ResponsePreview["text"].(string); ok {
				step.Message = msg
			} else if ev.StopReason != "" {
				step.Message = fmt.Sprintf("LLM turn %d (%s)", ev.Turn, ev.StopReason)
			}
			for _, tc := range ev.ToolCalls {
				args := tc.Arguments
				if args == "" {
					args = tc.ArgumentsPreview
				}
				step.ToolCalls = append(step.ToolCalls, map[string]any{
					"tool_call_id":  tc.ID,
					"function_name": tc.Name,
					"arguments":     args,
				})
			}
			step.Metrics = map[string]any{
				"turn":             ev.Turn,
				"ttft_ms":          ev.TTFTMS,
				"duration_ms":      ev.DurationMS,
				"input_tokens":     ev.InputTokens,
				"output_tokens":    ev.OutputTokens,
				"cached_tokens":    ev.CachedTokens,
				"cost_usd":         ev.CostUSD,
				"stop_reason":      ev.StopReason,
				"prompt_mutations": ev.PromptMutations,
				"stripped_tools":   ev.StrippedTools,
			}
		case domain.StreamTool:
			step.Source = "tool"
			step.Message = fmt.Sprintf("%s %v", ev.Cmd, ev.Args)
			obs := map[string]any{
				"pod":            ev.Pod,
				"cmd":            ev.Cmd,
				"args":           ev.Args,
				"stdout_preview": ev.StdoutPreview,
				"stderr_preview": ev.StderrPreview,
				"timed_out":      ev.TimedOut,
				"self_healed":    ev.SelfHealed,
			}
			if ev.ExitCode != nil {
				obs["exit_code"] = *ev.ExitCode
			}
			step.Observation = obs
			step.Metrics = map[string]any{
				"duration_ms":   ev.DurationMS,
				"cold_start_ms": ev.ColdStartMS,
			}
		case domain.StreamNet:
			step.Source = "network"
			step.Message = fmt.Sprintf("%s %s [%s]", ev.Method, ev.URL, ev.Action)
			step.Observation = map[string]any{
				"mode":        ev.Mode,
				"method":      ev.Method,
				"url":         ev.URL,
				"domain":      ev.Domain,
				"query":       ev.Query,
				"action":      ev.Action,
				"status_code": ev.StatusCode,
				"cache_hit":   ev.CacheHit,
				"bytes":       ev.Bytes,
			}
			step.Metrics = map[string]any{
				"duration_ms": ev.DurationMS,
			}
		default:
			step.Source = ev.Stream
			step.Metrics = map[string]any{"duration_ms": ev.DurationMS}
		}
		if len(ev.Extra) > 0 {
			step.Extra = ev.Extra
		}
		steps = append(steps, step)
	}

	finalMetrics := map[string]any{
		"turns":               trial.Turns,
		"total_input_tokens":  trial.InputTokens,
		"total_output_tokens": trial.OutputTokens,
		"total_cached_tokens": trial.CachedTokens,
		"total_cost_usd":      trial.CostUSD,
		"duration_ms":         trial.DurationMS,
		"tool_calls":          trial.ToolCalls,
		"net_requests":        trial.NetRequests,
	}
	if trial.Reward != nil {
		finalMetrics["passed"] = trial.Reward.Passed
		finalMetrics["score"] = trial.Reward.Score
		finalMetrics["reward"] = trial.Reward
	}

	meta := map[string]any{
		"job_id":           trial.JobID,
		"group_key":        trial.GroupKey,
		"repeat_index":     trial.RepeatIndex,
		"resolved_digests": trial.ResolvedDigests,
		"prismbench_atif":  true,
	}
	if trial.ActiveAttemptID != "" {
		meta["attempt_id"] = trial.ActiveAttemptID
	}

	return &domain.ATIFTrajectory{
		SchemaVersion: "ATIF-v1.2",
		SessionID:     trial.ID,
		Agent: map[string]any{
			"name":    trial.Axes[domain.AssetKindHarness],
			"version": trial.ResolvedDigests[domain.AssetKindHarness],
		},
		Model:        trial.Axes[domain.AssetKindModel],
		Axes:         trial.Axes,
		Metadata:     meta,
		Steps:        steps,
		FinalMetrics: finalMetrics,
	}
}
