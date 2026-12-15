# PrismBench Orthogonal Contracts (v2)

This document is the authoritative specification for PrismBench's **7+1 orthogonal asset layers**, **Experiment Matrix v0.2**, **v2 Attempt & Slice Execution Model**, **Layer 7 Grading Primitives**, and **Lossless Export Format (`prismbench.export.v1`)**. See [docs/architecture-v2.md](architecture-v2.md) for the single-process v2 Reconciler, `InProcessExecutor`, and 3-layer Gateway architecture.

---

## Layer 1 · Model (`adapters/models/*.yaml`)

```yaml
id: openai-gpt-5
kind: model
name: OpenAI GPT-5
tags: ["openai", "reasoning"]
spec:
  protocol: openai_responses         # openai_chat | openai_responses | anthropic_messages
  base_url: https://api.openai.com/v1 # loopback auto-rewritten for Docker; host.docker.internal rewritten for host probes
  api_key_env: OPENAI_API_KEY        # or inline api_key (never injected into Harness containers)
  upstream_model: gpt-5
  max_concurrency: 0                 # 0 = unlimited; >0 enforces global cross-trial FIFO queue (waiting is NOT failing)
  max_output_tokens: 0               # 0 = pass-through; >0 clamps outbound max_tokens / Anthropic fallback
  reasoning_effort: ""               # optional default reasoning effort
  pricing:
    currency: USD                    # Native currency ONLY (USD, CNY, EUR, ...) — no FX conversion
    per_tokens: 1000000
    input: 1.25
    output: 10.00
    cache_read: 0.125
    cache_write: 0.0
    cache_write_1h: 0.0
    tiers: []                        # optional tiered pricing by prompt length
```

- **Cross-trial Concurrency & Resilient Lease Renewal**: When `max_concurrency > 0`, Model Gateway coordinates global FIFO leases with `prismd` (backed by `ConcurrencySemaphore` with independent `SetLimit` / `Acquire`):
  - `POST /api/v1/runtime/model-leases/acquire` (`{"model_key", "limit", "trial_id", "ttl_sec"}` → `{"lease_id", "queued_ms"}`): Enqueues in strict FIFO order and acquires a safety-TTL lease (default `600s`) with jittered retry backoff on transient coordinator errors. Queue wait time is logged as `queued_ms` separately from upstream `ttft_ms` and `duration_ms`; requests cancelled while queued burn zero turns and emit no trace.
  - `POST /api/v1/runtime/model-leases/renew` (`{"lease_id", "ttl_sec"}` → `{"renewed": true, "lease_id"}`, or `404` if expired/unknown): Extends an active lease's safety TTL. Model Gateway runs a periodic heartbeat every `TTL/3` (tolerating transient 5xx/network errors) so long-running LLM or reasoning turns never lose their concurrency slot.
  - `POST /api/v1/runtime/model-leases/release` (`{"lease_id"}` → `{"released": bool, "lease_id"}`): Immediately releases the slot with bounded short retries; `prismd` also automatically releases all trial leases on attempt exit or cancellation.
  - `GET /api/v1/runtime/model-leases/status`: Returns live `busy` / `limit` / `queued` counts across all active or queued model lanes.
- **Discovery & Probing**: `POST /api/v1/models/discover` fetches upstream `/models`; `POST /api/v1/models/probe` probes `openai_chat`, `openai_responses`, and `anthropic_messages` in parallel with streaming support.

---

## Layer 2 · Harness (`adapters/harnesses/*.yaml`)

Harnesses declare **either** `layer_image` (preferred read-only OCI layer injected at `/opt/prism-harness:ro`) **or** `image` (monolithic fallback container) — never forced to specify both.

```yaml
id: codex-cli
kind: harness
name: OpenAI Codex CLI
spec:
  image: tooldock/real-harness-codex:local       # optional if layer_image is set
  layer_image: prismbench/harness-layer-codex:local
  env: {}                                        # optional container env defaults
  model_binding:
    protocol: openai_responses
    base_url_env: OPENAI_BASE_URL
    api_key_env: CODEX_API_KEY
    model_env: OPENAI_MODEL
    config_path: /root/.codex/config.toml        # remapped into /run/prism-harness-home when isolated
    config_template: |
      model = "{{slot.primary}}"
      ...
    model_slots:                                 # multi-role models routed via gateway slot/*
      primary:
        label: Primary Agent
        env: OPENAI_MODEL
        required: true
      review:
        label: Code Review
        env: CODEX_REVIEW_MODEL
        fallback_slot: primary
  context_projection:
    instruction_file: /workspace/AGENTS.md
    mcp_config_path: /root/.codex/config.toml
    mcp_config_format: codex_toml                # claude_json | codex_toml
  invoke_cmd: ["codex", "exec", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "{{instruction}}"]
  layer_invoke_cmd: ["/opt/prism-harness/bin/codex", "exec", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "{{instruction}}"]
```

- **Writable Runtime State & Cold-Resume**: `<attemptDir>/harness-state` is bind-mounted to `/run/prism-harness-home:rw` (`HOME`, `XDG_*`, `CODEX_HOME`, `CLAUDE_CONFIG_DIR`). Harness state never pollutes `/workspace` or `docker commit` snapshots. Harnesses that declare `resume_cmd` (or `layer_resume_cmd`) support both cold-swap pause/resume and in-place cold-resume of failed/cancelled trials from preserved `workspace/` + `harness-state/`.
- **Implicit ToolBus Defaults**: `toolbus_attach` defaults to `/run/toolbus`, `/opt/tool-shims/bin`, and `/etc/profile.d/tooldock.sh`.

---

## Layer 3 · Prompt (`adapters/prompts/*.yaml`)

Gateway-level system prompt mutations: `strategy` in `passthrough | append | prepend | patch | replace`, with auxiliary request filtering (`skip_auxiliary`) and KV-cache prefix preservation (`append`).

---

## Layer 4 · Context (`adapters/contexts/*.yaml`)

Filesystem-level workspace knowledge & skill projection (**ContextDock**, composable/stackable, automatically mapped to each Harness's `context_projection` paths such as `/workspace/AGENTS.md` + `~/.codex/skills` or `/workspace/CLAUDE.md` + `~/.claude/skills`):
- `discovery`: `none` | `catalog_hint` (projects ToolDock's live `catalog.json` tool index into `instruction_file`) | `skill` (also mounts `SKILL.md` guides).
- `skills`: Inline map (`{ "<name>": "<markdown>" }`) or host paths (`["contexts/<id>/..."]` pointing to `SKILL.md` files or skill folders with scripts/references), plus `include_tooldock_skill: true`.
- `instructions` / `instruction_append`: Appends project-level instruction sections into `AGENTS.md` / `CLAUDE.md` (orthogonal to gateway-level Layer 3 `Prompt` mutations).
- `files` / `source_dir` + `mount_path` (default `/workspace/docs:ro`) + `announce_corpus`: Mounts curated read-only reference docs / advisories / corpora for offline knowledge ablation.

---

## Asset Authoring & Archive Import (`POST /api/v1/assets/upload`)

- **WebUI & REST Inline CRUD**: `POST/PUT/DELETE /api/v1/assets` persists declarative YAML directly to `adapters/<folder>/<id>.yaml` (so Prompts, Contexts, MCP servers, Net profiles, etc. can be authored directly in the browser without archives).
- **Archive Upload**: `POST /api/v1/assets/upload` (also exposed via WebUI drag-and-drop and `prism assets upload`) safely unpacks `.zip`, `.tar`, `.tar.gz`, `.tgz`, or `.yaml` with zip-slip/symlink protection, auto-detecting single/multi Harbor benchmarks (`task.toml`), mixed `adapters/`+`benchmarks/` bundles, and Context Skill (`SKILL.md`) or reference corpus packs, then hot-syncs SQLite automatically.

---

## Layer 5 · Tools (`adapters/toolsets/*.yaml`) & MCP (`adapters/mcp/*.yaml`)

- **ToolDock** (`../ToolDock`, strictly independent sibling project): Composable isolated container tool pods mounted over Unix socket `/run/toolbus` + `/opt/tool-shims/bin`.
- **MCPDock (`kind: mcp`)**: Composable MCP servers supporting:
  - `transport: tooldock_mcp` — mounts ToolDock's standalone `toolbus-mcp` binary (`/opt/prism-mcp/bin/toolbus-mcp:ro`) + `catalog.json` for pure CLI-vs-MCP ablation.
  - `transport: stdio` — arbitrary command/args/env MCP server.
  - `transport: streamable_http` — external Streamable HTTP MCP endpoint (`url`, `headers`).
  - Automatically projected into `claude_json` or `codex_toml` (or custom `config_template`).

---

## Layer 6 · Network (`adapters/net-profiles/*.yaml`)

- `mode`: `offline` (strict `internal: true`, zero egress) | `filtered_egress` (dual-NIC NetDock proxy) | `full`.
- Under `filtered_egress`, strictly **4 toggleable modules** (`time_cutoff` and `snapshot_cache` default `false`):
  1. `domain_url_filter` (`allow_domains`, `block_domains`, `block_url_patterns`)
  2. `time_cutoff` (`enabled`, `engine: rule | llm`, `before`, `inherit_from_task`)
  3. `content_guard` (`enabled`, `engine: rule | llm`, `fingerprints`, `task_context`, `silent_drop_status`)
  4. `snapshot_cache` (`enabled`, `mode`, `cache_namespace`)
- Shared top-level `reviewer_llm` (`model_asset_id` or explicit `base_url`/`model`/`reasoning_effort`) batches `time_cutoff` + `content_guard` LLM reviews into a single call per page.

---

## Layer 7 · Benchmark & High-Freedom Grading (`benchmarks/<id>/`)

Harbor-compatible task directory:
- `task.toml` (`[metadata] id, name, description, tags`)
- `instruction.md`
- `environment/Dockerfile` (optional; defaults to `debian:bookworm-slim` when omitted)
- `environment/docker-compose.yaml` (optional; auto-detected `.yaml`/`.yml`/`compose.yaml`/`compose.yml` for multi-container sidecar/target topologies):
  - Follows Harbor's `services.main` convention: non-reserved `environment`, named/relative `volumes`, and `networks` declared on `main` are merged onto the Harness/BenchPod container, while Compose launches all remaining sidecar/target services with `--wait` (honoring `healthcheck` and `service_completed_successfully`).
  - Automatically strips `ports:` and `container_name:` (zero port/name collisions under concurrency), forces all networks `internal: true` with dedicated `/28` subnets from PrismBench's subnet pool, enforces `prismbench.managed=true` labels & fallback `ResourceLimits`, and rejects `network_mode: host`, `..` bind-mount escapes, and `privileged: true` on `services.main`. Non-`main` sidecars reject `privileged: true` by default, but may explicitly opt in via `[benchpod] allow_privileged = true` in `prism.toml` (emitting prominent warnings during `validate`, `compile`, and job creation; use only on dedicated/isolated hosts).
  - Network isolation: Harness attaches only to `services.main.networks` (or `prism.toml [benchpod].agent_networks`, falling back to `default`), preserving dual-network topologies such as `target_network` vs `private_network`; Isolated Grader attaches to all compose networks after Harness exits, and the stack is torn down (`down -v --remove-orphans`) with all `/28` subnets recycled.
- `tests/test.sh` (objective tasks only — writes `/logs/verifier/reward.txt` and `/logs/verifier/reward.json`)
- `solution/solve.sh` (optional Oracle solution verified via `prism oracle`)
- `prism.toml` (optional extensions: `[budget]`, `[evaluation]`, `[[deliverables.items]]`, `[spoiler_guard]`, `[runtime]`, `[benchpod]`, `[no_harness]`)

### Live Milestone Observer (`[evaluation.live_observer]`)

For tasks that track incremental milestones while the agent is still running (such as multi-stage pentest ranges), `prism.toml` can optionally designate a non-`main` Compose sidecar as a live observer:

```toml
[evaluation]
primary_metric = "milestone_score"

[evaluation.live_observer]
service = "judge"   # any Compose service other than "main"
```

- **How PrismBench Connects It**: When configured, PrismBench bind-mounts `<attemptDir>/observer:/run/prism-observer:rw` and sets `PRISM_OBSERVER_FILE=/run/prism-observer/milestones.json` on the declared sidecar only (never `main`, no host ports). `PrepareComposePlan` rejects `"main"` or unknown service names, and `prism oracle` validates that the sidecar writes valid JSON to `milestones.json`.
- **Snapshot Format**: The sidecar atomically updates `$PRISM_OBSERVER_FILE` with `{"milestones": [{"id", "label", "group", "order", "achieved", "value", "max_value", "achieved_at"}, ...]}` (a bare JSON array `[...]` is also accepted).
- **Live Streaming & Cold-Resume**: `EventIngester` tails snapshot changes in-process, emits `stream: "milestone"` trace events, updates `live_milestones` in SQLite, and pushes live updates over SSE (`trial.updated` + `trace.event`). Because `<attemptDir>/observer` survives container restarts, sidecars that reload `$PRISM_OBSERVER_FILE` on startup retain progress across cold-swap pause/resume.
- **Implementation Freedom**: PrismBench does not dictate how milestones are checked (flag submission, target-state polling, custom verifier, etc.). For a ready-to-use optional flag-based reference sidecar, see [docs/range-judge.md](range-judge.md).

### Per-Attempt Runtime Secrets (`[runtime.secrets]`)

To prevent agents from guessing flags or credentials by naming patterns across multi-stage targets, `prism.toml` can declare cryptographically random per-attempt secrets with customizable fixed-prefix templates:

```toml
[runtime.secrets]
format = "flag{tlo_{{hex:12}}}"        # supports {{hex}}, {{hex:N}} (6..64 bytes), {{uuid}}
keys = ["FLAG_1", "FLAG_2"]
mount_services = ["judge"]             # optional: bind-mounts secrets.json read-only to listed sidecars

[runtime.secrets.overrides]
FLAG_2 = "flag{smb_{{hex:12}}}"        # optional per-key template override
```

- **Auto-Derived Plaintext & SHA-256**: For each declared `KEY`, PrismBench generates both `${KEY}` (plaintext) and `${KEY_SHA256}` (64-char lowercase hex SHA-256), expanding them inside non-`main` Compose sidecars (and passing them as env vars to `[benchpod].target_cmd` and the Isolated Grader `tests/test.sh`).
- **Optional Read-Only File Mount**: Any sidecar listed in `mount_services` (plus the Isolated Grader) receives `<attemptDir>/secrets.json` mounted read-only at `/run/prism-secrets/secrets.json` with `PRISM_SECRETS_FILE=/run/prism-secrets/secrets.json` (`{"secrets": {...}, "sha256": {...}}`).
- **Strict Isolation**: `services.main` never receives secrets — `PrepareComposePlan` and `prism assets validate` reject any secret placeholder inside `services.main`, `"main"` in `mount_services`, or secret placeholders inside sidecar `build:` specs (since built images are cached across attempts).
- **Cold-Resume Consistency**: Secrets are persisted atomically to `<attemptDir>/secrets.json` (outside `/workspace`), so `cold_swap` pause/resume and `resume-failed` reuse the exact same secrets within an Attempt, while new Attempts, full Retries, and `prism oracle` runs generate fresh random values.

### 3 Universal Grading Primitives
1. **`Deliverables`**: Archived to `<attemptDir>/deliverables/` (scoped by `attempt_id`) and served at `GET /previews/{trial_id}/{path}?attempt_id=<id>` with `X-Content-Type-Options: nosniff` and strict CSP (`connect-src 'none'`). Kinds: `web_preview`, `markdown`, `text`, `code`, `diff`, `image`, `file`.
2. **`Observation`**: Pointwise evaluation records (`source: script | llm | human`, `attempt_id`, `judge_id`, `passed`, `score`, `metrics`, `rationale`). Harbor `tests/test.sh` automatically writes a `script` observation; `POST /api/v1/jobs/{id}/judge/rubric` writes `llm` observations. Default queries filter to `trials.active_attempt_id`, while historical attempts remain queryable via `?attempt_id=<id>`.
3. **`Comparison`**: Single-blind pairwise (`mode: pairwise`, `winner: a | b | tie | both_bad`) and listwise ranking (`mode: ranking`, `ranking: [trial_id, ...]`), supporting both `human` Arena votes and position-swap debiased `llm` judging (`POST /api/v1/jobs/{id}/judge/pairwise`), aggregated into Elo ratings (`K=32`, initial `1500`). Stale comparisons for a retried trial are cleared atomically when a new attempt is created.

### Attempt & Trial State Machine (v2)
- **Desired Intent**: `jobs.desired_state` (`active` | `paused` | `cancelled`) and `trials.desired_state` (`run` | `pause` | `cancel`).
- **Clean 7-State Attempt Lifecycle**: `pending` → `running` ↔ `paused` (`cold_swap` | `hot_freeze`) → `grading` → `completed` | `failed` | `cancelled`.
- **Billable Slices (`attempt_slices`)**: Every execution window records `started_at`, `ended_at`, `pause_reason`, and `swap_mode` in SQLite. `duration_ms` is deterministically summed from slices (open slice ticks live only while `running`).
- **Startup Recovery (`RecoverInterrupted`)**: When `prismd` starts, any attempt left in `running` or `grading` from a prior stop/crash is marked `failed` with `termination_reason = "interrupted"` (closing open slices) while leftover Docker resources are reaped in parallel.
- **Resume Failed/Cancelled vs. Full Retry**:
  - **In-Place Cold-Resume** (`POST /api/v1/trials/{id}/resume`, `POST /api/v1/jobs/{id}/resume-failed`): Resumes a paused trial, OR reopens a `failed`/`cancelled` (including `interrupted`) trial on the **same `Attempt`** with `SliceNo++` using its preserved `workspace/` + `harness-state/` (requires `resume_cmd`/`layer_resume_cmd` and preserved state in `docker` mode). `resume-failed` accepts optional `{"trial_ids": [...]}` and works even while sibling trials are running, returning `{"job", "resumed_trial_ids", "skipped_trial_ids"}`.
  - **Full Retry** (`POST /api/v1/trials/{id}/retry`, `POST /api/v1/jobs/{id}/retry-failed`): Atomically creates a **brand-new immutable `Attempt #N+1`** (`att_<8hex>`) starting from turn 0 and updates `trials.active_attempt_id`, keeping prior attempts' traces, deliverables, and observations intact (`GET /api/v1/trials/{id}/attempts`). `retry-failed` operates on finished jobs with optional `{"trial_ids": [...], "include_timeout": bool}` and returns `{"job", "retried_trial_ids"}`.
- **Evaluation Display State on `completed`**:
  - `pending_evaluation`: subjective / no `tests/test.sh` task (excluded from objective `Pass@1` failure denominator).
  - `evaluated`: non-binary metric/milestone evaluation without a binary pass/fail gate.
  - `passed` / `failed`.

---

## Layer 8 · Experiment v0.2, Dual Budgets & Lossless Telemetry

- **Matrix**: `sweep` (exclusive Cartesian axes) + `compose` (`mount` ×1, `ablate` ×2^k, `variants` ×V) + optional `model_slots` + `exclude`.
- **Concurrency**: `concurrency: 0` = unlimited parallel trials (each trial gets a dedicated `/28` subnet from `10.200.0.0/14`); still strictly bounded per model by `model.max_concurrency`. Live-mutable via `PATCH /api/v1/jobs/{id}/concurrency` without mutating `manifest_json`.
- **Dual Budgets (`0` = unlimited)**:
  - `trial_budget`: `max_turns`, `max_tokens`, `max_cost`, `wall_timeout_sec`, `token_accounting: total | billable`. Authoritative over task `prism.toml` defaults when explicitly provided.
  - `job_budget`: `total_max_tokens`, `total_max_cost` (enforced by the v2 `Reconciler`, calling `AbortJob` to set `desired_state = 'cancelled'` on breach).
- **Unified Lossless O(N) Telemetry (`attempts/<attempt_id>/events.jsonl`)**:
  - Each attempt has a single unified JSONL log appended directly in-process by `InProcessExecutor` (and simultaneously broadcast onto `EventBus`), storing flat `TraceEvent` records across `llm`, `tool`, `net`, and `milestone` streams with monotonic `seq`, `attempt_id`, and UTC commit `ts`.
  - Records full untruncated `request` and `response` (`text`, `thinking`, `tool_calls[]` with full `arguments`), `ttft_ms`, `queued_ms`, `duration_ms`, `tps`, `input_tokens`, `output_tokens`, `cached_tokens`, `cache_write_tokens`, `cache_write_1h_tokens`, `reasoning_tokens`, `cost_native`, and `currency`.
  - To keep multi-turn trace size strictly **O(N)** instead of **O(N²)** while staying 100% byte-for-byte lossless across linear turns, interleaved subagent branches, mid-session compactions, and cold-swap pauses/resumes (with automatic cross-slice sequence remapping):
    - Unchanged `request.system` is stored as `"system_ref_seq": <first_seq>`.
    - Unchanged `request.tools[]` schema is stored as `"tools_ref_seq": <first_seq>`.
    - Shared `request.messages[]` prefixes are stored as `"messages_prefix_ref": {"seq": <prev_seq>, "count": <k>}` + `"messages_delta": msgs[k:]` (when `k == 0`, full `"messages"` is written).
  - Queryable via `GET /api/v1/trials/{id}/traces?attempt_id=<id>&after_seq=<n>&stream=...&include_raw=...&expand_refs=...`. Live SSE (`GET /api/v1/jobs/{id}/events`) emits `id: <commit_ts_unix_nano>` exclusively on `trace.event` frames and replays missed events on `Last-Event-ID` or `?last_event_id=`.
- **Export (`prismbench.export.v1`)**: `GET /api/v1/jobs/{id}/export?format=zip|csv|json` packages `schema.json`, `job.json`, `manifest.lock.json`, `experiment.yaml`, `trials.csv`, `trials.jsonl`, `ablation.json`, `arena_leaderboard.json`, `observations.jsonl`, `comparisons.jsonl`, `deliverables.jsonl`, and per-trial `traces/<trial_id>/events.jsonl` alongside compatibility split `{llm,tool,net}_trace.jsonl` synthesized on the fly. `POST /api/v1/jobs/import` ingests either `events.jsonl` or legacy `{llm,tool,net}_trace.jsonl`.
