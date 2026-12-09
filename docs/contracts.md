# PrismBench Orthogonal Contracts (v1)

This document is the authoritative specification for PrismBench's **7+1 orthogonal asset layers**, **Experiment Matrix v0.2**, **Layer 7 Grading Primitives**, and **Lossless Export Format (`prismbench.export.v1`)**.

---

## Layer 1 · Model (`adapters/models/*.yaml`)

```yaml
id: deepseek-flash-cyber
kind: model
name: DeepSeek Flash Cyber
tags: ["deepseek", "local"]
spec:
  protocol: openai_chat              # openai_chat | openai_responses | anthropic_messages
  base_url: http://127.0.0.1:3425/v1 # loopback auto-rewritten for Docker; host.docker.internal rewritten for host probes
  api_key_env: MAGPIE_API_KEY        # or inline api_key (never injected into Harness containers)
  upstream_model: dpsk-modelhub/deepseek-flash-cyber
  max_concurrency: 0                 # 0 = unlimited; >0 enforces global cross-trial FIFO queue (waiting is NOT failing)
  max_output_tokens: 0               # 0 = pass-through; >0 clamps outbound max_tokens / Anthropic fallback
  reasoning_effort: ""               # optional default reasoning effort
  pricing:
    currency: USD                    # Native currency ONLY (USD, CNY, EUR, ...) — no FX conversion
    per_tokens: 1000000
    input: 0.15
    output: 0.60
    cache_read: 0.015
    cache_write: 0.0
    cache_write_1h: 0.0
    tiers: []                        # optional tiered pricing by prompt length
```

- **Cross-trial Concurrency**: Model Gateway acquires global FIFO leases via `prismd` (`/api/v1/runtime/model-leases/acquire|release`) when `max_concurrency > 0`. Queue wait time is logged as `queued_ms` separately from upstream `ttft_ms` and `duration_ms`.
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
    mcp_config_format: codex_toml                # claude_json | codex_toml | lancer_json
  invoke_cmd: ["codex", "exec", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "{{instruction}}"]
  layer_invoke_cmd: ["/opt/prism-harness/bin/codex", "exec", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "{{instruction}}"]
```

- **Writable Runtime State**: `<trialDir>/harness-state` is bind-mounted to `/run/prism-harness-home:rw` (`HOME`, `XDG_*`, `CODEX_HOME`, `CLAUDE_CONFIG_DIR`, `LANCER_SESSIONS_ROOT`). Harness state never pollutes `/workspace` or `docker commit` snapshots.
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
  - Automatically projected into `claude_json`, `codex_toml`, or `lancer_json`.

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
  - Automatically strips `ports:` and `container_name:` (zero port/name collisions under concurrency), forces all networks `internal: true` with dedicated `/28` subnets from PrismBench's subnet pool, enforces `prismbench.managed=true` labels & fallback `ResourceLimits`, and rejects `privileged: true`, `network_mode: host`, and `..` bind-mount escapes.
  - Network isolation: Harness attaches only to `services.main.networks` (or `prism.toml [benchpod].agent_networks`, falling back to `default`), preserving dual-network topologies such as `target_network` vs `private_network`; Isolated Grader attaches to all compose networks after Harness exits, and the stack is torn down (`down -v --remove-orphans`) with all `/28` subnets recycled.
- `tests/test.sh` (objective tasks only — writes `/logs/verifier/reward.txt` and `/logs/verifier/reward.json`)
- `solution/solve.sh` (optional Oracle solution verified via `prism oracle`)
- `prism.toml` (optional extensions: `[budget]`, `[[deliverables.items]]`, `[spoiler_guard]`, `[runtime]`)

### 3 Universal Grading Primitives
1. **`Deliverables`**: Archived to `<trialDir>/deliverables/` and served at `GET /previews/{trial_id}/{path}` with `X-Content-Type-Options: nosniff` and strict CSP (`connect-src 'none'`). Kinds: `web_preview`, `markdown`, `text`, `code`, `diff`, `image`, `file`.
2. **`Observation`**: Pointwise evaluation records (`source: script | llm | human`, `judge_id`, `passed`, `score`, `metrics`, `rationale`). Harbor `tests/test.sh` automatically writes a `script` observation; `POST /api/v1/jobs/{id}/judge/rubric` writes `llm` observations.
3. **`Comparison`**: Single-blind pairwise (`mode: pairwise`, `winner: a | b | tie | both_bad`) and listwise ranking (`mode: ranking`, `ranking: [trial_id, ...]`), supporting both `human` Arena votes and position-swap debiased `llm` judging (`POST /api/v1/jobs/{id}/judge/pairwise`), aggregated into Elo ratings (`K=32`, initial `1500`).

### Trial Display State Machine
- Execution lifecycle: `pending` → `running` → `grading` → `completed` | `failed` | `cancelled`.
- Evaluation display state on `completed`:
  - `pending_evaluation`: subjective / no `tests/test.sh` task (excluded from objective `Pass@1` failure denominator).
  - `passed` / `failed` / `abandoned`.

---

## Layer 8 · Experiment v0.2, Dual Budgets & Lossless Telemetry

- **Matrix**: `sweep` (exclusive Cartesian axes) + `compose` (`mount` ×1, `ablate` ×2^k, `variants` ×V) + optional `model_slots` + `exclude`.
- **Concurrency**: `concurrency: 0` = unlimited parallel trials (each trial gets a dedicated `/28` subnet from `10.200.0.0/14`); still strictly bounded per model by `model.max_concurrency`.
- **Dual Budgets (`0` = unlimited)**:
  - `trial_budget`: `max_turns`, `max_tokens`, `max_cost`, `wall_timeout_sec`, `token_accounting: total | billable`. Authoritative over task `prism.toml` defaults when explicitly provided.
  - `job_budget`: `total_max_tokens`, `total_max_cost` (enforced by `Scheduler`, cancelling remaining trials on breach).
- **Lossless O(N) Deduplicated `llm_trace.jsonl`**: Records full untruncated `request` and `response` (`text`, `thinking`, `tool_calls[]` with full `arguments`), `ttft_ms`, `queued_ms`, `duration_ms`, `tps`, `input_tokens`, `output_tokens`, `cached_tokens`, `cache_write_tokens`, `cache_write_1h_tokens`, `reasoning_tokens`, `cost_native`, and `currency`. To keep multi-turn trace size strictly **O(N)** instead of **O(N²)** while staying 100% byte-for-byte lossless across linear turns, interleaved subagent branches, and mid-session compactions:
  - Unchanged `request.system` is stored as `"system_ref_seq": <first_seq>`.
  - Unchanged `request.tools[]` schema is stored as `"tools_ref_seq": <first_seq>`.
  - Shared `request.messages[]` prefixes are stored as `"messages_prefix_ref": {"seq": <prev_seq>, "count": <k>}` + `"messages_delta": msgs[k:]` (when `k == 0`, full `"messages"` is written).
- **Export (`prismbench.export.v1`)**: `GET /api/v1/jobs/{id}/export?format=zip|csv|json` packages `schema.json`, `job.json`, `manifest.lock.json`, `experiment.yaml`, `trials.csv`, `trials.jsonl`, `ablation.json`, `arena_leaderboard.json`, `observations.jsonl`, `comparisons.jsonl`, `deliverables.jsonl`, and verbatim `traces/<trial_id>/*_trace.jsonl`.
