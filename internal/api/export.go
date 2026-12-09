package api

import (
	"archive/zip"
	"bytes"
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

	"github.com/prismbench/prismbench/internal/domain"
)

const exportSchemaVersion = "prismbench.export.v1"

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
	// Ensure legacy completed trials have backfilled avg_ttft_ms & tps before exporting!
	s.backfillTrialLatencyMetrics(ctx, jobID, trials)

	exportedAt := time.Now().UTC()
	safeJobID := sanitizeFilenameSegment(jobID)

	if format == "csv" {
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

	manifest := job.Manifest
	if manifest == nil && s.artifacts != nil {
		if m, mErr := s.artifacts.ReadManifestLock(jobID); mErr == nil {
			manifest = m
		}
	}
	ablation, err := s.store.ComputeAblation(ctx, jobID, nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "compute ablation: "+err.Error())
		return
	}
	leaderboard, err := s.store.ComputeArenaLeaderboard(ctx, jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "compute arena leaderboard: "+err.Error())
		return
	}
	observations, err := s.store.ListObservationsByJob(ctx, jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list observations: "+err.Error())
		return
	}
	comparisons, err := s.store.ListComparisonsByJob(ctx, jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list comparisons: "+err.Error())
		return
	}
	deliverables, err := s.store.ListDeliverablesByJob(ctx, jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list deliverables: "+err.Error())
		return
	}

	if format == "json" {
		snapshot := map[string]any{
			"schema_version":    exportSchemaVersion,
			"exported_at":       exportedAt.Format(time.RFC3339Nano),
			"job":               job,
			"manifest":          manifest,
			"trials":            trials,
			"ablation":          ablation,
			"arena_leaderboard": leaderboard,
			"observations":      observations,
			"comparisons":       comparisons,
			"deliverables":      deliverables,
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-export.json"`, safeJobID))
		w.WriteHeader(http.StatusOK)
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(snapshot)
		return
	}

	// format == "zip": assemble lossless archive in memory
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
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		b = append(b, '\n')
		return addZipBytes(name, b)
	}

	if err := addZipJSON("job.json", job); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if manifest != nil {
		if err := addZipJSON("manifest.lock.json", manifest); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if strings.TrimSpace(job.ExperimentYAML) != "" {
		if err := addZipBytes("experiment.yaml", []byte(job.ExperimentYAML)); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	csvBytes, err := buildTrialsCSV(trials)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := addZipBytes("trials.csv", csvBytes); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	trialsJSONL, err := marshalJSONLines(trials)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := addZipBytes("trials.jsonl", trialsJSONL); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := addZipJSON("ablation.json", ablation); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := addZipJSON("arena_leaderboard.json", leaderboard); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	obsJSONL, err := marshalJSONLines(observations)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := addZipBytes("observations.jsonl", obsJSONL); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	cmpJSONL, err := marshalJSONLines(comparisons)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := addZipBytes("comparisons.jsonl", cmpJSONL); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	dlvJSONL, err := marshalJSONLines(deliverables)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := addZipBytes("deliverables.jsonl", dlvJSONL); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Copy raw verbatim trace files + reward.json from each trial's artifact directory
	rawNames := []string{"llm_trace.jsonl", "tool_trace.jsonl", "net_trace.jsonl", "reward.json"}
	for _, tr := range trials {
		trialDir := tr.ArtifactDir
		if trialDir == "" && s.artifacts != nil {
			trialDir = s.artifacts.TrialDir(jobID, tr.ID)
		}
		if trialDir == "" {
			continue
		}
		for _, fname := range rawNames {
			path := filepath.Join(trialDir, fname)
			data, readErr := os.ReadFile(path)
			if readErr != nil && strings.HasSuffix(fname, ".jsonl") {
				// Fallback to logs/ subdirectory if raw sidecar trace wasn't ingested to root
				data, readErr = os.ReadFile(filepath.Join(trialDir, "logs", fname))
			}
			if readErr != nil {
				continue
			}
			if err := addZipBytes("traces/"+tr.ID+"/"+fname, data); err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
	}

	// Add schema.json listing all exported files (including itself)
	schemaFiles := append([]string{"schema.json"}, files...)
	schemaDoc := map[string]any{
		"schema_version": exportSchemaVersion,
		"job_id":         jobID,
		"exported_at":    exportedAt.Format(time.RFC3339Nano),
		"files":          schemaFiles,
	}
	if err := addZipJSON("schema.json", schemaDoc); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := zw.Close(); err != nil {
		writeError(w, http.StatusInternalServerError, "close zip archive: "+err.Error())
		return
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-export.zip"`, safeJobID))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func buildTrialsCSV(trials []domain.Trial) ([]byte, error) {
	axisSet := map[string]bool{}
	for _, tr := range trials {
		for k := range tr.Axes {
			axisSet[k] = true
		}
	}
	axes := make([]string, 0, len(axisSet))
	for k := range axisSet {
		axes = append(axes, k)
	}
	sort.Strings(axes)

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
		"post_search_abandoned",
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

		passedStr := "false"
		scoreStr := "0"
		rewardStatus := ""
		if tr.Reward != nil {
			passedStr = strconv.FormatBool(tr.Reward.Passed)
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
			strconv.FormatBool(tr.PostSearchAbandoned),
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
