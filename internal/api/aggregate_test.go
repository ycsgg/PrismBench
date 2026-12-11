package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

func seedAggregateJob(t *testing.T, srv *Server, job *domain.Job, trials []domain.Trial) {
	t.Helper()
	ctx := context.Background()
	if err := srv.store.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob(%s): %v", job.ID, err)
	}
	if _, err := srv.store.RecalculateJobSummary(ctx, job.ID); err != nil {
		t.Fatalf("RecalculateJobSummary(%s): %v", job.ID, err)
	}
}

func TestAggregateAnalyticsMultiJobUnionAndIntersection(t *testing.T) {
	srv, _, cleanup := newTestServer(t, 0)
	defer cleanup()
	h := srv.Handler()
	now := time.Now().UTC()

	// Job A: claude-code on bench-alpha, bench-beta (with harness_param.effort)
	jobA := &domain.Job{
		ID:     "job_agg_a",
		Name:   "Claude Code Sweep",
		Status: domain.StatusCompleted,
		Mode:   "dry_run",
		Manifest: &domain.ManifestLock{
			AxesOrder: []string{"model", "harness", "benchmark", "harness_param.effort"},
			Repeats:   1,
		},
		TotalTrials: 2,
		CreatedAt:   now,
	}
	trialsA := []domain.Trial{
		{
			ID:           "tr_a_1",
			JobID:        jobA.ID,
			GroupKey:     "model=sonnet|harness=claude-code|harness_param.effort=high",
			RepeatIndex:  1,
			Status:       domain.StatusCompleted,
			Axes:         map[string]string{"model": "sonnet", "harness": "claude-code", "benchmark": "bench-beta", "harness_param.effort": "high"},
			Reward:       &domain.Reward{Passed: true, Score: 1.0},
			Turns:        4,
			InputTokens:  1000,
			OutputTokens: 200,
			CostNative:   0.10,
			Currency:     "USD",
			CostUSD:      0.10,
			DurationMS:   1200,
			ToolCalls:    3,
			NetRequests:  1,
		},
		{
			ID:           "tr_a_2",
			JobID:        jobA.ID,
			GroupKey:     "model=sonnet|harness=claude-code|harness_param.effort=high",
			RepeatIndex:  1,
			Status:       domain.StatusFailed,
			Axes:         map[string]string{"model": "sonnet", "harness": "claude-code", "benchmark": "bench-alpha", "harness_param.effort": "high"},
			Reward:       &domain.Reward{Passed: false, Score: 0.0},
			Turns:        6,
			InputTokens:  2000,
			OutputTokens: 400,
			CostNative:   0.20,
			Currency:     "USD",
			CostUSD:      0.20,
			DurationMS:   2400,
			ToolCalls:    5,
			NetRequests:  2,
		},
	}
	seedAggregateJob(t, srv, jobA, trialsA)

	// Job B: codex on bench-beta, bench-gamma (with harness_param.approval)
	jobB := &domain.Job{
		ID:     "job_agg_b",
		Name:   "Codex Sweep",
		Status: domain.StatusCompleted,
		Mode:   "dry_run",
		Manifest: &domain.ManifestLock{
			AxesOrder: []string{"model", "harness", "benchmark", "harness_param.approval"},
			Repeats:   1,
		},
		TotalTrials: 2,
		CreatedAt:   now,
	}
	trialsB := []domain.Trial{
		{
			ID:           "tr_b_1",
			JobID:        jobB.ID,
			GroupKey:     "model=sonnet|harness=codex|harness_param.approval=auto",
			RepeatIndex:  1,
			Status:       domain.StatusCompleted,
			Axes:         map[string]string{"model": "sonnet", "harness": "codex", "benchmark": "bench-beta", "harness_param.approval": "auto"},
			Reward:       &domain.Reward{Passed: true, Score: 1.0},
			Turns:        2,
			InputTokens:  800,
			OutputTokens: 100,
			CostNative:   0.05,
			Currency:     "USD",
			CostUSD:      0.05,
			DurationMS:   900,
			ToolCalls:    2,
			NetRequests:  0,
		},
		{
			ID:           "tr_b_2",
			JobID:        jobB.ID,
			GroupKey:     "model=sonnet|harness=codex|harness_param.approval=auto",
			RepeatIndex:  1,
			Status:       domain.StatusCompleted,
			Axes:         map[string]string{"model": "sonnet", "harness": "codex", "benchmark": "bench-gamma", "harness_param.approval": "auto"},
			Reward:       &domain.Reward{Passed: false, Score: 0.25},
			Turns:        8,
			InputTokens:  1600,
			OutputTokens: 300,
			CostNative:   0.15,
			Currency:     "USD",
			CostUSD:      0.15,
			DurationMS:   1500,
			ToolCalls:    4,
			NetRequests:  1,
		},
	}
	seedAggregateJob(t, srv, jobB, trialsB)

	// 1. Default (union) alignment with duplicate/whitespace job_ids and group_by: ["harness"]
	unionPayload, _ := json.Marshal(map[string]any{
		"job_ids":  []string{"  job_agg_a ", "job_agg_b", "job_agg_a", "  "},
		"group_by": []string{"harness"},
	})
	rec := doReq(h, http.MethodPost, "/api/v1/analytics/aggregate", bytes.NewReader(unionPayload), "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("union status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var unionResp aggregateAnalyticsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &unionResp); err != nil {
		t.Fatalf("unmarshal union resp: %v", err)
	}

	if !reflect.DeepEqual(unionResp.JobIDs, []string{"job_agg_a", "job_agg_b"}) {
		t.Fatalf("job_ids = %v, want [job_agg_a job_agg_b]", unionResp.JobIDs)
	}
	if unionResp.BenchmarkAlign != "union" {
		t.Fatalf("benchmark_align = %q, want union", unionResp.BenchmarkAlign)
	}
	if !reflect.DeepEqual(unionResp.UnionBenchmarks, []string{"bench-alpha", "bench-beta", "bench-gamma"}) {
		t.Fatalf("union_benchmarks = %v", unionResp.UnionBenchmarks)
	}
	if !reflect.DeepEqual(unionResp.CommonBenchmarks, []string{"bench-beta"}) {
		t.Fatalf("common_benchmarks = %v, want [bench-beta]", unionResp.CommonBenchmarks)
	}
	if unionResp.TotalTrialsBeforeAlign != 4 || unionResp.TotalTrialsAfterAlign != 4 {
		t.Fatalf("trial counts before/after = %d/%d, want 4/4", unionResp.TotalTrialsBeforeAlign, unionResp.TotalTrialsAfterAlign)
	}
	if len(unionResp.Jobs) != 2 {
		t.Fatalf("jobs len = %d, want 2", len(unionResp.Jobs))
	}
	if unionResp.Jobs[0].Label != "Claude Code Sweep" || unionResp.Jobs[0].FailedTrials != 1 || unionResp.Jobs[0].PassedTrials != 1 || unionResp.Jobs[0].BenchmarksCount != 2 {
		t.Fatalf("unexpected job[0] summary: %+v", unionResp.Jobs[0])
	}
	if unionResp.Jobs[1].Label != "Codex Sweep" || unionResp.Jobs[1].FailedTrials != 0 || unionResp.Jobs[1].PassedTrials != 1 || unionResp.Jobs[1].BenchmarksCount != 2 {
		t.Fatalf("unexpected job[1] summary: %+v", unionResp.Jobs[1])
	}

	wantAxesOrder := []string{"job", "model", "harness", "benchmark", "harness_param.approval", "harness_param.effort"}
	if !reflect.DeepEqual(unionResp.Report.AxesOrder, wantAxesOrder) {
		t.Fatalf("axes_order = %v, want %v", unionResp.Report.AxesOrder, wantAxesOrder)
	}
	if len(unionResp.Report.Groups) != 2 {
		t.Fatalf("union report groups len = %d, want 2", len(unionResp.Report.Groups))
	}
	if unionResp.Report.Groups[0].GroupKey != "harness=claude-code" || unionResp.Report.Groups[0].TotalTrials != 2 || unionResp.Report.Groups[0].PassRate != 0.5 {
		t.Fatalf("unexpected claude-code group: %+v", unionResp.Report.Groups[0])
	}
	if unionResp.Report.Groups[1].GroupKey != "harness=codex" || unionResp.Report.Groups[1].TotalTrials != 2 || unionResp.Report.Groups[1].PassRate != 0.5 {
		t.Fatalf("unexpected codex group: %+v", unionResp.Report.Groups[1])
	}

	// 2. Intersection alignment: keeps only bench-beta (1 trial from each job, both passed -> 1.0 pass rate)
	interPayload, _ := json.Marshal(map[string]any{
		"job_ids":         []string{"job_agg_a", "job_agg_b"},
		"benchmark_align": "intersection",
		"group_by":        []string{"harness"},
	})
	rec2 := doReq(h, http.MethodPost, "/api/v1/analytics/aggregate", bytes.NewReader(interPayload), "application/json")
	if rec2.Code != http.StatusOK {
		t.Fatalf("intersection status = %d, body = %s", rec2.Code, rec2.Body.String())
	}

	var interResp aggregateAnalyticsResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &interResp); err != nil {
		t.Fatalf("unmarshal intersection resp: %v", err)
	}
	if interResp.BenchmarkAlign != "intersection" {
		t.Fatalf("benchmark_align = %q, want intersection", interResp.BenchmarkAlign)
	}
	if interResp.TotalTrialsBeforeAlign != 4 || interResp.TotalTrialsAfterAlign != 2 {
		t.Fatalf("trial counts before/after = %d/%d, want 4/2", interResp.TotalTrialsBeforeAlign, interResp.TotalTrialsAfterAlign)
	}
	if len(interResp.Report.Groups) != 2 {
		t.Fatalf("intersection groups len = %d, want 2", len(interResp.Report.Groups))
	}
	for _, g := range interResp.Report.Groups {
		if g.TotalTrials != 1 || g.PassedTrials != 1 || g.PassRate != 1.0 {
			t.Fatalf("expected 1/1 passed on bench-beta for %s, got %+v", g.GroupKey, g)
		}
	}

	// 3. Ensure original stored trials were NOT mutated with the virtual "job" axis
	storedTrials, err := srv.store.ListTrialsByJob(context.Background(), jobA.ID)
	if err != nil {
		t.Fatalf("ListTrialsByJob: %v", err)
	}
	for _, tr := range storedTrials {
		if _, leaked := tr.Axes["job"]; leaked {
			t.Fatalf("virtual 'job' axis leaked into stored trial %s: %+v", tr.ID, tr.Axes)
		}
	}
}

func TestAggregateAnalyticsDuplicateJobLabelsAndGroupByJob(t *testing.T) {
	srv, _, cleanup := newTestServer(t, 0)
	defer cleanup()
	h := srv.Handler()
	now := time.Now().UTC()

	// Two jobs with the same name (one with trailing whitespace) and a third with empty name
	j1 := &domain.Job{ID: "job_dup_1", Name: "Nightly Eval", Status: domain.StatusCompleted, Mode: "dry_run", CreatedAt: now}
	j2 := &domain.Job{ID: "job_dup_2", Name: "  Nightly Eval  ", Status: domain.StatusCompleted, Mode: "dry_run", CreatedAt: now}
	j3 := &domain.Job{ID: "job_unnamed", Name: "   ", Status: domain.StatusCompleted, Mode: "dry_run", CreatedAt: now}

	seedAggregateJob(t, srv, j1, []domain.Trial{
		{
			ID: "tr_dup_1", JobID: j1.ID, GroupKey: "model=m1", RepeatIndex: 1, Status: domain.StatusCompleted,
			Axes: map[string]string{"model": "m1", "benchmark": "task-1"}, Reward: &domain.Reward{Passed: true, Score: 1.0},
		},
	})
	seedAggregateJob(t, srv, j2, []domain.Trial{
		{
			ID: "tr_dup_2", JobID: j2.ID, GroupKey: "model=m1", RepeatIndex: 1, Status: domain.StatusCompleted,
			Axes: map[string]string{"model": "m1", "benchmark": "task-1"}, Reward: &domain.Reward{Passed: false, Score: 0.0},
		},
	})
	seedAggregateJob(t, srv, j3, []domain.Trial{
		{
			ID: "tr_dup_3", JobID: j3.ID, GroupKey: "model=m1", RepeatIndex: 1, Status: domain.StatusCompleted,
			Axes: map[string]string{"model": "m1", "benchmark": "task-1"}, Reward: &domain.Reward{Passed: true, Score: 0.8},
		},
	})

	payload, _ := json.Marshal(map[string]any{
		"job_ids":  []string{"job_dup_1", "job_dup_2", "job_unnamed"},
		"group_by": []string{"job"},
	})
	rec := doReq(h, http.MethodPost, "/api/v1/analytics/aggregate", bytes.NewReader(payload), "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var resp aggregateAnalyticsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	wantLabels := []string{"Nightly Eval (job_dup_1)", "Nightly Eval (job_dup_2)", "job_unnamed"}
	gotLabels := []string{resp.Jobs[0].Label, resp.Jobs[1].Label, resp.Jobs[2].Label}
	if !reflect.DeepEqual(gotLabels, wantLabels) {
		t.Fatalf("labels = %v, want %v", gotLabels, wantLabels)
	}

	if len(resp.Report.Groups) != 3 {
		t.Fatalf("groups len = %d, want 3", len(resp.Report.Groups))
	}
	byLabel := map[string]domain.AblationGroup{}
	for _, g := range resp.Report.Groups {
		byLabel[g.Axes["job"]] = g
	}
	if g, ok := byLabel["Nightly Eval (job_dup_1)"]; !ok || g.PassRate != 1.0 {
		t.Fatalf("expected Nightly Eval (job_dup_1) pass_rate 1.0, got %+v (ok=%v)", g, ok)
	}
	if g, ok := byLabel["Nightly Eval (job_dup_2)"]; !ok || g.PassRate != 0.0 {
		t.Fatalf("expected Nightly Eval (job_dup_2) pass_rate 0.0, got %+v (ok=%v)", g, ok)
	}
	if g, ok := byLabel["job_unnamed"]; !ok || g.AvgScore != 0.8 {
		t.Fatalf("expected job_unnamed avg_score 0.8, got %+v (ok=%v)", g, ok)
	}
}

func TestAggregateAnalyticsSingleJobComparisonsAndCSVExport(t *testing.T) {
	srv, _, cleanup := newTestServer(t, 0)
	defer cleanup()
	h := srv.Handler()
	ctx := context.Background()
	now := time.Now().UTC()

	job := &domain.Job{
		ID:     "job_single",
		Name:   "Single Arena Job",
		Status: domain.StatusCompleted,
		Mode:   "dry_run",
		Manifest: &domain.ManifestLock{
			AxesOrder: []string{"model", "harness", "benchmark"},
			Repeats:   1,
		},
		CreatedAt: now,
	}
	seedAggregateJob(t, srv, job, []domain.Trial{
		{
			ID: "tr_s_1", JobID: job.ID, GroupKey: "model=m1|harness=h1", RepeatIndex: 1, Status: domain.StatusCompleted,
			Axes: map[string]string{"model": "m1", "harness": "h1", "benchmark": "b1"},
			Reward: &domain.Reward{Passed: true, Score: 1.0}, Turns: 3, InputTokens: 500, OutputTokens: 100,
			CostNative: 0.02, Currency: "USD", CostUSD: 0.02, DurationMS: 1000, ToolCalls: 2, NetRequests: 1,
		},
		{
			ID: "tr_s_2", JobID: job.ID, GroupKey: "model=m1|harness=h2", RepeatIndex: 1, Status: domain.StatusCompleted,
			Axes: map[string]string{"model": "m1", "harness": "h2", "benchmark": "b1"},
			Reward: &domain.Reward{Passed: false, Score: 0.4}, Turns: 5, InputTokens: 700, OutputTokens: 150,
			CostNative: 0.04, Currency: "USD", CostUSD: 0.04, DurationMS: 1800, ToolCalls: 4, NetRequests: 2,
		},
	})
	if err := srv.store.CreateComparison(ctx, &domain.Comparison{
		ID:        "cmp_1",
		JobID:     job.ID,
		TaskID:    "b1",
		Mode:      "pairwise",
		JudgeKind: "human",
		TrialAID:  "tr_s_1",
		TrialBID:  "tr_s_2",
		Winner:    "a",
		CreatedAt: now,
	}); err != nil {
		t.Fatalf("CreateComparison: %v", err)
	}

	// 1. Single job JSON: common == union, no "job" in axes_order, Elo populated when group_by is empty
	jsonPayload, _ := json.Marshal(map[string]any{"job_ids": []string{job.ID}})
	rec := doReq(h, http.MethodPost, "/api/v1/analytics/aggregate", bytes.NewReader(jsonPayload), "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("single job status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp aggregateAnalyticsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !reflect.DeepEqual(resp.CommonBenchmarks, resp.UnionBenchmarks) {
		t.Fatalf("expected common == union for single job: common=%v union=%v", resp.CommonBenchmarks, resp.UnionBenchmarks)
	}
	for _, ax := range resp.Report.AxesOrder {
		if ax == "job" {
			t.Fatalf("did not expect virtual 'job' axis in single-job axes_order: %v", resp.Report.AxesOrder)
		}
	}
	if len(resp.Report.Groups) != 2 || resp.Report.Groups[0].Elo == nil || resp.Report.Groups[0].ArenaMatches != 1 {
		t.Fatalf("expected Arena Elo populated on single-job default grouping, got %+v", resp.Report.Groups)
	}

	// 2. CSV download via body "format": "csv"
	csvPayload, _ := json.Marshal(map[string]any{
		"job_ids":  []string{job.ID},
		"group_by": []string{"harness"},
		"format":   "csv",
	})
	recCSV := doReq(h, http.MethodPost, "/api/v1/analytics/aggregate", bytes.NewReader(csvPayload), "application/json")
	if recCSV.Code != http.StatusOK {
		t.Fatalf("csv status = %d, body = %s", recCSV.Code, recCSV.Body.String())
	}
	if ct := recCSV.Header().Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/csv; charset=utf-8", ct)
	}
	if cd := recCSV.Header().Get("Content-Disposition"); cd != `attachment; filename="prism-aggregate-analytics.csv"` {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	rows, err := csv.NewReader(strings.NewReader(recCSV.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	if len(rows) != 3 { // header + 2 harness groups
		t.Fatalf("csv rows = %d, want 3:\n%s", len(rows), recCSV.Body.String())
	}
	headerIdx := map[string]int{}
	for i, col := range rows[0] {
		headerIdx[col] = i
	}
	for _, reqCol := range []string{
		"group_key", "axis.harness", "total_trials", "completed_trials", "passed_trials",
		"pass_rate", "avg_score", "avg_turns", "avg_input_tokens", "avg_output_tokens",
		"total_cost_usd", "avg_duration_ms", "avg_tool_calls", "avg_net_requests",
	} {
		if _, ok := headerIdx[reqCol]; !ok {
			t.Fatalf("missing expected CSV column %q in headers %v", reqCol, rows[0])
		}
	}
	if rows[1][headerIdx["group_key"]] != "harness=h1" || rows[1][headerIdx["pass_rate"]] != "1" || rows[1][headerIdx["avg_duration_ms"]] != "1000" {
		t.Fatalf("unexpected row 1: %v", rows[1])
	}
	if rows[2][headerIdx["group_key"]] != "harness=h2" || rows[2][headerIdx["pass_rate"]] != "0" || rows[2][headerIdx["avg_score"]] != "0.4" {
		t.Fatalf("unexpected row 2: %v", rows[2])
	}

	// 3. CSV download via query parameter ?format=csv
	recCSVQuery := doReq(h, http.MethodPost, "/api/v1/analytics/aggregate?format=csv", bytes.NewReader(jsonPayload), "application/json")
	if recCSVQuery.Code != http.StatusOK {
		t.Fatalf("query csv status = %d, body = %s", recCSVQuery.Code, recCSVQuery.Body.String())
	}
	if ct := recCSVQuery.Header().Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Fatalf("query csv Content-Type = %q", ct)
	}
	if !strings.Contains(recCSVQuery.Body.String(), "model=m1|harness=h1") {
		t.Fatalf("expected group key in query csv body, got:\n%s", recCSVQuery.Body.String())
	}
}

func TestAggregateAnalyticsErrors(t *testing.T) {
	srv, _, cleanup := newTestServer(t, 0)
	defer cleanup()
	h := srv.Handler()

	// Seed one real job so invalid benchmark_align / partial missing job tests are realistic
	seedAggregateJob(t, srv, &domain.Job{
		ID: "job_exists", Name: "Existing", Status: domain.StatusCompleted, Mode: "dry_run", CreatedAt: time.Now().UTC(),
	}, nil)

	cases := []struct {
		name       string
		target     string
		body       string
		wantStatus int
	}{
		{
			name:       "invalid json",
			target:     "/api/v1/analytics/aggregate",
			body:       `{not-json`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "empty job_ids",
			target:     "/api/v1/analytics/aggregate",
			body:       `{"job_ids":[]}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "whitespace-only job_ids",
			target:     "/api/v1/analytics/aggregate",
			body:       `{"job_ids":["  ", ""]}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "invalid benchmark_align",
			target:     "/api/v1/analytics/aggregate",
			body:       `{"job_ids":["job_exists"],"benchmark_align":"overlap"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "invalid format",
			target:     "/api/v1/analytics/aggregate",
			body:       `{"job_ids":["job_exists"],"format":"xml"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "missing job",
			target:     "/api/v1/analytics/aggregate",
			body:       `{"job_ids":["job_exists","job_missing_999"]}`,
			wantStatus: http.StatusNotFound,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doReq(h, http.MethodPost, tc.target, strings.NewReader(tc.body), "application/json")
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestAggregateAnalyticsZIPExport(t *testing.T) {
	srv, _, cleanup := newTestServer(t, 0)
	defer cleanup()
	h := srv.Handler()
	now := time.Now().UTC()

	// Seed trace files on disk for two separate jobs (one shared benchmark "b_common", one disjoint "b_only_a")
	dirA1 := srv.artifacts.TrialDir("job_zip_a", "tr_za_1")
	dirA2 := srv.artifacts.TrialDir("job_zip_a", "tr_za_2")
	dirB1 := srv.artifacts.TrialDir("job_zip_b", "tr_zb_1")
	for _, d := range []string{filepath.Join(dirA1, "logs"), filepath.Join(dirA2, "logs"), filepath.Join(dirB1, "logs")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	_ = os.WriteFile(filepath.Join(dirA1, "logs", "llm_trace.jsonl"), []byte(`{"seq":1,"trial_id":"tr_za_1","stream":"llm"}`+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dirA2, "logs", "llm_trace.jsonl"), []byte(`{"seq":1,"trial_id":"tr_za_2","stream":"llm"}`+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dirB1, "logs", "llm_trace.jsonl"), []byte(`{"seq":1,"trial_id":"tr_zb_1","stream":"llm"}`+"\n"), 0o644)

	jobA := &domain.Job{ID: "job_zip_a", Name: "Exp A", Status: domain.StatusCompleted, Mode: "docker", CreatedAt: now}
	jobB := &domain.Job{ID: "job_zip_b", Name: "Exp B", Status: domain.StatusCompleted, Mode: "docker", CreatedAt: now}
	seedAggregateJob(t, srv, jobA, []domain.Trial{
		{
			ID: "tr_za_1", JobID: jobA.ID, GroupKey: "harness=claude-code|model=m1", RepeatIndex: 1, Status: domain.StatusCompleted,
			Axes: map[string]string{"harness": "claude-code", "model": "m1", "benchmark": "b_common", "toolset": "web+crypto"},
			Reward: &domain.Reward{Passed: true, Score: 1.0}, ArtifactDir: dirA1,
		},
		{
			ID: "tr_za_2", JobID: jobA.ID, GroupKey: "harness=claude-code|model=m1", RepeatIndex: 1, Status: domain.StatusCompleted,
			Axes: map[string]string{"harness": "claude-code", "model": "m1", "benchmark": "b_only_a", "toolset": "web+crypto"},
			Reward: &domain.Reward{Passed: false, Score: 0.0}, ArtifactDir: dirA2,
		},
	})
	seedAggregateJob(t, srv, jobB, []domain.Trial{
		{
			ID: "tr_zb_1", JobID: jobB.ID, GroupKey: "harness=codex-cli|model=m2", RepeatIndex: 1, Status: domain.StatusCompleted,
			Axes: map[string]string{"harness": "codex-cli", "model": "m2", "benchmark": "b_common", "toolset": "crypto+web"},
			Reward: &domain.Reward{Passed: true, Score: 1.0}, ArtifactDir: dirB1,
		},
	})

	body, _ := json.Marshal(map[string]any{
		"job_ids":         []string{jobA.ID, jobB.ID},
		"benchmark_align": "intersection",
		"group_by":        []string{"harness", "model"},
		"format":          "zip",
	})
	rec := doReq(h, http.MethodPost, "/api/v1/analytics/aggregate", bytes.NewReader(body), "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("zip status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("Content-Type = %q, want application/zip", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "prism-aggregate-2jobs-intersection.zip") {
		t.Fatalf("unexpected Content-Disposition = %q", cd)
	}

	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	entries := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open entry %s: %v", f.Name, err)
		}
		raw, _ := io.ReadAll(rc)
		_ = rc.Close()
		entries[f.Name] = string(raw)
	}

	for _, want := range []string{
		"schema.json",
		"job.json",
		"aggregate.json",
		"aggregate_groups.csv",
		"trials.jsonl",
		"trials.csv",
		"ablation.json",
		"traces/tr_za_1/llm_trace.jsonl",
		"traces/tr_zb_1/llm_trace.jsonl",
	} {
		if _, ok := entries[want]; !ok {
			t.Fatalf("expected %q in aggregated zip, got keys=%v", want, reflect.ValueOf(entries).MapKeys())
		}
	}
	// Disjoint benchmark trial tr_za_2 must be excluded under intersection alignment!
	if _, excluded := entries["traces/tr_za_2/llm_trace.jsonl"]; excluded {
		t.Fatalf("expected non-common benchmark trace tr_za_2 excluded under intersection alignment")
	}
	if !strings.Contains(entries["schema.json"], `"prismbench.export.v1"`) {
		t.Fatalf("expected prismbench.export.v1 schema_version, got: %s", entries["schema.json"])
	}
	if !strings.Contains(entries["trials.jsonl"], `"toolset":"crypto+web"`) {
		t.Fatalf("expected canonicalized toolset in trials.jsonl, got: %s", entries["trials.jsonl"])
	}
}
