package judge

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/prismbench/prismbench/internal/domain"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// newMockHTTPClient routes HTTP requests directly to an in-memory http.Handler with no TCP sockets.
func newMockHTTPClient(handler http.HandlerFunc) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}
}

func TestRewriteDockerHostForHostCall(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"http://host.docker.internal:3425/v1", "http://127.0.0.1:3425/v1"},
		{"https://HOST.DOCKER.INTERNAL/v1", "https://127.0.0.1/v1"},
		{"http://127.0.0.1:8080/v1", "http://127.0.0.1:8080/v1"},
		{"https://api.openai.com/v1", "https://api.openai.com/v1"},
	}
	for _, tc := range cases {
		if got := rewriteDockerHostForHostCall(tc.in); got != tc.want {
			t.Errorf("rewriteDockerHostForHostCall(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestEvaluateRubricOpenAIChat(t *testing.T) {
	t.Setenv("TEST_JUDGE_KEY", "secret-openai-key")

	var gotHost, gotPath, gotAuth, gotModel, gotEffort string
	client := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.URL.Host
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		gotModel, _ = req["model"].(string)
		gotEffort, _ = req["reasoning_effort"].(string)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{
					"message": map[string]any{
						"role": "assistant",
						"content": `{
							"passed": true,
							"score": 1.25,
							"metrics": {"Completeness": 0.95, "Quality": -0.2, "Clarity": 0.8},
							"rationale": "Solid implementation with clean layout and clear documentation."
						}`,
					},
				},
			},
		})
	})

	modelAsset := &domain.Asset{
		ID:   "deepseek-flash",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{
			"upstream_protocol": "openai_chat",
			"base_url":          "http://host.docker.internal:3425/v1",
			"api_key_env":       "TEST_JUDGE_KEY",
			"upstream_model":    "dpsk-modelhub/deepseek-flash",
			"reasoning_effort":  "low",
		},
	}

	j := New(client)
	obs, err := j.EvaluateRubric(context.Background(), modelAsset, RubricRequest{
		JobID:       "job_1",
		TrialID:     "tr_1",
		TaskName:    "Landing Page",
		Instruction: "Create a responsive landing page.",
		Deliverables: []domain.Deliverable{
			{Name: "index.html", Kind: "web_preview", Path: "index.html", InlineText: "<html><body><h1>Hello</h1></body></html>"},
		},
	})
	if err != nil {
		t.Fatalf("EvaluateRubric error: %v", err)
	}

	if gotHost != "127.0.0.1:3425" {
		t.Errorf("host = %q, want 127.0.0.1:3425 (host.docker.internal rewrite)", gotHost)
	}
	if gotPath != "/v1/chat/completions" {
		t.Errorf("path = %q, want /v1/chat/completions", gotPath)
	}
	if gotAuth != "Bearer secret-openai-key" {
		t.Errorf("Authorization = %q, want Bearer secret-openai-key", gotAuth)
	}
	if gotModel != "dpsk-modelhub/deepseek-flash" {
		t.Errorf("model = %q, want dpsk-modelhub/deepseek-flash", gotModel)
	}
	if gotEffort != "low" {
		t.Errorf("reasoning_effort = %q, want low", gotEffort)
	}
	if obs.Source != "llm" || obs.JudgeID != "deepseek-flash" {
		t.Errorf("unexpected source/judge_id: %+v", obs)
	}
	if obs.Passed == nil || !*obs.Passed {
		t.Errorf("expected passed=true, got %v", obs.Passed)
	}
	if obs.Score == nil || *obs.Score != 1.0 {
		t.Errorf("expected clamped score=1.0, got %v", obs.Score)
	}
	if obs.Metrics["completeness"] != 0.95 || obs.Metrics["quality"] != 0.0 || obs.Metrics["clarity"] != 0.8 {
		t.Errorf("unexpected normalized metrics: %+v", obs.Metrics)
	}
	if !strings.Contains(obs.Rationale, "Solid implementation") {
		t.Errorf("unexpected rationale: %q", obs.Rationale)
	}
}

func TestEvaluateRubricAnthropicMessagesAndFencedJSON(t *testing.T) {
	var gotPath, gotAPIKey, gotVersion string
	client := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAPIKey = r.Header.Get("x-api-key")
		gotVersion = r.Header.Get("anthropic-version")

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":   "msg_1",
			"type": "message",
			"content": []map[string]any{
				{
					"type": "text",
					"text": "<think>Let me analyze this carefully...</think>\nHere is my evaluation:\n```json\n{\"passed\": false, \"score\": 0.42, \"metrics\": {\"accuracy\": 0.4, \"clarity\": 0.5}, \"rationale\": \"Missing required API endpoint and error handling.\"}\n```\nHope this helps!",
				},
			},
		})
	})

	modelAsset := &domain.Asset{
		ID:   "claude-judge",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{
			"protocol":       "anthropic_messages",
			"base_url":       "http://mock.anthropic.local",
			"api_key":        "anth-test-key",
			"upstream_model": "claude-sonnet-4-5",
		},
	}

	j := New(client)
	obs, err := j.EvaluateRubric(context.Background(), modelAsset, RubricRequest{
		JobID:       "job_2",
		TrialID:     "tr_2",
		TaskName:    "REST API",
		Instruction: "Build /users endpoint.",
		Rubric:      "Check endpoint completeness and error handling.",
		Deliverables: []domain.Deliverable{
			{Name: "main.go", Kind: "code", InlineText: "package main\nfunc main() {}"},
		},
	})
	if err != nil {
		t.Fatalf("EvaluateRubric error: %v", err)
	}

	if gotPath != "/v1/messages" {
		t.Errorf("path = %q, want /v1/messages", gotPath)
	}
	if gotAPIKey != "anth-test-key" {
		t.Errorf("x-api-key = %q, want anth-test-key", gotAPIKey)
	}
	if gotVersion != "2023-06-01" {
		t.Errorf("anthropic-version = %q, want 2023-06-01", gotVersion)
	}
	if obs.Passed == nil || *obs.Passed {
		t.Errorf("expected passed=false, got %v", obs.Passed)
	}
	if obs.Score == nil || *obs.Score != 0.42 {
		t.Errorf("expected score=0.42, got %v", obs.Score)
	}
	if obs.Metrics["accuracy"] != 0.4 || obs.Metrics["clarity"] != 0.5 {
		t.Errorf("unexpected metrics: %+v", obs.Metrics)
	}
}

func TestEvaluateRubricOpenAIResponses(t *testing.T) {
	var gotPath string
	client := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "resp_1",
			"output": []map[string]any{
				{
					"type": "message",
					"content": []map[string]any{
						{
							"type": "output_text",
							"text": `{"passed": true, "score": 0.91, "metrics": {"quality": 0.91}, "rationale": "Clean and well structured."}`,
						},
					},
				},
			},
		})
	})

	modelAsset := &domain.Asset{
		ID:   "codex-judge",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{
			"protocol":       "openai_responses",
			"base_url":       "http://mock.openai.local/v1",
			"api_key":        "resp-key",
			"upstream_model": "gpt-5-codex",
		},
	}

	j := New(client)
	obs, err := j.EvaluateRubric(context.Background(), modelAsset, RubricRequest{
		JobID:        "job_r",
		TrialID:      "tr_r",
		TaskName:     "CLI Tool",
		Instruction:  "Write a CLI parser.",
		Deliverables: []domain.Deliverable{{Name: "cli.go", Kind: "code", InlineText: "package main"}},
	})
	if err != nil {
		t.Fatalf("EvaluateRubric responses error: %v", err)
	}
	if gotPath != "/v1/responses" {
		t.Errorf("path = %q, want /v1/responses", gotPath)
	}
	if obs.Score == nil || *obs.Score != 0.91 {
		t.Errorf("score = %v, want 0.91", obs.Score)
	}
}

func TestComparePairwisePositionSwapAgreementAndBlindness(t *testing.T) {
	var calls atomic.Int32
	var mu sync.Mutex
	var prompts []string

	// Content-aware judge: always picks whichever slot contains "EXCELLENT_SOLUTION_MARKER".
	client := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		bodyStr := string(body)

		mu.Lock()
		prompts = append(prompts, bodyStr)
		mu.Unlock()

		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		userMsg := req.Messages[len(req.Messages)-1].Content

		idxA := strings.Index(userMsg, "## Candidate A Deliverables")
		idxB := strings.Index(userMsg, "## Candidate B Deliverables")
		sectionA := userMsg[idxA:idxB]
		sectionB := userMsg[idxB:]

		winner := "tie"
		rationale := "Both equivalent."
		if strings.Contains(sectionA, "EXCELLENT_SOLUTION_MARKER") {
			winner = "a"
			rationale = "Candidate A has comprehensive implementation."
		} else if strings.Contains(sectionB, "EXCELLENT_SOLUTION_MARKER") {
			winner = "b"
			rationale = "Candidate B has comprehensive implementation."
		}

		replyJSON, _ := json.Marshal(map[string]string{
			"winner":    winner,
			"rationale": rationale,
		})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": string(replyJSON)}},
			},
		})
	})

	modelAsset := &domain.Asset{
		ID:   "deepseek-flash",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{
			"protocol":       "openai_chat",
			"base_url":       "http://mock.local/v1",
			"api_key":        "k",
			"upstream_model": "deepseek-flash",
		},
	}

	j := New(client)
	cmp, err := j.ComparePairwise(context.Background(), modelAsset, PairwiseRequest{
		JobID:       "job_blind",
		TaskID:      "task_ui",
		TaskName:    "Dashboard UI",
		Instruction: "Build an interactive analytics dashboard.",
		CandidateA: CandidateInput{
			TrialID: "tr_secret_alpha_999",
			Deliverables: []domain.Deliverable{
				{
					Name:       "index.html",
					Kind:       "web_preview",
					Path:       "index.html",
					PreviewURL: "/previews/tr_secret_alpha_999/index.html",
					InlineText: "<h1>EXCELLENT_SOLUTION_MARKER</h1><p>Full interactive dashboard</p>",
				},
			},
		},
		CandidateB: CandidateInput{
			TrialID: "tr_secret_beta_888",
			Deliverables: []domain.Deliverable{
				{
					Name:       "index.html",
					Kind:       "web_preview",
					Path:       "index.html",
					PreviewURL: "/previews/tr_secret_beta_888/index.html",
					InlineText: "<p>Minimal stub</p>",
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("ComparePairwise error: %v", err)
	}

	if calls.Load() != 2 {
		t.Fatalf("expected 2 concurrent position-swap passes, got %d", calls.Load())
	}
	if cmp.Mode != "pairwise" || cmp.JudgeKind != "llm" || cmp.JudgeID != "deepseek-flash" || !cmp.Blind {
		t.Errorf("unexpected comparison metadata: %+v", cmp)
	}
	if cmp.TrialAID != "tr_secret_alpha_999" || cmp.TrialBID != "tr_secret_beta_888" {
		t.Errorf("unexpected trial IDs: a=%q b=%q", cmp.TrialAID, cmp.TrialBID)
	}
	if cmp.Winner != "a" {
		t.Errorf("winner = %q, want 'a'", cmp.Winner)
	}

	// Verify strict blindness: no trial_id or preview_url leaked into any prompt!
	for i, p := range prompts {
		for _, forbidden := range []string{"tr_secret_alpha_999", "tr_secret_beta_888", "job_blind", "/previews/"} {
			if strings.Contains(p, forbidden) {
				t.Errorf("prompt %d leaked forbidden identifier %q", i, forbidden)
			}
		}
	}
}

func TestComparePairwisePositionBiasDebiasedToTie(t *testing.T) {
	var calls atomic.Int32

	// Position-biased judge: ALWAYS picks slot "a" regardless of content!
	client := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{
					"message": map[string]any{
						"content": `{"winner": "a", "rationale": "First candidate looks slightly better."}`,
					},
				},
			},
		})
	})

	modelAsset := &domain.Asset{
		ID:   "biased-judge",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{
			"protocol":       "openai_chat",
			"base_url":       "http://mock.local/v1",
			"api_key":        "k",
			"upstream_model": "biased",
		},
	}

	j := New(client)
	cmp, err := j.ComparePairwise(context.Background(), modelAsset, PairwiseRequest{
		JobID:       "job_bias",
		TaskID:      "task_essay",
		TaskName:    "Essay",
		Instruction: "Write a concise summary.",
		CandidateA:  CandidateInput{TrialID: "tr_a", Deliverables: []domain.Deliverable{{Name: "a.md", Kind: "markdown", InlineText: "Version A"}}},
		CandidateB:  CandidateInput{TrialID: "tr_b", Deliverables: []domain.Deliverable{{Name: "b.md", Kind: "markdown", InlineText: "Version B"}}},
	})
	if err != nil {
		t.Fatalf("ComparePairwise error: %v", err)
	}

	if calls.Load() != 2 {
		t.Fatalf("expected 2 passes, got %d", calls.Load())
	}
	if cmp.Winner != "tie" {
		t.Errorf("expected position-biased judge to be debiased to 'tie', got %q", cmp.Winner)
	}
	if !strings.Contains(cmp.Rationale, "[position-swap inconsistent -> tie]") {
		t.Errorf("expected inconsistency note in rationale, got %q", cmp.Rationale)
	}
}

func TestComparePairwiseBothBadAndNoSwap(t *testing.T) {
	var calls atomic.Int32
	client := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": `{"winner": "both_bad", "rationale": "Neither solved the prompt."}`}},
			},
		})
	})

	modelAsset := &domain.Asset{
		ID:   "strict-judge",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{"protocol": "openai_chat", "base_url": "http://mock.local/v1", "upstream_model": "m"},
	}

	j := New(client)
	// With default swap=true, both_bad + both_bad => both_bad.
	cmp, err := j.ComparePairwise(context.Background(), modelAsset, PairwiseRequest{
		JobID:      "job_1",
		TaskID:     "t1",
		CandidateA: CandidateInput{TrialID: "tr_a", Deliverables: []domain.Deliverable{{Name: "a.txt", InlineText: "broken"}}},
		CandidateB: CandidateInput{TrialID: "tr_b", Deliverables: []domain.Deliverable{{Name: "b.txt", InlineText: "empty"}}},
	})
	if err != nil {
		t.Fatalf("ComparePairwise error: %v", err)
	}
	if cmp.Winner != "both_bad" || calls.Load() != 2 {
		t.Errorf("got winner=%q calls=%d, want both_bad / 2", cmp.Winner, calls.Load())
	}

	// With swap=false, only 1 call should be made.
	calls.Store(0)
	noSwap := false
	cmp2, err := j.ComparePairwise(context.Background(), modelAsset, PairwiseRequest{
		JobID:        "job_1",
		TaskID:       "t1",
		CandidateA:   CandidateInput{TrialID: "tr_a", Deliverables: []domain.Deliverable{{Name: "a.txt", InlineText: "broken"}}},
		CandidateB:   CandidateInput{TrialID: "tr_b", Deliverables: []domain.Deliverable{{Name: "b.txt", InlineText: "empty"}}},
		PositionSwap: &noSwap,
	})
	if err != nil {
		t.Fatalf("ComparePairwise noSwap error: %v", err)
	}
	if cmp2.Winner != "both_bad" || calls.Load() != 1 {
		t.Errorf("got winner=%q calls=%d, want both_bad / 1", cmp2.Winner, calls.Load())
	}
}

func TestRenderDeliverablesDiskLoadAndSafeTruncation(t *testing.T) {
	trialDir := t.TempDir()
	delivDir := filepath.Join(trialDir, "deliverables")
	if err := os.MkdirAll(delivDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write a large multi-byte UTF-8 file (> 24KB) and a secret file outside deliverables/ to verify traversal protection.
	largeUTF8 := strings.Repeat("中文测试内容-PrismBench-Deliverable-\n", 1500) // ~60KB
	if err := os.WriteFile(filepath.Join(delivDir, "report.md"), []byte(largeUTF8), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trialDir, "secret.txt"), []byte("TOP_SECRET_DO_NOT_READ"), 0o644); err != nil {
		t.Fatal(err)
	}

	delivs := []domain.Deliverable{
		{Name: "traversal.txt", Kind: "text", Path: "../secret.txt"},
		{Name: "preview.png", Kind: "image", Path: "preview.png", MIME: "image/png", SizeBytes: 4096},
		{Name: "report.md", Kind: "markdown", Path: "report.md"},
		{Name: "extra.txt", Kind: "text", InlineText: "should be omitted after budget exhausted"},
	}

	rendered := RenderDeliverables(trialDir, delivs, DefaultMaxDeliverableBytes)
	if strings.Contains(rendered, "TOP_SECRET_DO_NOT_READ") {
		t.Fatalf("path traversal leaked secret file content")
	}
	if !strings.Contains(rendered, "Binary/non-text deliverable: preview.png") {
		t.Errorf("expected binary placeholder for image deliverable, got: %s", rendered[:min(len(rendered), 400)])
	}
	if !strings.Contains(rendered, "...[truncated]") {
		t.Errorf("expected truncation notice in rendered output")
	}
	if !strings.Contains(rendered, "1 more deliverable(s) omitted") {
		t.Errorf("expected omitted deliverables summary")
	}
	if !utf8.ValidString(rendered) {
		t.Errorf("truncated output broke UTF-8 validity")
	}
	if len(rendered) > DefaultMaxDeliverableBytes+256 {
		t.Errorf("rendered length %d exceeded budget %d + slack", len(rendered), DefaultMaxDeliverableBytes)
	}
}
