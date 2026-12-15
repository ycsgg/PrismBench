package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

const (
	assistantMaxToolSteps     = 48
	assistantApprovalWait     = 10 * time.Minute
	assistantSSEKeepaliveTick = 15 * time.Second
)

type assistantApprovalDecision struct {
	Approved bool
	Reason   string
}

type pendingAssistantApproval struct {
	ID         string
	SessionID  string
	ToolName   string
	Arguments  string
	Impact     string
	CreatedAt  time.Time
	decisionCh chan assistantApprovalDecision
}

type prismTrajUploadCacheEntry struct {
	Signature string
	DatasetID string
	TrialIDs  []string
}

type assistantManager struct {
	mu             sync.Mutex
	approvals      map[string]*pendingAssistantApproval
	prismTrajCache map[string]prismTrajUploadCacheEntry
}

func newAssistantManager() *assistantManager {
	return &assistantManager{
		approvals:      make(map[string]*pendingAssistantApproval),
		prismTrajCache: make(map[string]prismTrajUploadCacheEntry),
	}
}

func (m *assistantManager) getPrismTrajCache(key string) (prismTrajUploadCacheEntry, bool) {
	if m == nil {
		return prismTrajUploadCacheEntry{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ent, ok := m.prismTrajCache[key]
	if ok && len(ent.TrialIDs) > 0 {
		ent.TrialIDs = append([]string(nil), ent.TrialIDs...)
	}
	return ent, ok
}

func (m *assistantManager) setPrismTrajCache(key string, ent prismTrajUploadCacheEntry) {
	if m == nil {
		return
	}
	cp := ent
	if len(ent.TrialIDs) > 0 {
		cp.TrialIDs = append([]string(nil), ent.TrialIDs...)
	}
	m.mu.Lock()
	if m.prismTrajCache == nil {
		m.prismTrajCache = make(map[string]prismTrajUploadCacheEntry)
	}
	m.prismTrajCache[key] = cp
	m.mu.Unlock()
}

func (m *assistantManager) registerApproval(sessionID, toolName, argsJSON, impact string) *pendingAssistantApproval {
	m.mu.Lock()
	defer m.mu.Unlock()
	ap := &pendingAssistantApproval{
		ID:         "appr_" + shortRandHex(10),
		SessionID:  sessionID,
		ToolName:   toolName,
		Arguments:  argsJSON,
		Impact:     impact,
		CreatedAt:  time.Now().UTC(),
		decisionCh: make(chan assistantApprovalDecision, 1),
	}
	m.approvals[ap.ID] = ap
	return ap
}

func (m *assistantManager) resolveApproval(id string, approved bool, reason string) bool {
	m.mu.Lock()
	ap, ok := m.approvals[id]
	if ok {
		delete(m.approvals, id)
	}
	m.mu.Unlock()
	if !ok {
		return false
	}
	select {
	case ap.decisionCh <- assistantApprovalDecision{Approved: approved, Reason: reason}:
	default:
	}
	return true
}

func (m *assistantManager) dropApproval(id string) {
	m.mu.Lock()
	delete(m.approvals, id)
	m.mu.Unlock()
}

// --- HTTP Handlers ---

func (s *Server) handleListAssistantTools(w http.ResponseWriter, r *http.Request) {
	tools := s.buildAssistantTools()
	type dto struct {
		Name        string `json:"name"`
		Source      string `json:"source"`
		Category    string `json:"category"`
		HighRisk    bool   `json:"high_risk"`
		Description string `json:"description"`
	}
	items := make([]dto, 0, len(tools))
	for _, t := range tools {
		items = append(items, dto{
			Name:        t.Name,
			Source:      t.Source,
			Category:    t.Category,
			HighRisk:    t.HighRisk,
			Description: t.Description,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count": len(items),
		"items": items,
	})
}

func (s *Server) handleListAssistantSessions(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListAssistantSessions(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateAssistantSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title         string   `json:"title"`
		ModelID       string   `json:"model_id"`
		ContextJobIDs []string `json:"context_job_ids"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
			return
		}
	}
	sess := &domain.AssistantSession{
		Title:         strings.TrimSpace(req.Title),
		ModelID:       strings.TrimSpace(req.ModelID),
		ContextJobIDs: dedupeTrimmedStrings(req.ContextJobIDs),
	}
	if err := s.store.CreateAssistantSession(r.Context(), sess); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, sess)
}

func (s *Server) handleGetAssistantSession(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	sess, err := s.store.GetAssistantSession(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if sess == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("assistant session %q not found", id))
		return
	}
	msgs, err := s.store.ListAssistantMessages(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session":  sess,
		"messages": msgs,
	})
}

func (s *Server) handleUpdateAssistantSession(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	sess, err := s.store.GetAssistantSession(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if sess == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("assistant session %q not found", id))
		return
	}
	var req struct {
		Title         *string  `json:"title"`
		ModelID       *string  `json:"model_id"`
		ContextJobIDs []string `json:"context_job_ids"`
		HasJobIDs     bool     `json:"-"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	var rawMap map[string]any
	_ = json.Unmarshal(raw, &rawMap)
	if req.Title != nil && strings.TrimSpace(*req.Title) != "" {
		sess.Title = strings.TrimSpace(*req.Title)
	}
	if req.ModelID != nil {
		sess.ModelID = strings.TrimSpace(*req.ModelID)
	}
	if _, hasJobs := rawMap["context_job_ids"]; hasJobs {
		sess.ContextJobIDs = dedupeTrimmedStrings(req.ContextJobIDs)
	}
	if err := s.store.UpdateAssistantSession(r.Context(), sess); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleDeleteAssistantSession(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	deleted, err := s.store.DeleteAssistantSession(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, fmt.Sprintf("assistant session %q not found", id))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleResolveAssistantApproval(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	var req struct {
		Approved bool   `json:"approved"`
		Reason   string `json:"reason"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	if s.assistant == nil || !s.assistant.resolveApproval(id, req.Approved, strings.TrimSpace(req.Reason)) {
		writeError(w, http.StatusNotFound, fmt.Sprintf("approval %q not found or already resolved", id))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"approval_id": id,
		"approved":    req.Approved,
	})
}

// handleAssistantChat handles POST /api/v1/assistant/sessions/{id}/chat.
// Streams SSE events while executing a bounded multi-step tool-calling loop with
// high-risk approval gating and PrismTraj deep trajectory bridging.
func (s *Server) handleAssistantChat(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sessionID := strings.TrimSpace(r.PathValue("id"))

	sess, err := s.store.GetAssistantSession(ctx, sessionID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if sess == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("assistant session %q not found", sessionID))
		return
	}

	var req struct {
		Message       string   `json:"message"`
		ModelID       string   `json:"model_id"`
		ContextJobIDs []string `json:"context_job_ids"`
		Language      string   `json:"language"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	userMsgText := strings.TrimSpace(req.Message)
	if userMsgText == "" {
		writeError(w, http.StatusBadRequest, "message is required")
		return
	}

	modelID := strings.TrimSpace(req.ModelID)
	if modelID == "" {
		modelID = strings.TrimSpace(sess.ModelID)
	}
	if modelID == "" {
		writeError(w, http.StatusBadRequest, "model_id is required (select a registered model asset)")
		return
	}
	modelAsset, err := s.store.GetAsset(ctx, domain.AssetKindModel, modelID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "lookup model asset: "+err.Error())
		return
	}
	if modelAsset == nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("model asset %q not found", modelID))
		return
	}
	endpoint, err := resolveAssistantModelEndpoint(modelAsset)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Update session model / context_job_ids / auto-title on first user message
	changed := false
	if sess.ModelID != modelID {
		sess.ModelID = modelID
		changed = true
	}
	if req.ContextJobIDs != nil {
		sess.ContextJobIDs = dedupeTrimmedStrings(req.ContextJobIDs)
		changed = true
	}
	existingMsgs, err := s.store.ListAssistantMessages(ctx, sessionID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(existingMsgs) == 0 && (sess.Title == "" || sess.Title == "New AI Analysis" || sess.Title == "新分析会话") {
		sess.Title = truncateText(strings.ReplaceAll(userMsgText, "\n", " "), 42)
		changed = true
	}
	if changed {
		_ = s.store.UpdateAssistantSession(ctx, sess)
	}

	// Persist user message immediately
	userMsg := &domain.AssistantMessage{
		SessionID: sessionID,
		Role:      "user",
		Content:   userMsgText,
		ToolOK:    true,
	}
	if err := s.store.AppendAssistantMessage(ctx, userMsg); err != nil {
		writeError(w, http.StatusInternalServerError, "save user message: "+err.Error())
		return
	}
	history := append(existingMsgs, *userMsg)

	// Prepare SSE stream
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	var sseMu sync.Mutex
	emit := func(eventType string, payload map[string]any) {
		if payload == nil {
			payload = map[string]any{}
		}
		payload["type"] = eventType
		b, err := json.Marshal(payload)
		if err != nil {
			return
		}
		sseMu.Lock()
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventType, string(b))
		flusher.Flush()
		sseMu.Unlock()
	}

	// Periodic SSE comment keepalive prevents idle drops across proxies/browsers
	// during slow LLM reasoning or long-running Python analytics steps.
	keepaliveStop := make(chan struct{})
	defer close(keepaliveStop)
	go func() {
		ticker := time.NewTicker(assistantSSEKeepaliveTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-keepaliveStop:
				return
			case <-ticker.C:
				sseMu.Lock()
				_, _ = io.WriteString(w, ": keepalive\n\n")
				flusher.Flush()
				sseMu.Unlock()
			}
		}
	}()

	emit("session", map[string]any{"session": sess})

	tools := s.buildAssistantTools()
	toolByName := make(map[string]assistantToolSpec, len(tools))
	for _, t := range tools {
		toolByName[t.Name] = t
	}
	systemPrompt := s.buildAssistantSystemPrompt(ctx, sess, strings.TrimSpace(req.Language))

	for step := 1; step <= assistantMaxToolSteps; step++ {
		if ctx.Err() != nil {
			emit("done", map[string]any{"aborted": true})
			return
		}

		emit("step_start", map[string]any{"step": step})

		llmResp, callErr := s.streamAssistantTurnWithRetry(ctx, sessionID, step, endpoint, systemPrompt, history, tools, assistantTurnCallbacks{
			OnThinkingDelta: func(delta string) {
				emit("thinking_delta", map[string]any{"step": step, "delta": delta})
			},
			OnTextDelta: func(delta string) {
				emit("text_delta", map[string]any{"step": step, "delta": delta})
			},
		})
		if callErr != nil {
			if ctx.Err() != nil {
				log.Printf("assistant session=%s step=%d aborted by client context: %v", sessionID, step, ctx.Err())
				emit("done", map[string]any{"aborted": true})
				return
			}
			log.Printf("assistant session=%s step=%d llm error: %v", sessionID, step, callErr)
			emit("error", map[string]any{"error": callErr.Error()})
			return
		}

		// Persist assistant turn
		asstMsg := &domain.AssistantMessage{
			SessionID: sessionID,
			Role:      "assistant",
			Content:   llmResp.Content,
			Reasoning: llmResp.Reasoning,
			ToolCalls: llmResp.ToolCalls,
			ToolOK:    true,
		}
		if err := s.store.AppendAssistantMessage(ctx, asstMsg); err != nil {
			emit("error", map[string]any{"error": "save assistant message: " + err.Error()})
			return
		}
		history = append(history, *asstMsg)

		// No tool calls => turn complete!
		if len(llmResp.ToolCalls) == 0 {
			emit("done", map[string]any{"steps": step})
			return
		}

		// Execute requested tool calls sequentially (enforcing high-risk approval gates)
		for _, tc := range llmResp.ToolCalls {
			spec, found := toolByName[tc.Name]
			if !found {
				res := errToolResult(fmt.Sprintf("unknown tool %q", tc.Name))
				toolMsg := &domain.AssistantMessage{
					SessionID:  sessionID,
					Role:       "tool",
					Content:    res.Text,
					ToolCallID: tc.ID,
					ToolName:   tc.Name,
					ToolOK:     false,
					Meta:       map[string]any{"summary": res.Summary, "source": "prismbench", "category": "read"},
				}
				_ = s.store.AppendAssistantMessage(ctx, toolMsg)
				history = append(history, *toolMsg)
				emit("tool_end", map[string]any{
					"call_id": tc.ID,
					"name":    tc.Name,
					"ok":      false,
					"summary": res.Summary,
				})
				continue
			}

			emit("tool_start", map[string]any{
				"call_id":      tc.ID,
				"name":         tc.Name,
				"source":       spec.Source,
				"category":     spec.Category,
				"high_risk":    spec.HighRisk,
				"args_preview": truncateText(tc.Arguments, 240),
				"arguments":    tc.Arguments,
			})

			var res assistantToolResult
			approvalMeta := map[string]any{}

			if spec.HighRisk {
				impact := fmt.Sprintf("Execute high-risk action %s", tc.Name)
				if spec.ImpactFn != nil {
					impact = spec.ImpactFn(ctx, json.RawMessage(tc.Arguments))
				}
				ap := s.assistant.registerApproval(sessionID, tc.Name, tc.Arguments, impact)
				emit("approval_required", map[string]any{
					"approval_id": ap.ID,
					"call_id":     tc.ID,
					"tool_name":   tc.Name,
					"arguments":   tc.Arguments,
					"impact":      impact,
				})

				timer := time.NewTimer(assistantApprovalWait)
				var decision assistantApprovalDecision
				var waitedErr error
				select {
				case decision = <-ap.decisionCh:
					timer.Stop()
				case <-timer.C:
					s.assistant.dropApproval(ap.ID)
					waitedErr = fmt.Errorf("approval timed out after %v", assistantApprovalWait)
				case <-ctx.Done():
					timer.Stop()
					s.assistant.dropApproval(ap.ID)
					emit("done", map[string]any{"aborted": true})
					return
				}

				if waitedErr != nil {
					res = errToolResult(waitedErr.Error())
					approvalMeta = map[string]any{
						"approval_id": ap.ID,
						"status":      "timeout",
						"impact":      impact,
					}
					emit("approval_resolved", map[string]any{
						"approval_id": ap.ID,
						"call_id":     tc.ID,
						"approved":    false,
						"reason":      waitedErr.Error(),
					})
				} else if !decision.Approved {
					msg := "User rejected high-risk action"
					if decision.Reason != "" {
						msg += ": " + decision.Reason
					}
					res = errToolResult(msg)
					approvalMeta = map[string]any{
						"approval_id": ap.ID,
						"status":      "rejected",
						"impact":      impact,
						"reason":      decision.Reason,
					}
					emit("approval_resolved", map[string]any{
						"approval_id": ap.ID,
						"call_id":     tc.ID,
						"approved":    false,
						"reason":      decision.Reason,
					})
				} else {
					approvalMeta = map[string]any{
						"approval_id": ap.ID,
						"status":      "approved",
						"impact":      impact,
					}
					emit("approval_resolved", map[string]any{
						"approval_id": ap.ID,
						"call_id":     tc.ID,
						"approved":    true,
					})
					start := time.Now()
					res = spec.Handler(ctx, json.RawMessage(tc.Arguments))
					res.DurationMS = time.Since(start).Milliseconds()
				}
			} else {
				start := time.Now()
				res = spec.Handler(ctx, json.RawMessage(tc.Arguments))
				res.DurationMS = time.Since(start).Milliseconds()
			}

			meta := map[string]any{
				"source":        spec.Source,
				"category":      spec.Category,
				"high_risk":     spec.HighRisk,
				"summary":       res.Summary,
				"duration_ms":   res.DurationMS,
				"approx_tokens": res.ApproxTokens,
			}
			if res.DraftCard != nil {
				meta["draft_card"] = res.DraftCard
			}
			if res.ChartCard != nil {
				meta["chart_card"] = res.ChartCard
			}
			if len(res.Figures) > 0 {
				meta["figures"] = res.Figures
			}
			if res.ActionReceipt != nil {
				meta["action_receipt"] = res.ActionReceipt
			}
			if len(approvalMeta) > 0 {
				meta["approval"] = approvalMeta
			}

			toolMsg := &domain.AssistantMessage{
				SessionID:  sessionID,
				Role:       "tool",
				Content:    res.Text,
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				ToolOK:     res.OK,
				Meta:       meta,
			}
			_ = s.store.AppendAssistantMessage(ctx, toolMsg)
			history = append(history, *toolMsg)

			emit("tool_end", map[string]any{
				"call_id":        tc.ID,
				"name":           tc.Name,
				"source":         spec.Source,
				"category":       spec.Category,
				"ok":             res.OK,
				"duration_ms":    res.DurationMS,
				"approx_tokens":  res.ApproxTokens,
				"summary":        res.Summary,
				"result_preview": truncateText(res.Text, 1200),
				"draft_card":     res.DraftCard,
				"chart_card":     res.ChartCard,
				"figures":        res.Figures,
				"action_receipt": res.ActionReceipt,
			})
		}
	}

	// Reached max tool steps while the model still called tools: force one final
	// tool-less synthesis turn so the user always receives a complete summary instead
	// of stopping silently on a raw tool result.
	if ctx.Err() == nil {
		finalStep := assistantMaxToolSteps + 1
		emit("step_start", map[string]any{"step": finalStep})
		synthPrompt := systemPrompt + "\n\n[System Note] You have reached the maximum tool-call steps for this turn. Do NOT request any further tool calls; synthesize a clear, complete final report directly from all evidence already collected."
		if finalResp, err := s.streamAssistantTurnWithRetry(ctx, sessionID, finalStep, endpoint, synthPrompt, history, nil, assistantTurnCallbacks{
			OnThinkingDelta: func(delta string) {
				emit("thinking_delta", map[string]any{"step": finalStep, "delta": delta})
			},
			OnTextDelta: func(delta string) {
				emit("text_delta", map[string]any{"step": finalStep, "delta": delta})
			},
		}); err == nil && (strings.TrimSpace(finalResp.Content) != "" || strings.TrimSpace(finalResp.Reasoning) != "") {
			asstMsg := &domain.AssistantMessage{
				SessionID: sessionID,
				Role:      "assistant",
				Content:   finalResp.Content,
				Reasoning: finalResp.Reasoning,
				ToolOK:    true,
			}
			_ = s.store.AppendAssistantMessage(ctx, asstMsg)
		} else if err != nil && ctx.Err() == nil {
			log.Printf("assistant session=%s final synthesis error: %v", sessionID, err)
		}
	}

	emit("done", map[string]any{"steps": assistantMaxToolSteps, "max_steps_reached": true})
}

func (s *Server) buildAssistantSystemPrompt(ctx context.Context, sess *domain.AssistantSession, lang string) string {
	var b strings.Builder
	b.WriteString("You are the PrismBench AI Analysis & Operations Assistant embedded inside the PrismBench evaluation control plane.\n\n")
	b.WriteString("## Core Capabilities & Workflow Rules\n")
	b.WriteString("1. **Experiment Inspection & Custom Python Analytics (`run_analysis_python`)**: Use `list_jobs`, `get_job_detail`, and `aggregate_analytics` for quick summaries (including `metric_aggs`, `milestone_aggs`, `milestone_curve`, and Arena Elo). For ANY custom filtering, cohort selection (e.g. tasks passed by all compared groups, divergent tasks, tag/harness-param/outcome slicing), gated performance/geomean metrics, dataset-level metrics (F1/AUC), milestone progression, Arena analysis, quantiles, Pareto frontiers, or statistical tests, write a Python script and run it via `run_analysis_python`. Inside the read-only sandbox, `import prism` gives `prism.load_trials(job_ids=None)` (nullable bool `passed`; `outcome` includes `passed`, `evaluated`, `pending_evaluation`, `failed_grade`, `wall_timeout`, `budget_tripped`, `runtime_error`, `cancelled`, `in_progress`), `prism.load_metrics(job_ids=None)` (`trial_metrics`: `evaluator_id, metric_name, kind, bool_val, num_val, text_val, unit, direction, baseline, is_gate`), `prism.load_milestones(job_ids=None)` (`trial_milestones`: `milestone_id, label, grp, ord, achieved, value, max_value, achieved_at_ms, source` where `source` is `'final'` or `'live'` from `live_observer` for running/paused/cancelled/ungraded trials), `prism.load_observations(job_ids=None)` (`trial_observations`), `prism.load_comparisons(job_ids=None)` (`arena_comparisons`), `prism.load_jobs()`, `prism.load_benchmarks()`, and `prism.query_sql(sql)`. `pandas`, `numpy`, `scipy`, `plotly`, `matplotlib`, `seaborn`, and `sqlite3` are pre-installed with PrismBench's matching visual theme auto-applied (`prism.PALETTE`, `prism.STATUS_COLORS`, default Plotly template `prismbench`). Use `prism.save_plotly(title, subtitle=\"\", fig=fig)` for interactive Plotly charts directly in chat, or `prism.save_figure(title, subtitle=\"\")` for custom Matplotlib/Seaborn static figures. Print clean JSON/tables to stdout; if a script errors, inspect stderr and fix it.\n")
	b.WriteString("1b. **Visualizations**: Choose the right visualization tool for each chart:\n   - **Preferred for data-driven & rich charts (`prism.save_plotly(title, subtitle=\"\", fig=fig)` inside `run_analysis_python`)**: Computes and plots directly from pandas DataFrames with zero manual JSON copying, while giving the user full browser interactivity (hover tooltips with per-task details, zoom/pan, legend toggles, light/dark mode adaptation, PNG export). Ideal for boxplot/violin distributions, ECDF curves, large task×harness heatmaps, log-scale cost/accuracy Pareto scatter with bubble sizes, horizontal ranked bars, dual-axis charts, and multi-panel subplots. Supported Plotly trace types: `scatter`, `bar`, `box`, `violin`, `heatmap`, `histogram`, `histogram2d`, `contour`, `pie` (avoid hardcoding black/`#0f172a` trace text colors so dark mode stays crisp; do NOT duplicate `title` in `layout.title`).\n   - **Custom static charts (`prism.save_figure(title, subtitle=\"\")` inside `run_analysis_python`)**: Use Matplotlib/Seaborn when you need custom layouts not covered by standard Plotly traces (e.g., UpSet plots, custom rounded-pill annotations, bespoke scientific diagrams). Combined limit: max 4 figures/charts per Python run.\n   - **Quick simple cards (`render_chart`)**: Good for lightweight comparisons without running Python: small `bar`/`stacked_bar`/`line`/`scatter` (with server-computed Pareto frontier via `show_pareto_frontier=true` + `x_goal`/`y_goal`), small `heatmap` (every cell `row`/`col` must exactly match `rows`/`columns`; statuses: `pass`, `warn`, `fail`, `error`, `na`), `radar`, or `pie` (<=6 slices).\n   - **Quality discipline**: Aim for **2–4 high-signal charts per analysis** (avoid chart spam), keep titles/subtitles concise (state exact cohort/filter/alignment in `subtitle`), and NEVER claim visual encodings (such as reference lines, error bars, or bubble sizes) that were not actually plotted.\n")
	b.WriteString("2. **Deep Trajectory Forensics (via PrismTraj)**: For any trial trace analysis, NEVER guess — call `traj_get_trial_digest(trial_id)` FIRST to get a token-budgeted overview, then drill into `traj_get_conversation_outline`, `traj_get_message_window`, `traj_get_block_content`, `traj_get_file_diff`, `traj_search_trajectories`, `traj_compare_trial_pair`, or `traj_analyze_funnel` (which includes Shell AST command breakdown).\n")
	b.WriteString("2b. **Read-Only Asset File Inspection (`list_asset_files`, `read_asset_file`)**: For any non-model registered asset (`benchmark`, `context`, `harness`, `prompt`, `toolset`, `mcp`, `net_profile`, `harness_preset`), use `list_asset_files(kind, id, subdir?)` to explore its backing files on disk and `read_asset_file(kind, id, path, start_line?, end_line?)` to read line-bounded slices (e.g., benchmark task instructions/tests/reference solutions/Dockerfiles, context corpora/skills, or adapter definitions). Binary files return metadata instead of raw bytes. Always inspect actual files rather than guessing task or asset details.\n")
	b.WriteString("3. **Experiment Drafting (Draft-Only, Never Auto-Launch)**: When asked to design or configure an experiment, ALWAYS call `list_assets` (and `list_benchmark_groups` if relevant) first to verify exact asset IDs, then call `draft_experiment` so PrismBench's real compiler validates it and attaches an interactive 'Load into Builder' card. Remind the user to review required fields (name, repeats, concurrency) and run manually in the Builder.\n")
	b.WriteString("4. **Operations Control**: Reversible actions (`pause_job`, `resume_job`, `pause_trial`, `resume_trial`, `retry_trial`, `retry_failed_trials`) execute immediately. High-risk termination actions (`cancel_job`, `cancel_trial`) trigger an explicit user approval card — always provide a clear `reason`.\n")
	b.WriteString("5. **Formatting & Traceability**: Cite exact `job_...` and `tr_...` IDs in backticks so the UI renders them as clickable jump links. Keep summaries structured with concise Markdown tables and concrete, evidence-backed recommendations.\n")

	if strings.HasPrefix(strings.ToLower(lang), "zh") {
		b.WriteString("6. **Language**: Respond in concise, clear Simplified Chinese unless the user writes in another language.\n")
	}

	if len(sess.ContextJobIDs) > 0 {
		b.WriteString("\n## Pinned Experiment Context (User Currently Focused On)\n")
		for _, jid := range sess.ContextJobIDs {
			if j, err := s.store.GetJob(ctx, jid); err == nil && j != nil {
				if j.BinaryTrials == 0 && j.EvaluatedTrials > 0 {
					b.WriteString(fmt.Sprintf("- `%s` — **%s** (status=%s, %d/%d evaluated, cost=%.4f %s)\n",
						j.ID, j.Name, j.Status, j.EvaluatedTrials, j.TotalTrials, j.TotalCostNative, j.Currency))
				} else {
					b.WriteString(fmt.Sprintf("- `%s` — **%s** (status=%s, %d/%d passed, cost=%.4f %s)\n",
						j.ID, j.Name, j.Status, j.PassedTrials, j.TotalTrials, j.TotalCostNative, j.Currency))
				}
			} else {
				b.WriteString(fmt.Sprintf("- `%s`\n", jid))
			}
		}
	}
	return b.String()
}
