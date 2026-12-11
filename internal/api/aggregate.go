package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/analytics"
	"github.com/prismbench/prismbench/internal/domain"
)

const (
	benchmarkAlignUnion        = "union"
	benchmarkAlignIntersection = "intersection"
)

type aggregateAnalyticsRequest struct {
	JobIDs         []string `json:"job_ids"`
	BenchmarkAlign string   `json:"benchmark_align"`
	GroupBy        []string `json:"group_by"`
	Format         string   `json:"format"`
}

type aggregateJobSummary struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Label           string `json:"label"`
	Status          string `json:"status"`
	TotalTrials     int    `json:"total_trials"`
	CompletedTrials int    `json:"completed_trials"`
	PassedTrials    int    `json:"passed_trials"`
	FailedTrials    int    `json:"failed_trials"`
	EvaluatedTrials int    `json:"evaluated_trials,omitempty"`
	BinaryTrials    int    `json:"binary_trials,omitempty"`
	BenchmarksCount int    `json:"benchmarks_count"`
}

type aggregateAnalyticsResponse struct {
	JobIDs                 []string                 `json:"job_ids"`
	Jobs                   []aggregateJobSummary    `json:"jobs"`
	BenchmarkAlign         string                   `json:"benchmark_align"`
	UnionBenchmarks        []string                 `json:"union_benchmarks"`
	CommonBenchmarks       []string                 `json:"common_benchmarks"`
	TotalTrialsBeforeAlign int                      `json:"total_trials_before_align"`
	TotalTrialsAfterAlign  int                      `json:"total_trials_after_align"`
	Report                 *domain.AblationReport   `json:"report"`
	ArenaLeaderboard       *domain.ArenaLeaderboard `json:"arena_leaderboard,omitempty"`
}

func (s *Server) handleAggregateAnalytics(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var req aggregateAnalyticsRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1*1024*1024)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}

	jobIDs := dedupeTrimmedStrings(req.JobIDs)
	if len(jobIDs) == 0 {
		writeError(w, http.StatusBadRequest, "job_ids must contain at least one job id")
		return
	}

	align := strings.ToLower(strings.TrimSpace(req.BenchmarkAlign))
	if align == "" {
		align = benchmarkAlignUnion
	}
	if align != benchmarkAlignUnion && align != benchmarkAlignIntersection {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid benchmark_align %q (expected union or intersection)", req.BenchmarkAlign))
		return
	}

	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = strings.ToLower(strings.TrimSpace(req.Format))
	}
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "csv" && format != "zip" {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unsupported format %q (expected json, csv, or zip)", format))
		return
	}

	groupBy := dedupeTrimmedStrings(req.GroupBy)

	type loadedJob struct {
		job        *domain.Job
		manifest   *domain.ManifestLock
		trials     []domain.Trial
		benchmarks map[string]bool
		baseLabel  string
		label      string
	}

	loaded := make([]loadedJob, 0, len(jobIDs))
	labelCounts := make(map[string]int, len(jobIDs))
	unionBenchSet := map[string]bool{}

	for _, jobID := range jobIDs {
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
		if len(trials) > 0 {
			s.backfillTrialLatencyMetrics(ctx, jobID, trials)
		}

		manifest := job.Manifest
		if manifest == nil && s.artifacts != nil {
			if m, mErr := s.artifacts.ReadManifestLock(jobID); mErr == nil {
				manifest = m
			}
		}

		benchSet := map[string]bool{}
		for _, tr := range trials {
			if b := strings.TrimSpace(tr.Axes[domain.AssetKindBenchmark]); b != "" {
				benchSet[b] = true
				unionBenchSet[b] = true
			}
		}

		baseLabel := strings.TrimSpace(job.Name)
		if baseLabel == "" {
			baseLabel = job.ID
		}
		labelCounts[baseLabel]++

		loaded = append(loaded, loadedJob{
			job:        job,
			manifest:   manifest,
			trials:     trials,
			benchmarks: benchSet,
			baseLabel:  baseLabel,
		})
	}

	for i := range loaded {
		if labelCounts[loaded[i].baseLabel] > 1 {
			loaded[i].label = fmt.Sprintf("%s (%s)", loaded[i].baseLabel, loaded[i].job.ID)
		} else {
			loaded[i].label = loaded[i].baseLabel
		}
	}

	unionBenchmarks := make([]string, 0, len(unionBenchSet))
	for b := range unionBenchSet {
		unionBenchmarks = append(unionBenchmarks, b)
	}
	sort.Strings(unionBenchmarks)

	commonBenchmarks := make([]string, 0, len(unionBenchmarks))
	commonBenchSet := make(map[string]bool, len(unionBenchmarks))
	if len(loaded) == 1 {
		commonBenchmarks = append(commonBenchmarks, unionBenchmarks...)
		for _, b := range commonBenchmarks {
			commonBenchSet[b] = true
		}
	} else {
		for _, b := range unionBenchmarks {
			inAll := true
			for _, item := range loaded {
				if !item.benchmarks[b] {
					inAll = false
					break
				}
			}
			if inAll {
				commonBenchmarks = append(commonBenchmarks, b)
				commonBenchSet[b] = true
			}
		}
	}

	jobSummaries := make([]aggregateJobSummary, 0, len(loaded))
	allJobs := make([]*domain.Job, 0, len(loaded))
	allManifests := make([]*domain.ManifestLock, 0, len(loaded))
	mergedTrials := make([]domain.Trial, 0)

	for _, item := range loaded {
		allJobs = append(allJobs, item.job)
		allManifests = append(allManifests, item.manifest)

		totalTrials := len(item.trials)
		completedTrials := 0
		passedTrials := 0
		failedTrials := 0
		evaluatedTrials := 0
		binaryTrials := 0
		if totalTrials == 0 {
			totalTrials = item.job.TotalTrials
			completedTrials = item.job.CompletedTrials
			passedTrials = item.job.PassedTrials
			failedTrials = item.job.FailedTrials
			evaluatedTrials = item.job.EvaluatedTrials
			binaryTrials = item.job.BinaryTrials
		} else {
			for _, tr := range item.trials {
				switch tr.Status {
				case domain.StatusCompleted:
					completedTrials++
					if tr.Reward != nil {
						if ps := tr.Reward.PassedState(); ps != nil {
							binaryTrials++
							evaluatedTrials++
							if *ps {
								passedTrials++
							}
						} else if strings.EqualFold(strings.TrimSpace(tr.Reward.Status), "evaluated") {
							evaluatedTrials++
						}
					}
				case domain.StatusFailed:
					completedTrials++
					failedTrials++
				case domain.StatusCancelled:
					completedTrials++
				}
			}
		}

		jobSummaries = append(jobSummaries, aggregateJobSummary{
			ID:              item.job.ID,
			Name:            item.job.Name,
			Label:           item.label,
			Status:          item.job.Status,
			TotalTrials:     totalTrials,
			CompletedTrials: completedTrials,
			PassedTrials:    passedTrials,
			FailedTrials:    failedTrials,
			EvaluatedTrials: evaluatedTrials,
			BinaryTrials:    binaryTrials,
			BenchmarksCount: len(item.benchmarks),
		})

		for _, tr := range item.trials {
			mergedTrials = append(mergedTrials, cloneTrialWithJobAxis(tr, item.label))
		}
	}

	totalBeforeAlign := len(mergedTrials)
	filteredTrials := mergedTrials
	if align == benchmarkAlignIntersection {
		filteredTrials = make([]domain.Trial, 0, len(mergedTrials))
		for _, tr := range mergedTrials {
			if b := strings.TrimSpace(tr.Axes[domain.AssetKindBenchmark]); b != "" && commonBenchSet[b] {
				filteredTrials = append(filteredTrials, tr)
			}
		}
	}

	mergedAxesOrder := buildMergedAxesOrder(allJobs, allManifests, mergedTrials)
	syntheticJob := buildSyntheticAggregateJob(allJobs, allManifests, mergedAxesOrder)

	filteredTrialSet := make(map[string]bool, len(filteredTrials))
	for _, tr := range filteredTrials {
		filteredTrialSet[tr.ID] = true
	}
	var comparisons []domain.Comparison
	for _, item := range loaded {
		if cmps, err := s.store.ListComparisonsByJob(ctx, item.job.ID); err == nil {
			for _, c := range cmps {
				if comparisonInTrialSet(c, filteredTrialSet) {
					comparisons = append(comparisons, c)
				}
			}
		}
	}

	report := analytics.ComputeAblation(syntheticJob, filteredTrials, comparisons, groupBy)
	var arenaLB *domain.ArenaLeaderboard
	if len(comparisons) > 0 {
		arenaLB = analytics.ComputeArenaLeaderboardByAxes(syntheticJob.ID, filteredTrials, comparisons, groupBy)
	}

	respPayload := aggregateAnalyticsResponse{
		JobIDs:                 jobIDs,
		Jobs:                   jobSummaries,
		BenchmarkAlign:         align,
		UnionBenchmarks:        unionBenchmarks,
		CommonBenchmarks:       commonBenchmarks,
		TotalTrialsBeforeAlign: totalBeforeAlign,
		TotalTrialsAfterAlign:  len(filteredTrials),
		Report:                 report,
		ArenaLeaderboard:       arenaLB,
	}

	if format == "csv" {
		csvBytes, err := buildAggregateGroupsCSV(report)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "build aggregate csv: "+err.Error())
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="prism-aggregate-analytics.csv"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(csvBytes)
		return
	}

	if format == "zip" {
		filename := fmt.Sprintf("prism-aggregate-%djobs-%s.zip", len(jobIDs), align)
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
		w.WriteHeader(http.StatusOK)
		_ = s.streamAggregateExportZIP(ctx, w, syntheticJob, filteredTrials, respPayload)
		return
	}

	writeJSON(w, http.StatusOK, respPayload)
}

func dedupeTrimmedStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		v := strings.TrimSpace(raw)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func canonicalizeUnorderedAxisSet(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.Contains(trimmed, "+") {
		return trimmed
	}
	parts := dedupeTrimmedStrings(strings.Split(trimmed, "+"))
	if len(parts) <= 1 {
		return strings.Join(parts, "+")
	}
	sort.Strings(parts)
	return strings.Join(parts, "+")
}

func cloneTrialWithJobAxis(tr domain.Trial, jobLabel string) domain.Trial {
	cloned := tr
	axes := make(map[string]string, len(tr.Axes)+1)
	for k, v := range tr.Axes {
		if k == domain.AssetKindToolset || k == domain.AssetKindMCP {
			axes[k] = canonicalizeUnorderedAxisSet(v)
		} else {
			axes[k] = v
		}
	}
	axes["job"] = jobLabel
	cloned.Axes = axes
	return cloned
}

func buildMergedAxesOrder(jobs []*domain.Job, manifests []*domain.ManifestLock, trials []domain.Trial) []string {
	axisSet := map[string]bool{}
	for _, m := range manifests {
		if m == nil {
			continue
		}
		for _, ax := range m.AxesOrder {
			ax = strings.TrimSpace(ax)
			if ax != "" && ax != "job" {
				axisSet[ax] = true
			}
		}
	}
	for _, tr := range trials {
		for k := range tr.Axes {
			k = strings.TrimSpace(k)
			if k != "" && k != "job" {
				axisSet[k] = true
			}
		}
	}

	out := make([]string, 0, len(axisSet)+1)
	if len(jobs) > 1 {
		out = append(out, "job")
	}

	canonicalSet := make(map[string]bool, len(domain.CanonicalAxisOrder))
	for _, k := range domain.CanonicalAxisOrder {
		canonicalSet[k] = true
		if axisSet[k] {
			out = append(out, k)
		}
	}

	var extra []string
	for k := range axisSet {
		if !canonicalSet[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	out = append(out, extra...)
	return out
}

func buildSyntheticAggregateJob(jobs []*domain.Job, manifests []*domain.ManifestLock, axesOrder []string) *domain.Job {
	if len(jobs) == 1 {
		j := jobs[0]
		repeats := 1
		if manifests[0] != nil && manifests[0].Repeats > 1 {
			repeats = manifests[0].Repeats
		}
		return &domain.Job{
			ID:     j.ID,
			Name:   j.Name,
			Status: j.Status,
			Manifest: &domain.ManifestLock{
				AxesOrder: axesOrder,
				Repeats:   repeats,
			},
		}
	}

	repeats := 1
	commonRepeats := 0
	allSameRepeats := true
	for _, m := range manifests {
		r := 1
		if m != nil && m.Repeats > 1 {
			r = m.Repeats
		}
		if commonRepeats == 0 {
			commonRepeats = r
		} else if commonRepeats != r {
			allSameRepeats = false
		}
	}
	if allSameRepeats && commonRepeats > 1 {
		repeats = commonRepeats
	}

	return &domain.Job{
		ID:     "aggregate",
		Name:   fmt.Sprintf("Aggregate (%d jobs)", len(jobs)),
		Status: aggregateJobStatus(jobs),
		Manifest: &domain.ManifestLock{
			AxesOrder: axesOrder,
			Repeats:   repeats,
		},
	}
}

func aggregateJobStatus(jobs []*domain.Job) string {
	if len(jobs) == 0 {
		return domain.StatusCompleted
	}
	first := jobs[0].Status
	allSame := true
	hasRunning := false
	hasPaused := false
	hasPending := false
	hasFailed := false
	hasCancelled := false

	for _, j := range jobs {
		if j.Status != first {
			allSame = false
		}
		switch j.Status {
		case domain.StatusRunning, domain.StatusGrading:
			hasRunning = true
		case domain.StatusPaused:
			hasPaused = true
		case domain.StatusPending:
			hasPending = true
		case domain.StatusFailed:
			hasFailed = true
		case domain.StatusCancelled:
			hasCancelled = true
		}
	}
	if allSame && first != "" {
		return first
	}
	switch {
	case hasRunning:
		return domain.StatusRunning
	case hasPaused:
		return domain.StatusPaused
	case hasPending:
		return domain.StatusPending
	case hasFailed:
		return domain.StatusFailed
	case hasCancelled:
		return domain.StatusCancelled
	default:
		return domain.StatusCompleted
	}
}

func comparisonInTrialSet(c domain.Comparison, trialSet map[string]bool) bool {
	if strings.EqualFold(strings.TrimSpace(c.Mode), "ranking") {
		if len(c.Ranking) < 2 {
			return false
		}
		for _, tid := range c.Ranking {
			if !trialSet[tid] {
				return false
			}
		}
		return true
	}
	return trialSet[c.TrialAID] && trialSet[c.TrialBID]
}

func formatMetricAggCSVCell(agg domain.MetricAgg) string {
	if agg.IncompatibleUnits {
		return "incompatible_units"
	}
	switch agg.Kind {
	case "bool":
		if agg.PassRate != nil {
			return strconv.FormatFloat(*agg.PassRate, 'f', -1, 64)
		}
	case "number":
		if agg.Mean != nil {
			return strconv.FormatFloat(*agg.Mean, 'f', -1, 64)
		}
	case "category":
		return agg.Mode
	}
	return ""
}

func buildAggregateGroupsCSV(report *domain.AblationReport) ([]byte, error) {
	axisSet := map[string]bool{}
	metricSet := map[string]bool{}
	if report != nil {
		for _, g := range report.Groups {
			for k := range g.Axes {
				axisSet[k] = true
			}
			for mk := range g.MetricAggs {
				metricSet[mk] = true
			}
		}
	}

	axes := make([]string, 0, len(axisSet))
	added := make(map[string]bool, len(axisSet))
	if report != nil {
		for _, ax := range report.AxesOrder {
			if axisSet[ax] && !added[ax] {
				axes = append(axes, ax)
				added[ax] = true
			}
		}
	}
	var remaining []string
	for k := range axisSet {
		if !added[k] {
			remaining = append(remaining, k)
		}
	}
	sort.Strings(remaining)
	axes = append(axes, remaining...)

	metricNames := make([]string, 0, len(metricSet))
	for mk := range metricSet {
		metricNames = append(metricNames, mk)
	}
	sort.Strings(metricNames)

	headers := []string{"group_key"}
	for _, ax := range axes {
		headers = append(headers, "axis."+ax)
	}
	headers = append(headers,
		"total_trials",
		"completed_trials",
		"evaluated_trials",
		"binary_trials",
		"passed_trials",
		"pass_rate",
		"unique_tasks",
		"avg_score",
	)
	for _, mk := range metricNames {
		headers = append(headers, "metric."+mk)
	}
	headers = append(headers,
		"avg_turns",
		"avg_input_tokens",
		"avg_output_tokens",
		"avg_cost_native",
		"total_cost_native",
		"currency",
		"avg_cost_usd",
		"total_cost_usd",
		"avg_duration_ms",
		"duration_std_dev_ms",
		"avg_ttft_ms",
		"avg_tps",
		"avg_tool_calls",
		"avg_net_requests",
	)

	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	if err := cw.Write(headers); err != nil {
		return nil, err
	}

	if report != nil {
		for _, g := range report.Groups {
			row := make([]string, 0, len(headers))
			row = append(row, g.GroupKey)
			for _, ax := range axes {
				row = append(row, g.Axes[ax])
			}
			row = append(row,
				strconv.Itoa(g.TotalTrials),
				strconv.Itoa(g.CompletedTrials),
				strconv.Itoa(g.EvaluatedTrials),
				strconv.Itoa(g.BinaryTrials),
				strconv.Itoa(g.PassedTrials),
				strconv.FormatFloat(g.PassRate, 'f', -1, 64),
				strconv.Itoa(g.UniqueTasks),
				strconv.FormatFloat(g.AvgScore, 'f', -1, 64),
			)
			for _, mk := range metricNames {
				cell := ""
				if agg, ok := g.MetricAggs[mk]; ok {
					cell = formatMetricAggCSVCell(agg)
				}
				row = append(row, cell)
			}
			row = append(row,
				strconv.FormatFloat(g.AvgTurns, 'f', -1, 64),
				strconv.FormatFloat(g.AvgInputTokens, 'f', -1, 64),
				strconv.FormatFloat(g.AvgOutputTokens, 'f', -1, 64),
				strconv.FormatFloat(g.AvgCostNative, 'f', -1, 64),
				strconv.FormatFloat(g.TotalCostNative, 'f', -1, 64),
				g.Currency,
				strconv.FormatFloat(g.AvgCostUSD, 'f', -1, 64),
				strconv.FormatFloat(g.TotalCostUSD, 'f', -1, 64),
				strconv.FormatFloat(g.AvgDurationMS, 'f', -1, 64),
				strconv.FormatFloat(g.DurationStdDevMS, 'f', -1, 64),
				strconv.FormatFloat(g.AvgTTFTMS, 'f', -1, 64),
				strconv.FormatFloat(g.AvgTPS, 'f', -1, 64),
				strconv.FormatFloat(g.AvgToolCalls, 'f', -1, 64),
				strconv.FormatFloat(g.AvgNetRequests, 'f', -1, 64),
			)
			if err := cw.Write(row); err != nil {
				return nil, err
			}
		}
	}

	cw.Flush()
	if err := cw.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// streamAggregateExportZIP writes a lossless, PrismTraj-compatible prismbench.export.v1 ZIP
// archive combining the aligned trials, aggregated analytics report, group CSV, metadata, and
// raw verbatim trace files across all selected experiments using streaming io.Copy.
func (s *Server) streamAggregateExportZIP(
	ctx context.Context,
	w io.Writer,
	syntheticJob *domain.Job,
	trials []domain.Trial,
	aggResp aggregateAnalyticsResponse,
) error {
	zw := zip.NewWriter(w)
	defer zw.Close()

	var files []string
	addBytes := func(name string, data []byte) error {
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
	addJSON := func(name string, v any) error {
		data, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		data = append(data, '\n')
		return addBytes(name, data)
	}
	addFileStream := func(name, hostPath string) error {
		f, err := os.Open(hostPath)
		if err != nil {
			return err
		}
		defer f.Close()
		fw, err := zw.Create(name)
		if err != nil {
			return err
		}
		if _, err := io.Copy(fw, f); err != nil {
			return err
		}
		files = append(files, name)
		return nil
	}

	// Build enriched synthetic job summary for job.json
	exportJob := *syntheticJob
	exportJob.TotalTrials = len(trials)
	exportJob.CompletedTrials = 0
	exportJob.PassedTrials = 0
	exportJob.FailedTrials = 0
	exportJob.EvaluatedTrials = 0
	exportJob.BinaryTrials = 0
	exportJob.TotalCostUSD = 0
	exportJob.TotalCostNative = 0
	exportJob.TotalInputTokens = 0
	exportJob.TotalOutputTokens = 0
	for _, tr := range trials {
		switch tr.Status {
		case domain.StatusCompleted:
			exportJob.CompletedTrials++
			if tr.Reward != nil {
				if ps := tr.Reward.PassedState(); ps != nil {
					exportJob.BinaryTrials++
					exportJob.EvaluatedTrials++
					if *ps {
						exportJob.PassedTrials++
					}
				} else if strings.EqualFold(strings.TrimSpace(tr.Reward.Status), "evaluated") {
					exportJob.EvaluatedTrials++
				}
			}
		case domain.StatusFailed:
			exportJob.CompletedTrials++
			exportJob.FailedTrials++
		case domain.StatusCancelled:
			exportJob.CompletedTrials++
		}
		exportJob.TotalCostUSD += tr.CostUSD
		exportJob.TotalCostNative += tr.CostNative
		exportJob.TotalInputTokens += tr.InputTokens
		exportJob.TotalOutputTokens += tr.OutputTokens
		if exportJob.Currency == "" && tr.Currency != "" {
			exportJob.Currency = tr.Currency
		}
	}
	if exportJob.Extra == nil {
		exportJob.Extra = map[string]any{}
	}
	exportJob.Extra["aggregated_job_ids"] = aggResp.JobIDs
	exportJob.Extra["benchmark_align"] = aggResp.BenchmarkAlign

	if err := addJSON("job.json", &exportJob); err != nil {
		return err
	}
	if err := addJSON("aggregate.json", aggResp); err != nil {
		return err
	}
	if groupsCSV, err := buildAggregateGroupsCSV(aggResp.Report); err == nil {
		if err := addBytes("aggregate_groups.csv", groupsCSV); err != nil {
			return err
		}
	}
	if trialsCSV, err := buildTrialsCSV(trials); err == nil {
		if err := addBytes("trials.csv", trialsCSV); err != nil {
			return err
		}
	}
	if trialsJSONL, err := marshalJSONLines(trials); err == nil {
		if err := addBytes("trials.jsonl", trialsJSONL); err != nil {
			return err
		}
	}
	if err := addJSON("ablation.json", aggResp.Report); err != nil {
		return err
	}

	// Filter observations, comparisons, and deliverables to aligned trials across all selected jobs
	trialSet := make(map[string]bool, len(trials))
	for _, tr := range trials {
		trialSet[tr.ID] = true
	}
	var allObs []domain.Observation
	var allCmps []domain.Comparison
	var allDlvs []domain.Deliverable
	for _, jid := range aggResp.JobIDs {
		if obs, err := s.store.ListObservationsByJob(ctx, jid); err == nil {
			for _, o := range obs {
				if o.TrialID == "" || trialSet[o.TrialID] {
					allObs = append(allObs, o)
				}
			}
		}
		if cmps, err := s.store.ListComparisonsByJob(ctx, jid); err == nil {
			for _, c := range cmps {
				if comparisonInTrialSet(c, trialSet) {
					allCmps = append(allCmps, c)
				}
			}
		}
		if dlvs, err := s.store.ListDeliverablesByJob(ctx, jid); err == nil {
			for _, d := range dlvs {
				if d.TrialID == "" || trialSet[d.TrialID] {
					allDlvs = append(allDlvs, d)
				}
			}
		}
	}
	if obsJSONL, err := marshalJSONLines(allObs); err == nil {
		if err := addBytes("observations.jsonl", obsJSONL); err != nil {
			return err
		}
	}
	if cmpJSONL, err := marshalJSONLines(allCmps); err == nil {
		if err := addBytes("comparisons.jsonl", cmpJSONL); err != nil {
			return err
		}
	}
	if dlvJSONL, err := marshalJSONLines(allDlvs); err == nil {
		if err := addBytes("deliverables.jsonl", dlvJSONL); err != nil {
			return err
		}
	}

	// Stream raw verbatim trace files + reward.json from each trial's real source artifact directory
	rawNames := []string{"llm_trace.jsonl", "tool_trace.jsonl", "net_trace.jsonl", "reward.json"}
	seenTraceDir := make(map[string]bool, len(trials))
	for _, tr := range trials {
		trialDir := tr.ArtifactDir
		if trialDir == "" && s.artifacts != nil && tr.JobID != "" {
			trialDir = s.artifacts.TrialDir(tr.JobID, tr.ID)
		}
		if trialDir == "" {
			continue
		}
		traceKey := tr.ID
		if seenTraceDir[traceKey] && tr.JobID != "" {
			traceKey = tr.JobID + "__" + tr.ID
		}
		seenTraceDir[traceKey] = true

		for _, fname := range rawNames {
			path := filepath.Join(trialDir, fname)
			if _, statErr := os.Stat(path); statErr != nil {
				if strings.HasSuffix(fname, ".jsonl") {
					alt := filepath.Join(trialDir, "logs", fname)
					if _, altErr := os.Stat(alt); altErr == nil {
						path = alt
					} else {
						continue
					}
				} else {
					alt := filepath.Join(trialDir, "verifier", fname)
					if _, altErr := os.Stat(alt); altErr == nil {
						path = alt
					} else {
						continue
					}
				}
			}
			if err := addFileStream("traces/"+traceKey+"/"+fname, path); err != nil {
				return err
			}
		}
	}

	schemaFiles := append([]string{"schema.json"}, files...)
	schemaDoc := map[string]any{
		"schema_version":     exportSchemaVersion,
		"job_id":             exportJob.ID,
		"aggregated_job_ids": aggResp.JobIDs,
		"benchmark_align":    aggResp.BenchmarkAlign,
		"exported_at":        time.Now().UTC().Format(time.RFC3339Nano),
		"files":              schemaFiles,
	}
	if err := addJSON("schema.json", schemaDoc); err != nil {
		return err
	}
	return zw.Close()
}
