package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Server is the PrismBench Model Gateway Sidecar HTTP server.
type Server struct {
	cfg           *Config
	client        *http.Client
	streamClients map[time.Duration]*http.Client
	clientMu      sync.Mutex
	coordClient   *http.Client
	rewriter      *PromptRewriter
	stripper      *ToolStripper
	budget        *BudgetTracker
	lanes         *ConcurrencyLanes
	tracer        *TraceWriter
	faults                     *FaultInjector
	startedAt                  time.Time
	mux                        *http.ServeMux
	upstreamMaxRetriesOverride int
	retrySleepFn               func(ctx context.Context, d time.Duration) bool
}

// NewServer constructs a ready-to-serve Model Gateway Sidecar from cfg.
func NewServer(cfg *Config) (*Server, error) {
	if cfg == nil {
		return nil, errors.New("gateway config is nil")
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	rewriter, err := NewPromptRewriter(cfg.PromptRewrite)
	if err != nil {
		return nil, err
	}
	baseTransport := cloneDefaultTransport()
	s := &Server{
		cfg: cfg,
		// No Client.Timeout on the shared client: non-streaming requests enforce
		// TimeoutSec via request context, and streaming requests use streamClientFor
		// (ResponseHeaderTimeout) + idleTimeoutReader so active long-reasoning
		// streams are never killed at a fixed wall-clock cap.
		client: &http.Client{
			Transport: baseTransport,
		},
		streamClients: map[time.Duration]*http.Client{},
		coordClient:   &http.Client{}, // no hard timeout; relies on caller ctx for FIFO wait
		rewriter:      rewriter,
		stripper:      NewToolStripper(cfg.ToolStrip),
		budget:        NewBudgetTracker(cfg.Budget),
		lanes:         NewConcurrencyLanes(),
		tracer:        NewTraceWriter(cfg.TracePath, cfg.TraceDir),
		faults:                     NewFaultInjector(cfg.FaultInjection),
		startedAt:                  time.Now(),
		mux:                        http.NewServeMux(),
		upstreamMaxRetriesOverride: -1,
	}
	s.registerRoutes()
	return s, nil
}

func cloneDefaultTransport() *http.Transport {
	if dt, ok := http.DefaultTransport.(*http.Transport); ok && dt != nil {
		return dt.Clone()
	}
	return &http.Transport{}
}

func (s *Server) streamClientFor(headerTimeout time.Duration) *http.Client {
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	if c, ok := s.streamClients[headerTimeout]; ok {
		return c
	}
	tr := cloneDefaultTransport()
	tr.ResponseHeaderTimeout = headerTimeout
	c := &http.Client{Transport: tr}
	s.streamClients[headerTimeout] = c
	return c
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

// Close flushes and closes underlying resources such as trace files.
func (s *Server) Close() error {
	if s.client != nil {
		s.client.CloseIdleConnections()
	}
	s.clientMu.Lock()
	for _, c := range s.streamClients {
		c.CloseIdleConnections()
	}
	s.clientMu.Unlock()
	if s.tracer != nil {
		return s.tracer.Close()
	}
	return nil
}

// Budget returns the underlying BudgetTracker for inspection or testing.
func (s *Server) Budget() *BudgetTracker {
	return s.budget
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("/healthz", s.handleHealth)
	s.mux.HandleFunc("/metrics", s.handleMetrics)
	s.mux.HandleFunc("/v1/models", s.handleModels)
	s.mux.HandleFunc("/models", s.handleModels)

	s.mux.HandleFunc("/v1/chat/completions", s.handleLLM(ProtocolOpenAIChat))
	s.mux.HandleFunc("/chat/completions", s.handleLLM(ProtocolOpenAIChat))

	s.mux.HandleFunc("/v1/responses", s.handleLLM(ProtocolOpenAIResponses))
	s.mux.HandleFunc("/responses", s.handleLLM(ProtocolOpenAIResponses))

	s.mux.HandleFunc("/v1/messages", s.handleLLM(ProtocolAnthropicMessages))
	s.mux.HandleFunc("/messages", s.handleLLM(ProtocolAnthropicMessages))
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":     "ok",
		"service":    "prism-model-gateway",
		"uptime_sec": int64(time.Since(s.startedAt).Seconds()),
	})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"uptime_sec": int64(time.Since(s.startedAt).Seconds()),
		"budget":     s.cfg.Budget,
		"trials":     s.budget.Snapshots(),
	})
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeProtocolError(w, ProtocolOpenAIChat, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "method not allowed", 0)
		return
	}
	now := time.Now().Unix()
	seen := map[string]bool{}
	var data []map[string]any
	addModel := func(id, owner string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		if owner == "" {
			owner = "prismbench"
		}
		data = append(data, map[string]any{
			"id":       id,
			"object":   "model",
			"created":  now,
			"owned_by": owner,
		})
	}
	for _, m := range s.cfg.Models {
		addModel(m.ID, m.OwnedBy)
	}
	for pattern, route := range s.cfg.Routes {
		if !strings.Contains(pattern, "*") {
			addModel(pattern, string(route.Protocol))
		}
		if route.Model != "" {
			addModel(route.Model, string(route.Protocol))
		}
	}
	if s.cfg.Upstream.Model != "" {
		addModel(s.cfg.Upstream.Model, string(s.cfg.Upstream.Protocol))
	}
	if len(data) == 0 {
		addModel("default", string(s.cfg.Upstream.Protocol))
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"object": "list",
		"data":   data,
	})
}

func (s *Server) handleLLM(clientProto Protocol) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeProtocolError(w, clientProto, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "only POST is supported", 0)
			return
		}

		start := time.Now()
		requestID := "req_" + shortID()
		trialID := s.resolveTrialID(r)

		rawBody, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
		if err != nil {
			writeProtocolError(w, clientProto, http.StatusBadRequest, "invalid_request_error", "read_error", "failed to read request body", 0)
			return
		}

		reqIR, err := parseInboundRequest(clientProto, rawBody)
		if err != nil {
			writeProtocolError(w, clientProto, http.StatusBadRequest, "invalid_request_error", "invalid_json", err.Error(), 0)
			return
		}

		upstream := s.cfg.ResolveUpstream(reqIR.Model)
		upstreamProto := upstream.Protocol
		upstreamModel := upstream.Model
		if upstreamModel == "" {
			upstreamModel = reqIR.Model
		}

		isAuxiliary := s.rewriter.IsAuxiliary(reqIR)

		// Hard Budget Circuit Breaker (fail-closed pre-flight check).
		turn, tripped, trippedMsg := s.budget.CheckAndBegin(trialID, isAuxiliary)
		if tripped != "" {
			writeProtocolError(w, clientProto, http.StatusTooManyRequests, "rate_limit_error", "budget_exceeded", trippedMsg, 0)
			_ = s.tracer.Write(TraceRecord{
				TS:               start.UTC().Format(time.RFC3339Nano),
				TrialID:          trialID,
				Turn:             turn,
				RequestID:        requestID,
				ClientProtocol:   clientProto,
				UpstreamProtocol: upstreamProto,
				Model:            reqIR.Model,
				UpstreamModel:    upstreamModel,
				IsAuxiliary:      isAuxiliary,
				DurationMs:       time.Since(start).Milliseconds(),
				StatusCode:       http.StatusTooManyRequests,
				BudgetTripped:    tripped,
				RequestPreview:   buildRequestPreview(reqIR, s.cfg.PreviewMaxChars),
				Request:          buildFullRequestTrace(reqIR),
				Error:            trippedMsg,
			})
			return
		}

		// Optional Fault Injection (Harness robustness ablation).
		faultDec := s.faults.Evaluate(turn, isAuxiliary)
		if faultDec.Latency > 0 {
			timer := time.NewTimer(faultDec.Latency)
			select {
			case <-r.Context().Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		if faultDec.RejectStatus != 0 {
			writeProtocolError(w, clientProto, faultDec.RejectStatus, "", "injected_fault", faultDec.RejectMessage, faultDec.RetryAfterSec)
			_ = s.tracer.Write(TraceRecord{
				TS:               start.UTC().Format(time.RFC3339Nano),
				TrialID:          trialID,
				Turn:             turn,
				RequestID:        requestID,
				ClientProtocol:   clientProto,
				UpstreamProtocol: upstreamProto,
				Model:            reqIR.Model,
				UpstreamModel:    upstreamModel,
				IsAuxiliary:      isAuxiliary,
				DurationMs:       time.Since(start).Milliseconds(),
				StatusCode:       faultDec.RejectStatus,
				RequestPreview:   buildRequestPreview(reqIR, s.cfg.PreviewMaxChars),
				Request:          buildFullRequestTrace(reqIR),
				Error:            faultDec.RejectMessage,
			})
			return
		}

		// Build outbound payload: pass-through preserves unknown/vendor fields,
		// cross-protocol compiles through canonical IR.
		var (
			outboundBody    []byte
			strippedTools   []string
			promptMutations []string
		)
		passThrough := clientProto == upstreamProto

		// Evaluate optional budget countdown notice (default off; zero KV-cache prefix impact).
		noticeTags, budgetNotice := s.budget.NextNotice(trialID, isAuxiliary)

		if passThrough {
			rawMap, err := ensureJSONObjectMap(rawBody)
			if err != nil {
				writeProtocolError(w, clientProto, http.StatusBadRequest, "invalid_request_error", "invalid_json", err.Error(), 0)
				return
			}
			strippedTools = s.stripper.StripRawMap(rawMap)
			// Keep IR in sync for OnlyWithTools checks and request preview.
			_ = s.stripper.StripIR(reqIR)
			promptMutations = s.rewriter.ApplyToRawMap(clientProto, rawMap, reqIR, isAuxiliary)
			_ = s.rewriter.ApplyToIR(reqIR, isAuxiliary)
			if budgetNotice != "" {
				if injectNoticeIntoRawMap(clientProto, rawMap, budgetNotice) {
					_ = injectNoticeIntoIR(reqIR, budgetNotice)
					for _, tag := range noticeTags {
						promptMutations = append(promptMutations, "budget_notice:"+tag)
					}
				}
			}
			if upstream.Model != "" {
				rawMap["model"] = upstream.Model
			}
			if upstream.MaxOutputTokens > 0 {
				key := "max_tokens"
				if upstreamProto == ProtocolOpenAIResponses {
					key = "max_output_tokens"
				}
				if existing, ok := rawMap[key].(float64); ok {
					if int(existing) <= 0 || int(existing) > upstream.MaxOutputTokens {
						rawMap[key] = upstream.MaxOutputTokens
					}
				} else if upstreamProto == ProtocolAnthropicMessages {
					rawMap[key] = upstream.MaxOutputTokens
				}
			}
			if clientProto == ProtocolOpenAIChat && reqIR.Stream {
				ensureChatStreamIncludeUsage(rawMap)
			}
			outboundBody, err = json.Marshal(rawMap)
			if err != nil {
				writeProtocolError(w, clientProto, http.StatusInternalServerError, "server_error", "marshal_error", err.Error(), 0)
				return
			}
		} else {
			strippedTools = s.stripper.StripIR(reqIR)
			promptMutations = s.rewriter.ApplyToIR(reqIR, isAuxiliary)
			if budgetNotice != "" && injectNoticeIntoIR(reqIR, budgetNotice) {
				for _, tag := range noticeTags {
					promptMutations = append(promptMutations, "budget_notice:"+tag)
				}
			}
			if upstream.MaxOutputTokens > 0 {
				if reqIR.MaxTokens <= 0 || reqIR.MaxTokens > upstream.MaxOutputTokens {
					reqIR.MaxTokens = upstream.MaxOutputTokens
				}
			}
			outboundBody, err = buildOutboundRequest(upstreamProto, reqIR, upstreamModel)
			if err != nil {
				writeProtocolError(w, clientProto, http.StatusInternalServerError, "server_error", "translate_error", err.Error(), 0)
				return
			}
		}

		reqPreview := buildRequestPreview(reqIR, s.cfg.PreviewMaxChars)
		reqFull := buildFullRequestTrace(reqIR)

		// Per-model FIFO concurrency limiter (waiting is NOT failing).
		// Slot is held through full response / SSE stream completion via defer.
		var queuedMs int64
		if upstream.MaxConcurrency > 0 {
			laneKey := firstNonEmpty(upstreamModel, reqIR.Model, "default")
			var releaseSlot func()
			var acqErr error
			queuedMs, releaseSlot, acqErr = s.acquireConcurrencySlot(r.Context(), laneKey, upstream.MaxConcurrency, trialID)
			if acqErr != nil {
				// Client cancelled/disconnected while queued.
				return
			}
			defer releaseSlot()
		}
		upstreamStart := time.Now()

		// Send HTTP request to upstream provider.
		// Non-streaming requests enforce TimeoutSec on the full request lifecycle;
		// streaming requests enforce TimeoutSec only as ResponseHeaderTimeout and
		// use StreamIdleTimeoutSec on the SSE body so active long-reasoning streams
		// can run past TimeoutSec without being aborted.
		headerTimeoutSec := upstream.TimeoutSec
		if headerTimeoutSec <= 0 {
			headerTimeoutSec = 300
		}
		headerTimeout := time.Duration(headerTimeoutSec) * time.Second
		streamIdleTimeoutSec := upstream.StreamIdleTimeoutSec
		if streamIdleTimeoutSec <= 0 {
			streamIdleTimeoutSec = 300
		}
		streamIdleTimeout := time.Duration(streamIdleTimeoutSec) * time.Second

		var (
			upCtx      context.Context
			upCancel   context.CancelFunc
			httpClient *http.Client
		)
		if reqIR.Stream {
			upCtx, upCancel = context.WithCancel(r.Context())
			httpClient = s.streamClientFor(headerTimeout)
		} else {
			upCtx, upCancel = context.WithTimeout(r.Context(), headerTimeout)
			httpClient = s.client
		}
		defer upCancel()

		upURL := upstreamEndpointURL(upstream.BaseURL, upstreamProto)
		upResp, err := s.doUpstreamWithRetry(upCtx, httpClient, upURL, outboundBody, reqIR.Stream, r.Header, upstream, passThrough)
		if err != nil {
			errMsg := fmt.Sprintf("upstream transport error: %v", err)
			writeProtocolError(w, clientProto, http.StatusBadGateway, "server_error", "upstream_unreachable", errMsg, 0)
			_ = s.tracer.Write(TraceRecord{
				TS:               start.UTC().Format(time.RFC3339Nano),
				TrialID:          trialID,
				Turn:             turn,
				RequestID:        requestID,
				ClientProtocol:   clientProto,
				UpstreamProtocol: upstreamProto,
				Model:            reqIR.Model,
				UpstreamModel:    upstreamModel,
				IsAuxiliary:      isAuxiliary,
				PromptMutations:  promptMutations,
				StrippedTools:    strippedTools,
				QueuedMs:         queuedMs,
				DurationMs:       time.Since(upstreamStart).Milliseconds(),
				StatusCode:       http.StatusBadGateway,
				RequestPreview:   reqPreview,
				Request:          reqFull,
				Error:            errMsg,
			})
			return
		}
		defer upResp.Body.Close()

		// Non-2xx upstream error handling.
		if upResp.StatusCode < 200 || upResp.StatusCode >= 300 {
			var errBodyReader io.Reader = upResp.Body
			if reqIR.Stream {
				ir := newIdleTimeoutReader(upResp.Body, headerTimeout, upCancel)
				defer ir.Close()
				errBodyReader = ir
			}
			errBody, _ := io.ReadAll(io.LimitReader(errBodyReader, 1<<20))
			errMsg := extractUpstreamErrorMessage(errBody, upResp.StatusCode)
			if passThrough && json.Valid(errBody) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(upResp.StatusCode)
				_, _ = w.Write(errBody)
			} else {
				writeProtocolError(w, clientProto, upResp.StatusCode, "", "", errMsg, 0)
			}
			_ = s.tracer.Write(TraceRecord{
				TS:               start.UTC().Format(time.RFC3339Nano),
				TrialID:          trialID,
				Turn:             turn,
				RequestID:        requestID,
				ClientProtocol:   clientProto,
				UpstreamProtocol: upstreamProto,
				Model:            reqIR.Model,
				UpstreamModel:    upstreamModel,
				IsAuxiliary:      isAuxiliary,
				PromptMutations:  promptMutations,
				StrippedTools:    strippedTools,
				QueuedMs:         queuedMs,
				DurationMs:       time.Since(upstreamStart).Milliseconds(),
				StatusCode:       upResp.StatusCode,
				RequestPreview:   reqPreview,
				Request:          reqFull,
				Error:            errMsg,
			})
			return
		}

		// Handle streaming vs non-streaming 2xx responses.
		isStreamResp := reqIR.Stream && strings.Contains(strings.ToLower(upResp.Header.Get("Content-Type")), "text/event-stream")
		if isStreamResp {
			streamReader := newIdleTimeoutReader(upResp.Body, streamIdleTimeout, upCancel)
			defer streamReader.Close()
			s.handleStreamingResponse(w, streamReader, streamContext{
				start:           upstreamStart,
				queuedMs:        queuedMs,
				trialID:         trialID,
				turn:            turn,
				requestID:       requestID,
				clientProto:     clientProto,
				upstreamProto:   upstreamProto,
				passThrough:     passThrough,
				model:           reqIR.Model,
				upstreamModel:   upstreamModel,
				isAuxiliary:     isAuxiliary,
				promptMutations: promptMutations,
				strippedTools:   strippedTools,
				reqPreview:      reqPreview,
				reqFull:         reqFull,
				truncateAfter:   faultDec.TruncateAfterEvents,
			})
			return
		}

		// Non-streaming response path.
		var respBodyReader io.Reader = upResp.Body
		if reqIR.Stream {
			ir := newIdleTimeoutReader(upResp.Body, headerTimeout, upCancel)
			defer ir.Close()
			respBodyReader = ir
		}
		respBody, err := io.ReadAll(io.LimitReader(respBodyReader, 64<<20))
		if err != nil {
			errMsg := fmt.Sprintf("read upstream response: %v", err)
			writeProtocolError(w, clientProto, http.StatusBadGateway, "server_error", "upstream_read_error", errMsg, 0)
			return
		}

		res, parseErr := parseOutboundResponse(upstreamProto, respBody)
		if parseErr != nil {
			if passThrough {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(upResp.StatusCode)
				_, _ = w.Write(respBody)
				return
			}
			errMsg := fmt.Sprintf("decode upstream response: %v", parseErr)
			writeProtocolError(w, clientProto, http.StatusBadGateway, "server_error", "upstream_decode_error", errMsg, 0)
			return
		}

		var clientBody []byte
		if passThrough {
			clientBody = respBody
		} else {
			clientBody = renderInboundResponse(clientProto, res, reqIR.Model)
		}

		durMs := max(time.Since(upstreamStart).Milliseconds(), 1)
		servedModel := firstNonEmpty(res.Model, upstreamModel)
		costNative, currency := EstimateCost(reqIR.Model, servedModel, res.Usage, s.cfg.Pricing)
		s.budget.RecordUsageNative(trialID, res.Usage, costNative, currency)
		costUSD := 0.0
		if currency == "USD" {
			costUSD = costNative
		}
		respPreview, toolCalls := buildResponsePreview(res, s.cfg.PreviewMaxChars)
		respFull := buildFullResponseTrace(res)

		_ = s.tracer.Write(TraceRecord{
			TS:                 start.UTC().Format(time.RFC3339Nano),
			TrialID:            trialID,
			Turn:               turn,
			RequestID:          requestID,
			ClientProtocol:     clientProto,
			UpstreamProtocol:   upstreamProto,
			Model:              reqIR.Model,
			UpstreamModel:      servedModel,
			IsAuxiliary:        isAuxiliary,
			PromptMutations:    promptMutations,
			StrippedTools:      strippedTools,
			QueuedMs:           queuedMs,
			TTFTMs:             durMs,
			DurationMs:         durMs,
			TPS:                calcTurnTPS(res.Usage.Output, durMs, durMs),
			InputTokens:        res.Usage.TotalInput(),
			OutputTokens:       res.Usage.Output,
			CachedTokens:       res.Usage.CacheRead,
			CacheWriteTokens:   res.Usage.CacheWrite,
			CacheWrite1hTokens: res.Usage.CacheWrite1h,
			ReasoningTokens:    res.Usage.Reasoning,
			CostNative:         costNative,
			Currency:           currency,
			CostUSD:            costUSD,
			StopReason:         traceStopReason(res.Stop),
			StatusCode:         http.StatusOK,
			RequestPreview:     reqPreview,
			ResponsePreview:    respPreview,
			Request:            reqFull,
			Response:           respFull,
			ToolCalls:          toolCalls,
		})

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(clientBody)
	}
}

type streamContext struct {
	start           time.Time
	queuedMs        int64
	trialID         string
	turn            int
	requestID       string
	clientProto     Protocol
	upstreamProto   Protocol
	passThrough     bool
	model           string
	upstreamModel   string
	isAuxiliary     bool
	promptMutations []string
	strippedTools   []string
	reqPreview      map[string]any
	reqFull         map[string]any
	truncateAfter   int
}

func (s *Server) handleStreamingResponse(w http.ResponseWriter, body io.Reader, sc streamContext) {
	sse := newSSEWriter(w)
	dec := newStreamDecoder(sc.upstreamProto)
	var enc StreamEncoder
	if !sc.passThrough {
		enc = newStreamEncoder(sc.clientProto, sse, sc.model)
	}

	var col Collector
	var ttftMs int64
	eventCount := 0
	truncated := false
	sawStop := false
	sawError := false
	sawDoneMarker := false
	resID := ""
	errTruncated := errors.New("stream_truncated_fault")

	emit := func(ev Event) {
		if ttftMs == 0 && isContentEvent(ev.Kind) {
			ttftMs = max(time.Since(sc.start).Milliseconds(), 1)
		}
		switch ev.Kind {
		case EvStart:
			if ev.MsgID != "" && resID == "" {
				resID = ev.MsgID
			}
		case EvStop:
			sawStop = true
		case EvError:
			sawError = true
		}
		col.Add(ev)
		if enc != nil {
			enc.Emit(ev)
		}
	}

	readErr := readSSE(body, func(evName, data string) error {
		eventCount++
		trimmed := strings.TrimSpace(data)
		if trimmed == "[DONE]" {
			sawDoneMarker = true
		} else if sc.upstreamProto == ProtocolAnthropicMessages &&
			(evName == "message_stop" || strings.Contains(trimmed, `"message_stop"`)) {
			sawDoneMarker = true
		}
		if sc.passThrough {
			sse.WriteRaw(evName, data)
		}
		if err := dec.Decode(evName, data, emit); err != nil {
			return err
		}
		if sc.truncateAfter > 0 && eventCount >= sc.truncateAfter {
			truncated = true
			return errTruncated
		}
		return nil
	})

	var streamErrMsg string
	if !truncated {
		if readErr != nil && !errors.Is(readErr, errTruncated) {
			streamErrMsg = readErr.Error()
		} else if !sawError && !sawStop && !sawDoneMarker {
			streamErrMsg = "upstream SSE stream ended unexpectedly before completion"
		}
	}

	switch {
	case truncated:
		// Intentional fault injection: abort stream without emitting completion or error.
	case streamErrMsg != "":
		// Mid-stream read error, idle timeout, or unexpected EOF before completion:
		// never synthesize a clean completion (response.completed / message_stop / [DONE]).
		col.Add(Event{Kind: EvError, Text: streamErrMsg})
		if !sawError {
			if enc != nil {
				enc.Emit(Event{Kind: EvError, Text: streamErrMsg})
			} else {
				writeSSEStreamError(sse, sc.clientProto, sc.model, resID, streamErrMsg)
			}
		}
	case sawError:
		// Upstream already sent a terminal error event (already forwarded/encoded);
		// do not follow it with a fake clean completion.
	default:
		dec.Flush(emit)
		if enc != nil {
			enc.Finish()
		}
	}

	res := col.Finish()
	durMs := max(time.Since(sc.start).Milliseconds(), 1)
	servedModel := firstNonEmpty(res.Model, sc.upstreamModel)
	costNative, currency := EstimateCost(sc.model, servedModel, res.Usage, s.cfg.Pricing)
	s.budget.RecordUsageNative(sc.trialID, res.Usage, costNative, currency)
	costUSD := 0.0
	if currency == "USD" {
		costUSD = costNative
	}
	respPreview, toolCalls := buildResponsePreview(&res, s.cfg.PreviewMaxChars)
	respFull := buildFullResponseTrace(&res)

	errStr := res.Error
	if truncated {
		errStr = "injected fault: stream truncated"
	} else if streamErrMsg != "" {
		errStr = streamErrMsg
	}

	stopReason := traceStopReason(res.Stop)
	if errStr != "" && !sawStop {
		stopReason = "error"
	}

	_ = s.tracer.Write(TraceRecord{
		TS:                 sc.start.UTC().Format(time.RFC3339Nano),
		TrialID:            sc.trialID,
		Turn:               sc.turn,
		RequestID:          sc.requestID,
		ClientProtocol:     sc.clientProto,
		UpstreamProtocol:   sc.upstreamProto,
		Model:              sc.model,
		UpstreamModel:      servedModel,
		IsAuxiliary:        sc.isAuxiliary,
		PromptMutations:    sc.promptMutations,
		StrippedTools:      sc.strippedTools,
		QueuedMs:           sc.queuedMs,
		TTFTMs:             ttftMs,
		DurationMs:         durMs,
		TPS:                calcTurnTPS(res.Usage.Output, durMs, ttftMs),
		InputTokens:        res.Usage.TotalInput(),
		OutputTokens:       res.Usage.Output,
		CachedTokens:       res.Usage.CacheRead,
		CacheWriteTokens:   res.Usage.CacheWrite,
		CacheWrite1hTokens: res.Usage.CacheWrite1h,
		ReasoningTokens:    res.Usage.Reasoning,
		CostNative:         costNative,
		Currency:           currency,
		CostUSD:            costUSD,
		StopReason:         stopReason,
		StatusCode:         http.StatusOK,
		RequestPreview:     sc.reqPreview,
		ResponsePreview:    respPreview,
		Request:            sc.reqFull,
		Response:           respFull,
		ToolCalls:          toolCalls,
		Error:              errStr,
	})
}

func calcTurnTPS(outputTokens int, durationMs, ttftMs int64) float64 {
	if outputTokens <= 0 || durationMs <= 0 {
		return 0
	}
	genMs := durationMs - ttftMs
	if ttftMs <= 0 || genMs <= 0 {
		genMs = durationMs
	}
	return math.Round((float64(outputTokens)/(float64(genMs)/1000.0))*100) / 100
}

func isContentEvent(k EventKind) bool {
	switch k {
	case EvText, EvThink, EvToolStart, EvToolArgs:
		return true
	}
	return false
}

func traceStopReason(stop string) string {
	switch stop {
	case "tool":
		return "tool_use"
	case "length":
		return "max_tokens"
	case "filter":
		return "content_filter"
	case "stop":
		return "stop"
	default:
		return stop
	}
}

// resolveTrialID determines the trial ID from X-Prism-Trial-ID header, API key convention
// (`prism-trial-<id>` or `sk-prism-trial-<id>`), or config default.
func (s *Server) resolveTrialID(r *http.Request) string {
	if id := strings.TrimSpace(r.Header.Get("X-Prism-Trial-ID")); id != "" {
		return id
	}
	for _, rawKey := range []string{
		strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")),
		strings.TrimSpace(r.Header.Get("x-api-key")),
	} {
		if id := extractTrialIDFromKey(rawKey); id != "" {
			return id
		}
	}
	return s.cfg.DefaultTrialID
}

func extractTrialIDFromKey(key string) string {
	for _, prefix := range []string{"prism-trial-", "sk-prism-trial-"} {
		if id, ok := strings.CutPrefix(key, prefix); ok && id != "" {
			return id
		}
	}
	return ""
}

func upstreamEndpointURL(baseURL string, proto Protocol) string {
	base := strings.TrimRight(baseURL, "/")
	switch proto {
	case ProtocolOpenAIChat:
		if strings.HasSuffix(base, "/chat/completions") {
			return base
		}
		if strings.HasSuffix(base, "/v1") {
			return base + "/chat/completions"
		}
		return base + "/v1/chat/completions"
	case ProtocolOpenAIResponses:
		if strings.HasSuffix(base, "/responses") {
			return base
		}
		if strings.HasSuffix(base, "/v1") {
			return base + "/responses"
		}
		return base + "/v1/responses"
	case ProtocolAnthropicMessages:
		if strings.HasSuffix(base, "/messages") {
			return base
		}
		if strings.HasSuffix(base, "/v1") {
			return base + "/messages"
		}
		return base + "/v1/messages"
	default:
		return base
	}
}

func applyUpstreamAuthHeaders(upReq *http.Request, clientHdr http.Header, upstream UpstreamConfig, passThrough bool) {
	apiKey := upstream.ResolvedAPIKey()
	switch upstream.Protocol {
	case ProtocolAnthropicMessages:
		if apiKey != "" {
			upReq.Header.Set("x-api-key", apiKey)
		}
		ver := upstream.AnthropicVersion
		if passThrough {
			if cv := clientHdr.Get("anthropic-version"); cv != "" {
				ver = cv
			}
			if beta := clientHdr.Get("anthropic-beta"); beta != "" {
				upReq.Header.Set("anthropic-beta", beta)
			}
		}
		upReq.Header.Set("anthropic-version", ver)
	default:
		if apiKey != "" {
			upReq.Header.Set("Authorization", "Bearer "+apiKey)
		}
	}
	for k, v := range upstream.Headers {
		upReq.Header.Set(k, v)
	}
}

func ensureChatStreamIncludeUsage(rawMap map[string]any) {
	so, ok := rawMap["stream_options"].(map[string]any)
	if !ok || so == nil {
		rawMap["stream_options"] = map[string]any{"include_usage": true}
		return
	}
	if _, exists := so["include_usage"]; !exists {
		so["include_usage"] = true
	}
}

func parseInboundRequest(proto Protocol, body []byte) (*Request, error) {
	switch proto {
	case ProtocolOpenAIChat:
		return parseOpenAIChatRequest(body)
	case ProtocolOpenAIResponses:
		return parseOpenAIResponsesRequest(body)
	case ProtocolAnthropicMessages:
		return parseAnthropicRequest(body)
	default:
		return nil, fmt.Errorf("unsupported inbound protocol %q", proto)
	}
}

func buildOutboundRequest(proto Protocol, req *Request, upstreamModel string) ([]byte, error) {
	switch proto {
	case ProtocolOpenAIChat:
		return buildOpenAIChatRequest(req, upstreamModel)
	case ProtocolOpenAIResponses:
		return buildOpenAIResponsesRequest(req, upstreamModel)
	case ProtocolAnthropicMessages:
		return buildAnthropicRequest(req, upstreamModel)
	default:
		return nil, fmt.Errorf("unsupported outbound protocol %q", proto)
	}
}

func parseOutboundResponse(proto Protocol, body []byte) (*Result, error) {
	switch proto {
	case ProtocolOpenAIChat:
		return parseOpenAIChatResponse(body)
	case ProtocolOpenAIResponses:
		return parseOpenAIResponsesResponse(body)
	case ProtocolAnthropicMessages:
		return parseAnthropicResponse(body)
	default:
		return nil, fmt.Errorf("unsupported outbound protocol %q", proto)
	}
}

func renderInboundResponse(proto Protocol, res *Result, model string) []byte {
	switch proto {
	case ProtocolOpenAIChat:
		return renderOpenAIChatResponse(res, model)
	case ProtocolOpenAIResponses:
		return renderOpenAIResponsesResponse(res, model)
	case ProtocolAnthropicMessages:
		return renderAnthropicResponse(res, model)
	default:
		return nil
	}
}

func newStreamDecoder(proto Protocol) StreamDecoder {
	switch proto {
	case ProtocolOpenAIChat:
		return newOpenAIChatStreamDecoder()
	case ProtocolOpenAIResponses:
		return newOpenAIResponsesStreamDecoder()
	case ProtocolAnthropicMessages:
		return newAnthropicStreamDecoder()
	default:
		return newOpenAIChatStreamDecoder()
	}
}

func newStreamEncoder(proto Protocol, w *sseWriter, model string) StreamEncoder {
	switch proto {
	case ProtocolOpenAIChat:
		return newOpenAIChatStreamEncoder(w, model)
	case ProtocolOpenAIResponses:
		return newOpenAIResponsesStreamEncoder(w, model)
	case ProtocolAnthropicMessages:
		return newAnthropicStreamEncoder(w, model)
	default:
		return newOpenAIChatStreamEncoder(w, model)
	}
}

// NewRequestID generates a unique gateway request ID (exported helper).
func NewRequestID() string {
	return "req_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
}

// ShutdownContext helper for graceful server shutdown.
func ShutdownServer(srv *http.Server, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return srv.Shutdown(ctx)
}

func (s *Server) acquireConcurrencySlot(ctx context.Context, modelKey string, limit int, trialID string) (int64, func(), error) {
	if limit <= 0 {
		return 0, func() {}, nil
	}
	coordURL := strings.TrimRight(strings.TrimSpace(s.cfg.CoordinatorURL), "/")
	if coordURL != "" {
		queuedMS, rel, err := s.acquireCoordinatorLease(ctx, coordURL, modelKey, limit, trialID)
		if err == nil {
			return queuedMS, rel, nil
		}
		if ctx.Err() != nil {
			return queuedMS, nil, ctx.Err()
		}
		// Graceful fallback to local FIFO lanes if coordinator is unreachable.
	}
	return s.lanes.Acquire(ctx, modelKey, limit)
}

func (s *Server) acquireCoordinatorLease(ctx context.Context, coordURL, modelKey string, limit int, trialID string) (int64, func(), error) {
	body, _ := json.Marshal(map[string]any{
		"model_key": modelKey,
		"limit":     limit,
		"trial_id":  trialID,
		"ttl_sec":   600,
	})
	var resp *http.Response
	var lastErr error
	backoffs := []time.Duration{200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, 1200 * time.Millisecond}
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, coordURL+"/api/v1/runtime/model-leases/acquire", bytes.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, lastErr = s.coordClient.Do(req)
		if lastErr == nil {
			break
		}
		if ctx.Err() != nil || attempt == len(backoffs) {
			return 0, nil, lastErr
		}
		select {
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		case <-time.After(backoffs[attempt]):
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, nil, fmt.Errorf("coordinator lease acquire HTTP %d", resp.StatusCode)
	}
	var out struct {
		LeaseID  string `json:"lease_id"`
		QueuedMS int64  `json:"queued_ms"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.LeaseID == "" {
		return 0, nil, fmt.Errorf("invalid coordinator lease response")
	}

	var once sync.Once
	release := func() {
		once.Do(func() {
			relCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			relBody, _ := json.Marshal(map[string]any{"lease_id": out.LeaseID})
			relReq, err := http.NewRequestWithContext(relCtx, http.MethodPost, coordURL+"/api/v1/runtime/model-leases/release", bytes.NewReader(relBody))
			if err != nil {
				return
			}
			relReq.Header.Set("Content-Type", "application/json")
			if rResp, err := s.coordClient.Do(relReq); err == nil {
				_, _ = io.Copy(io.Discard, rResp.Body)
				_ = rResp.Body.Close()
			}
		})
	}
	return out.QueuedMS, release, nil
}
