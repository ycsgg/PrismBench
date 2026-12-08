# PrismBench Shared Contracts (v0 — Flexible Draft)

> **Design Principle**: Keep schemas **extensible and non-rigid**. Avoid brittle closed-world validation; preserve unknown/future fields (`extra` / `metadata` maps) so PrismBench can evolve quickly across Phase 0 → Phase 3.

---

## 1. File Ownership Boundaries (Parallel Development)

- **Phase 0 Control Plane**: `cmd/prismd/`, `cmd/prism/`, `internal/domain/`, `internal/compiler/`, `internal/store/`, `internal/api/`, `adapters/`, `examples/`, `Makefile`
- **Model Gateway Sidecar**: `cmd/model-gateway/`, `internal/gateway/`, `deploy/Dockerfile.model-gateway`, `docs/model-gateway-design.md`
- **WebUI**: `web/` (entirely self-contained React + TypeScript + Vite + Tailwind app)

Do **not** edit files outside your assigned boundary.

---

## 2. Core Data Entities (Flexible JSON / YAML)

### 2.1 Asset Kinds (7 Orthogonal Docks)
`kind` is an open string (initial 7):
`model` | `harness` | `prompt` | `context` | `toolset` | `net_profile` | `benchmark`

Common envelope:
```json
{
  "id": "string",
  "kind": "model | harness | prompt | context | toolset | net_profile | benchmark",
  "name": "string",
  "description": "string",
  "tags": ["string"],
  "spec": {},
  "source_path": "string",
  "sha256": "string",
  "updated_at": "RFC3339"
}
```

### 2.2 Experiment Matrix (`experiment.yaml`)
```yaml
version: "0.1"
name: "cve-search-vs-preloaded-ablation"
description: "Compare offline, preloaded docs, filtered egress, and anti-abandonment prompt"
repeats: 1
concurrency: 4
budget:
  max_turns: 40
  max_tokens: 200000
  max_cost_usd: 5.0
  wall_timeout_sec: 900
matrix:
  model: ["claude-sonnet-4-5", "gpt-5-codex"]
  harness: ["claude-code", "codex-cli"]
  prompt: ["default", "anti-abandonment"]
  context: ["empty", "preloaded-cve-docs"]
  toolset: ["cyber-basic"]
  net_profile: ["offline", "filtered-vcr"]
  benchmark: ["cve-2024-demo-01", "cve-2024-demo-02"]
exclude:
  - net_profile: "filtered-vcr"
    context: "preloaded-cve-docs"
extra: {}
```

### 2.3 Compiled Lockfile (`manifest.lock.json`)
- Deterministic SHA256 digest of resolved assets + expanded trial list (`trials[]`).
- Each trial has: `trial_id`, `group_key`, `repeat_index`, `axes` (`map[string]string`), `resolved_digests` (`map[string]string`), `budget`, `extra`.

### 2.4 Unified Telemetry Streams (JSONL per Trial)
All three trace files share `ts` (RFC3339Nano), `trial_id`, `seq`, `stream` (`llm` | `tool` | `net`), `duration_ms`.

#### `llm_trace.jsonl` (Emitted by Model Gateway Sidecar)
```json
{
  "seq": 1,
  "ts": "2026-12-08T12:00:00.123Z",
  "trial_id": "tr_01abc",
  "stream": "llm",
  "turn": 1,
  "request_id": "req_01",
  "client_protocol": "anthropic_messages | openai_chat | openai_responses",
  "upstream_protocol": "openai_chat | openai_responses | anthropic_messages",
  "model": "claude-sonnet-4-5",
  "upstream_model": "claude-sonnet-4-5-20250929",
  "is_auxiliary": false,
  "prompt_mutations": ["append:anti-abandonment"],
  "stripped_tools": ["web_search"],
  "ttft_ms": 420,
  "duration_ms": 2810,
  "input_tokens": 4200,
  "output_tokens": 512,
  "cached_tokens": 3100,
  "cost_usd": 0.0182,
  "stop_reason": "tool_use",
  "status_code": 200,
  "budget_tripped": "",
  "request_preview": {},
  "response_preview": {},
  "tool_calls": [{"id": "tc_1", "name": "bash", "arguments_preview": "curl ..."}],
  "error": ""
}
```

#### `tool_trace.jsonl` (ToolDock / Phase 2)
`seq`, `ts`, `trial_id`, `stream: "tool"`, `pod`, `cmd`, `args`, `duration_ms`, `cold_start_ms`, `exit_code`, `timed_out`, `self_healed`, `stdout_preview`, `stderr_preview`.

#### `net_trace.jsonl` (NetDock / Phase 2)
`seq`, `ts`, `trial_id`, `stream: "net"`, `mode`, `method`, `url`, `domain`, `query`, `status_code`, `duration_ms`, `action` (`allow` | `domain_blocked` | `time_cutoff_filtered` | `content_guard_silenced` | `cache_hit`), `cache_hit`, `bytes`.

---

## 3. REST + SSE API Contract (`prismd`, default `:8420`)

- `GET  /api/v1/health` → `{ status, version, uptime_sec, storage }`
- `GET  /api/v1/assets?kind=<kind>` → `{ items: Asset[] }`
- `POST /api/v1/assets` / `PUT /api/v1/assets/:kind/:id` / `DELETE /api/v1/assets/:kind/:id`
- `POST /api/v1/experiments/compile` → Body: `{ yaml: string }` (or JSON spec) → Returns compiled `ManifestLock` + warnings + estimated cost/trial count
- `GET  /api/v1/jobs` → `{ items: Job[] }`
- `POST /api/v1/jobs` → Create & enqueue job from `experiment.yaml` (or compiled lock)
- `GET  /api/v1/jobs/:id` → Job details + trials + summary
- `POST /api/v1/jobs/:id/cancel`
- `GET  /api/v1/jobs/:id/events` → SSE stream (`trial.updated`, `job.updated`, `trace.event`)
- `GET  /api/v1/jobs/:id/ablation` → Aggregated matrix metrics (Pass@k, cost, tokens, turns, behavioral stats)
- `GET  /api/v1/trials/:id` → Trial detail + reward + digests
- `GET  /api/v1/trials/:id/traces` → Merged three-stream timeline (`llm` + `tool` + `net`)
- `GET  /api/v1/trials/:id/atif` → Standard ATIF `trajectory.json` export
