package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/analytics"
	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/store"
)

const exportSchemaVersion = "prismbench.export.v1"

type jobExportBundle struct {
	Job          *domain.Job
	Manifest     *domain.ManifestLock
	Trials       []domain.Trial
	Ablation     *domain.AblationReport
	Leaderboard  *domain.ArenaLeaderboard
	Observations []domain.Observation
	Comparisons  []domain.Comparison
	Deliverables []domain.Deliverable
	ExportedAt   time.Time
}

func (s *Server) collectJobExportBundle(ctx context.Context, jobID string) (*jobExportBundle, int, error) {
	job, err := s.store.GetJob(ctx, jobID)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if job == nil {
		return nil, http.StatusNotFound, fmt.Errorf("job %q not found", jobID)
	}

	trials, err := s.store.ListTrialsByJob(ctx, jobID)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}

	manifest := job.Manifest
	if manifest == nil && s.artifacts != nil {
		if m, mErr := s.artifacts.ReadManifestLock(jobID); mErr == nil {
			manifest = m
		}
	}
	observations, err := s.store.ListObservationsByJob(ctx, jobID)
	if err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("list observations: %w", err)
	}
	comparisons, err := s.store.ListComparisonsByJob(ctx, jobID)
	if err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("list comparisons: %w", err)
	}
	deliverables, err := s.store.ListDeliverablesByJob(ctx, jobID)
	if err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("list deliverables: %w", err)
	}
	ablation := analytics.ComputeAblation(job, trials, comparisons, nil)
	leaderboard := analytics.ComputeArenaLeaderboard(jobID, trials, comparisons)

	return &jobExportBundle{
		Job:          job,
		Manifest:     manifest,
		Trials:       trials,
		Ablation:     ablation,
		Leaderboard:  leaderboard,
		Observations: observations,
		Comparisons:  comparisons,
		Deliverables: deliverables,
		ExportedAt:   time.Now().UTC(),
	}, http.StatusOK, nil
}

func (s *Server) buildJobExportZIPBytes(b *jobExportBundle) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	var files []string

	addZipBytes := func(name string, data []byte) error {
		fw, err := zw.Create(name)
		if err != nil {
			return err
		}
		if _, err := fw.Write(data); err != nil {
			return err
		}
		files = append(files, name)
		return nil
	}
	addZipJSON := func(name string, v any) error {
		data, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		data = append(data, '\n')
		return addZipBytes(name, data)
	}

	if err := addZipJSON("job.json", b.Job); err != nil {
		return nil, err
	}
	if b.Manifest != nil {
		if err := addZipJSON("manifest.lock.json", b.Manifest); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(b.Job.ExperimentYAML) != "" {
		if err := addZipBytes("experiment.yaml", []byte(b.Job.ExperimentYAML)); err != nil {
			return nil, err
		}
	}

	csvBytes, err := buildTrialsCSV(b.Trials)
	if err != nil {
		return nil, err
	}
	if err := addZipBytes("trials.csv", csvBytes); err != nil {
		return nil, err
	}

	trialsJSONL, err := marshalJSONLines(b.Trials)
	if err != nil {
		return nil, err
	}
	if err := addZipBytes("trials.jsonl", trialsJSONL); err != nil {
		return nil, err
	}

	if err := addZipJSON("ablation.json", b.Ablation); err != nil {
		return nil, err
	}
	if err := addZipJSON("arena_leaderboard.json", b.Leaderboard); err != nil {
		return nil, err
	}

	obsJSONL, err := marshalJSONLines(b.Observations)
	if err != nil {
		return nil, err
	}
	if err := addZipBytes("observations.jsonl", obsJSONL); err != nil {
		return nil, err
	}

	cmpJSONL, err := marshalJSONLines(b.Comparisons)
	if err != nil {
		return nil, err
	}
	if err := addZipBytes("comparisons.jsonl", cmpJSONL); err != nil {
		return nil, err
	}

	dlvJSONL, err := marshalJSONLines(b.Deliverables)
	if err != nil {
		return nil, err
	}
	if err := addZipBytes("deliverables.jsonl", dlvJSONL); err != nil {
		return nil, err
	}

	// Export per-trial active-attempt events.jsonl + compatibility split {llm,tool,net}_trace.jsonl + reward.json.
	for _, tr := range b.Trials {
		attemptDir := tr.ArtifactDir
		if attemptDir == "" && s.artifacts != nil && tr.ActiveAttemptID != "" {
			attemptDir = s.artifacts.AttemptDir(b.Job.ID, tr.ActiveAttemptID)
		}
		if err := addTrialTracesToZip(addZipBytes, "traces/"+tr.ID, attemptDir, tr.Reward); err != nil {
			return nil, err
		}
	}

	// Add schema.json listing all exported files (including itself)
	schemaFiles := append([]string{"schema.json"}, files...)
	schemaDoc := map[string]any{
		"schema_version": exportSchemaVersion,
		"job_id":         b.Job.ID,
		"exported_at":    b.ExportedAt.Format(time.RFC3339Nano),
		"files":          schemaFiles,
	}
	if err := addZipJSON("schema.json", schemaDoc); err != nil {
		return nil, err
	}

	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("close zip archive: %w", err)
	}
	return buf.Bytes(), nil
}

func (s *Server) handleExportJob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	jobID := strings.TrimSpace(r.PathValue("id"))
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "zip"
	}
	if format != "zip" && format != "csv" && format != "json" {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unsupported export format %q (expected zip, csv, or json)", format))
		return
	}

	safeJobID := sanitizeFilenameSegment(jobID)

	if format == "csv" {
		job, err := s.store.GetJob(ctx, jobID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if job == nil {
			writeError(w, http.StatusNotFound, fmt.Sprintf("job %q not found", jobID))
			return
		}
		trials, err := s.store.ListTrialsByJob(ctx, jobID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		csvBytes, err := buildTrialsCSV(trials)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "build trials csv: "+err.Error())
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-trials.csv"`, safeJobID))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(csvBytes)
		return
	}

	bundle, statusCode, err := s.collectJobExportBundle(ctx, jobID)
	if err != nil {
		writeError(w, statusCode, err.Error())
		return
	}

	if format == "json" {
		snapshot := map[string]any{
			"schema_version":    exportSchemaVersion,
			"exported_at":       bundle.ExportedAt.Format(time.RFC3339Nano),
			"job":               bundle.Job,
			"manifest":          bundle.Manifest,
			"trials":            bundle.Trials,
			"ablation":          bundle.Ablation,
			"arena_leaderboard": bundle.Leaderboard,
			"observations":      bundle.Observations,
			"comparisons":       bundle.Comparisons,
			"deliverables":      bundle.Deliverables,
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-export.json"`, safeJobID))
		w.WriteHeader(http.StatusOK)
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(snapshot)
		return
	}

	zipBytes, err := s.buildJobExportZIPBytes(bundle)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-export.zip"`, safeJobID))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(zipBytes)
}

func buildTrialsCSV(trials []domain.Trial) ([]byte, error) {
	axisSet := map[string]bool{}
	metricSet := map[string]bool{}
	for _, tr := range trials {
		for k := range tr.Axes {
			axisSet[k] = true
		}
		if tr.Reward != nil {
			for k := range tr.Reward.Metrics {
				metricSet[k] = true
			}
		}
	}
	axes := make([]string, 0, len(axisSet))
	for k := range axisSet {
		axes = append(axes, k)
	}
	sort.Strings(axes)

	metricKeys := make([]string, 0, len(metricSet))
	for k := range metricSet {
		metricKeys = append(metricKeys, k)
	}
	sort.Strings(metricKeys)

	headers := []string{"trial_id", "job_id", "group_key", "repeat_index"}
	for _, ax := range axes {
		headers = append(headers, "axis."+ax)
	}
	headers = append(headers,
		"model_slots_json",
		"mounted_json",
		"status",
		"passed",
		"score",
		"reward_status",
	)
	for _, mk := range metricKeys {
		headers = append(headers, "metric."+mk)
	}
	headers = append(headers,
		"turns",
		"input_tokens",
		"output_tokens",
		"cached_tokens",
		"cache_hit_rate",
		"cost_native",
		"currency",
		"duration_ms",
		"avg_ttft_ms",
		"tps",
		"tool_calls",
		"net_requests",
		"started_at",
		"finished_at",
		"error",
	)

	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	if err := cw.Write(headers); err != nil {
		return nil, err
	}

	for _, tr := range trials {
		row := make([]string, 0, len(headers))
		row = append(row, tr.ID, tr.JobID, tr.GroupKey, strconv.Itoa(tr.RepeatIndex))
		for _, ax := range axes {
			row = append(row, tr.Axes[ax])
		}

		slotsJSON := "{}"
		if len(tr.ModelSlots) > 0 {
			if b, err := json.Marshal(tr.ModelSlots); err == nil {
				slotsJSON = string(b)
			}
		}
		mountedJSON := "{}"
		if len(tr.Mounted) > 0 {
			if b, err := json.Marshal(tr.Mounted); err == nil {
				mountedJSON = string(b)
			}
		}

		passedStr := ""
		scoreStr := "0"
		rewardStatus := ""
		if tr.Reward != nil {
			if ps := tr.Reward.PassedState(); ps != nil {
				passedStr = strconv.FormatBool(*ps)
			}
			scoreStr = strconv.FormatFloat(tr.Reward.Score, 'f', -1, 64)
			rewardStatus = tr.Reward.Status
		}

		cacheHitRate := 0.0
		if tr.InputTokens > 0 {
			cacheHitRate = math.Round((float64(tr.CachedTokens)/float64(tr.InputTokens))*10000) / 10000
		}

		startedAt := ""
		if tr.StartedAt != nil && !tr.StartedAt.IsZero() {
			startedAt = tr.StartedAt.UTC().Format(time.RFC3339Nano)
		}
		finishedAt := ""
		if tr.FinishedAt != nil && !tr.FinishedAt.IsZero() {
			finishedAt = tr.FinishedAt.UTC().Format(time.RFC3339Nano)
		}

		row = append(row,
			slotsJSON,
			mountedJSON,
			tr.Status,
			passedStr,
			scoreStr,
			rewardStatus,
		)
		for _, mk := range metricKeys {
			val := ""
			if tr.Reward != nil {
				if mv, ok := tr.Reward.Metrics[mk]; ok {
					val = formatMetricCSVValue(mv)
				}
			}
			row = append(row, val)
		}
		row = append(row,
			strconv.Itoa(tr.Turns),
			strconv.Itoa(tr.InputTokens),
			strconv.Itoa(tr.OutputTokens),
			strconv.Itoa(tr.CachedTokens),
			strconv.FormatFloat(cacheHitRate, 'f', -1, 64),
			strconv.FormatFloat(tr.CostNative, 'f', -1, 64),
			tr.Currency,
			strconv.FormatInt(tr.DurationMS, 10),
			strconv.FormatFloat(tr.AvgTTFTMS, 'f', -1, 64),
			strconv.FormatFloat(tr.TPS, 'f', -1, 64),
			strconv.Itoa(tr.ToolCalls),
			strconv.Itoa(tr.NetRequests),
			startedAt,
			finishedAt,
			tr.Error,
		)
		if err := cw.Write(row); err != nil {
			return nil, err
		}
	}

	cw.Flush()
	if err := cw.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func formatMetricCSVValue(mv domain.MetricValue) string {
	switch {
	case mv.Bool != nil:
		return strconv.FormatBool(*mv.Bool)
	case mv.Number != nil:
		return strconv.FormatFloat(*mv.Number, 'f', -1, 64)
	default:
		return mv.Text
	}
}

func marshalJSONLines[T any](items []T) ([]byte, error) {
	var buf bytes.Buffer
	for _, item := range items {
		b, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

func sanitizeFilenameSegment(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return "job"
	}
	return out
}

// addTrialTracesToZip writes events.jsonl plus synthesized compatibility split streams
// (llm_trace.jsonl, tool_trace.jsonl, net_trace.jsonl) and reward.json into the ZIP
// under prefix (e.g. "traces/<trial_id>").
func addTrialTracesToZip(add func(name string, data []byte) error, prefix, attemptDir string, reward *domain.Reward) error {
	if attemptDir != "" {
		eventsPath := filepath.Join(attemptDir, "events.jsonl")
		if rawEvents, err := os.ReadFile(eventsPath); err == nil {
			if err := add(prefix+"/events.jsonl", rawEvents); err != nil {
				return err
			}
			if evs, pErr := store.ReadAttemptEventsFromPath(eventsPath, 0); pErr == nil && len(evs) > 0 {
				var llmEvs, toolEvs, netEvs []domain.TraceEvent
				for _, ev := range evs {
					switch ev.Stream {
					case domain.StreamLLM:
						llmEvs = append(llmEvs, ev)
					case domain.StreamTool:
						toolEvs = append(toolEvs, ev)
					case domain.StreamNet:
						netEvs = append(netEvs, ev)
					}
				}
				if len(llmEvs) > 0 {
					if b, err := marshalJSONLines(llmEvs); err == nil {
						if err := add(prefix+"/llm_trace.jsonl", b); err != nil {
							return err
						}
					}
				}
				if len(toolEvs) > 0 {
					if b, err := marshalJSONLines(toolEvs); err == nil {
						if err := add(prefix+"/tool_trace.jsonl", b); err != nil {
							return err
						}
					}
				}
				if len(netEvs) > 0 {
					if b, err := marshalJSONLines(netEvs); err == nil {
						if err := add(prefix+"/net_trace.jsonl", b); err != nil {
							return err
						}
					}
				}
			}
		} else {
			// Legacy fallback when attemptDir holds split *_trace.jsonl directly.
			for _, fname := range []string{"llm_trace.jsonl", "tool_trace.jsonl", "net_trace.jsonl"} {
				data, rErr := os.ReadFile(filepath.Join(attemptDir, fname))
				if rErr != nil {
					data, rErr = os.ReadFile(filepath.Join(attemptDir, "logs", fname))
				}
				if rErr == nil {
					if err := add(prefix+"/"+fname, data); err != nil {
						return err
					}
				}
			}
		}

		if rewardBytes, err := os.ReadFile(filepath.Join(attemptDir, "reward.json")); err == nil {
			return add(prefix+"/reward.json", rewardBytes)
		}
	}
	if reward != nil {
		if data, err := json.MarshalIndent(reward, "", "  "); err == nil {
			return add(prefix+"/reward.json", append(data, '\n'))
		}
	}
	return nil
}
