<p align="center">
  <img src="docs/logo.svg" alt="PrismBench Logo" width="84" height="84" />
</p>

<h1 align="center">PrismBench</h1>

<p align="center">
  Orthogonal evaluation and ablation platform for AI Agents, Harnesses, Models, Prompts, Contexts, Tools/MCP, and Network Egress policies.
</p>

Each trial runs inside an isolated Docker environment (`internal: true` network + dedicated `/28` subnet pool) routed through PrismBench's **Model Gateway** (3×3 protocol translation, native-currency billing, per-model FIFO concurrency limits, and lossless turn-by-turn telemetry), with optional **ToolDock** isolated tool pods, **MCPDock** multi-harness MCP projection, **NetDock** anti-contamination egress filtering, and **BenchDock** Harbor-compatible grading + Blind Arena / LLM-as-a-Judge evaluation.

---

## Architecture

![PrismBench Architecture](docs/architecture.svg)

### 7 + 1 Orthogonal Layers
1. **`MODEL`**: Upstream endpoint, wire protocol (`openai_chat` / `openai_responses` / `anthropic_messages`), native-currency pricing (`input`, `output`, `cache_read`, `cache_write`, `cache_write_1h`), `max_concurrency` (cross-trial FIFO queue, `0` = unlimited), `max_output_tokens`, and multi-role `model_slots` (`primary`, `subagent`, `looper`, `review`, etc.).
2. **`HARNESS`**: Declarative adapter (`adapters/harnesses/*.yaml`) supporting read-only OCI `layer_image` injection (`/opt/prism-harness:ro`) or monolithic `image` fallback, with writable host-mounted runtime state (`/run/prism-harness-home:rw`).
3. **`PROMPT`**: Gateway-level system prompt mutations (`append` / `prepend` / `patch` / `replace`) with auxiliary-request filtering and KV-cache protection.
4. **`CONTEXT`**: Composable filesystem-level context projection (**ContextDock**) — mounts `SKILL.md` skill bundles (`~/.claude/skills`, `~/.codex/skills`), ToolDock `catalog.json` tool-discovery hints, read-only reference corpora (`/workspace/docs:ro`), and `AGENTS.md` / `CLAUDE.md` instruction appends.
5. **`TOOLS`** *(via independent sibling project `ToolDock`)*: Composable container tool pods mounted over Unix socket `/run/toolbus` + `/opt/tool-shims/bin`.
6. **`MCP`**: Composable declarative MCP servers (`adapters/mcp/*.yaml`: `stdio`, `streamable_http`, or standalone ToolDock `toolbus-mcp`), automatically projected into each Harness's native config (`claude_json`, `codex_toml`, `lancer_json`).
7. **`NETWORK`**: `offline`, `full`, or `filtered_egress` with 4 toggleable modules (`domain_url_filter`, `time_cutoff [rule|llm]`, `content_guard [rule|llm]`, `snapshot_cache`) and configurable `reviewer_llm`.
8. **`BENCH` & Layer 7 Grading**: Harbor-compatible task directories (`task.toml`, `instruction.md`, `environment/Dockerfile`, optional multi-container `environment/docker-compose.yaml` with forced `internal: true` `/28` networks and dual-network isolation, `tests/test.sh`, `solution/solve.sh`, optional `prism.toml`) plus 3 universal grading primitives:
   - **`Deliverables`** (`web_preview` rendered in CSP-sandboxed iframes, `markdown`, `text`, `code`, `diff`, `image`, `file`)
   - **`Observation`** (pointwise `script`, `llm` Rubric Judge, and `human` scores)
   - **`Comparison`** (single-blind 1v1 pairwise & listwise ranking with Elo leaderboard, plus position-swap debiased LLM pairwise judging)

---

## Quick Start

### Prerequisites
- Go 1.24+
- Node.js 20+ & npm (for WebUI)
- Docker Engine 26+ (Docker Desktop / OrbStack / Linux Docker; Docker 28+ recommended for Mode B OCI layer mounts)
- [ToolDock](https://github.com/ycsgg/ToolDock) — PrismBench's standalone container tool bus dependency (provides isolated Layer 5 CLI tool pods and `toolbus-mcp`)
- [PrismTraj](https://github.com/ycsgg/PrismTraj) *(optional companion)* — standalone deep trajectory auditing, full-text search, Pareto analytics, and A/B diff workbench (wired via `--prismtraj-url`)

### 1. Clone & Build ToolDock (Required Dependency)

```bash
git clone https://github.com/ycsgg/ToolDock.git ../ToolDock
cd ../ToolDock && make build
# On macOS (or cross-arch hosts), also build the static Linux toolbus-mcp binary for Docker Harness containers:
CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) go build -o bin/toolbus-mcp-linux-$(go env GOARCH) ./cmd/toolbus-mcp
cd -
```

### 2. Build PrismBench Binaries, WebUI, and Sidecar / Harness Images

```bash
# Build Go control plane & CLI
make build

# Build WebUI static bundle
make build-web

# Build core sidecar images (Model Gateway + NetDock Proxy)
docker build -f deploy/Dockerfile.model-gateway -t prismbench/model-gateway:local .
docker build -f deploy/Dockerfile.netdock-proxy -t prismbench/netdock-proxy:local .

# Build built-in Harness images (100% standalone)
docker build -f deploy/Dockerfile.harness-claude-code -t prismbench/harness-claude-code:v0 .
docker build -f deploy/Dockerfile.harness-codex-cli -t prismbench/harness-codex-cli:v0 .
docker build -f deploy/Dockerfile.harness-layer-codex -t prismbench/harness-layer-codex:local .

# (Optional) Build images for the 6 example ToolDock diamond-DAG toolsets (requires ../ToolDock/examples/real-tools/build.sh base images)
./deploy/tooldock/build.sh
```
*(Tip: behind a China network mirror, pass `--build-arg NPM_REGISTRY=https://registry.npmmirror.com` and/or `--build-arg GOPROXY=https://goproxy.cn,direct`.)*

### 3. (Optional) Clone, Build & Run PrismTraj (Companion Trajectory Workbench)

```bash
git clone https://github.com/ycsgg/PrismTraj.git ../PrismTraj
cd ../PrismTraj && (cd web && npm install) && make build
./bin/prismtraj --host 127.0.0.1 --port 8430
```
*(PrismBench runs cleanly without PrismTraj; when `prismtraj` is running on `--prismtraj-url`, one-click audit/analytics jump buttons in Overview, Monitor, and Results Analysis mount or upload the selected job automatically.)*

### 4. Start `prismd`

```bash
./bin/prismd \
  --addr 127.0.0.1:8420 \
  --data-dir ./data \
  --workspace . \
  --web-dist ./web/dist \
  --tooldock-bin ../ToolDock/bin/tooldock \
  --prismtraj-url http://127.0.0.1:8430
```

Out of the box, `adapters/` ships minimal built-in defaults (`claude-code`, `codex-cli`, `default` prompt, `tooldock-hint` / `skill-tooldock` contexts, and `offline` / `filtered-vcr` / `full-audit` network profiles). Additional example models, MCP configs, skills, prompts, and 6 example ToolDock diamond-DAG toolsets (`sage`, `pwntools`, `crypto-libs`, `reverse`, `web-pentest`, `chromium-misc` — backed by `deploy/tooldock/tooldock.yaml` using ToolDock's native `--layers` composition) live under `examples/adapters/` and can be imported anytime via WebUI upload or copied into `adapters/`.

Open `http://127.0.0.1:8420` in your browser:
- **Catalog (`资产库`)**: Add models with one-click `/models` discovery, 3-protocol auto-detection & TTFT probe, configure `max_concurrency` / `max_output_tokens` / native pricing; create/edit `PROMPT`, `CONTEXT`, `MCP`, `NET_PROFILE`, `HARNESS`, and `TOOLSET` directly in the browser (no archive needed); drag-and-drop upload `.zip` / `.tar` / `.tar.gz` / `.tgz` asset packages (Harbor benchmarks, Skill/doc bundles, or mixed `adapters/` packs); manage custom Benchmark Groups; and hot-sync workspace assets.
- **Experiment Builder (`实验编排`)**: Compose `sweep` (exclusive) and `compose` (`mount` / `ablate` / `variants`) matrices, assign multi-role `model_slots`, configure dual-tier budgets (`trial_budget` + `job_budget`, `0` = unlimited), and launch high-concurrency Docker runs (`concurrency: 0` = unlimited).
- **Monitor (`运行监控`)**: Live per-model concurrency pool bar (`busy / limit · queued`), real-time per-trial counters, single-trial live trace viewer, slide-over Deliverables & Human Grading drawer, single-trial cancel, retry-failed, job cleanup, and one-click jump into standalone [PrismTraj](https://github.com/ycsgg/PrismTraj) (`--prismtraj-url`) for deep trajectory auditing.
- **Human & AI Evaluation (`人工测评`)**: Single-blind 1v1 & listwise ranking Arena (prioritizing `pending_evaluation` subjective tasks), Elo leaderboard, and LLM-as-a-Judge (Rubric & position-swap debiased 1v1).
- **Results Analysis (`结果分析`)**: Pivot matrix (Pass@1, Pass@k, repeat `± σ`, Wall Clock, Native Cost, Tokens/Cache%, TTFT/TPS, Elo), side-by-side Trial Diff, Execution Trace, lossless `.zip` / `.csv` / `.json` data export, and one-click deep-link jump to [PrismTraj](https://github.com/ycsgg/PrismTraj) (Job Pareto/Analytics, Single Trial Audit, or Side-by-Side A/B Compare).

---

## Integrating Any Harness

PrismBench is agnostic to how a Harness image or OCI layer is built (whether wrapping an upstream release untouched or packaging a custom fork) — it only requires the resulting package and `adapters/harnesses/<name>.yaml` to satisfy the Layer 2 contract:

1. **Single-shot CLI Harnesses** (e.g., `codex-cli`, `claude-code`):
   - Package a lean container image (or read-only OCI `layer_image` at `/opt/prism-harness`).
   - Declare `adapters/harnesses/<name>.yaml` mapping `model_binding` (`protocol`, `base_url_env`, `api_key_env`, `model_slots`, optional `config_path` + `config_template`), `context_projection` (`instruction_file`, `skills_dir`, `mcp_config_path`, `mcp_config_format`), and `invoke_cmd`.
2. **Daemon / SDK-Based Orchestrators**:
   - Provide a headless entrypoint (e.g., thin wrapper or custom entrypoint) that reads `config_path`, runs the task in `/workspace`, writes internal runtime state under `/run/prism-harness-home` (host-mounted `harness-state/`), waits for completion, and exits.

---

## External Benchmark Converters

Core `prism` / `prismd` stays strictly decoupled from third-party benchmark formats. Standalone converter scripts live under [scripts/converters/](scripts/converters/README.md):

- `scripts/converters/jsonl_to_prism.py` — converts JSONL prompt lists (UI / writing / coding) into Harbor task directories with `[deliverables]`.
- `scripts/converters/swebench_to_prism.py` — converts SWE-bench JSONL rows into Harbor task directories (`task.toml`, `instruction.md`, `environment/Dockerfile`, `tests/test.sh`, `solution/solve.sh`).

Place converted tasks in `./benchmarks/<task-id>/` and click **Sync Assets** (`POST /api/v1/assets/sync`).

---

## Lossless Export Format (`prismbench.export.v1`)

`GET /api/v1/jobs/{id}/export?format=zip` produces a self-contained archive for standalone external analytics modules (DuckDB / Pandas / Jupyter):

- `schema.json` — export schema metadata & file inventory
- `job.json`, `manifest.lock.json`, `experiment.yaml` — immutable experiment specification & asset SHA-256 digests
- `trials.csv`, `trials.jsonl` — flat & structured per-trial metrics (`axis.*`, `duration_ms`, `avg_ttft_ms`, `tps`, token & cache breakdown, native currency cost, reward)
- `ablation.json`, `arena_leaderboard.json` — aggregated group metrics & Elo ratings
- `observations.jsonl`, `comparisons.jsonl`, `deliverables.jsonl` — all script/LLM/human evaluations
- `traces/<trial_id>/{llm,tool,net}_trace.jsonl`, `reward.json` — verbatim turn-by-turn lossless telemetry (`ttft_ms`, `queued_ms`, `duration_ms`, `tps`, token & cache breakdown, `cost_native`, full tool calls & responses, plus O(N) lossless deduplicated requests via `system_ref_seq`, `tools_ref_seq`, and `messages_prefix_ref` + `messages_delta`)

---

## CLI & Agent Skills

PrismBench ships with a full-featured `prism` CLI (every command supports `--json`) and portable `SKILL.md` guides so AI Agents can author assets, orchestrate experiments, monitor runs, run LLM Judge, and export datasets directly:

- **Agent Skills**:
  - [skills/prismbench-author/SKILL.md](skills/prismbench-author/SKILL.md) — authoring, validating, and hot-syncing all 8 asset types (`model`, `harness`, `prompt`, `context`, `toolset`, `mcp`, `net_profile`, `benchmark`)
  - [skills/prismbench-operator/SKILL.md](skills/prismbench-operator/SKILL.md) — writing v0.2 `experiment.yaml`, compiling, launching, monitoring, retrying failed trials, running LLM-as-a-Judge, and exporting datasets
- **Reference Docs**:
  - [docs/contracts.md](docs/contracts.md) — authoritative v1 contract specification for all 7+1 layers, grading primitives, and `prismbench.export.v1`
  - [docs/model-gateway-design.md](docs/model-gateway-design.md) — 3×3 protocol translation and gateway architecture

### Common `prism` CLI Commands

```bash
# Scaffold, validate, upload (.zip/.tar.gz/.yaml), or hot-sync assets into running prismd
./bin/prism assets init model my-model --base-url http://127.0.0.1:3425/v1 --upstream-model dpsk/flash
./bin/prism assets init benchmark my-task --grading objective
./bin/prism assets validate benchmarks/my-task
./bin/prism assets upload ./my-task.zip --overwrite
./bin/prism assets sync

# Discover models & auto-detect protocols
./bin/prism models discover --base-url http://127.0.0.1:3425/v1 --api-key magpie
./bin/prism models probe --base-url http://127.0.0.1:3425/v1 --model dpsk/flash --api-key magpie

# Manage custom benchmark groups
./bin/prism groups create "swe-core" --tasks swe-hard-tx-engine,bench-swebench-01

# Compile, run with live progress, monitor, recover, judge & export
./bin/prism compile experiment.yaml
./bin/prism run experiment.yaml --mode docker --watch
./bin/prism jobs status <job_id> --watch
./bin/prism trials cancel <trial_id>
./bin/prism jobs retry-failed <job_id> --include-timeout
./bin/prism jobs judge <job_id> --mode pairwise --model deepseek-flash-cyber --sync
./bin/prism jobs export <job_id> --format zip -o ./<job_id>-export.zip
```

---

## Running Tests

```bash
go vet ./...
go test -race -count=1 ./...
cd web && npm run typecheck && npm run build
```
