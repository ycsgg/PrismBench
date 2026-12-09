package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type handlerRoundTripper struct {
	h http.Handler
}

func (rt handlerRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rt.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

func runCLIForTest(t *testing.T, cmd string, args ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	prevOut := stdout
	stdout = &buf
	defer func() { stdout = prevOut }()
	err := dispatch(cmd, args)
	return buf.String(), err
}

func TestAssetsInitAndValidateAllEightKinds(t *testing.T) {
	ws := t.TempDir()

	cases := []struct {
		args         []string
		expectedPath string
		wantKind     string
		wantID       string
	}{
		{
			args: []string{"init", "model", "my-deepseek", "--workspace", ws, "--name", "My DeepSeek", "--base-url", "http://127.0.0.1:3425/v1", "--protocol", "openai_chat", "--upstream-model", "deepseek-chat", "--api-key", "sk-1", "--max-concurrency", "4", "--max-output-tokens", "8192", "--currency", "CNY", "--price-input", "2.0", "--price-output", "8.0", "--price-cache-read", "0.2", "--tags", "local,cn", "--json"},
			expectedPath: filepath.Join(ws, "adapters", "models", "my-deepseek.yaml"),
			wantKind:     "model",
			wantID:       "my-deepseek",
		},
		{
			args: []string{"init", "harness", "my-agent", "--workspace", ws, "--layer-image", "prismbench/my-agent:local", "--protocol", "anthropic_messages", "--mcp-format", "claude_json", "--multi-slot", "--json"},
			expectedPath: filepath.Join(ws, "adapters", "harnesses", "my-agent.yaml"),
			wantKind:     "harness",
			wantID:       "my-agent",
		},
		{
			args: []string{"init", "prompt", "verify-first", "--workspace", ws, "--strategy", "append", "--content", "Verify everything.", "--json"},
			expectedPath: filepath.Join(ws, "adapters", "prompts", "verify-first.yaml"),
			wantKind:     "prompt",
			wantID:       "verify-first",
		},
		{
			args: []string{"init", "context", "hint-ctx", "--workspace", ws, "--discovery", "catalog_hint", "--instruction", "Use tooldock", "--json"},
			expectedPath: filepath.Join(ws, "adapters", "contexts", "hint-ctx.yaml"),
			wantKind:     "context",
			wantID:       "hint-ctx",
		},
		{
			args: []string{"init", "toolset", "cyber-suite", "--workspace", ws, "--pods", "re,web,crypto", "--json"},
			expectedPath: filepath.Join(ws, "adapters", "toolsets", "cyber-suite.yaml"),
			wantKind:     "toolset",
			wantID:       "cyber-suite",
		},
		{
			args: []string{"init", "mcp", "custom-mcp", "--workspace", ws, "--transport", "stdio", "--command", "python3", "--args", "-u,server.py", "--prefix", "custom_", "--json"},
			expectedPath: filepath.Join(ws, "adapters", "mcp", "custom-mcp.yaml"),
			wantKind:     "mcp",
			wantID:       "custom-mcp",
		},
		{
			args: []string{"init", "net_profile", "filtered-llm", "--workspace", ws, "--mode", "filtered_egress", "--time-cutoff-engine", "llm", "--content-guard-engine", "rule", "--json"},
			expectedPath: filepath.Join(ws, "adapters", "net-profiles", "filtered-llm.yaml"),
			wantKind:     "net_profile",
			wantID:       "filtered-llm",
		},
		{
			args: []string{"init", "benchmark", "obj-task-01", "--workspace", ws, "--grading", "objective", "--tags", "cyber,re", "--json"},
			expectedPath: filepath.Join(ws, "benchmarks", "obj-task-01"),
			wantKind:     "benchmark",
			wantID:       "obj-task-01",
		},
		{
			args: []string{"init", "benchmark", "subj-ui-01", "--workspace", ws, "--grading", "subjective", "--deliverable-kind", "web_preview", "--deliverable-path", "index.html", "--tags", "ui,subjective", "--json"},
			expectedPath: filepath.Join(ws, "benchmarks", "subj-ui-01"),
			wantKind:     "benchmark",
			wantID:       "subj-ui-01",
		},
	}

	for _, tc := range cases {
		out, err := runCLIForTest(t, "assets", tc.args...)
		if err != nil {
			t.Fatalf("assets init %s/%s failed: %v (out=%s)", tc.wantKind, tc.wantID, err, out)
		}
		if _, err := os.Stat(tc.expectedPath); err != nil {
			t.Fatalf("expected scaffolded path %s to exist: %v", tc.expectedPath, err)
		}

		// Refuse overwrite without --force
		if _, err := runCLIForTest(t, "assets", tc.args...); err == nil {
			t.Fatalf("expected overwrite error without --force for %s", tc.expectedPath)
		}
		// Succeed with --force
		forceArgs := append(append([]string{}, tc.args...), "--force")
		if _, err := runCLIForTest(t, "assets", forceArgs...); err != nil {
			t.Fatalf("expected --force overwrite to succeed for %s: %v", tc.expectedPath, err)
		}

		// Validate the scaffolded asset
		valOut, err := runCLIForTest(t, "assets", "validate", tc.expectedPath, "--json")
		if err != nil {
			t.Fatalf("assets validate %s failed: %v (out=%s)", tc.expectedPath, err, valOut)
		}
		var rep validationReport
		if err := json.Unmarshal([]byte(valOut), &rep); err != nil {
			t.Fatalf("parse validation report: %v", err)
		}
		if !rep.Valid || rep.Kind != tc.wantKind || rep.ID != tc.wantID {
			t.Fatalf("unexpected validation report for %s: %+v", tc.expectedPath, rep)
		}
	}

	// Verify objective task has executable tests/test.sh & solution/solve.sh, while subjective task does NOT have tests/test.sh
	objTest := filepath.Join(ws, "benchmarks", "obj-task-01", "tests", "test.sh")
	if info, err := os.Stat(objTest); err != nil || info.Mode()&0o111 == 0 {
		t.Fatalf("expected executable tests/test.sh for objective benchmark")
	}
	if _, err := os.Stat(filepath.Join(ws, "benchmarks", "obj-task-01", "solution", "solve.sh")); err != nil {
		t.Fatalf("expected solution/solve.sh for objective benchmark")
	}
	if _, err := os.Stat(filepath.Join(ws, "benchmarks", "subj-ui-01", "tests", "test.sh")); !os.IsNotExist(err) {
		t.Fatalf("subjective benchmark should not create tests/test.sh")
	}

	// Verify invalid YAML and invalid benchmark dir fail validation with error
	badYAML := filepath.Join(ws, "bad.yaml")
	_ = os.WriteFile(badYAML, []byte("kind: model\n"), 0o644) // missing id
	if _, err := runCLIForTest(t, "assets", "validate", badYAML, "--json"); err == nil {
		t.Fatalf("expected invalid YAML to fail validation")
	}
	emptyDir := filepath.Join(ws, "empty-bench")
	_ = os.MkdirAll(emptyDir, 0o755)
	if _, err := runCLIForTest(t, "assets", "validate", emptyDir); err == nil {
		t.Fatalf("expected empty benchmark dir to fail validation")
	}

	// Verify `assets list` with --q and --tag filtering
	listOut, err := runCLIForTest(t, "assets", "list", "--workspace", ws, "--q", "DeepSeek", "--tag", "CN", "--json")
	if err != nil {
		t.Fatalf("assets list failed: %v", err)
	}
	if !strings.Contains(listOut, `"my-deepseek"`) || strings.Contains(listOut, `"my-agent"`) {
		t.Fatalf("unexpected filtered assets list: %s", listOut)
	}
}

func TestCLIHTTPSubcommandsModelsGroupsJobsTrialsAndWatch(t *testing.T) {
	var mu sync.Mutex
	statusCalls := 0
	var recorded []string

	mux := http.NewServeMux()
	recordReq := func(r *http.Request) {
		mu.Lock()
		recorded = append(recorded, r.Method+" "+r.URL.RequestURI())
		mu.Unlock()
	}

	mux.HandleFunc("POST /api/v1/assets/sync", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		_, _ = w.Write([]byte(`{"assets_loaded":12,"tasks_loaded":4}`))
	})
	mux.HandleFunc("POST /api/v1/models/discover", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		_, _ = w.Write([]byte(`{"ok":true,"models":[{"id":"deepseek-r1","owned_by":"deepseek"}],"latency_ms":15}`))
	})
	mux.HandleFunc("POST /api/v1/models/probe", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		_, _ = w.Write([]byte(`{"ok":true,"recommended_protocol":"openai_chat","supported_protocols":["openai_chat"],"results":[{"protocol":"openai_chat","supported":true,"status_code":200,"ttft_ms":80,"latency_ms":120}]}`))
	})
	mux.HandleFunc("GET /api/v1/benchmark-groups", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		_, _ = w.Write([]byte(`{"items":[{"id":"grp_1","name":"Cyber Core","task_ids":["t1","t2"]}]}`))
	})
	mux.HandleFunc("POST /api/v1/benchmark-groups", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["name"] != "My Suite" {
			t.Errorf("unexpected group name: %v", body["name"])
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"grp_new","name":"My Suite","task_ids":["t1","t2"]}`))
	})
	mux.HandleFunc("DELETE /api/v1/benchmark-groups/{id}", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		_, _ = w.Write([]byte(`{"deleted":true,"id":"` + r.PathValue("id") + `"}`))
	})
	mux.HandleFunc("GET /api/v1/jobs", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		_, _ = w.Write([]byte(`{"items":[{"id":"job_1","name":"exp-1","status":"completed","mode":"docker","total_trials":2,"completed_trials":2,"passed_trials":2,"total_cost_native":0.12,"currency":"USD"}]}`))
	})
	mux.HandleFunc("POST /api/v1/jobs", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"job_run1","job":{"id":"job_run1","name":"watch-exp","status":"running","mode":"dry_run","total_trials":1}}`))
	})
	mux.HandleFunc("GET /api/v1/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		mu.Lock()
		statusCalls++
		n := statusCalls
		mu.Unlock()
		st := "running"
		comp := 0
		if n >= 2 {
			st = "completed"
			comp = 1
		}
		_, _ = w.Write([]byte(`{"job":{"id":"` + r.PathValue("id") + `","name":"watch-exp","status":"` + st + `","mode":"dry_run","total_trials":1,"completed_trials":` + string(rune('0'+comp)) + `,"passed_trials":` + string(rune('0'+comp)) + `,"total_cost_native":0.05,"currency":"USD"},"trials":[{"id":"tr_1","status":"` + st + `","turns":3,"input_tokens":100,"output_tokens":50,"avg_ttft_ms":120,"tps":45.5,"group_key":"model=m1"}]}`))
	})
	mux.HandleFunc("GET /api/v1/runtime/model-leases/status", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"items":[{"model_key":"deepseek-flash","busy":2,"limit":4,"queued":1}]}`))
	})
	mux.HandleFunc("POST /api/v1/jobs/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		_, _ = w.Write([]byte(`{"id":"` + r.PathValue("id") + `","status":"cancelled"}`))
	})
	mux.HandleFunc("POST /api/v1/jobs/{id}/retry-failed", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["include_timeout"] != true {
			t.Errorf("expected include_timeout=true, got %+v", body)
		}
		_, _ = w.Write([]byte(`{"retried_trial_ids":["tr_1","tr_2"]}`))
	})
	mux.HandleFunc("DELETE /api/v1/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		if r.URL.Query().Get("force") != "true" {
			t.Errorf("expected force=true query param")
		}
		_, _ = w.Write([]byte(`{"deleted":true,"id":"` + r.PathValue("id") + `"}`))
	})
	mux.HandleFunc("GET /api/v1/jobs/{id}/ablation", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		_, _ = w.Write([]byte(`{"job_id":"` + r.PathValue("id") + `","job_name":"exp","status":"completed","groups":[{"group_key":"model=m1","total_trials":2,"completed_trials":2,"pass_rate":1.0,"avg_score":1.0,"avg_ttft_ms":110,"avg_tps":55.2}]}`))
	})
	mux.HandleFunc("GET /api/v1/jobs/{id}/export", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		_, _ = w.Write([]byte("PK-FAKE-ZIP-BYTES"))
	})
	mux.HandleFunc("POST /api/v1/jobs/{id}/judge/rubric", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		raw, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(raw), `"judge_model_id":"judge-m"`) || !strings.Contains(string(raw), `"sync":true`) {
			t.Errorf("unexpected rubric judge body: %s", string(raw))
		}
		_, _ = w.Write([]byte(`{"status":"completed","completed":2,"total":2}`))
	})
	mux.HandleFunc("POST /api/v1/jobs/{id}/judge/pairwise", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		raw, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(raw), `"max_pairs":5`) || !strings.Contains(string(raw), `"position_swap":true`) {
			t.Errorf("unexpected pairwise judge body: %s", string(raw))
		}
		_, _ = w.Write([]byte(`{"status":"completed","completed":5,"total":5}`))
	})
	mux.HandleFunc("POST /api/v1/trials/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		_, _ = w.Write([]byte(`{"id":"` + r.PathValue("id") + `","status":"cancelled"}`))
	})
	mux.HandleFunc("GET /api/v1/trials/{id}/traces", func(w http.ResponseWriter, r *http.Request) {
		recordReq(r)
		if r.URL.Query().Get("include_raw") != "true" {
			t.Errorf("expected include_raw=true")
		}
		_, _ = w.Write([]byte(`{"trial_id":"` + r.PathValue("id") + `","count":1,"items":[{"seq":1,"stream":"llm","turn":1,"model":"m1","request":{"system":"full"}}]}`))
	})

	prevClient := httpClient
	httpClient = &http.Client{Transport: handlerRoundTripper{h: mux}}
	defer func() { httpClient = prevClient }()

	srv := "http://mock.prismd.local"

	// Exercise all CLI commands
	if out, err := runCLIForTest(t, "assets", "sync", "--server", srv, "--json"); err != nil || !strings.Contains(out, `"assets_loaded"`) {
		t.Fatalf("assets sync failed: %v %s", err, out)
	}
	if out, err := runCLIForTest(t, "models", "discover", "--base-url", "http://127.0.0.1:3425/v1", "--server", srv, "--json"); err != nil || !strings.Contains(out, "deepseek-r1") {
		t.Fatalf("models discover failed: %v %s", err, out)
	}
	if out, err := runCLIForTest(t, "models", "probe", "--base-url", "http://127.0.0.1:3425/v1", "--model", "deepseek-r1", "--protocol", "auto", "--server", srv); err != nil || !strings.Contains(out, "Recommended protocol: openai_chat") {
		t.Fatalf("models probe failed: %v %s", err, out)
	}
	if out, err := runCLIForTest(t, "groups", "list", "--server", srv, "--json"); err != nil || !strings.Contains(out, "Cyber Core") {
		t.Fatalf("groups list failed: %v %s", err, out)
	}
	if out, err := runCLIForTest(t, "groups", "create", "My Suite", "--tasks", "t1,t2", "--desc", "demo", "--server", srv, "--json"); err != nil || !strings.Contains(out, "grp_new") {
		t.Fatalf("groups create failed: %v %s", err, out)
	}
	if out, err := runCLIForTest(t, "groups", "delete", "grp_new", "--server", srv, "--json"); err != nil || !strings.Contains(out, `"deleted": true`) {
		t.Fatalf("groups delete failed: %v %s", err, out)
	}
	if out, err := runCLIForTest(t, "jobs", "list", "--server", srv); err != nil || !strings.Contains(out, "job_1") {
		t.Fatalf("jobs list failed: %v %s", err, out)
	}

	// jobs status --watch polls from running -> completed and displays active model leases!
	if out, err := runCLIForTest(t, "jobs", "status", "job_1", "--watch", "--interval", "5ms", "--server", srv); err != nil || !strings.Contains(out, "deepseek-flash=2/4(q=1)") || !strings.Contains(out, "status=completed") {
		t.Fatalf("jobs status --watch failed: %v %s", err, out)
	}

	if _, err := runCLIForTest(t, "jobs", "cancel", "job_1", "--server", srv, "--json"); err != nil {
		t.Fatalf("jobs cancel failed: %v", err)
	}
	if out, err := runCLIForTest(t, "jobs", "retry-failed", "job_1", "--include-timeout", "--trials", "tr_1,tr_2", "--server", srv, "--json"); err != nil || !strings.Contains(out, "tr_2") {
		t.Fatalf("jobs retry-failed failed: %v %s", err, out)
	}
	if _, err := runCLIForTest(t, "jobs", "delete", "job_1", "--force", "--server", srv, "--json"); err != nil {
		t.Fatalf("jobs delete failed: %v", err)
	}
	if out, err := runCLIForTest(t, "jobs", "ablation", "job_1", "--server", srv); err != nil || !strings.Contains(out, "55.2") {
		t.Fatalf("jobs ablation failed: %v %s", err, out)
	}

	exportPath := filepath.Join(t.TempDir(), "out.zip")
	if _, err := runCLIForTest(t, "jobs", "export", "job_1", "--format", "zip", "-o", exportPath, "--server", srv); err != nil {
		t.Fatalf("jobs export failed: %v", err)
	}
	if raw, err := os.ReadFile(exportPath); err != nil || string(raw) != "PK-FAKE-ZIP-BYTES" {
		t.Fatalf("unexpected exported file contents: %q err=%v", string(raw), err)
	}

	if _, err := runCLIForTest(t, "jobs", "judge", "job_1", "--mode", "rubric", "--model", "judge-m", "--sync", "--server", srv, "--json"); err != nil {
		t.Fatalf("jobs judge rubric failed: %v", err)
	}
	if _, err := runCLIForTest(t, "jobs", "judge", "job_1", "--mode", "pairwise", "--model", "judge-m", "--max-pairs", "5", "--position-swap=true", "--sync", "--server", srv, "--json"); err != nil {
		t.Fatalf("jobs judge pairwise failed: %v", err)
	}
	if _, err := runCLIForTest(t, "trials", "cancel", "tr_1", "--server", srv, "--json"); err != nil {
		t.Fatalf("trials cancel failed: %v", err)
	}
	if out, err := runCLIForTest(t, "trials", "traces", "tr_1", "--include-raw", "--server", srv, "--json"); err != nil || !strings.Contains(out, `"system": "full"`) {
		t.Fatalf("trials traces failed: %v %s", err, out)
	}

	// Verify `prism run -f <exp.yaml> --watch`
	expFile := filepath.Join(t.TempDir(), "exp.yaml")
	_ = os.WriteFile(expFile, []byte("version: \"0.2\"\nname: watch-exp\nsweep:\n  model: [m1]\n"), 0o644)
	mu.Lock()
	statusCalls = 0
	mu.Unlock()
	if out, err := runCLIForTest(t, "run", "-f", expFile, "--watch", "--interval", "5ms", "--server", srv); err != nil || !strings.Contains(out, "Submitted job job_run1") || !strings.Contains(out, "status=completed") {
		t.Fatalf("prism run --watch failed: %v %s", err, out)
	}
}
