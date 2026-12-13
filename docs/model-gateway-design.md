# PrismBench Model Gateway Sidecar Design (v2)

## 1. Role in PrismBench

The **Model Gateway Sidecar** (`cmd/model-gateway`, `internal/gateway`) is the single mandatory LLM egress point for every PrismBench Trial container. It sits across the Trial's isolated Docker internal network boundary (`internal: true`) and upstream LLM providers, enabling clean single-variable ablation across **Model × Harness × Prompt × Tools** without modifying blackbox Harness binaries (e.g., Claude Code, Codex CLI, custom agents).

Key responsibilities:
1. **3-Layer Protocol Pipeline (3 × 3 matrix)**: Inbound `POST /v1/chat/completions`, `POST /v1/responses`, `POST /v1/messages` ↔ Outbound `openai_chat`, `openai_responses`, `anthropic_messages` (non-streaming JSON and SSE streaming, plus raw pass-through fast path).
2. **Per-Model FIFO Concurrency Control (`ConcurrencySemaphore`)**: Cross-trial concurrency limiting (local semaphore or remote `prismd` lease coordinator) where waiting is accounted separately as `queued_ms` and cancelled-while-queued requests never burn turns or pollute traces.
3. **Prefix-Cache-Safe Prompt Rewrite & Budget Notice Engine**: Deterministic `append`, `prepend`, `patch` (regex), and `replace` rules plus optional progressive budget notices, with **auxiliary request filtering** (compaction, summary, title helper detection) so background Harness loops are never corrupted.
4. **Server-Side Tool Stripping**: Strips provider built-in cloud tools (`web_search*`, `web_fetch*`, `code_interpreter*`, `web_search_20250305`, `web_search_preview`, `web_search_options`, etc.) and records `stripped_tools` in telemetry.
5. **Hard Budget Circuit Breaker**: Fail-closed per-trial enforcement of `max_turns`, `max_tokens`, `max_cost` / `max_cost_usd`, and `wall_timeout_sec`, returning native OpenAI or Anthropic HTTP `429` error envelopes.
6. **Zero-Intrusion Lossless Telemetry**: Concurrency-safe, line-flushed JSONL (`seq`, `ts`, `trial_id`, `stream: "llm"`, `ttft_ms`, `queued_ms`, `duration_ms`, token/cache accounting, native-currency cost, `prompt_mutations`, `stripped_tools`, `tool_calls`, `budget_tripped`, O(N) lossless deduplication via `system_ref_seq` / `tools_ref_seq` / `messages_prefix_ref`). In v2, `prismd`'s in-process attempt runner (`InProcessExecutor` + `EventIngester`) ingests per-slice sidecar logs into `<attemptDir>/events.jsonl` and remaps dedupe reference sequence numbers seamlessly across cold-swap slices.
7. **Upstream Retry & Optional Fault Injection**: Automatic transient upstream retry (`RetryPolicy`), plus deterministic (`on_turns`, `every_n`) and seeded probabilistic injection of HTTP `429`, HTTP `502`, artificial latency, and mid-stream SSE truncation for Harness robustness ablations.

---

## 2. Three-Layer Architecture (`internal/gateway`)

PrismBench v2 structures the gateway into three strictly separated layers so protocol codecs, cross-cutting policies, and provider-family behaviors evolve independently:

```text
Harness (Claude Code / Codex CLI / Custom)
  │  POST /v1/chat/completions | /v1/responses | /v1/messages
  │  Headers: X-Prism-Trial-ID or Bearer prism-trial-<id>
  ▼
┌──────────────────────────────────────────────────────────────────────┐
│ Layer A · Stateless Ingress Codecs (ingress.go, codec_*.go)          │
│   IngressCodec: DecodeRequest · EncodeResponse · NewStreamEncoder ·  │
│   WriteError (zero policy, zero mutable state)                       │
└──────────────────────────────────┬───────────────────────────────────┘
                                   │ Exchange (canonical IR + optional RawMap / PassThrough)
                                   ▼
┌──────────────────────────────────────────────────────────────────────┐
│ Layer B · Protocol-Agnostic IR Middleware (pipeline.go, semaphore.go)│
│   1. BudgetGuard.PreCheck      (fail-fast read-only 429; skips FIFO) │
│   2. ConcurrencySemaphore      (strict FIFO; SetLimit decoupled)     │
│   3. TraceRecorder             (single unified defer trace writer)   │
│   4. BudgetGuard.BeginTurn     (atomic re-check + turn increment)    │
│   5. RequestMutator            (ToolStrip, PromptRewrite,            │
│                                 NoticeInjector, FaultInjector)       │
│   6. RetryPolicy               (transient upstream retry loop)       │
└──────────────────────────────────┬───────────────────────────────────┘
                                   ▼
┌──────────────────────────────────────────────────────────────────────┐
│ Layer C · Family Egress Drivers (egress.go)                          │
│   • AnthropicDriver        (/v1/messages)                            │
│   • OpenAIResponsesDriver  (/v1/responses)                           │
│   • OpenAIChatDriver       (/v1/chat/completions)                    │
└──────────────────────────────────────────────────────────────────────┘
```

### Layer A — Stateless Ingress Codecs (`ingress.go`, `codec_*.go`)
- Each wire format implements `IngressCodec`: `Protocol()`, `DecodeRequest`, `EncodeResponse`, `NewStreamEncoder`, and `WriteError`.
- Parses inbound JSON into canonical `Request` IR (`Message`, `Part`, `Tool`, `Usage`, `Event`, `Result`) while retaining the original `RawMap` when `client_protocol == upstream_protocol` (`PassThrough`).
- Contains zero budget, concurrency, tracing, or retry state.

### Layer B — Protocol-Agnostic IR Middleware (`pipeline.go`, `semaphore.go`)
The middleware chain executes in a strict, invariant-preserving order:

1. **`BudgetGuard.PreCheck`**: Read-only fail-fast check before entering the concurrency queue so already-exhausted trials do not occupy FIFO queue slots. Rejected `429` calls are still captured by telemetry without consuming an upstream request.
2. **`ConcurrencySemaphore.Acquire`**: Strict per-key FIFO semaphore (`semaphore.go`) that separates configuration (`SetLimit(key, limit)`, which immediately drains newly unblocked waiters on scale-up) from acquisition (`Acquire(ctx, key)`). Exposed behind a unified `Limiter` interface (supporting remote `CoordinatorURL` leases) and a source-compatible `ConcurrencyLanes` facade. Requests cancelled while queued return immediately without incrementing `MaxTurns` or polluting traces.
3. **`TraceRecorder`**: Single unified `defer` trace writer wrapping `BudgetGuard.BeginTurn`, `FaultInjector`, `RetryPolicy`, and `EgressDriver` — eliminating duplicate trace emission paths while guaranteeing every accepted or rejected attempt is recorded once.
4. **`BudgetGuard.BeginTurn`**: Atomically re-checks limits, increments the turn counter, and settles native-currency usage (`RecordUsageNative`) after the upstream call finishes.
5. **`RequestMutator`**: Applies `ToolStrip`, `PromptRewrite`, `NoticeInjector`, and `FaultInjector`.
   - **Pass-Through (`client_protocol == upstream_protocol`)**: Mutates `Exchange.RawMap` directly (`StripRawMap`, `ApplyToRawMap`, `injectNoticeIntoRawMap`, `Driver.PreparePassThrough`) and streams raw upstream SSE frames untouched while tee-decoding into `Collector` & TTFT timers — preserving vendor-specific fields (`encrypted_content`, `namespace` tools, `cache_control`, `prompt_cache_key`, `extra_body`).
   - **Cross-Protocol (`client_protocol != upstream_protocol`)**: Mutates canonical `Request` IR and delegates encoding/stream decoding to Layer C.
6. **`RetryPolicy`**: Retries retryable upstream transport/5xx/429 failures with backoff before returning the final response.

### Layer C — 3-Family Egress Drivers (`egress.go`)

Each upstream protocol family implements `EgressDriver`, isolating KV-cache, thinking/reasoning, and tool-calling semantics:

| Family Driver | KV Cache Behavior | Thinking / Reasoning | Tool Calling & Output Clamping |
|---|---|---|---|
| **`AnthropicDriver`** (`anthropic_messages`) | Automatic **3-breakpoint prompt caching** (system, tools, trailing message prefix) with `cache_control` preservation in pass-through and `cache_write` / `cache_write_1h` / `cache_read` usage separation. | Supports both adaptive and explicit token-budget `thinking` blocks, preserving opaque thinking `signature` fields across multi-turn tool loops. | Enforces strict `tool_use` → immediate `tool_result` pairing (synthesizing error results for interrupted calls), reversible `[A-Za-z0-9_-]+` safe call IDs, and outbound `max_tokens` clamping / fallback. |
| **`OpenAIResponsesDriver`** (`openai_responses`) | Preserves and propagates `prompt_cache_key` and cached prompt token accounting (`input_tokens_details.cached_tokens`). | Propagates `reasoning.effort` and preserves opaque `reasoning.encrypted_content` items in pass-through mode. | Maps function & namespace tools cleanly, strips configured server-side tools (`web_search*`, `code_interpreter*`), and clamps `max_output_tokens`. |
| **`OpenAIChatDriver`** (`openai_chat`) | Automatically injects `stream_options.include_usage = true` on SSE streams so cached prompt token counts are always reported; separates `UncachedInput` vs `CacheRead` without double-counting. | Extracts and forwards `reasoning_content` / `reasoning` deltas and `reasoning_tokens` usage. | Holds interleaved streaming tool-call argument deltas by index until valid JSON completes (`openAIChatStreamDecoder`) and clamps `max_tokens`. |

---

## 3. Design Patterns Distilled from `yetone/magpie`

This sidecar studies and credits design patterns from the MIT-licensed [`yetone/magpie`](https://github.com/yetone/magpie) gateway, distilled down to a lean benchmark runtime (zero desktop/UI/subscription dependencies):

| Pattern | Source in `yetone/magpie` | How PrismBench Applies It |
| --- | --- | --- |
| **Canonical IR & Event Stream** | `internal/gateway/ir.go` (`Request`, `Message`, `Part`, `Event`, `Collector`) | All cross-protocol translation routes through a single canonical IR instead of writing N×N ad-hoc converters. `Collector` doubles as our telemetry extractor for `response_preview`, `tool_calls`, `stop_reason`, and `Usage`. |
| **Unified Cache-Aware Usage Accounting** | `internal/gateway/ir.go` (`Usage`, `prompt()`) & `chat.go`/`anthropic.go` | Separates `UncachedInput`, `CacheRead`, `CacheWrite`, `CacheWrite1h`, and `Output` internally so OpenAI (`prompt_tokens` includes cached tokens) and Anthropic (`input_tokens` excludes cached tokens) never double-count or under-count cached reads. |
| **Interleaved Tool-Call Stream Decoding** | `internal/gateway/chat.go` (`chatDecoder`, `heldCall`, `jsonWhole`) | OpenAI Chat streams may interleave argument deltas across tool indices; `openAIChatStreamDecoder` holds concurrent calls until the active call completes valid JSON and flushes held calls in index order. |
| **Anthropic Tool-Pairing & Safe IDs** | `internal/gateway/anthropic.go` (`pairToolBlocks`, `safeCallID`/`rawCallID`) | Guarantees every assistant `tool_use` has a matching `tool_result` in the immediately following user turn and reversibly base64url-encodes tool IDs to satisfy Anthropic's `[A-Za-z0-9_-]+` regex. |
| **Compaction / Auxiliary Request Detection** | `internal/gateway/compacting.go` (`compactSystems`, `compactAsks`, `compactLead`) | Detects compaction/title/summary helper loops across major CLI harnesses to mark `is_auxiliary: true` and skip prompt mutation. |
| **Large-Buffer SSE Reader & Flushed Writer** | `internal/gateway/sse.go` (`readSSE`, `sseWriter`) | 64 KiB initial / 32 MiB max scanner buffer handles oversized tool payloads cleanly while flushing every SSE frame with `X-Accel-Buffering: no`. |

---

## 4. Operational Endpoints & Configuration

- `POST /v1/chat/completions` (OpenAI Chat Completions)
- `POST /v1/responses` (OpenAI Responses API)
- `POST /v1/messages` (Anthropic Messages API)
- `GET /v1/models` (OpenAI-compatible model catalog)
- `GET /healthz` (Liveness & uptime JSON)
- `GET /metrics` (Live per-trial turns, tokens, cached tokens, cost, and budget-tripped status)

### Minimal YAML Configuration Example

```yaml
listen_addr: "0.0.0.0:8080"
default_trial_id: "tr_01abc"
trace_path: "/logs/{trial_id}/llm_trace.jsonl"

upstream:
  protocol: "anthropic_messages" # openai_chat | openai_responses | anthropic_messages
  base_url: "https://api.anthropic.com"
  api_key_env: "ANTHROPIC_API_KEY"
  model: "claude-sonnet-4-5-20250929"

prompt_rewrite:
  enabled: true
  rules:
    - id: "verify-empirically"
      strategy: "append" # append | prepend | patch | replace
      target: "system"   # system | first_user
      only_with_tools: true
      content: "Verify every fix empirically with tests before finishing."

tool_strip:
  enabled: true
  default_builtins: true

budget:
  max_turns: 40
  max_tokens: 200000
  max_cost_usd: 5.0
  wall_timeout_sec: 900
```
