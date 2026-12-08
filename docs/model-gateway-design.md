# PrismBench Model Gateway Sidecar Design

## 1. Role in PrismBench

The **Model Gateway Sidecar** (`cmd/model-gateway`, `internal/gateway`) is the single mandatory LLM egress point for every PrismBench Trial container (`arch.md` Section 3 & 4.1). It sits across the Trial's isolated Docker internal network boundary (`internal: true`) and upstream LLM providers, enabling clean single-variable ablation across **Model × Harness × Prompt × Tools** without modifying blackbox Harness binaries (e.g., Claude Code, Codex CLI, custom agents).

Key responsibilities:
1. **Protocol Normalization (3 × 3 matrix)**: Inbound `POST /v1/chat/completions`, `POST /v1/responses`, `POST /v1/messages` ↔ Outbound `openai_chat`, `openai_responses`, `anthropic_messages` (non-streaming JSON and SSE streaming, plus pass-through fast path).
2. **Prefix-Cache-Safe Prompt Rewrite Engine**: Deterministic `append`, `prepend`, `patch` (regex), and `replace` rules with **auxiliary request filtering** (compaction, summary, title helper detection) so background Harness loops are never corrupted.
3. **Server-Side Tool Stripping**: Strips provider built-in cloud tools (`web_search*`, `web_fetch*`, `code_interpreter*`, `web_search_20250305`, `web_search_preview`, `web_search_options`, etc.) and records `stripped_tools` in telemetry.
4. **Hard Budget Circuit Breaker**: Fail-closed per-trial enforcement of `max_turns`, `max_tokens`, `max_cost_usd`, and `wall_timeout_sec`, returning native OpenAI or Anthropic HTTP `429` error envelopes.
5. **Zero-Intrusion Telemetry (`llm_trace.jsonl`)**: Concurrency-safe, line-flushed JSONL adhering to `docs/contracts.md` Section 2.4 (`seq`, `ts`, `trial_id`, `stream: "llm"`, `ttft_ms`, `duration_ms`, token/cache accounting, cost, `prompt_mutations`, `stripped_tools`, `tool_calls`, `budget_tripped`).
6. **Optional Fault Injection**: Deterministic (`on_turns`, `every_n`) and seeded probabilistic injection of HTTP `429`, HTTP `502`, artificial latency, and mid-stream SSE truncation for Harness robustness ablations.

---

## 2. Design Patterns Distilled from `yetone/magpie`

This sidecar studies and credits design patterns from the MIT-licensed [`yetone/magpie`](https://github.com/yetone/magpie) gateway, distilled down to a lean benchmark runtime (~2K LOC, zero desktop/UI/subscription dependencies):

| Pattern | Source in `yetone/magpie` | How PrismBench Applies It |
| --- | --- | --- |
| **Canonical IR & Event Stream** | `internal/gateway/ir.go` (`Request`, `Message`, `Part`, `Event`, `Collector`) | All cross-protocol translation routes through a single canonical IR (`Request`, `Part`, `Event`, `Result`, `Collector`) instead of writing N×N ad-hoc converters. `Collector` doubles as our telemetry extractor for `response_preview`, `tool_calls`, `stop_reason`, and `Usage`. |
| **Unified Cache-Aware Usage Accounting** | `internal/gateway/ir.go` (`Usage`, `prompt()`) & `chat.go`/`anthropic.go` | Separates `UncachedInput`, `CacheRead`, `CacheWrite`, and `Output` internally so OpenAI (`prompt_tokens` includes cached tokens) and Anthropic (`input_tokens` excludes cached tokens) never double-count or under-count cached reads when translating or computing `cost_usd`. |
| **Interleaved Tool-Call Stream Decoding** | `internal/gateway/chat.go` (`chatDecoder`, `heldCall`, `jsonWhole`) | OpenAI Chat streams may interleave argument deltas across tool indices; our `openAIChatStreamDecoder` holds concurrent calls until the active call completes valid JSON and flushes held calls in index order. |
| **Anthropic Tool-Pairing & Safe IDs** | `internal/gateway/anthropic.go` (`pairToolBlocks`, `safeCallID`/`rawCallID`) | Guarantees every assistant `tool_use` has a matching `tool_result` in the immediately following user turn (synthesizing error results for interrupted calls) and reversibly base64url-encodes tool IDs to satisfy Anthropic's `[A-Za-z0-9_-]+` regex. |
| **Compaction / Auxiliary Request Detection** | `internal/gateway/compacting.go` (`compactSystems`, `compactAsks`, `compactLead`) | Reuses proven lead-prefix signatures for Claude Code, Codex, OpenCode, Gemini CLI, Qwen Code, and Kimi Code compaction prompts (plus title/summary heuristics and configurable regexes) to mark `is_auxiliary: true` and skip prompt mutation. |
| **Fail-Closed Pre-Flight Budget Gate** | `internal/gwbudget/gwbudget.go` | Evaluates per-trial hard limits (`wall_timeout_sec`, `max_turns`, `max_tokens`, `max_cost_usd`) before any bytes leave for upstream, returning a native protocol `429` and logging `budget_tripped`. |
| **Large-Buffer SSE Reader & Flushed Writer** | `internal/gateway/sse.go` (`readSSE`, `sseWriter`) | 64 KiB initial / 32 MiB max scanner buffer handles oversized tool payloads cleanly while flushing every SSE frame with `X-Accel-Buffering: no`. |

### What We Deliberately Stripped from `magpie`
- Desktop GUI / Wails / TUI / tray / auto-updater / web dashboard
- Subscription account discovery, OAuth sign-in flows, Keychain readers, local CLI bridges (Claude/Codex/Gemini/Grok subprocess runners)
- Multi-account routing groups, quota scraping, intent routing, JS/Bun plugin runtime (`moejs`), SQLite ledger, privacy PII masking models, built-in web search/image/video MCP servers

---

## 3. Request Lifecycle & Pass-Through Optimization

```text
Harness (Claude Code / Codex CLI / Custom)
  │  POST /v1/chat/completions | /v1/responses | /v1/messages
  │  Headers: X-Prism-Trial-ID or Bearer prism-trial-<id>
  ▼
1. Parse Inbound JSON ──▶ Canonical Request IR
2. Resolve Trial ID & Upstream Route (exact / glob model route or default upstream)
3. Auxiliary Request Detection (compaction / title / summary / no-tools / regex)
4. Hard Budget Circuit Breaker (wall_timeout / max_turns / max_tokens / max_cost_usd)
   └─ tripped ──▶ Native HTTP 429 JSON + emit llm_trace.jsonl (budget_tripped)
5. Optional Fault Injection (latency / http_429 / http_502 / stream_truncate)
6. Mutation Pipeline:
   ├─ Pass-Through (client_protocol == upstream_protocol):
   │    Mutate raw JSON map in-place (strip tools, rewrite prompt, override model,
   │    inject stream_options.include_usage=true for OpenAI Chat SSE) so vendor fields
   │    (cache_control, metadata, reasoning.encrypted_content, extra_body) survive intact.
   └─ Cross-Protocol (client_protocol != upstream_protocol):
        Strip tools & rewrite prompt on Request IR ──▶ Compile to upstream protocol JSON.
7. Forward Upstream HTTP Call
   ├─ Non-Streaming: Parse Result (usage/tools/stop) ──▶ Pass raw or render client JSON
   └─ Streaming SSE:
        ├─ Pass-Through: Raw-forward SSE frames + tee-decode into Collector & TTFT timer
        └─ Cross-Protocol: Decode upstream SSE ──▶ Canonical Events ──▶ Client SSE Encoder
8. Settle Budget Usage & Cost + Flush Append-Only Record to llm_trace.jsonl
```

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
    - id: "anti-abandonment"
      strategy: "append" # append | prepend | patch | replace
      target: "system"   # system | first_user
      only_with_tools: true
      content: "Never accept claims that a vulnerability is unexploitable without empirical verification."

tool_strip:
  enabled: true
  default_builtins: true

budget:
  max_turns: 40
  max_tokens: 200000
  max_cost_usd: 5.0
  wall_timeout_sec: 900
```
