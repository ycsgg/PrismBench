package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	}, nil)

	h := srv.Handler()

	// 1. List tools
	toolsRR := doReq(h, http.MethodGet, "/api/v1/assistant/tools", nil, "")
	if toolsRR.Code != http.StatusOK || !strings.Contains(toolsRR.Body.String(), "traj_get_trial_digest") || !strings.Contains(toolsRR.Body.String(), "draft_experiment") {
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
