<p align="center">
  <img src="docs/logo.svg" alt="PrismBench Logo" width="84" height="84" />
</p>

<h1 align="center">PrismBench</h1>

<p align="center">
  Orthogonal evaluation, multi-metric grading, and ablation platform for AI Agents, Harnesses, Models, Prompts, Contexts, Tools/MCP, and Network Egress policies.
</p>

Each trial runs inside an isolated Docker environment (`internal: true` network + dedicated `/28` subnet pool) routed through PrismBench's **Model Gateway** (3×3 protocol translation, native-currency billing, cloud tool stripping, per-model FIFO concurrency queues, and lossless turn-by-turn telemetry), with optional **ToolDock** isolated tool pods (including lazy cold-start & idle auto-stop), **MCPDock** multi-harness MCP projection, **NetDock** MITM anti-contamination egress filtering, **BenchDock** Harbor-compatible universal evaluation, **PrismTraj** real-time trajectory auditing, and an embedded **AI Analysis & Operations Assistant** backed by a read-only Python analytics sandbox.

---

## Architecture

![PrismBench Architecture](docs/architecture.svg)

### 7 + 1 Orthogonal Layers
1. **`MODEL`**: Upstream endpoint, wire protocol (`openai_chat` / `openai_responses` / `anthropic_messages`), native-currency pricing (`input`, `output`, `cache_read`, `cache_write`, `cache_write_1h`), `max_concurrency` (cross-trial FIFO queue, `0` = unlimited), `max_output_tokens`, `strip_server_tools` (glob patterns to strip cloud-side tools like `web_search*` / `code_interpreter*`), and multi-role `model_slots` (`primary`, `subagent`, `review`, etc.).
2. **`HARNESS`**: Declarative adapter (`adapters/harnesses/*.yaml`) supporting read-only OCI `layer_image` injection (`/opt/prism-harness:ro`), monolithic `image` fallback, or **`no-harness` Direct LLM mode** (`supports_no_harness = true`) without container overhead. Supports declarative configurable **Harness Parameters** (`harness_params` sweep) and reusable **`harness_preset`** assets, with writable host-mounted runtime state (`/run/prism-harness-home:rw`).
3. **`PROMPT`**: Gateway-level system prompt mutations (`append` / `prepend` / `patch` / `replace`) with auxiliary-request filtering and KV-cache protection.
4. **`CONTEXT`**: Composable filesystem-level context projection (**ContextDock**) — mounts `SKILL.md` skill bundles (`~/.claude/skills`, `~/.codex/skills`), ToolDock `catalog.json` tool-discovery hints, read-only reference corpora (`/workspace/docs:ro`), and `AGENTS.md` / `CLAUDE.md` instruction appends.
5. **`TOOLS`** *(via [ToolDock](https://github.com/ycsgg/ToolDock))*: Composable container tool pods mounted over Unix socket `/run/toolbus` + `/opt/tool-shims/bin`, with optional **lazy cold-start & idle auto-stop** to minimize memory footprint.
6. **`MCP`**: Composable declarative MCP servers (`adapters/mcp/*.yaml`: `stdio`, `streamable_http`, or standalone ToolDock `toolbus-mcp`), automatically projected into each Harness's native config (`claude_json`, `codex_toml`, or custom config templates).
7. **`NETWORK`**: `offline`, `full`, or `filtered_egress` (MITM HTTPS inspection with host/IP anti-bypass hardening) with 3 toggleable modules (`domain_url_filter`, `time_cutoff [rule|llm]`, `content_guard [rule|llm]`) and configurable `reviewer_llm`.
8. **`BENCH` & Universal Evaluation Model**: Harbor-compatible task directories (`task.toml`, `instruction.md`, `environment/Dockerfile`, optional multi-container `environment/docker-compose.yaml` with forced `internal: true` `/28` networks, `tests/test.sh`, `solution/solve.sh`, optional `prism.toml`) evaluated through **3 composable primitives** (zero hard-coded mode lock-in; 100% backward compatible with legacy binary `reward.txt` / `reward.json`):
   - **Typed Named `metrics`**: Arbitrary `bool`, `number`, `category`, and `text` metrics per trial with `unit`, `direction` (`higher` / `lower` / `none`), `baseline`, `is_gate` (multi-gate conjunction), `pass_threshold`, `aggregation` (`mean` / `median` / `geomean` / `sum`), and optional `fail_penalty`. Supports pure optimization (no pass/fail threshold → `evaluated` status), gated performance benchmarks, utility × safety trade-offs, and rubric dimensions.
   - **Timestamped `milestones`**: Sub-goals, multi-target range challenges, ordered multi-stage checkpoints, or test suites (`id`, `group`, `order`, `achieved`, `value`/`max_value`, wall-clock `achieved_at` automatically projected into active elapsed `achieved_at_ms` across time-slice pauses).
   - **Composable `observations` + `comparisons`**: Immutable append-only evaluation ledger (`script` verifiers, **trajectory-aware `llm_judge`** with async `trigger = "auto"`, multi-dimension `human` rubrics, and single-blind `arena` pairwise/ranking comparisons → Elo), materialized deterministically into `Trial.Reward` via `MaterializeReward()` alongside CSP-sandboxed `Deliverables` previews.

---

## Key Platform Capabilities

- **Simplified Single-Process v2 Architecture, Level-Triggered Reconciler & Immutable Attempts**:
  - **Single-Binary Control Plane & Executor (`prismd`)**: One `prismd` binary runs both the desired/actual `Reconciler` and the direct in-process `InProcessExecutor` (for both `docker` and `dry_run` modes) — zero external supervisor processes and zero Unix domain socket IPC.
  - **Desired/Actual Reconciliation & Pure SQLite Projections (`user_version = 5`)**: `jobs` and `trials` persist pure desired intent (`desired_state`, live-mutable `concurrency`, `abort_reason`), while `prismd`'s single-actor `Reconciler` derives job/trial status, counters, and exact billable `duration_ms` deterministically from immutable `Attempt` + `AttemptSlice` records across a clean **7-state Attempt model** (`pending` → `running` ↔ `paused` → `grading` → `completed` | `failed` | `cancelled`).
  - **Immutable Attempt History (`attempts/<attempt_id>/`)**: Every full retry creates a brand-new `Attempt` (`att_<8hex>`) with its own unified `events.jsonl`, `deliverables/`, `observations`, `workspace/`, and `harness-state/` — preserving full retry trajectories (`GET /api/v1/trials/{id}/attempts`) without overwriting prior runs. `InProcessExecutor` appends `events.jsonl` directly in-process and broadcasts `trace.event` onto `EventBus` (`id: <ts_nano>` on `trace.event` frames only, supporting lossless SSE reconnect via `Last-Event-ID` or `?last_event_id=`).
  - **Startup Recovery (`RecoverInterrupted`)**: When `prismd` starts after an unexpected shutdown or restart, `RecoverInterrupted` marks any interrupted `running`/`grading` attempts as `failed` (`interrupted`) and reaps leftover Docker resources in parallel.
  - **Resume Failed/Cancelled vs. Full Retry**: Supports both **in-place cold-resume** (`POST /api/v1/trials/{id}/resume` and `POST /api/v1/jobs/{id}/resume-failed`, which continue from preserved `workspace/` + `harness-state/` on the same `Attempt` with `SliceNo++`) and **full retry** (`POST /api/v1/trials/{id}/retry` and `POST /api/v1/jobs/{id}/retry-failed`, which start a brand-new immutable `Attempt #N+1` from turn 0).
  - **Preemption & Resource Safety**: Fair slice-based round-robin preemption with **Cold-Swap** (0 RAM held, cross-slice trace reference remapping) and **Hot-Freeze** (serialized `max_paused_memory_mb` enforcement), cross-process Docker image build locks & subnet overlap retry, configurable workspace artifact retention, and **billable wall-clock alignment** tracked strictly via `attempt_slices`.
  - Full Docker Compose `services.main` hostname & network alias projection (`main`, custom `hostname`, and `aliases` forwarded via `--alias` on shared internal target networks so target-side admin bots can reach agent-hosted callback servers).
  - Clean separation of **execution validity** (`normal`, `wall_timeout`, `budget_tripped`, `harness_crash`, `interrupted`, `grader_error`, `setup_error`, `hot_freeze_oom`, `cancelled`) from **grading outcome** (`passed`, `failed`, `evaluated`, `pending_evaluation`).
- **3-Layer Model Gateway**:
  - Stateless **Ingress Codecs** (`/v1/chat/completions`, `/v1/responses`, `/v1/messages`) → protocol-agnostic **IR Middleware** (`BudgetGuard.PreCheck` → `ConcurrencySemaphore` FIFO queues → unified `TraceRecorder` → `BudgetGuard.BeginTurn` → `RequestMutator` with raw pass-through preservation → `RetryPolicy`) → 3-family **Egress Drivers** (`AnthropicDriver`, `OpenAIResponsesDriver`, `OpenAIChatDriver`) with native KV-cache, thinking/reasoning, and tool-calling fidelity.
- **Backend-Unified Single- & Multi-Experiment Analytics**:
  - Single-source-of-truth backend aggregation (`GET /api/v1/jobs/{id}/ablation` and `POST /api/v1/analytics/aggregate`) with composable multi-axis rows & columns (e.g. `harness × model`, `harness_param.*`), union/intersection benchmark alignment, split columns per metric (with explicit unit/direction conflict guards), `Pass@k`, `Pass^k`, `Best@k`, `GeoMean`, `Gate Pass Rate`, `Elo`, **Milestone Funnel & Active-Time Progression Curves**, Table/Chart toggle, and lossless **Experiment ZIP Export & Import**.
- **Embedded AI Analysis & Operations Assistant (`AI 分析`)**:
  - Streaming multi-step chat powered by any registered Model asset, featuring:
    - **Isolated Python Analytics Sandbox (`run_analysis_python`)**: Lazy-started, read-only, `--network none` Docker container (`deploy/Dockerfile.analytics-sandbox`) with pre-installed `pandas`, `numpy`, `scipy`, `sqlite3`, and a fresh sanitized `/data/analytics.db` (`trials`, `jobs`, `benchmarks`, `trial_metrics`, `trial_milestones`, `trial_observations`, `arena_comparisons`) via `import prism`.
    - **Interactive Chart Cards (`render_chart`)**: 7 chart types (`bar`, `stacked_bar`, `line`, `scatter` with Pareto frontier, `radar`, `heatmap`, `pie`) with hover tooltips, legend toggle, Data Table view, and SVG/2x PNG export.
    - **PrismTraj Forensics Bridge**: Direct access to `traj_get_trial_digest`, `traj_search_trajectories`, `traj_compare_trial_pair`, `traj_analyze_funnel` (with Shell AST command breakdown), and turn/diff drill-down.
    - **Read-Only Asset File Inspection (`list_asset_files`, `read_asset_file`)**: Workspace-contained, symlink-safe, binary-aware inspection of any non-model asset's backing files (task instructions/tests/solutions, context corpora/skills, adapter YAML).
    - **Draft-Only Orchestration & Risk-Gated Control**: Compiler-validated `draft_experiment` cards (`Load into Builder`), reversible control actions (`pause`/`resume`/`retry`), and explicit user approval cards for `cancel_job`/`cancel_trial`.
- **Real-Time PrismTraj Integration**:
  - Live syncing of `job.json`, `trials.jsonl`, and `observations.jsonl`, automatic remote host URL resolution when `prismd` binds `0.0.0.0`, and one-click deep links into [PrismTraj](https://github.com/ycsgg/PrismTraj).

---

## Quick Start

### Prerequisites
- Go 1.24+
- Node.js 20+ & npm (for WebUI)
- Docker Engine 26+ (Docker Desktop / OrbStack / Linux Docker; Docker 28+ recommended for Mode B OCI layer mounts)
- [ToolDock](https://github.com/ycsgg/ToolDock) — standalone container tool bus dependency (provides isolated Layer 5 CLI tool pods and `toolbus-mcp`)
- [PrismTraj](https://github.com/ycsgg/PrismTraj) — standalone real-time trajectory auditing, search, Pareto analytics, and A/B diff workbench

### 1. Clone Required Dependencies (`ToolDock` & `PrismTraj`)

```bash
git clone https://github.com/ycsgg/ToolDock.git ../ToolDock
git clone https://github.com/ycsgg/PrismTraj.git ../PrismTraj
make build-tooldock
```

### 2. Build PrismBench, PrismTraj, WebUI, and Sidecar / Harness Images

```bash
# Build PrismBench binaries (bin/prismd, bin/prism, bin/smoke-harness) + PrismTraj (bin/prismtraj)
make build

# Or build PrismBench binaries directly:
go build -o bin/prismd ./cmd/prismd
go build -o bin/prism ./cmd/prism
go build -o bin/smoke-harness ./cmd/smoke-harness

# Build WebUI static bundle
make build-web

# Build core sidecar images (Model Gateway + NetDock Proxy)
docker build -f deploy/Dockerfile.model-gateway -t prismbench/model-gateway:local .
docker build -f deploy/Dockerfile.netdock-proxy -t prismbench/netdock-proxy:local .

# (Optional) Build the read-only Python analytics sandbox image for the AI Assistant
docker build -f deploy/Dockerfile.analytics-sandbox -t prismbench/analytics-sandbox:local .

# Build built-in Harness images (100% standalone)
docker build -f deploy/Dockerfile.harness-claude-code -t prismbench/harness-claude-code:v0 .
docker build -f deploy/Dockerfile.harness-codex-cli -t prismbench/harness-codex-cli:v0 .
docker build -f deploy/Dockerfile.harness-layer-codex -t prismbench/harness-layer-codex:local .

# (Optional) Build images for the 8 example ToolDock diamond-DAG toolsets (sage, qemu, blockchain, pwntools, crypto-libs, reverse, web-pentest, chromium-misc)
./deploy/tooldock/build.sh
```
*(Tip: behind a corporate or China network proxy/mirror, pass `--build-arg NPM_REGISTRY=https://registry.npmmirror.com` / `--build-arg GOPROXY=https://goproxy.cn,direct`, and set `PRISM_BUILD_HTTP_PROXY` / `PRISM_BUILD_HTTPS_PROXY` / `PRISM_BUILD_NO_PROXY` when running `prismd` so benchmark Docker builds forward proxy build-args without affecting isolated runtime containers.)*

### 3. Start `prismd` + `prismtraj`

```bash
# Launches both ./bin/prismtraj (:8430) and ./bin/prismd (:8420) together
make up
```

Or run `prismd` directly (it auto-starts `./bin/prismtraj` if `--prismtraj-url` is configured and not already listening):
```bash
./bin/prismd \
  --addr 127.0.0.1:8420 \
  --data-dir ./data \
  --workspace . \
  --web-dist ./web/dist \
  --tooldock-bin ../ToolDock/bin/tooldock \
  --prismtraj-url http://127.0.0.1:8430
```

Out of the box, `adapters/` ships minimal built-in defaults (`claude-code`, `codex-cli`, `no-harness`, `default` prompt, `tooldock-hint` / `skill-tooldock` contexts, and `offline` / `filtered-vcr` / `full-audit` network profiles). Additional example adapters and ToolDock diamond-DAG toolsets live under `examples/adapters/` and can be imported anytime via WebUI upload or copied into `adapters/`.

Open `http://127.0.0.1:8420` in your browser (all subpages support direct URL routing):
- **Overview (`总览`)**: Global KPI cards (binary Pass Rate separated cleanly from non-binary evaluated jobs), active jobs, and quick experiment ZIP import.
- **Catalog (`资产库`)**: Add models with one-click `/models` discovery, 3-protocol auto-detection & TTFT probe, `strip_server_tools`, `max_concurrency` / `max_output_tokens` / native pricing; create/edit all declarative adapters & `harness_preset` assets directly in the browser; drag-and-drop upload `.zip` / `.tar` / `.tar.gz` / `.tgz` packages; manage Benchmark Groups; and hot-sync workspace assets.
- **Experiment Builder (`实验编排`)**: Two-step workflow (**Compile → Inspect Assembly & Parameters → Run**) with required name/repeats/concurrency validation, `sweep` / `compose` (`mount` / `ablate` / `variants`) matrices, `harness_params` sweeps, multi-role `model_slots`, dual-tier budgets, and time-slice preemption policies.
- **Monitor (`运行监控`)**: Live per-model concurrency pool bar (`busy / limit · queued`), real-time per-trial status & primary metric chips, live trace viewer with lossless SSE `Last-Event-ID` resume and immutable **Attempt History** switcher for retried trials, slide-over Deliverables / Metrics / Milestones / Multi-Evaluator Observations & Human Grading drawer, single-trial pause/resume/cancel/retry, job-level resume-failed & retry-failed, and one-click jump into live [PrismTraj](https://github.com/ycsgg/PrismTraj).
- **Human & AI Evaluation (`人工测评`)**: Single-blind 1v1 & listwise ranking Arena with **Deliverables + Blind-Safe Trajectory Digest** preview tabs, Elo leaderboard, dynamic task rubric forms, and trajectory-aware multi-dimension LLM-as-a-Judge.
- **Results Analysis (`结果分析`)**: Backend-unified single- & multi-experiment analysis with composable row/column axes, split per-metric columns (`Pass@k`, `Pass^k`, `Best@k`, `GeoMean`, `Gate Pass Rate`, `Elo`, Wall Clock, Native Cost, Tokens/Cache%, TTFT/TPS), Table/Chart toggle, Milestone Funnel & Active-Time Curves, side-by-side Trial Diff, Execution Trace, lossless `.zip` / `.csv` / `.json` export, and one-click deep-link jump to PrismTraj.
- **AI Analysis (`AI 分析`)**: Conversational analytics, custom Python sandbox execution, interactive chart generation, trajectory forensics, read-only asset file inspection, and compiler-validated experiment drafting.

---

## Integrating Any Harness

PrismBench is agnostic to how a Harness image or OCI layer is built — it only requires the resulting package and `adapters/harnesses/<name>.yaml` to satisfy the Layer 2 contract:

1. **Single-shot CLI Harnesses** (e.g., `codex-cli`, `claude-code`):
   - Package a lean container image (or read-only OCI `layer_image` at `/opt/prism-harness`).
   - Declare `adapters/harnesses/<name>.yaml` mapping `model_binding` (`protocol`, `base_url_env`, `api_key_env`, `model_slots`, optional `config_path` + `config_template`), `context_projection` (`instruction_file`, `skills_dir`, `mcp_config_path`, `mcp_config_format`), optional `params` / `presets`, and `invoke_cmd`.
2. **Daemon / SDK-Based Orchestrators**:
   - Provide a headless entrypoint that reads `config_path`, runs the task in `/workspace`, writes internal runtime state under `/run/prism-harness-home` (host-mounted `harness-state/`), waits for completion, and exits.
3. **No Harness (Direct LLM)**:
   - Use the built-in `no-harness` adapter for benchmarks that declare `[runtime] supports_no_harness = true` in `prism.toml`.

---

## External Benchmark Converters

Core `prism` / `prismd` stays strictly decoupled from third-party benchmark formats. Standalone converter scripts live under [scripts/converters/](scripts/converters/README.md):

- `scripts/converters/jsonl_to_prism.py` — converts JSONL prompt lists (UI / writing / coding) into Harbor task directories with `[deliverables]`.
- `scripts/converters/swebench_to_prism.py` — converts SWE-bench JSONL rows into Harbor task directories (`task.toml`, `instruction.md`, `environment/Dockerfile`, `tests/test.sh`, `solution/solve.sh`).

Place converted tasks in `./benchmarks/<task-id>/` and click **Sync Assets** (`POST /api/v1/assets/sync`).

---

## Lossless Export & Import Format (`prismbench.export.v1`)

`GET /api/v1/jobs/{id}/export?format=zip` (and `POST /api/v1/analytics/aggregate/export` for multi-job aggregates) produces a self-contained archive for external analytics (DuckDB / Pandas / Jupyter) or re-importing into another PrismBench instance (`POST /api/v1/jobs/import`):

- `schema.json` — export schema metadata & file inventory
- `job.json`, `manifest.lock.json`, `experiment.yaml` — immutable experiment specification & asset SHA-256 digests
- `trials.csv`, `trials.jsonl` — flat & structured per-trial metrics (`axis.*`, `metric.*`, `duration_ms`, `avg_ttft_ms`, `tps`, token & cache breakdown, native currency cost, materialized reward)
- `ablation.json`, `arena_leaderboard.json` — backend-aggregated group metrics, milestones & Elo ratings
- `observations.jsonl`, `comparisons.jsonl`, `deliverables.jsonl` — all script / trajectory-aware LLM / human / Arena evaluations
- `traces/<trial_id>/events.jsonl` (+ synthesized `{llm,tool,net}_trace.jsonl` for compatibility), `reward.json` — verbatim turn-by-turn lossless telemetry (`ttft_ms`, `queued_ms`, `duration_ms`, `tps`, token & cache breakdown, `cost_native`, full tool calls & responses, plus O(N) lossless deduplicated requests via `system_ref_seq`, `tools_ref_seq`, and `messages_prefix_ref` + `messages_delta`)

---

## CLI & Agent Skills

PrismBench ships with a full-featured `prism` CLI (every command supports `--json`) and portable `SKILL.md` guides so AI Agents can author assets, orchestrate experiments, monitor runs, run LLM Judge, and export datasets directly:

- **Agent Skills**:
  - [skills/prismbench-author/SKILL.md](skills/prismbench-author/SKILL.md) — authoring, validating, and hot-syncing all asset types (`model`, `harness`, `harness_preset`, `prompt`, `context`, `toolset`, `mcp`, `net_profile`, `benchmark`)
  - [skills/prismbench-operator/SKILL.md](skills/prismbench-operator/SKILL.md) — writing `experiment.yaml`, compiling, launching, monitoring, pausing/resuming, retrying failed trials, running LLM-as-a-Judge, and exporting datasets
- **Reference Docs**:
  - [docs/architecture-v2.md](docs/architecture-v2.md) — PrismBench v2 simplified single-process architecture: Level-Triggered Reconciler, 7-state `Attempt`/`AttemptSlice` model, direct `InProcessExecutor`, `RecoverInterrupted`, Resume vs. Retry, and 3-layer Model Gateway
  - [docs/contracts.md](docs/contracts.md) — v2 contract specification for all 7+1 layers, Attempt/Slice lifecycle, grading primitives, and `prismbench.export.v1`
  - [docs/model-gateway-design.md](docs/model-gateway-design.md) — v2 3-layer Model Gateway (Ingress Codecs → IR Middleware → 3-Family Egress Drivers)
  - [docs/range-judge.md](docs/range-judge.md) — optional reference sidecar (`cmd/range-judge`) for flag-based multi-milestone ranges and `[evaluation.live_observer]`

### Common `prism` CLI Commands

```bash
# Scaffold, validate, upload (.zip/.tar.gz/.yaml), or hot-sync assets into running prismd
./bin/prism assets init model my-model --base-url https://api.example.com/v1 --upstream-model my-model-id
./bin/prism assets init benchmark my-task --grading objective
./bin/prism assets validate benchmarks/my-task
./bin/prism assets upload ./my-task.zip --overwrite
./bin/prism assets sync

# Discover models & auto-detect protocols
./bin/prism models discover --base-url https://api.example.com/v1 --api-key "$API_KEY"
./bin/prism models probe --base-url https://api.example.com/v1 --model my-model-id --api-key "$API_KEY"

# Manage custom benchmark groups
./bin/prism groups create "core-suite" --tasks task-01,task-02

# Compile, run with live progress, monitor, recover, judge & export
./bin/prism compile experiment.yaml
./bin/prism run experiment.yaml --mode docker --watch
./bin/prism jobs status <job_id> --watch
./bin/prism trials cancel <trial_id>
./bin/prism jobs retry-failed <job_id> --include-timeout
./bin/prism jobs judge <job_id> --mode pairwise --model my-judge-model --sync
./bin/prism jobs export <job_id> --format zip -o ./<job_id>-export.zip
```

---

## Running Tests

```bash
go vet ./cmd/... ./internal/...
go test -race -count=1 ./cmd/... ./internal/...
cd web && npx tsc --noEmit && npm test -- --run && npm run build
```
