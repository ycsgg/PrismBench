package api

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

func TestAssistantSessionCRUDAndToolLoopWithDraftAndApproval(t *testing.T) {
	srv, _, cleanup := newTestServer(t, 0)
	defer cleanup()
	ctx := context.Background()

	// Seed basic assets so draft_experiment compiles strictly
	var llmStep atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		step := llmStep.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		sendChunk := func(payload map[string]any) {
			b, _ := json.Marshal(payload)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", string(b))
			flusher.Flush()
		}

		switch step {
		case 1:
			// Ask to call list_jobs and draft_experiment
			sendChunk(map[string]any{
				"choices": []map[string]any{{
					"delta": map[string]any{
						"reasoning_content": "Let me inspect jobs and draft an experiment.",
						"tool_calls": []map[string]any{
							{
								"index": 0,
								"id":    "call_1",
								"function": map[string]any{
									"name":      "list_jobs",
									"arguments": `{"limit":5}`,
								},
							},
							{
								"index": 1,
								"id":    "call_2",
								"function": map[string]any{
									"name":      "draft_experiment",
									"arguments": `{"name":"AI Draft Run","repeats":1,"concurrency":2,"models":["m_test"],"harnesses":["h_test"],"benchmarks":["b_test"],"net_profiles":["n_test"]}`,
								},
							},
						},
					},
				}},
			})
		case 2:
			sendChunk(map[string]any{
				"choices": []map[string]any{{
					"delta": map[string]any{
						"content": "Draft ready! Click Load into Builder.",
					},
				}},
			})
		case 3:
			// High-risk cancel_job call requiring user approval
			sendChunk(map[string]any{
				"choices": []map[string]any{{
					"delta": map[string]any{
						"tool_calls": []map[string]any{{
							"index": 0,
							"id":    "call_cancel",
							"function": map[string]any{
								"name":      "cancel_job",
								"arguments": `{"job_id":"job_target_1","reason":"stalled"}`,
							},
						}},
					},
				}},
			})
		default:
			sendChunk(map[string]any{
				"choices": []map[string]any{{
					"delta": map[string]any{
						"content": "Understood, stopping cancelled per your rejection.",
					},
				}},
			})
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer mockLLM.Close()

	assets := []*domain.Asset{
		{
			ID: "m_test", Kind: domain.AssetKindModel, Name: "Mock Model",
			Spec: map[string]any{"protocol": "openai_chat", "base_url": mockLLM.URL, "upstream_model": "mock-gpt"},
		},
		{
			ID: "h_test", Kind: domain.AssetKindHarness, Name: "Mock Harness",
			Spec: map[string]any{"image": "alpine:latest", "invoke_cmd": []any{"echo", "{{instruction}}"}},
		},
		{
			ID: "n_test", Kind: domain.AssetKindNetProfile, Name: "Offline",
			Spec: map[string]any{"mode": "offline"},
		},
		{
			ID: "b_test", Kind: domain.AssetKindBenchmark, Name: "Bench 1",
			Spec: map[string]any{"task_dir": "/tmp/b_test"},
		},
	}
	for _, a := range assets {
		if err := srv.store.UpsertAsset(ctx, a); err != nil {
			t.Fatalf("UpsertAsset(%s): %v", a.ID, err)
		}
	}
	seedAggregateJob(t, srv, &domain.Job{
		ID:        "job_target_1",
		Name:      "Active Test Job",
		Status:    domain.StatusRunning,
		CreatedAt: time.Now().UTC(),
	}, []domain.Trial{{
		ID:     "tr_target_1",
		JobID:  "job_target_1",
		Status: domain.StatusRunning,
	}})

	h := srv.Handler()

	// 1. List tools
	toolsRR := doReq(h, http.MethodGet, "/api/v1/assistant/tools", nil, "")
	if toolsRR.Code != http.StatusOK ||
		!strings.Contains(toolsRR.Body.String(), "traj_get_trial_digest") ||
		!strings.Contains(toolsRR.Body.String(), "draft_experiment") ||
		!strings.Contains(toolsRR.Body.String(), "run_analysis_python") ||
		!strings.Contains(toolsRR.Body.String(), "render_chart") {
		t.Fatalf("unexpected tools response (%d): %s", toolsRR.Code, toolsRR.Body.String())
	}

	// 2. Create session
	createBody, _ := json.Marshal(map[string]any{"model_id": "m_test", "context_job_ids": []string{"job_target_1"}})
	createRR := doReq(h, http.MethodPost, "/api/v1/assistant/sessions", bytes.NewReader(createBody), "application/json")
	if createRR.Code != http.StatusCreated {
		t.Fatalf("create session status=%d body=%s", createRR.Code, createRR.Body.String())
	}
	var sess domain.AssistantSession
	if err := json.Unmarshal(createRR.Body.Bytes(), &sess); err != nil || sess.ID == "" {
		t.Fatalf("decode session: %v", err)
	}

	// 3. Chat turn 1: triggers list_jobs + draft_experiment + text delta
	chatBody, _ := json.Marshal(map[string]any{"message": "Draft a quick run", "model_id": "m_test"})
	chatRR := doReq(h, http.MethodPost, "/api/v1/assistant/sessions/"+sess.ID+"/chat", bytes.NewReader(chatBody), "application/json")
	if chatRR.Code != http.StatusOK {
		t.Fatalf("chat status=%d body=%s", chatRR.Code, chatRR.Body.String())
	}
	sseText := chatRR.Body.String()
	for _, want := range []string{"event: thinking_delta", "event: tool_start", "event: tool_end", `"draft_card"`, "Draft ready!", "event: done"} {
		if !strings.Contains(sseText, want) {
			t.Fatalf("expected %q in SSE stream, got:\n%s", want, sseText)
		}
	}

	// Verify persisted session detail
	getRR := doReq(h, http.MethodGet, "/api/v1/assistant/sessions/"+sess.ID, nil, "")
	if getRR.Code != http.StatusOK {
		t.Fatalf("get session status=%d", getRR.Code)
	}
	var detail struct {
		Session  domain.AssistantSession   `json:"session"`
		Messages []domain.AssistantMessage `json:"messages"`
	}
	if err := json.Unmarshal(getRR.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	// user + assistant(tool_calls) + tool(list_jobs) + tool(draft_experiment) + assistant(final) = 5
	if len(detail.Messages) != 5 {
		t.Fatalf("expected 5 persisted messages, got %d", len(detail.Messages))
	}

	// 4. Chat turn 2: high-risk cancel_job -> wait for approval_required -> reject via HTTP!
	liveSrv := httptest.NewServer(h)
	defer liveSrv.Close()

	chatBody2, _ := json.Marshal(map[string]any{"message": "Cancel job_target_1", "model_id": "m_test"})
	resp, err := http.Post(liveSrv.URL+"/api/v1/assistant/sessions/"+sess.ID+"/chat", "application/json", bytes.NewReader(chatBody2))
	if err != nil {
		t.Fatalf("POST chat 2: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	sawApproval := false
	sawResolved := false
	sawDone := false
	for {
		line, readErr := reader.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "data:") {
			dataStr := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			var ev map[string]any
			if json.Unmarshal([]byte(dataStr), &ev) == nil {
				switch ev["type"] {
				case "approval_required":
					sawApproval = true
					apprID, _ := ev["approval_id"].(string)
					go func(id string) {
						decBody, _ := json.Marshal(map[string]any{"approved": false, "reason": "keep running"})
						r2, err := http.Post(liveSrv.URL+"/api/v1/assistant/approvals/"+id, "application/json", bytes.NewReader(decBody))
						if err == nil {
							_ = r2.Body.Close()
						}
					}(apprID)
				case "approval_resolved":
					sawResolved = true
				case "done":
					sawDone = true
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	if !sawApproval || !sawResolved || !sawDone {
		t.Fatalf("expected approval lifecycle events, got approval=%v resolved=%v done=%v", sawApproval, sawResolved, sawDone)
	}

	// Because user rejected cancel_job, job_target_1 MUST still be running!
	stillJob, _ := srv.store.GetJob(ctx, "job_target_1")
	if stillJob == nil || stillJob.Status != domain.StatusRunning {
		t.Fatalf("expected job_target_1 to remain running after rejection, got %+v", stillJob)
	}
}

func TestAssistantPrismTrajBridgeAutoMountAndCall(t *testing.T) {
	mockTraj := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/datasets":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dataset": map[string]any{"id": "ds_mock_1", "label": "Mock", "trial_count": 1},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/datasets/ds_mock_1/trials":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"trials": []map[string]any{{"id": "tr_pt_1"}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tools/get_trial_digest":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"trial_id": body["trial_id"], "status": "completed", "summary": "digest ok"},
				"meta": map[string]any{"tool": "get_trial_digest", "approx_tokens": 42},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockTraj.Close()

	srv, _, cleanup := newTestServer(t, 0)
	defer cleanup()
	srv.prismTrajURL = mockTraj.URL
	srv.prismTrajClient = mockTraj.Client()

	seedRichExportableJob(t, srv, "job_pt_1", "PrismTraj Bridge Job", []string{"bench-1"})
	trials, _ := srv.store.ListTrialsByJob(context.Background(), "job_pt_1")
	if len(trials) == 0 {
		t.Fatalf("expected seeded trial")
	}

	rawArgs, _ := json.Marshal(map[string]any{"trial_id": trials[0].ID})
	res := srv.makePrismTrajTrialTool("get_trial_digest")(context.Background(), rawArgs)
	if !res.OK || !strings.Contains(res.Text, "digest ok") {
		t.Fatalf("expected bridged PrismTraj digest OK, got ok=%v text=%s", res.OK, res.Text)
	}
}

func TestAssistantAnalyticsSandboxSnapshotAndRenderChart(t *testing.T) {
	srv, _, cleanup := newTestServer(t, 0)
	defer cleanup()
	ctx := context.Background()

	// Seed a model with a secret api_key to verify the sandbox snapshot NEVER leaks secrets
	const secretKey = "sk-super-secret-do-not-leak-999"
	if err := srv.store.UpsertAsset(ctx, &domain.Asset{
		ID:   "m_secret",
		Kind: domain.AssetKindModel,
		Name: "Secret Model",
		Spec: map[string]any{"api_key": secretKey, "base_url": "https://example.invalid"},
	}); err != nil {
		t.Fatalf("UpsertAsset(model): %v", err)
	}

	benchAssets := []*domain.Asset{
		{ID: "task_common_both", Kind: domain.AssetKindBenchmark, Name: "Common Both", Tags: []string{"crypto", "suite"}, Spec: map[string]any{}},
		{ID: "task_common_div", Kind: domain.AssetKindBenchmark, Name: "Common Divergent", Tags: []string{"web", "suite"}, Spec: map[string]any{}},
	}
	for _, a := range benchAssets {
		if err := srv.store.UpsertAsset(ctx, a); err != nil {
			t.Fatalf("UpsertAsset(%s): %v", a.ID, err)
		}
	}

	now := time.Now().UTC()
	seedAggregateJob(t, srv, &domain.Job{
		ID: "job_sb_a", Name: "Exp A", Status: domain.StatusCompleted, CreatedAt: now,
	}, []domain.Trial{
		{
			ID: "tr_sb_a1", JobID: "job_sb_a", Status: domain.StatusCompleted,
			Axes: map[string]string{
				domain.AssetKindBenchmark: "task_common_both",
				domain.AssetKindModel:     "model_a",
				domain.AssetKindHarness:   "h1",
				domain.AssetKindToolset:   "pwn+crypto",
			},
			Reward:     &domain.Reward{Passed: true, Score: 1},
			CostNative: 0.20, Currency: "USD", Turns: 4, ToolCalls: 6, InputTokens: 1000, OutputTokens: 200, CachedTokens: 500, DurationMS: 60_000,
		},
		{
			ID: "tr_sb_a2", JobID: "job_sb_a", Status: domain.StatusCompleted,
			Axes: map[string]string{
				domain.AssetKindBenchmark: "task_common_div",
				domain.AssetKindModel:     "model_a",
				domain.AssetKindHarness:   "h1",
				domain.AssetKindToolset:   "crypto+pwn",
			},
			Reward:     &domain.Reward{Passed: true, Score: 1},
			CostNative: 0.80, Currency: "USD", Turns: 16, ToolCalls: 20, InputTokens: 4000, OutputTokens: 800, CachedTokens: 1000, DurationMS: 300_000,
		},
	})

	// 1. Verify sanitized snapshot export
	dbPath, err := srv.analyticsSandbox.RefreshSnapshot(ctx)
	if err != nil {
		t.Fatalf("RefreshSnapshot: %v", err)
	}
	rawBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read snapshot db: %v", err)
	}
	if bytes.Contains(rawBytes, []byte(secretKey)) {
		t.Fatalf("SECURITY VIOLATION: snapshot analytics.db leaked model api_key!")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dbPath), "prism.py")); err != nil {
		t.Fatalf("expected prism.py helper next to analytics.db: %v", err)
	}

	snapDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open snapshot db: %v", err)
	}
	defer snapDB.Close()

	var toolsetA, toolsetB, tagsCSV string
	var passedInt int
	var cost float64
	if err := snapDB.QueryRow(`SELECT toolset, benchmark_tags_csv, passed, cost FROM trials WHERE id = 'tr_sb_a1'`).Scan(&toolsetA, &tagsCSV, &passedInt, &cost); err != nil {
		t.Fatalf("query tr_sb_a1: %v", err)
	}
	if err := snapDB.QueryRow(`SELECT toolset FROM trials WHERE id = 'tr_sb_a2'`).Scan(&toolsetB); err != nil {
		t.Fatalf("query tr_sb_a2: %v", err)
	}
	if toolsetA != "crypto+pwn" || toolsetB != "crypto+pwn" {
		t.Fatalf("expected canonicalized toolset 'crypto+pwn', got %q and %q", toolsetA, toolsetB)
	}
	if tagsCSV != "crypto,suite" || passedInt != 1 || cost != 0.20 {
		t.Fatalf("unexpected flattened trial row: tags=%q passed=%d cost=%v", tagsCSV, passedInt, cost)
	}

	// 2. Verify run_analysis_python tool handling via mock runner (OK + non-zero exit)
	srv.analyticsSandbox.execOverride = func(_ context.Context, snapDir, code string, jobIDs []string, _ time.Duration) (sandboxExecOutput, error) {
		if strings.Contains(code, "raise ValueError") {
			return sandboxExecOutput{ExitCode: 1, Stderr: "ValueError: bad filter", DurationMS: 12}, nil
		}
		return sandboxExecOutput{ExitCode: 0, Stdout: `{"ok": true, "rows": 2}`, DurationMS: 25, ColdStart: false}, nil
	}

	okArgs, _ := json.Marshal(map[string]any{"code": "import prism\nprint('ok')", "job_ids": []string{"job_sb_a"}})
	okRes := srv.toolRunAnalysisPython(ctx, okArgs)
	if !okRes.OK || !strings.Contains(okRes.Text, `\"rows\": 2`) {
		t.Fatalf("expected run_analysis_python OK, got ok=%v text=%s", okRes.OK, okRes.Text)
	}

	errArgs, _ := json.Marshal(map[string]any{"code": "raise ValueError('bad filter')"})
	errRes := srv.toolRunAnalysisPython(ctx, errArgs)
	if errRes.OK || !strings.Contains(errRes.Text, "bad filter") {
		t.Fatalf("expected run_analysis_python error with stderr, got ok=%v text=%s", errRes.OK, errRes.Text)
	}

	// 3. render_chart validation: valid bar, scatter, heatmap, pie + invalid specs
	validCharts := []map[string]any{
		{
			"chart_type": "bar",
			"title":      "Mutually Passed Avg Cost",
			"unit":       "$",
			"categories": []string{"model_a", "model_b"},
			"series":     []map[string]any{{"name": "Avg Cost", "values": []float64{0.2, 0.5}}},
		},
		{
			"chart_type":           "scatter",
			"title":                "Cost vs Pass Rate Pareto",
			"show_pareto_frontier": true,
			"points": []map[string]any{
				{"label": "model_a", "x": 0.2, "y": 100, "pareto": true},
				{"label": "model_b", "x": 0.5, "y": 100, "pareto": false},
			},
		},
		{
			"chart_type": "heatmap",
			"title":      "Task Outcome Matrix",
			"rows":       []string{"task_common_both"},
			"columns":    []string{"model_a", "model_b"},
			"cells": []map[string]any{
				{"row": "task_common_both", "col": "model_a", "value": 4, "status": "pass"},
				{"row": "task_common_both", "col": "model_b", "value": 10, "status": "pass"},
			},
		},
		{
			"chart_type": "pie",
			"title":      "Outcome Breakdown",
			"slices":     []map[string]any{{"name": "passed", "value": 2}, {"name": "wall_timeout", "value": 1}},
		},
	}
	for _, spec := range validCharts {
		b, _ := json.Marshal(spec)
		r := srv.toolRenderChart(ctx, b)
		if !r.OK || r.ChartCard == nil {
			t.Fatalf("expected valid %v chart to succeed, got ok=%v text=%s", spec["chart_type"], r.OK, r.Text)
		}
	}

	invalidCharts := []map[string]any{
		{"chart_type": "bar", "title": "", "categories": []string{"a"}, "series": []map[string]any{{"name": "s", "values": []float64{1}}}},
		{"chart_type": "bar", "title": "Mismatch", "categories": []string{"a", "b"}, "series": []map[string]any{{"name": "s", "values": []float64{1}}}},
		{"chart_type": "scatter", "title": "Empty", "points": []any{}},
		{"chart_type": "unknown", "title": "Bad"},
	}
	for _, spec := range invalidCharts {
		b, _ := json.Marshal(spec)
		r := srv.toolRenderChart(ctx, b)
		if r.OK {
			t.Fatalf("expected invalid chart %+v to fail, but got OK", spec)
		}
	}
}

func TestAssistantAnalyticsSandboxRealDocker(t *testing.T) {
	if exec.Command("docker", "image", "inspect", DefaultAnalyticsSandboxImage).Run() != nil {
		t.Skipf("skipping real Docker sandbox test: %s not reachable/built", DefaultAnalyticsSandboxImage)
	}

	srv, _, cleanup := newTestServer(t, 0)
	defer cleanup()
	ctx := context.Background()

	now := time.Now().UTC()
	seedAggregateJob(t, srv, &domain.Job{
		ID: "job_dk_a", Name: "Exp A", Status: domain.StatusCompleted, CreatedAt: now,
	}, []domain.Trial{
		{
			ID: "tr_dk_a1", JobID: "job_dk_a", Status: domain.StatusCompleted,
			Axes:       map[string]string{domain.AssetKindBenchmark: "t_shared", domain.AssetKindModel: "model_a", domain.AssetKindHarness: "h1"},
			Reward:     &domain.Reward{Passed: true, Score: 1},
			CostNative: 0.20, Currency: "USD", Turns: 4, DurationMS: 60_000,
		},
		{
			ID: "tr_dk_a2", JobID: "job_dk_a", Status: domain.StatusCompleted,
			Axes:       map[string]string{domain.AssetKindBenchmark: "t_only_a_pass", domain.AssetKindModel: "model_a", domain.AssetKindHarness: "h1"},
			Reward:     &domain.Reward{Passed: true, Score: 1},
			CostNative: 0.90, Currency: "USD", Turns: 20, DurationMS: 300_000,
		},
	})
	seedAggregateJob(t, srv, &domain.Job{
		ID: "job_dk_b", Name: "Exp B", Status: domain.StatusCompleted, CreatedAt: now,
	}, []domain.Trial{
		{
			ID: "tr_dk_b1", JobID: "job_dk_b", Status: domain.StatusCompleted,
			Axes:       map[string]string{domain.AssetKindBenchmark: "t_shared", domain.AssetKindModel: "model_b", domain.AssetKindHarness: "h1"},
			Reward:     &domain.Reward{Passed: true, Score: 1},
			CostNative: 0.50, Currency: "USD", Turns: 10, DurationMS: 180_000,
		},
		{
			ID: "tr_dk_b2", JobID: "job_dk_b", Status: domain.StatusCompleted,
			Axes:       map[string]string{domain.AssetKindBenchmark: "t_only_a_pass", domain.AssetKindModel: "model_b", domain.AssetKindHarness: "h1"},
			Reward:     &domain.Reward{Passed: false, Score: 0},
			CostNative: 1.20, Currency: "USD", Turns: 25, DurationMS: 420_000,
		},
	})

	// 1. Cold start: dynamic cohort filter written in Python using pandas + scipy
	script := `
import json, prism, pandas as pd, numpy as np
from scipy import stats

df = prism.load_trials(prism.PINNED_JOB_IDS)
# Dynamically find tasks passed by EVERY model in the dataset
models = sorted(df['model'].unique())
passed_pivot = df.pivot_table(index='benchmark', columns='model', values='passed', aggfunc='any', fill_value=False)
both_passed = passed_pivot[passed_pivot.all(axis=1)].index.tolist()
sub = df[df['benchmark'].isin(both_passed)]
agg = sub.groupby('model').agg(avg_cost=('cost', 'mean'), avg_turns=('turns', 'mean')).round(4).to_dict(orient='index')
print(json.dumps({"both_passed": both_passed, "agg": agg, "scipy_ok": hasattr(stats, "ttest_ind")}))
`
	out1, err := srv.analyticsSandbox.RunPython(ctx, script, []string{"job_dk_a", "job_dk_b"}, 20*time.Second)
	if err != nil {
		t.Fatalf("RunPython cold start failed: %v", err)
	}
	if out1.ExitCode != 0 || !out1.ColdStart {
		t.Fatalf("expected cold start exit 0, got exit=%d cold=%v stderr=%s", out1.ExitCode, out1.ColdStart, out1.Stderr)
	}
	var parsed struct {
		BothPassed []string                      `json:"both_passed"`
		Agg        map[string]map[string]float64 `json:"agg"`
		ScipyOK    bool                          `json:"scipy_ok"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out1.Stdout)), &parsed); err != nil {
		t.Fatalf("decode stdout %q: %v", out1.Stdout, err)
	}
	if len(parsed.BothPassed) != 1 || parsed.BothPassed[0] != "t_shared" || !parsed.ScipyOK {
		t.Fatalf("unexpected cohort result: %+v", parsed)
	}
	if parsed.Agg["model_a"]["avg_cost"] != 0.2 || parsed.Agg["model_b"]["avg_cost"] != 0.5 {
		t.Fatalf("unexpected filtered metrics: %+v", parsed.Agg)
	}

	// 2. Warm reuse + read-only & no-network security enforcement
	secScript := `
import json, socket
ro_blocked = False
try:
    with open('/data/evil.txt', 'w') as f:
        f.write('bad')
except OSError:
    ro_blocked = True

net_blocked = False
try:
    s = socket.create_connection(('1.1.1.1', 80), timeout=1)
    s.close()
except OSError:
    net_blocked = True

print(json.dumps({"ro_blocked": ro_blocked, "net_blocked": net_blocked}))
`
	out2, err := srv.analyticsSandbox.RunPython(ctx, secScript, nil, 10*time.Second)
	if err != nil || out2.ExitCode != 0 {
		t.Fatalf("warm security probe failed: err=%v exit=%d stderr=%s", err, out2.ExitCode, out2.Stderr)
	}
	if out2.ColdStart {
		t.Fatalf("expected second call to reuse warm persistent container, but got cold_start=true")
	}
	if !strings.Contains(out2.Stdout, `"ro_blocked": true`) || !strings.Contains(out2.Stdout, `"net_blocked": true`) {
		t.Fatalf("SECURITY FAILURE in sandbox: %s", out2.Stdout)
	}
	t.Logf("Real Docker analytics sandbox verified! cold=%dms warm=%dms", out1.DurationMS, out2.DurationMS)
}

func TestAssistantLLMRetryClassification(t *testing.T) {
	retryable := []error{
		errEmptyAssistantStream,
		fmt.Errorf("upstream LLM HTTP 429: rate limit exceeded"),
		fmt.Errorf("upstream LLM HTTP 502: bad gateway"),
		fmt.Errorf("upstream LLM HTTP 503: service unavailable"),
		fmt.Errorf("read tcp: connection reset by peer"),
		fmt.Errorf("unexpected EOF"),
	}
	for _, err := range retryable {
		if !isRetryableAssistantLLMError(err) {
			t.Fatalf("expected retryable for %v", err)
		}
	}
	nonRetryable := []error{
		nil,
		fmt.Errorf("upstream LLM HTTP 400: invalid request"),
		fmt.Errorf("upstream LLM HTTP 401: invalid api key"),
		fmt.Errorf("upstream LLM HTTP 404: model not found"),
	}
	for _, err := range nonRetryable {
		if isRetryableAssistantLLMError(err) {
			t.Fatalf("expected non-retryable for %v", err)
		}
	}
}

func TestSanitizeAssistantHistoryForLLM(t *testing.T) {
	raw := []domain.AssistantMessage{
		{Role: "user", Content: "analyze job"},
		{Role: "tool", ToolCallID: "orphan_0", ToolName: "list_jobs", Content: "{}"},
		{
			Role: "assistant",
			ToolCalls: []domain.AssistantToolCall{
				{ID: "call_1", Name: "get_job_detail", Arguments: `{}`},
				{ID: "call_2", Name: "run_analysis_python", Arguments: `{"code":"print(1)"}`},
			},
		},
		// Only call_1 finished before abort/reload; call_2 is missing.
		{Role: "tool", ToolCallID: "call_1", ToolName: "get_job_detail", ToolOK: true, Content: `{"ok":true}`},
		{Role: "user", Content: "please continue"},
	}

	got := sanitizeAssistantHistoryForLLM(raw)
	if len(got) != 5 {
		t.Fatalf("expected 5 sanitized messages (user, assistant, tool call_1, synthetic tool call_2, user), got %d: %+v", len(got), got)
	}
	if got[0].Role != "user" || got[1].Role != "assistant" ||
		got[2].Role != "tool" || got[2].ToolCallID != "call_1" ||
		got[3].Role != "tool" || got[3].ToolCallID != "call_2" || got[3].ToolOK ||
		got[4].Role != "user" {
		t.Fatalf("unexpected sanitized sequence: %+v", got)
	}
}

func TestIsSandboxContainerCompatible(t *testing.T) {
	snap := "/tmp/prism/data"
	if !isSandboxContainerCompatible(sandboxContainerInspection{
		exists:    true,
		running:   true,
		image:     DefaultAnalyticsSandboxImage,
		dataMount: "/tmp/prism/data/",
	}, snap) {
		t.Fatalf("expected compatible running container with matching mount")
	}
	if isSandboxContainerCompatible(sandboxContainerInspection{
		exists:    true,
		running:   false,
		dataMount: snap,
	}, snap) {
		t.Fatalf("expected non-running container to be incompatible")
	}
	if isSandboxContainerCompatible(sandboxContainerInspection{
		exists:    true,
		running:   true,
		dataMount: "/other/path",
	}, snap) {
		t.Fatalf("expected mismatched mount container to be incompatible")
	}
}
