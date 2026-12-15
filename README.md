<p align="center">
  <img src="docs/logo.svg" alt="PrismBench Logo" width="84" height="84" />
</p>

<h1 align="center">PrismBench</h1>

<p align="center">
  Orthogonal evaluation, multi-metric grading, and ablation platform for AI Agents, Harnesses, Models, Prompts, Contexts, Tools/MCP, and Network Egress policies.
</p>

PrismBench runs every trial inside an isolated Docker environment (`internal: true` network + dedicated `/28` subnet pool) routed through a **3-layer Model Gateway** (3×3 protocol translation, native-currency billing, server-tool stripping, FIFO concurrency queues, and lossless O(N) telemetry), paired with **ToolDock** isolated tool pods (sharing the trial's agent NetNS), **MCPDock** multi-harness MCP projection, **NetDock** MITM anti-contamination egress filtering, **BenchDock** Harbor-compatible universal evaluation, **PrismTraj** real-time trajectory forensics, and an embedded **AI Analysis & Operations Assistant** backed by an isolated Python analytics sandbox.

---

## Architecture

![PrismBench Architecture](docs/architecture.svg)

### 7 + 1 Orthogonal Layers

| Layer | Asset / Config | Responsibility |
|---|---|---|
| **1. MODEL** | `adapters/models/*.yaml` | Upstream endpoint, wire protocol (`openai_chat` / `openai_responses` / `anthropic_messages`), native-currency pricing (`input`, `output`, `cache_read`, `cache_write`, `cache_write_1h`), global FIFO `max_concurrency`, `max_output_tokens`, `strip_server_tools`, and multi-role `model_slots`. |
| **2. HARNESS** | `adapters/harnesses/*.yaml` | Agent runtime adapter supporting read-only OCI `layer_image` injection (`/opt/prism-harness:ro`, Mode B), monolithic `image` (Mode A), or **`no-harness` Direct LLM mode** (`supports_no_harness = true`), with sweepable `harness_params`, reusable `harness_preset` assets, and persistent `/run/prism-harness-home:rw`. |
| **3. PROMPT** | `adapters/prompts/*.yaml` | Gateway-level system prompt mutations (`append` / `prepend` / `patch` / `replace`) with auxiliary-request filtering and KV-cache prefix protection (ships built-in `default` and `no-container-escape`). |
| **4. CONTEXT** | `adapters/contexts/*.yaml` | Composable filesystem context projection (**ContextDock**): `SKILL.md` skill bundles (`~/.claude/skills`, `~/.codex/skills`), ToolDock `catalog.json` discovery hints, read-only reference corpora (`/workspace/docs:ro`), and `AGENTS.md` / `CLAUDE.md` appends. |
| **5. TOOLS** | `adapters/toolsets/*.yaml` | Composable container tool pods via [ToolDock](https://github.com/ycsgg/ToolDock) over `/run/toolbus` + `/opt/tool-shims/bin`, sharing the trial's **Agent Pod NetNS (`trial-net-pause`)** with optional lazy cold-start & idle auto-stop. |
| **6. MCP** | `adapters/mcp/*.yaml` | Declarative MCP servers (`stdio`, `streamable_http`, or ToolDock `toolbus-mcp`), automatically projected into each Harness's native config (`claude_json`, `codex_toml`, or custom templates). |
| **7. NETWORK** | `adapters/net-profiles/*.yaml` | `offline`, `full`, or `filtered_egress` (MITM HTTPS inspection with anti-bypass hardening) with 4 toggleable modules (`domain_url_filter`, `time_cutoff [rule\|llm]`, `content_guard [rule\|llm]`, `snapshot_cache`) and configurable `reviewer_llm`. |
| **8. BENCH** | `benchmarks/<id>/` | Harbor-compatible task (`task.toml`, `instruction.md`, `environment/Dockerfile`, optional `docker-compose.yaml`, `tests/test.sh`, `solution/solve.sh`, optional `prism.toml`) graded via typed `metrics`, timestamped `milestones`, and composable `observations` / `comparisons`. |

---

## Core Platform Capabilities

### 1. Single-Process Control Plane & Attempt Lifecycle
- **Single Binary (`prismd`)**: Runs the HTTP/SSE API, SQLite sole-writer store, global `LeaseManager`, single-actor level-triggered `Reconciler`, and direct `InProcessExecutor` (`docker` & `dry_run`) in one process — zero external supervisor processes or UDS IPC.
- **Clean 7-State Attempt Model**: `pending` → `running` ↔ `paused` (`cold_swap` | `hot_freeze`) → `grading` → `completed` | `failed` | `cancelled`, with exact billable `duration_ms` summed strictly from `attempt_slices` and clean separation of execution validity (`termination_reason`) from grading outcome (`passed` / `failed` / `evaluated` / `pending_evaluation`).
- **Immutable Attempts & Recovery**: Full retries create a new immutable `Attempt #N+1` (`attempts/<attempt_id>/`) preserving prior trajectories, deliverables, and observations; **Resume Failed/Cancelled** continues in-place on the same Attempt (`SliceNo++`) from preserved `workspace/` + `harness-state/`. On unexpected restarts, `RecoverInterrupted` marks active attempts `interrupted` and reaps leftover Docker resources in parallel.
- **Fair Preemption**: Deterministic round-robin time-slice preemption with **Cold-Swap** (0 RAM held, cross-slice trace reference remapping) and **Hot-Freeze** (serialized `max_paused_memory_mb` enforcement).

### 2. Isolated Trial Sandbox, Shared Agent NetNS & Runtime Secrets
- **Shared Agent Pod NetNS (`trial-net-pause`)**: Harness and all ephemeral ToolDock tool pods (eager and lazy broker-mounted) share one per-trial network namespace, so `127.0.0.1` listeners and SSH tunnels (`ssh -L` / `ssh -D`) work seamlessly across tools while control-plane sidecars (`model-gateway`, `netdock-proxy`) stay strictly isolated.
- **Hardened Multi-Container Compose**: Auto-strips `ports:` / `container_name:`, forces all Compose networks `internal: true` on isolated `/28` subnets, isolates multi-service backend L2 domains, forwards `services.main` hostnames & aliases, blocks reserved control-plane DNS names (`model-gateway`, `netdock-proxy`), and forbids `privileged: true` on `services.main` (non-`main` sidecars require explicit `[benchpod] allow_privileged = true` with prominent warnings).
- **Per-Attempt Random Secrets (`[runtime.secrets]`)**: Generates `crypto/rand` secrets from customizable fixed-prefix templates (e.g. `flag{prefix_{{hex:12}}}`, `{{hex}}`, `{{hex:N}}`, `{{uuid}}`, plus per-key `overrides`). Auto-derives `${KEY}` and `${KEY_SHA256}` strictly in non-`main` sidecars and the Isolated Grader (plus optional read-only `/run/prism-secrets/secrets.json` mount via `mount_services`), rejects any secret reference in `services.main` or sidecar `build:`, and persists per Attempt for cold-resume consistency.

### 3. Three-Layer Model Gateway
- **Layer A (Ingress Codecs)**: Stateless `/v1/chat/completions`, `/v1/responses`, and `/v1/messages` codecs.
- **Layer B (IR Middleware)**: Fixed pipeline — `BudgetGuard.PreCheck` → global FIFO `ConcurrencySemaphore` → unified `TraceRecorder` → `BudgetGuard.BeginTurn` → `RequestMutator` (tool stripping, prompt rewrite, budget notices, fault injection, raw pass-through preservation) → `RetryPolicy`.
- **Layer C (Egress Drivers)**: Family-specific `AnthropicDriver`, `OpenAIResponsesDriver`, and `OpenAIChatDriver` preserving native KV-cache breakpoints / `prompt_cache_key`, reasoning/thinking blocks, and tool-call fidelity.

### 4. Universal Evaluation, Live Milestones & Pentest Ranges
- **3 Composable Primitives**: Typed named `metrics` (`bool`, `number`, `category`, `text` with gates, thresholds, directions, aggregations), timestamped `milestones` (active-time `achieved_at_ms` aligned across pauses), and append-only `observations` + `comparisons` (`script`, trajectory-aware `llm_judge`, `human` rubrics, and single-blind `arena` pairwise/ranking → Elo), alongside CSP-sandboxed `Deliverables` previews.
- **Live Milestone Observer (`[evaluation.live_observer]`)**: Bind-mounts `<attemptDir>/observer:/run/prism-observer:rw` onto any declared non-`main` sidecar and streams real-time milestone updates into `events.jsonl` (`stream: "milestone"`), SQLite, and Monitor UI with cold-resume persistence.
- **Optional Reference Range Judge (`prismbench/range-judge:local`)**: Ready-to-use constant-time SHA-256 flag-verification sidecar (`cmd/range-judge`) that pairs directly with `[runtime.secrets]` (`${FLAG_SHA256}`) and `[evaluation.live_observer]`.

### 5. Unified Analytics, PrismTraj & Embedded AI Assistant
- **Backend-Unified Analytics**: Single- & multi-experiment aggregation (`GET /api/v1/jobs/{id}/ablation`, `POST /api/v1/analytics/aggregate`) with composable multi-axis rows/columns, split per-metric columns (`Pass@k`, `Pass^k`, `Best@k`, `GeoMean`, `Gate Pass Rate`, `Elo`, Wall Clock, Native Cost, Tokens/Cache%, TTFT/TPS), Milestone Funnel & Active-Time curves, and lossless `.zip` / `.csv` / `.json` export & import.
- **Real-Time PrismTraj Integration**: Live syncing of `job.json`, `trials.jsonl`, and `observations.jsonl`, automatic remote host resolution, and one-click deep links into [PrismTraj](https://github.com/ycsgg/PrismTraj).
- **Embedded AI Assistant (`AI 分析`)**: Streaming multi-step chat backed by a lazy-started, read-only, `--network none` Python sandbox (`deploy/Dockerfile.analytics-sandbox` with `pandas`, `numpy`, `scipy`, `plotly`, `matplotlib`, `seaborn`, CJK fonts, and `/data/analytics.db` via `import prism`), producing built-in `render_chart` cards, interactive **Plotly** cards (`prism.save_plotly()`), high-DPI **Matplotlib** figures (`prism.save_figure()`), PrismTraj forensics, read-only asset file inspection, and compiler-validated `draft_experiment` cards.

---

## Quick Start

### Prerequisites
- Go 1.24+
- Node.js 20+ & npm (for WebUI)
- Docker Engine 26+ (Docker 28+ recommended for Mode B OCI layer mounts)
- [ToolDock](https://github.com/ycsgg/ToolDock) — standalone container tool bus (`../ToolDock`)
- [PrismTraj](https://github.com/ycsgg/PrismTraj) — standalone trajectory auditing workbench (`../PrismTraj`)

### 1. Clone Dependencies & Build Binaries

```bash
git clone https://github.com/ycsgg/ToolDock.git ../ToolDock
git clone https://github.com/ycsgg/PrismTraj.git ../PrismTraj

# Build ToolDock CLI + tooldock/toolbus:local image
make build-tooldock

# Build PrismBench binaries (bin/prismd, bin/prism, bin/smoke-harness) + PrismTraj (bin/prismtraj)
make build

# Build WebUI production bundle
make build-web
```

### 2. Build Sidecar & Harness Images

```bash
# Core sidecars (required for docker mode)
docker build -f deploy/Dockerfile.model-gateway -t prismbench/model-gateway:local .
docker build -f deploy/Dockerfile.netdock-proxy -t prismbench/netdock-proxy:local .

# Built-in Harness images
docker build -f deploy/Dockerfile.harness-claude-code -t prismbench/harness-claude-code:v0 .
docker build -f deploy/Dockerfile.harness-codex-cli -t prismbench/harness-codex-cli:v0 .
docker build -f deploy/Dockerfile.harness-layer-codex -t prismbench/harness-layer-codex:local .

# Optional: AI Assistant Python analytics sandbox (Plotly + Matplotlib + CJK fonts)
docker build -f deploy/Dockerfile.analytics-sandbox -t prismbench/analytics-sandbox:local .

# Optional: Reference multi-milestone flag judge sidecar for pentest/range tasks
docker build -f deploy/Dockerfile.range-judge -t prismbench/range-judge:local .

# Optional: Example ToolDock diamond-DAG toolsets
./deploy/tooldock/build.sh
```

*(Behind a corporate or China proxy/mirror, pass `--build-arg NPM_REGISTRY=https://registry.npmmirror.com` / `--build-arg GOPROXY=https://goproxy.cn,direct`, and set `PRISM_BUILD_HTTP_PROXY` / `PRISM_BUILD_HTTPS_PROXY` / `PRISM_BUILD_NO_PROXY` when running `prismd` so benchmark image builds inherit proxy build-args without affecting isolated runtime containers.)*

### 3. Launch `prismd` + `prismtraj`

```bash
make up
```

Or launch `prismd` directly (auto-starts `./bin/prismtraj` when `--prismtraj-url` is not already listening):

```bash
./bin/prismd \
  --addr 127.0.0.1:8420 \
  --data-dir ./data \
  --workspace . \
  --web-dist ./web/dist \
  --tooldock-bin ../ToolDock/bin/tooldock \
  --prismtraj-url http://127.0.0.1:8430
```

Out of the box, `adapters/` includes built-in defaults (`claude-code`, `codex-cli`, `no-harness`, `default` & `no-container-escape` prompts, `tooldock-hint` / `skill-tooldock` contexts, and `offline` / `filtered-vcr` / `full-audit` network profiles). Extra example adapters and toolsets live under `examples/adapters/`.

### WebUI Pages (`http://127.0.0.1:8420`)
- **Overview (`总览`)**: Global KPI cards (binary Pass Rate separated from non-binary evaluated jobs), cross-platform host resource monitor (RAM, CPU, Docker containers, disk usage), active jobs, and ZIP import.
- **Catalog (`资产库`)**: Model discovery & 3-protocol TTFT probe, inline YAML CRUD for all asset types and `harness_preset`, drag-and-drop `.zip`/`.tar.gz` archive upload, Benchmark Groups, and workspace hot-sync.
- **Experiment Builder (`实验编排`)**: Two-step **Compile → Review & Run** workflow with localized compile warnings, `sweep` / `compose` matrices, `harness_params` sweeps, multi-role `model_slots`, dual-tier budgets, and preemption policies.
- **Monitor (`运行监控`)**: Live per-model concurrency pool bar (pinning active `0/N` pools), real-time status & live milestone chips, compact single-line live trace stream with SSE `Last-Event-ID` reconnect, immutable **Attempt History** switcher, **Experiment Status (`实验状态`)** config tab, Deliverables / Observations / Human Grading drawer, pause/resume/retry controls, and PrismTraj deep links.
- **Human & AI Evaluation (`人工测评`)**: Single-blind 1v1 & listwise ranking Arena with Deliverables + blind-safe Trajectory Digest tabs, Elo leaderboard, dynamic rubrics, and trajectory-aware LLM-as-a-Judge.
- **Results Analysis (`结果分析`)**: Single- & multi-experiment comparison tables/charts, Milestone Funnel & Active-Time curves, side-by-side Trial Diff, execution traces, and lossless export.
- **AI Analysis (`AI 分析`)**: Conversational analytics with isolated Python execution, Plotly/Matplotlib charts, PrismTraj forensics, asset file inspection, and experiment drafting.

---

## Integrating Any Harness

PrismBench is agnostic to how a Harness image or OCI layer is built — only `adapters/harnesses/<name>.yaml` must satisfy the Layer 2 contract:

1. **CLI Harnesses** (e.g. `codex-cli`, `claude-code`): Package a container image (or read-only OCI `layer_image` at `/opt/prism-harness`) and declare `model_binding`, `context_projection`, optional `params` / `presets`, `invoke_cmd`, and optional `resume_cmd` / `layer_resume_cmd` for Cold-Swap & Resume.
2. **Daemon / SDK Orchestrators**: Provide a headless entrypoint that reads `config_path`, operates in `/workspace`, stores mutable runtime state under `/run/prism-harness-home`, and exits upon completion.
3. **No Harness (Direct LLM)**: Use the built-in `no-harness` adapter for benchmarks declaring `[runtime] supports_no_harness = true`.

---

## External Benchmark Converters

Standalone converter scripts live under [scripts/converters/](scripts/converters/README.md) so core `prism` / `prismd` stays decoupled from third-party dataset schemas:

- `scripts/converters/jsonl_to_prism.py` — converts JSONL prompt lists into Harbor task directories with `[deliverables]`.
- `scripts/converters/swebench_to_prism.py` — converts SWE-bench JSONL rows into Harbor task directories.

Place converted tasks in `./benchmarks/<task-id>/` and run `prism assets sync` (or click **Sync Assets** in WebUI).

---

## Lossless Export & Import (`prismbench.export.v1`)

`GET /api/v1/jobs/{id}/export?format=zip` (and `POST /api/v1/analytics/aggregate/export`) outputs a self-contained archive re-importable via `POST /api/v1/jobs/import`:

- `schema.json`, `job.json`, `manifest.lock.json`, `experiment.yaml`
- `trials.csv`, `trials.jsonl`, `ablation.json`, `arena_leaderboard.json`
- `observations.jsonl`, `comparisons.jsonl`, `deliverables.jsonl`
- `traces/<trial_id>/events.jsonl` (+ synthesized `{llm,tool,net}_trace.jsonl` compatibility views), `reward.json` — O(N) lossless deduplicated telemetry (`system_ref_seq`, `tools_ref_seq`, `messages_prefix_ref` + `messages_delta`)

---

## CLI, Agent Skills & Reference Docs

- **Portable Agent Skills** (self-contained `SKILL.md` + `references/`):
  - [skills/prismbench-author/SKILL.md](skills/prismbench-author/SKILL.md) — authoring, validating, oracle-testing, and syncing assets & benchmarks
  - [skills/prismbench-operator/SKILL.md](skills/prismbench-operator/SKILL.md) — compiling, launching, monitoring, resuming/retrying, judging, and exporting experiments
- **Technical Reference Docs**:
  - [docs/architecture-v2.md](docs/architecture-v2.md) — single-process Reconciler, 7-state `Attempt`/`AttemptSlice` model, `InProcessExecutor`, shared NetNS, and Resume vs. Retry
  - [docs/contracts.md](docs/contracts.md) — authoritative 7+1 layer contract, `[runtime.secrets]`, `[evaluation.live_observer]`, grading primitives, and `prismbench.export.v1`
  - [docs/model-gateway-design.md](docs/model-gateway-design.md) — 3-layer Model Gateway (Ingress Codecs → IR Middleware → 3-Family Egress Drivers)
  - [docs/range-judge.md](docs/range-judge.md) — optional reference sidecar (`cmd/range-judge`) for flag-based multi-milestone ranges

### Common `prism` CLI Commands *(all commands support `--json`)*

```bash
# Scaffold, validate, oracle-test, upload, or hot-sync assets
./bin/prism assets init model my-model --base-url https://api.example.com/v1 --upstream-model my-model-id
./bin/prism assets init benchmark my-task --grading objective
./bin/prism assets validate benchmarks/my-task
./bin/prism oracle benchmarks/my-task
./bin/prism assets upload ./my-task.zip --overwrite
./bin/prism assets sync

# Discover models & probe protocols
./bin/prism models discover --base-url https://api.example.com/v1 --api-key "$API_KEY"
./bin/prism models probe --base-url https://api.example.com/v1 --model my-model-id --api-key "$API_KEY"

# Manage benchmark groups
./bin/prism groups create "core-suite" --tasks task-01,task-02

# Compile, run, monitor, recover, judge & export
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
