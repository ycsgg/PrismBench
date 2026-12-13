package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Server is the PrismBench Model Gateway Sidecar HTTP server.
// It wires Layer A (stateless IngressCodecs), Layer B (protocol-agnostic IR Middleware
// Pipeline + ConcurrencySemaphore), and Layer C (self-contained family EgressDrivers).
type Server struct {
	cfg           *Config
	client        *http.Client
	streamClients map[time.Duration]*http.Client
	clientMu      sync.Mutex
	coordClient   *http.Client
	rewriter      *PromptRewriter
	stripper      *ToolStripper
	budget        *BudgetTracker
	sem           *ConcurrencySemaphore
	limiter       Limiter
	tracer        *TraceWriter
	faults        *FaultInjector
	pipeline      *Pipeline
	startedAt     time.Time
	mux           *http.ServeMux

	// Test hooks for upstream retry behavior.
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
	sem := NewConcurrencySemaphore()
	seedSemaphoreLimits(sem, cfg)
	coordClient := &http.Client{} // no hard timeout; relies on caller ctx for FIFO wait

	s := &Server{
		cfg: cfg,
		// No Client.Timeout on the shared client: non-streaming requests enforce
		// TimeoutSec via request context, and streaming requests use streamClientFor
		// (ResponseHeaderTimeout) + idleTimeoutReader so active long-reasoning
		// streams are never killed at a fixed wall-clock cap.
		client: &http.Client{
			Transport: baseTransport,
		},
		streamClients:              map[time.Duration]*http.Client{},
		coordClient:                coordClient,
		rewriter:                   rewriter,
		stripper:                   NewToolStripper(cfg.ToolStrip),
		budget:                     NewBudgetTracker(cfg.Budget),
		sem:                        sem,
		limiter:                    newCoordinatorLimiter(cfg.CoordinatorURL, coordClient, sem),
		tracer:                     NewTraceWriter(cfg.TracePath, cfg.TraceDir),
		faults:                     NewFaultInjector(cfg.FaultInjection),
		startedAt:                  time.Now(),
		mux:                        http.NewServeMux(),
		upstreamMaxRetriesOverride: -1,
	}
	s.pipeline = newPipeline(s)
	s.registerRoutes()
	return s, nil
}

func seedSemaphoreLimits(sem *ConcurrencySemaphore, cfg *Config) {
	if cfg.Upstream.MaxConcurrency > 0 && cfg.Upstream.Model != "" {
		sem.SetLimit(cfg.Upstream.Model, cfg.Upstream.MaxConcurrency)
	}
	for pattern, route := range cfg.Routes {
		if route.MaxConcurrency <= 0 {
			continue
		}
		if route.Model != "" {
			sem.SetLimit(route.Model, route.MaxConcurrency)
		} else if !strings.Contains(pattern, "*") && pattern != "" {
			sem.SetLimit(pattern, route.MaxConcurrency)
		}
	}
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

// Semaphore returns the underlying per-model ConcurrencySemaphore for dynamic limit
// reconfiguration or live inspection.
func (s *Server) Semaphore() *ConcurrencySemaphore {
	return s.sem
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("/healthz", s.handleHealth)
	s.mux.HandleFunc("/metrics", s.handleMetrics)
	s.mux.HandleFunc("/v1/models", s.handleModels)
	s.mux.HandleFunc("/models", s.handleModels)

	s.mux.HandleFunc("/v1/chat/completions", s.handleLLM(openAIChatCodec))
	s.mux.HandleFunc("/chat/completions", s.handleLLM(openAIChatCodec))

	s.mux.HandleFunc("/v1/responses", s.handleLLM(openAIResponsesCodec))
	s.mux.HandleFunc("/responses", s.handleLLM(openAIResponsesCodec))

	s.mux.HandleFunc("/v1/messages", s.handleLLM(anthropicCodec))
	s.mux.HandleFunc("/messages", s.handleLLM(anthropicCodec))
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
		"lanes":      s.sem.Snapshot(),
	})
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		openAIChatCodec.WriteError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "method not allowed", 0)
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

// handleLLM is the Layer A HTTP ingress entrypoint: decodes wire JSON into canonical IR,
// detects lossless passThrough mode, builds an Exchange, and hands off to the Layer B pipeline.
func (s *Server) handleLLM(codec IngressCodec) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			codec.WriteError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "only POST is supported", 0)
			return
		}

		start := time.Now()
		rawBody, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
		if err != nil {
			codec.WriteError(w, http.StatusBadRequest, "invalid_request_error", "read_error", "failed to read request body", 0)
			return
		}

		reqIR, err := codec.DecodeRequest(rawBody)
		if err != nil {
			codec.WriteError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", err.Error(), 0)
			return
		}

		upstream := s.cfg.ResolveUpstream(reqIR.Model)
		driver, err := egressDriverFor(upstream.Protocol)
		if err != nil {
			codec.WriteError(w, http.StatusInternalServerError, "server_error", "unsupported_protocol", err.Error(), 0)
			return
		}
		upstreamModel := firstNonEmpty(upstream.Model, reqIR.Model)
		passThrough := codec.Protocol() == driver.Protocol()

		var rawMap map[string]any
		if passThrough {
			rawMap, err = ensureJSONObjectMap(rawBody)
			if err != nil {
				codec.WriteError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", err.Error(), 0)
				return
			}
		}

		ex := &Exchange{
			RequestID:          "req_" + shortID(),
			TrialID:            s.resolveTrialID(r),
			Start:              start,
			UpstreamStart:      start,
			ClientHeaders:      r.Header,
			Writer:             w,
			Codec:              codec,
			Driver:             driver,
			PassThrough:        passThrough,
			Upstream:           upstream,
			UpstreamModel:      upstreamModel,
			IsAuxiliary:        s.rewriter.IsAuxiliary(reqIR),
			SkipPrefixMutation: s.rewriter.SkipPrefixMutation(reqIR),
			Req:                reqIR,
			RawBody:            rawBody,
			RawMap:             rawMap,
		}

		s.pipeline.Execute(r.Context(), ex)

		// Flush buffered non-streaming 2xx client body AFTER budget settlement,
		// trace persistence, and semaphore release have completed.
		if len(ex.ClientBody) > 0 {
			status := ex.StatusCode
			if status == 0 {
				status = http.StatusOK
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write(ex.ClientBody)
		}
	}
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

// NewRequestID generates a unique gateway request ID (exported helper).
func NewRequestID() string {
	return "req_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
}

// ShutdownServer gracefully shuts down an HTTP server within timeout.
func ShutdownServer(srv *http.Server, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return srv.Shutdown(ctx)
}
