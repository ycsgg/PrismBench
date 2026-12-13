package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Layer B — Protocol-Agnostic IR Middleware Pipeline.
//
// Exchange carries the per-request state from Layer A (IngressCodec) through
// Layer B (Middleware Pipeline) to Layer C (EgressDriver) and back.
type Exchange struct {
	// Immutable ingress metadata
	RequestID     string
	TrialID       string
	Start         time.Time
	ClientHeaders http.Header
	Writer        http.ResponseWriter

	// Layer A / Layer C contracts
	Codec       IngressCodec
	Driver      EgressDriver
	PassThrough bool

	// Upstream routing
	Upstream           UpstreamConfig
	UpstreamModel      string
	IsAuxiliary        bool
	SkipPrefixMutation bool

	// Canonical IR + lossless pass-through map
	Req          *Request
	RawBody      []byte
	RawMap       map[string]any
	OutboundBody []byte

	// Middleware-populated execution metadata
	Turn            int
	QueuedMs        int64
	UpstreamStart   time.Time
	PromptMutations []string
	StrippedTools   []string
	TruncateAfter   int
	ReqPreview      map[string]any
	ReqFull         map[string]any

	// Outcome populated by BudgetGuard, FaultInjector, or EgressDriver
	Completed     bool
	ServedModel   string
	StatusCode    int
	BudgetTripped string
	StopReason    string
	TTFTMs        int64
	DurationMs    int64
	TPS           float64
	Usage         Usage
	CostNative    float64
	Currency      string
	CostUSD       float64
	RespPreview   map[string]any
	RespFull      map[string]any
	ToolCalls     []ToolCallTrace
	Error         string

	// Buffered non-streaming client response body written after budget/trace settlement.
	ClientBody []byte

	// SkipTrace suppresses trace output when a request is aborted before execution
	// (e.g. cancelled during fault latency sleep).
	SkipTrace bool
}

// ExchangeHandler processes a single Exchange inside the Layer B pipeline.
type ExchangeHandler func(ctx context.Context, ex *Exchange)

// Middleware wraps an ExchangeHandler.
type Middleware func(next ExchangeHandler) ExchangeHandler

func chainMiddleware(final ExchangeHandler, mws ...Middleware) ExchangeHandler {
	h := final
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

// Pipeline executes the ordered Layer B middleware chain over an Exchange:
//  1. BudgetGuard.PreCheck       — read-only fail-fast 429 without queueing in FIFO lane (recorded via TraceRecorder)
//  2. ConcurrencySemaphore       — strict FIFO slot acquisition (cancelled-while-queued burns 0 turns, writes 0 trace)
//  3. TraceRecorder              — single unified trace-write defer with monotonic completion-time TS
//  4. BudgetGuard.BeginTurn      — atomic re-check + turn increment; post-call EstimateCost + RecordUsageNative
//  5. RequestMutator             — FaultInjector + ToolStrip + PromptRewrite + NoticeInjector + Driver prep (IR & RawMap)
//  6. RetryPolicy -> EgressDriver — transparent upstream retries + Layer C family egress execution
type Pipeline struct {
	srv     *Server
	handler ExchangeHandler
}

func newPipeline(srv *Server) *Pipeline {
	p := &Pipeline{srv: srv}
	p.handler = chainMiddleware(
		p.egressHandler,
		p.budgetPreCheckMiddleware,
		p.concurrencyMiddleware,
		p.traceRecorderMiddleware,
		p.budgetBeginTurnMiddleware,
		p.requestMutatorMiddleware,
	)
	return p
}

// Execute runs the full Layer B middleware pipeline for ex.
func (p *Pipeline) Execute(ctx context.Context, ex *Exchange) {
	p.handler(ctx, ex)
}

// Step 1: BudgetGuard.PreCheck — fail-fast 429 before entering the FIFO concurrency lane.
func (p *Pipeline) budgetPreCheckMiddleware(next ExchangeHandler) ExchangeHandler {
	return func(ctx context.Context, ex *Exchange) {
		turn, tripped, trippedMsg := p.srv.budget.PreCheck(ex.TrialID, ex.IsAuxiliary)
		if tripped != "" {
			ex.Turn = turn
			ex.StatusCode = http.StatusTooManyRequests
			ex.BudgetTripped = tripped
			ex.Error = trippedMsg
			ex.DurationMs = time.Since(ex.Start).Milliseconds()
			ex.Codec.WriteError(ex.Writer, http.StatusTooManyRequests, "rate_limit_error", "budget_exceeded", trippedMsg, 0)
			p.recordTrace(ex)
			return
		}
		next(ctx, ex)
	}
}

// Step 2: ConcurrencySemaphore.Acquire — strict FIFO queueing.
// Cancelled-while-queued returns immediately without burning MaxTurns or writing a trace record.
func (p *Pipeline) concurrencyMiddleware(next ExchangeHandler) ExchangeHandler {
	return func(ctx context.Context, ex *Exchange) {
		if ex.Upstream.MaxConcurrency > 0 {
			laneKey := firstNonEmpty(ex.UpstreamModel, ex.Req.Model, "default")
			queuedMs, releaseSlot, err := p.srv.limiter.Acquire(ctx, laneKey, ex.Upstream.MaxConcurrency, ex.TrialID)
			if err != nil {
				// Client cancelled/disconnected while queued: 0 turns burned, 0 trace written.
				return
			}
			defer releaseSlot()
			ex.QueuedMs = queuedMs
		}
		ex.UpstreamStart = time.Now()
		next(ctx, ex)
	}
}

// Step 3: TraceRecorder — single unified trace-write defer covering BeginTurn 429,
// FaultInjector, RetryPolicy, and Layer C EgressDriver outcomes.
func (p *Pipeline) traceRecorderMiddleware(next ExchangeHandler) ExchangeHandler {
	return func(ctx context.Context, ex *Exchange) {
		defer func() {
			if !ex.SkipTrace {
				p.recordTrace(ex)
			}
		}()
		next(ctx, ex)
	}
}

// Step 4: BudgetGuard.BeginTurn — atomic re-check + turn increment; post-call RecordUsageNative.
func (p *Pipeline) budgetBeginTurnMiddleware(next ExchangeHandler) ExchangeHandler {
	return func(ctx context.Context, ex *Exchange) {
		turn, tripped, trippedMsg := p.srv.budget.BeginTurn(ex.TrialID, ex.IsAuxiliary)
		if tripped != "" {
			ex.Turn = turn
			ex.StatusCode = http.StatusTooManyRequests
			ex.BudgetTripped = tripped
			ex.Error = trippedMsg
			ex.DurationMs = time.Since(ex.Start).Milliseconds()
			ex.Codec.WriteError(ex.Writer, http.StatusTooManyRequests, "rate_limit_error", "budget_exceeded", trippedMsg, 0)
			return
		}
		ex.Turn = turn

		next(ctx, ex)

		if ex.Completed {
			servedModel := firstNonEmpty(ex.ServedModel, ex.UpstreamModel)
			costNative, currency := EstimateCost(ex.Req.Model, servedModel, ex.Usage, p.srv.cfg.Pricing)
			p.srv.budget.RecordUsageNative(ex.TrialID, ex.Usage, costNative, currency)
			ex.CostNative = costNative
			ex.Currency = currency
			if currency == "USD" {
				ex.CostUSD = costNative
			}
		}
	}
}

// Step 5: RequestMutator — FaultInjector + ToolStrip + PromptRewrite + NoticeInjector
// + Driver pass-through/translated preparation & outbound payload serialization.
func (p *Pipeline) requestMutatorMiddleware(next ExchangeHandler) ExchangeHandler {
	return func(ctx context.Context, ex *Exchange) {
		// 5a. Fault Injection (evaluated before mutating one-shot budget notices).
		faultDec := p.srv.faults.Evaluate(ex.Turn, ex.IsAuxiliary)
		if faultDec.Latency > 0 {
			timer := time.NewTimer(faultDec.Latency)
			select {
			case <-ctx.Done():
				timer.Stop()
				ex.SkipTrace = true
				return
			case <-timer.C:
			}
		}
		if faultDec.RejectStatus != 0 {
			ex.StatusCode = faultDec.RejectStatus
			ex.Error = faultDec.RejectMessage
			ex.DurationMs = time.Since(ex.Start).Milliseconds()
			ex.Codec.WriteError(ex.Writer, faultDec.RejectStatus, "", "injected_fault", faultDec.RejectMessage, faultDec.RetryAfterSec)
			return
		}
		ex.TruncateAfter = faultDec.TruncateAfterEvents

		// 5b. Budget countdown notice (default off; tail-only for zero KV-cache prefix impact).
		noticeTags, budgetNotice := p.srv.budget.NextNotice(ex.TrialID, ex.IsAuxiliary)

		// 5c. Mutate IR + RawMap (when PassThrough) and serialize outbound body.
		if ex.PassThrough {
			ex.StrippedTools = p.srv.stripper.StripRawMap(ex.RawMap)
			// Keep IR in sync for OnlyWithTools checks and request trace preview.
			_ = p.srv.stripper.StripIR(ex.Req)
			ex.PromptMutations = p.srv.rewriter.ApplyToRawMap(ex.Codec.Protocol(), ex.RawMap, ex.Req, ex.SkipPrefixMutation)
			_ = p.srv.rewriter.ApplyToIR(ex.Req, ex.SkipPrefixMutation)
			if budgetNotice != "" && injectNoticeIntoRawMap(ex.Codec.Protocol(), ex.RawMap, budgetNotice) {
				_ = injectNoticeIntoIR(ex.Req, budgetNotice)
				for _, tag := range noticeTags {
					ex.PromptMutations = append(ex.PromptMutations, "budget_notice:"+tag)
				}
			}
			ex.Driver.PreparePassThrough(ex)
			body, err := json.Marshal(ex.RawMap)
			if err != nil {
				ex.StatusCode = http.StatusInternalServerError
				ex.Error = err.Error()
				ex.DurationMs = time.Since(ex.Start).Milliseconds()
				ex.Codec.WriteError(ex.Writer, http.StatusInternalServerError, "server_error", "marshal_error", err.Error(), 0)
				return
			}
			ex.OutboundBody = body
		} else {
			ex.StrippedTools = p.srv.stripper.StripIR(ex.Req)
			ex.PromptMutations = p.srv.rewriter.ApplyToIR(ex.Req, ex.SkipPrefixMutation)
			if budgetNotice != "" && injectNoticeIntoIR(ex.Req, budgetNotice) {
				for _, tag := range noticeTags {
					ex.PromptMutations = append(ex.PromptMutations, "budget_notice:"+tag)
				}
			}
			ex.Driver.PrepareRequest(ex)
			body, err := ex.Driver.EncodeRequest(ex.Req, ex.UpstreamModel)
			if err != nil {
				ex.StatusCode = http.StatusInternalServerError
				ex.Error = err.Error()
				ex.DurationMs = time.Since(ex.Start).Milliseconds()
				ex.Codec.WriteError(ex.Writer, http.StatusInternalServerError, "server_error", "translate_error", err.Error(), 0)
				return
			}
			ex.OutboundBody = body
		}

		ex.ReqPreview = buildRequestPreview(ex.Req, p.srv.cfg.PreviewMaxChars)
		ex.ReqFull = buildFullRequestTrace(ex.Req)

		next(ctx, ex)
	}
}

// Step 6: RetryPolicy -> Layer C EgressDriver execution.
func (p *Pipeline) egressHandler(ctx context.Context, ex *Exchange) {
	ex.UpstreamStart = time.Now()

	headerTimeoutSec := ex.Upstream.TimeoutSec
	if headerTimeoutSec <= 0 {
		headerTimeoutSec = 300
	}
	headerTimeout := time.Duration(headerTimeoutSec) * time.Second
	streamIdleTimeoutSec := ex.Upstream.StreamIdleTimeoutSec
	if streamIdleTimeoutSec <= 0 {
		streamIdleTimeoutSec = 300
	}
	streamIdleTimeout := time.Duration(streamIdleTimeoutSec) * time.Second

	var (
		upCtx      context.Context
		upCancel   context.CancelFunc
		httpClient *http.Client
	)
	if ex.Req.Stream {
		upCtx, upCancel = context.WithCancel(ctx)
		httpClient = p.srv.streamClientFor(headerTimeout)
	} else {
		upCtx, upCancel = context.WithTimeout(ctx, headerTimeout)
		httpClient = p.srv.client
	}
	defer upCancel()

	upURL := ex.Driver.EndpointURL(ex.Upstream.BaseURL)
	upResp, err := p.srv.doUpstreamWithRetry(upCtx, httpClient, upURL, ex.OutboundBody, ex.Req.Stream, ex.ClientHeaders, ex.Upstream, ex.Driver, ex.PassThrough)
	if err != nil {
		errMsg := fmt.Sprintf("upstream transport error: %v", err)
		ex.StatusCode = http.StatusBadGateway
		ex.DurationMs = time.Since(ex.UpstreamStart).Milliseconds()
		ex.Error = errMsg
		ex.Codec.WriteError(ex.Writer, http.StatusBadGateway, "server_error", "upstream_unreachable", errMsg, 0)
		return
	}
	defer upResp.Body.Close()

	// Non-2xx upstream error handling.
	if upResp.StatusCode < 200 || upResp.StatusCode >= 300 {
		var errBodyReader io.Reader = upResp.Body
		if ex.Req.Stream {
			ir := newIdleTimeoutReader(upResp.Body, headerTimeout, upCancel)
			defer ir.Close()
			errBodyReader = ir
		}
		errBody, _ := io.ReadAll(io.LimitReader(errBodyReader, 1<<20))
		errMsg := extractUpstreamErrorMessage(errBody, upResp.StatusCode)
		ex.StatusCode = upResp.StatusCode
		ex.DurationMs = time.Since(ex.UpstreamStart).Milliseconds()
		ex.Error = errMsg
		if ex.PassThrough && json.Valid(errBody) {
			ex.Writer.Header().Set("Content-Type", "application/json")
			ex.Writer.WriteHeader(upResp.StatusCode)
			_, _ = ex.Writer.Write(errBody)
		} else {
			ex.Codec.WriteError(ex.Writer, upResp.StatusCode, "", "", errMsg, 0)
		}
		return
	}

	// 2xx streaming SSE path.
	isStreamResp := ex.Req.Stream && strings.Contains(strings.ToLower(upResp.Header.Get("Content-Type")), "text/event-stream")
	if isStreamResp {
		streamReader := newIdleTimeoutReader(upResp.Body, streamIdleTimeout, upCancel)
		defer streamReader.Close()
		p.handleStreamingEgress(ex, streamReader)
		return
	}

	// 2xx non-streaming response path.
	var respBodyReader io.Reader = upResp.Body
	if ex.Req.Stream {
		ir := newIdleTimeoutReader(upResp.Body, headerTimeout, upCancel)
		defer ir.Close()
		respBodyReader = ir
	}
	respBody, err := io.ReadAll(io.LimitReader(respBodyReader, 64<<20))
	if err != nil {
		errMsg := fmt.Sprintf("read upstream response: %v", err)
		ex.StatusCode = http.StatusBadGateway
		ex.DurationMs = time.Since(ex.UpstreamStart).Milliseconds()
		ex.Error = errMsg
		ex.Codec.WriteError(ex.Writer, http.StatusBadGateway, "server_error", "upstream_read_error", errMsg, 0)
		return
	}

	res, parseErr := ex.Driver.DecodeResponse(respBody)
	if parseErr != nil {
		ex.DurationMs = max(time.Since(ex.UpstreamStart).Milliseconds(), 1)
		if ex.PassThrough {
			ex.StatusCode = upResp.StatusCode
			ex.ClientBody = respBody
			ex.Error = fmt.Sprintf("decode upstream response: %v", parseErr)
			return
		}
		errMsg := fmt.Sprintf("decode upstream response: %v", parseErr)
		ex.StatusCode = http.StatusBadGateway
		ex.Error = errMsg
		ex.Codec.WriteError(ex.Writer, http.StatusBadGateway, "server_error", "upstream_decode_error", errMsg, 0)
		return
	}

	var clientBody []byte
	if ex.PassThrough {
		clientBody = respBody
	} else {
		clientBody = ex.Codec.EncodeResponse(res, ex.Req.Model)
	}

	durMs := max(time.Since(ex.UpstreamStart).Milliseconds(), 1)
	respPreview, toolCalls := buildResponsePreview(res, p.srv.cfg.PreviewMaxChars)
	respFull := buildFullResponseTrace(res)

	ex.Completed = true
	ex.ServedModel = firstNonEmpty(res.Model, ex.UpstreamModel)
	ex.StatusCode = http.StatusOK
	ex.TTFTMs = durMs
	ex.DurationMs = durMs
	ex.TPS = calcTurnTPS(res.Usage.Output, durMs, durMs)
	ex.Usage = res.Usage
	ex.StopReason = traceStopReason(res.Stop)
	ex.RespPreview = respPreview
	ex.RespFull = respFull
	ex.ToolCalls = toolCalls
	ex.ClientBody = clientBody
}

func (p *Pipeline) handleStreamingEgress(ex *Exchange, body io.Reader) {
	sse := newSSEWriter(ex.Writer)
	dec := ex.Driver.NewStreamDecoder()
	var enc StreamEncoder
	if !ex.PassThrough {
		enc = ex.Codec.NewStreamEncoder(sse, ex.Req.Model)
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
			ttftMs = max(time.Since(ex.UpstreamStart).Milliseconds(), 1)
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
		} else if ex.Driver.Protocol() == ProtocolAnthropicMessages &&
			(evName == "message_stop" || strings.Contains(trimmed, `"message_stop"`)) {
			sawDoneMarker = true
		}
		if ex.PassThrough {
			sse.WriteRaw(evName, data)
		}
		if err := dec.Decode(evName, data, emit); err != nil {
			return err
		}
		if ex.TruncateAfter > 0 && eventCount >= ex.TruncateAfter {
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
				ex.Codec.WriteStreamError(sse, ex.Req.Model, resID, streamErrMsg)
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
	durMs := max(time.Since(ex.UpstreamStart).Milliseconds(), 1)
	respPreview, toolCalls := buildResponsePreview(&res, p.srv.cfg.PreviewMaxChars)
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

	ex.Completed = true
	ex.ServedModel = firstNonEmpty(res.Model, ex.UpstreamModel)
	ex.StatusCode = http.StatusOK
	ex.TTFTMs = ttftMs
	ex.DurationMs = durMs
	ex.TPS = calcTurnTPS(res.Usage.Output, durMs, ttftMs)
	ex.Usage = res.Usage
	ex.StopReason = stopReason
	ex.RespPreview = respPreview
	ex.RespFull = respFull
	ex.ToolCalls = toolCalls
	ex.Error = errStr
}

// recordTrace is the single unified trace-writing path for the entire gateway.
// TraceWriter.Write stamps monotonic completion-time TS under mutex.
func (p *Pipeline) recordTrace(ex *Exchange) {
	reqPreview := ex.ReqPreview
	if reqPreview == nil && ex.Req != nil {
		reqPreview = buildRequestPreview(ex.Req, p.srv.cfg.PreviewMaxChars)
	}
	reqFull := ex.ReqFull
	if reqFull == nil && ex.Req != nil {
		reqFull = buildFullRequestTrace(ex.Req)
	}
	upstreamModel := firstNonEmpty(ex.ServedModel, ex.UpstreamModel)
	_ = p.srv.tracer.Write(TraceRecord{
		TrialID:            ex.TrialID,
		Turn:               ex.Turn,
		RequestID:          ex.RequestID,
		ClientProtocol:     ex.Codec.Protocol(),
		UpstreamProtocol:   ex.Driver.Protocol(),
		Model:              ex.Req.Model,
		UpstreamModel:      upstreamModel,
		IsAuxiliary:        ex.IsAuxiliary,
		PromptMutations:    ex.PromptMutations,
		StrippedTools:      ex.StrippedTools,
		QueuedMs:           ex.QueuedMs,
		TTFTMs:             ex.TTFTMs,
		DurationMs:         ex.DurationMs,
		TPS:                ex.TPS,
		InputTokens:        ex.Usage.TotalInput(),
		OutputTokens:       ex.Usage.Output,
		CachedTokens:       ex.Usage.CacheRead,
		CacheWriteTokens:   ex.Usage.CacheWrite,
		CacheWrite1hTokens: ex.Usage.CacheWrite1h,
		ReasoningTokens:    ex.Usage.Reasoning,
		CostNative:         ex.CostNative,
		Currency:           ex.Currency,
		CostUSD:            ex.CostUSD,
		StopReason:         ex.StopReason,
		StatusCode:         ex.StatusCode,
		BudgetTripped:      ex.BudgetTripped,
		RequestPreview:     reqPreview,
		ResponsePreview:    ex.RespPreview,
		Request:            reqFull,
		Response:           ex.RespFull,
		ToolCalls:          ex.ToolCalls,
		Error:              ex.Error,
	})
}
