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
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

// ArtifactStore manages immutable lockfiles, three-stream JSONL traces, and reward files on disk:
//
//	<rootDir>/
//	  <job_id>/
//	    experiment.yaml
//	    manifest.lock.json
//	    trials/
//	      <trial_id>/
//	        llm_trace.jsonl
//	        tool_trace.jsonl
//	        net_trace.jsonl
//	        reward.json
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

// TrialDir returns the directory for a given trial inside a job.
func (a *ArtifactStore) TrialDir(jobID, trialID string) string {
	return filepath.Join(a.rootDir, jobID, "trials", trialID)
}

// RemoveTrialDir completely removes a trial's artifact directory (workspace, harness-state,
// logs, traces, etc.). When host os.RemoveAll fails on Linux due to root-owned files written
// by Docker containers, it falls back to a scoped ephemeral container cleanup before retrying
// os.RemoveAll so retried trials NEVER inherit stale workspace files (such as an old flag.txt).
func (a *ArtifactStore) RemoveTrialDir(jobID, trialID string) error {
	return a.removeManagedDir(a.TrialDir(jobID, trialID))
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

// AppendTraceEvent appends a TraceEvent to its stream-specific JSONL file
// (llm_trace.jsonl, tool_trace.jsonl, net_trace.jsonl, or <stream>_trace.jsonl).
func (a *ArtifactStore) AppendTraceEvent(jobID, trialID string, ev domain.TraceEvent) error {
	dir := a.TrialDir(jobID, trialID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	stream := ev.Stream
	if stream == "" {
		stream = domain.StreamLLM
	}
	fileName := fmt.Sprintf("%s_trace.jsonl", stream)
	path := filepath.Join(dir, fileName)

	line, err := json.Marshal(ev)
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

// WriteReward writes reward.json to the trial's artifact directory.
func (a *ArtifactStore) WriteReward(jobID, trialID string, reward *domain.Reward) error {
	if reward == nil {
		return nil
	}
	dir := a.TrialDir(jobID, trialID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(reward, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "reward.json"), b, 0o644)
}

// ReadReward reads reward.json from a trial's artifact directory.
func (a *ArtifactStore) ReadReward(jobID, trialID string) (*domain.Reward, error) {
	b, err := os.ReadFile(filepath.Join(a.TrialDir(jobID, trialID), "reward.json"))
	if err != nil {
		return nil, err
	}
	var rw domain.Reward
	if err := json.Unmarshal(b, &rw); err != nil {
		return nil, err
	}
	return &rw, nil
}

// ReadMergedTraces reads llm_trace.jsonl, tool_trace.jsonl, and net_trace.jsonl (plus any
// future *_trace.jsonl files) for a trial, returning them merged and sorted chronologically.
func (a *ArtifactStore) ReadMergedTraces(jobID, trialID string) ([]domain.TraceEvent, error) {
	dir := a.TrialDir(jobID, trialID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []domain.TraceEvent{}, nil
		}
		return nil, err
	}

	var events []domain.TraceEvent
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if filepath.Ext(name) != ".jsonl" {
			continue
		}
		evList, err := readJSONLFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		events = append(events, evList...)
	}

	sort.SliceStable(events, func(i, j int) bool {
		if !events[i].TS.Equal(events[j].TS) {
			return events[i].TS.Before(events[j].TS)
		}
		if events[i].Seq != events[j].Seq {
			return events[i].Seq < events[j].Seq
		}
		return events[i].Stream < events[j].Stream
	})

	if events == nil {
		events = []domain.TraceEvent{}
	}
	return events, nil
}

func readJSONLFile(path string) ([]domain.TraceEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var out []domain.TraceEvent
	reader := bufio.NewReaderSize(f, 256*1024)
	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var ev domain.TraceEvent
			if err := json.Unmarshal(trimmed, &ev); err == nil {
				out = append(out, ev)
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

// ExportATIF converts a Trial and its merged three-stream telemetry into a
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
				"turn":            ev.Turn,
				"ttft_ms":         ev.TTFTMS,
				"duration_ms":     ev.DurationMS,
				"input_tokens":    ev.InputTokens,
				"output_tokens":   ev.OutputTokens,
				"cached_tokens":   ev.CachedTokens,
				"cost_usd":        ev.CostUSD,
				"stop_reason":     ev.StopReason,
				"prompt_mutations": ev.PromptMutations,
				"stripped_tools":  ev.StrippedTools,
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
		"turns":                 trial.Turns,
		"total_input_tokens":    trial.InputTokens,
		"total_output_tokens":   trial.OutputTokens,
		"total_cached_tokens":   trial.CachedTokens,
		"total_cost_usd":        trial.CostUSD,
		"duration_ms":           trial.DurationMS,
		"tool_calls":          trial.ToolCalls,
		"net_requests":        trial.NetRequests,
	}
	if trial.Reward != nil {
		finalMetrics["passed"] = trial.Reward.Passed
		finalMetrics["score"] = trial.Reward.Score
		finalMetrics["reward"] = trial.Reward
	}

	return &domain.ATIFTrajectory{
		SchemaVersion: "ATIF-v1.2",
		SessionID:     trial.ID,
		Agent: map[string]any{
			"name":    trial.Axes[domain.AssetKindHarness],
			"version": trial.ResolvedDigests[domain.AssetKindHarness],
		},
		Model: trial.Axes[domain.AssetKindModel],
		Axes:  trial.Axes,
		Metadata: map[string]any{
			"job_id":           trial.JobID,
			"group_key":        trial.GroupKey,
			"repeat_index":     trial.RepeatIndex,
			"resolved_digests": trial.ResolvedDigests,
			"prismbench_atif":  true,
		},
		Steps:        steps,
		FinalMetrics: finalMetrics,
	}
}
