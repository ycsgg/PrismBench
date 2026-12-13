package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
)

func TestGetTrialTracesExpandRefs(t *testing.T) {
	srv, _ := newTestUploadServer(t)
	ctx := context.Background()

	jobID := "job_expand"
	trialID := "tr_expand_001"
	attemptID := "att_expand01"
	trialDir := srv.artifacts.AttemptDir(jobID, attemptID)

	job := &domain.Job{ID: jobID, Name: "expand-refs-test", Status: domain.StatusCompleted, Mode: "docker", TotalTrials: 1, CreatedAt: time.Now().UTC()}
	trials := []domain.Trial{{ID: trialID, JobID: jobID, ActiveAttemptID: attemptID, Status: domain.StatusCompleted, ArtifactDir: trialDir}}
	if err := srv.store.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	tracePath := filepath.Join(trialDir, "events.jsonl")
	tw := gateway.NewTraceWriter(tracePath, "")
	tools := []map[string]any{{"type": "function", "name": "bash", "description": "Run bash"}}
	m0 := map[string]any{"role": "user", "parts": []map[string]any{{"kind": "text", "text": "step 1"}}}
	m1 := map[string]any{"role": "assistant", "parts": []map[string]any{{"kind": "text", "text": "thinking"}}}
	m2 := map[string]any{"role": "user", "parts": []map[string]any{{"kind": "text", "text": "step 2"}}}

	if err := tw.Write(gateway.TraceRecord{
		TrialID: trialID,
		Turn:    1,
		Request: map[string]any{"system": "SYS_PROMPT", "tools": tools, "messages": []map[string]any{m0}},
	}); err != nil {
		t.Fatalf("write turn 1: %v", err)
	}
	if err := tw.Write(gateway.TraceRecord{
		TrialID: trialID,
		Turn:    2,
		Request: map[string]any{"system": "SYS_PROMPT", "tools": tools, "messages": []map[string]any{m0, m1, m2}},
	}); err != nil {
		t.Fatalf("write turn 2: %v", err)
	}
	_ = tw.Close()

	// 1. Default -> raw omitted
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/trials/"+trialID+"/traces", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("default traces status=%d", rr.Code)
	}
	var resp1 struct {
		Items []domain.TraceEvent `json:"items"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &resp1)
	if len(resp1.Items) != 2 || resp1.Items[1].Request != nil {
		t.Fatalf("expected raw omitted by default, got %+v", resp1.Items)
	}

	// 2. include_raw=true (compact O(N) refs preserved)
	rr2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr2, httptest.NewRequest(http.MethodGet, "/api/v1/trials/"+trialID+"/traces?include_raw=true", nil))
	var resp2 struct {
		Items []domain.TraceEvent `json:"items"`
	}
	_ = json.Unmarshal(rr2.Body.Bytes(), &resp2)
	if _, hasRef := resp2.Items[1].Request["messages_prefix_ref"]; !hasRef {
		t.Fatalf("expected compact messages_prefix_ref when expand_refs is false, got %+v", resp2.Items[1].Request)
	}

	// 3. include_raw=true&expand_refs=true -> turn 2 expanded to full system, tools, and 3 messages!
	rr3 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr3, httptest.NewRequest(http.MethodGet, "/api/v1/trials/"+trialID+"/traces?include_raw=true&expand_refs=true", nil))
	var resp3 struct {
		Items []domain.TraceEvent `json:"items"`
	}
	_ = json.Unmarshal(rr3.Body.Bytes(), &resp3)
	req2 := resp3.Items[1].Request
	if req2["system"] != "SYS_PROMPT" {
		t.Fatalf("expected expanded system='SYS_PROMPT', got %v", req2["system"])
	}
	if _, hasTools := req2["tools"]; !hasTools {
		t.Fatalf("expected expanded tools, got %+v", req2)
	}
	msgs, ok := req2["messages"].([]any)
	if !ok || len(msgs) != 3 {
		t.Fatalf("expected 3 expanded messages on turn 2, got %+v", req2["messages"])
	}
}
