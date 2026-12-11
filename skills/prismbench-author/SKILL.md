---
name: prismbench-author
description: Create, validate, and register PrismBench assets across all 8 orthogonal layers (model, harness, prompt, context, toolset, mcp, net_profile, benchmark) using declarative YAML/Harbor contracts and the prism CLI.
---

# PrismBench Asset Authoring Skill

Use this skill whenever you need to add or update PrismBench assets (models, harnesses, prompts, contexts, toolsets, MCP servers, network profiles, or benchmark tasks) without breaking PrismBench's orthogonal contracts.

## Core Principles

1. **Declarative & Version-Pinned**: Every asset lives in `adapters/<folder>/<id>.yaml` (or `benchmarks/<id>/` for Harbor tasks) and is content-addressed by SHA-256 on compilation.
2. **Orthogonal Separation**:
   - Never bundle toolkits inside Harness images (tools belong in `ToolDock` / `toolset` or `mcp`).
   - Never hardcode benchmark suite membership inside `task.toml` (groups are managed by PrismBench via `prism groups` or WebUI).
   - **Contract-Only Harness Boundary**: PrismBench is agnostic to how a Harness image/layer is produced (whether wrapping an unmodified upstream release or building a customized fork) — it only requires the resulting OCI layer/image and adapter YAML to honor the Layer 2 contract (route LLM calls via `model_binding`, keep runtime state inside `/run/prism-harness-home`, and execute via `invoke_cmd`).
3. **Validate & Hot-Sync (or Upload Archive)**: After authoring any asset locally, validate and hot-sync into a running `prismd` without restarting — or upload a `.zip` / `.tar.gz` / `.yaml` directly via CLI or WebUI:
   ```bash
   ./bin/prism assets validate <path>
   ./bin/prism assets sync --server http://127.0.0.1:8420
   # Or push a zipped benchmark / skill pack / mixed asset bundle directly:
   ./bin/prism assets upload ./my-task.zip --overwrite --server http://127.0.0.1:8420 --json
   ```

---

## Quick Scaffolding with `prism assets init`

Prefer generating a clean skeleton with `prism assets init <kind> <id>` and then customizing the fields:

```bash
# 1. Model (native currency pricing + per-model FIFO concurrency + output limit)
./bin/prism assets init model my-model \
  --base-url http://127.0.0.1:3425/v1 \
  --upstream-model provider/model-id \
  --protocol openai_chat \
  --api-key-env MY_API_KEY \
  --max-concurrency 4 \
  --currency USD --price-input 0.5 --price-output 2.0 --price-cache-read 0.05

# Auto-discover remote models or detect supported protocols first:
./bin/prism models discover --base-url http://127.0.0.1:3425/v1 --api-key-env MY_API_KEY --json
./bin/prism models probe --base-url http://127.0.0.1:3425/v1 --model provider/model-id --api-key-env MY_API_KEY --json

# 2. Harness (Mode B read-only OCI layer preferred, or monolithic image fallback)
./bin/prism assets init harness my-agent --image my-org/my-agent:local --protocol openai_chat --mcp-format claude_json

# 3. Prompt (gateway-level system prompt mutation)
./bin/prism assets init prompt strict-verify --strategy append --content "Always verify your final answer by running tests."

# 4. Context (tool discovery + read-only corpus mount)
./bin/prism assets init context repo-docs --discovery catalog_hint --corpus ./docs

# 5. Toolset (ToolDock isolated container tool pods)
./bin/prism assets init toolset sec-stack --pods re,crypto,web

# 6. MCP Server (ToolDock MCP bridge, stdio, or Streamable HTTP)
./bin/prism assets init mcp tooldock-mcp --transport tooldock_mcp
./bin/prism assets init mcp my-http-mcp --transport streamable_http --url http://host.docker.internal:8787/mcp

# 7. Network Profile (offline | filtered_egress | full; rule | llm engines)
./bin/prism assets init net_profile filtered-llm --mode filtered_egress --time-cutoff-engine llm --content-guard-engine llm

# 8a. Objective Harbor Benchmark (automated tests/test.sh + solution/solve.sh)
./bin/prism assets init benchmark my-coding-task --grading objective

# 8b. Subjective Arena Benchmark (web_preview or markdown deliverable, no test.sh)
./bin/prism assets init benchmark my-ui-task --grading subjective --deliverable-kind web_preview --deliverable-path index.html
```

---

## Asset Contract Quick Reference

### 1. Model (`adapters/models/<id>.yaml`)
- `spec.protocol`: `openai_chat` | `openai_responses` | `anthropic_messages`.
- `spec.base_url`: Host loopback (`127.0.0.1` / `localhost`) is automatically rewritten to `host.docker.internal` inside Docker trials; `host.docker.internal` is rewritten to `127.0.0.1` for host probes/judges.
- `spec.max_concurrency`: Cross-trial global FIFO concurrency ceiling (`0` = unlimited). Queued requests wait without failing and record `queued_ms`.
- `spec.max_output_tokens`: Per-request output token ceiling (`0` = pass-through).
- `spec.pricing`: Native currency only (`currency`, `per_tokens`, `input`, `output`, `cache_read`, `cache_write`, `cache_write_1h`, optional `tiers`). Never do FX conversion.

### 2. Harness (`adapters/harnesses/<id>.yaml`)
- Provide **`spec.layer_image`** (preferred: mounted read-only at `/opt/prism-harness:ro` onto any BenchPod) **or** **`spec.image`** (fallback monolithic image). Both are not required simultaneously.
- Writable harness runtime state is always bind-mounted at `/run/prism-harness-home:rw` (Go injects POSIX `HOME` and `XDG_*`; harness-specific paths like `CODEX_HOME` or `CLAUDE_CONFIG_DIR` should be declared in `spec.env` using `{{isolated_home}}`, e.g. `CODEX_HOME: "{{isolated_home}}/.codex"`).
- **Pause & Time-Slice Rotation (`resume_cmd` / `layer_resume_cmd`)**: Declare `spec.resume_cmd` (and `spec.layer_resume_cmd` for Mode B) using `{{resume_prompt}}` so PrismBench can **release all containers (`0 MB` RAM)** during manual pause or round-robin time-slicing (`time_slice_sec`) and resume seamlessly in fresh containers with `/workspace` and `/run/prism-harness-home` preserved. Harnesses without `resume_cmd` fall back to in-memory `docker pause` (bounded by `max_paused_memory_mb`; exceeding the cap aborts the trial as error).
- **Avoid Prompt Text in ANY Process `argv` (Anti-`pkill -f` Self-Kill)**: Redirect `{{instruction}}` / `{{resume_prompt}}` into stdin via `/bin/sh -c "printf '%s' \"\$1\" > /tmp/.prism_inst && exec 0</tmp/.prism_inst && rm -f /tmp/.prism_inst && exec <harness-cli> ..." -- "{{instruction}}"` (see `claude-code.yaml` and `codex-cli.yaml`), **AND never let an inner wrapper script forward stdin prompt text back onto a child CLI's `--prompt`/`--desc` flag** (stage it into a file inside the workspace/home instead). Otherwise container commands like `pkill -f <keyword>` will match `/proc/<pid>/cmdline` and SIGTERM the harness itself.
- **Pin Container Interpreter Path for Script Entrypoints (Anti-ToolDock `$PATH` Hijack)**: ToolDock prepends `/run/toolbus/bin` (which exports shims such as `python3`, `node`, etc. routed to remote ToolDock Pods) to the harness container's `$PATH`. Never start a Python/Node harness entrypoint with `#!/usr/bin/env python3` (or bare `python3` in `invoke_cmd`), or ToolDock will route the harness script itself into a remote ToolDock Pod where the script does not exist (`No such file or directory`). Always pin the absolute local interpreter path in both the shebang (e.g. `#!/usr/local/bin/python3`) and `invoke_cmd` (e.g. `["/usr/local/bin/python3", "/usr/local/bin/<runner>", ...]`) so the harness runs on its own runtime while agent shell commands still transparently route through ToolDock.
- Multi-role harnesses declare `spec.model_binding.model_slots` (`primary`, `subagent`, `looper`, `review`, etc.) with `fallback_slot: primary` and optional `config_path` + `config_template` (`{{base_url}}`, `{{api_key}}`, `{{slot.primary}}`, ...).
- `spec.context_projection.mcp_config_format`: `claude_json` | `codex_toml` (or custom JSON format).
- For daemon/SDK orchestrators without a single-shot CLI, provide a small headless runner entrypoint in the container image that executes a single task against `/workspace` and exits cleanly.

### 3. Prompt (`adapters/prompts/<id>.yaml`)
- `spec.strategy`: `passthrough` | `append` | `prepend` | `patch` | `replace`.
- Gateway automatically skips auxiliary requests (title/compaction) and preserves KV cache prefixes when appending.

### 4. Context (`adapters/contexts/<id>.yaml`)
- `spec.discovery`: `none` | `catalog_hint` (projects ToolDock `catalog.json` into `AGENTS.md`/`CLAUDE.md`).
- `spec.corpus_dir`: Optional host directory bind-mounted read-only to `/workspace/docs:ro`.

### 5. Toolset (`adapters/toolsets/<id>.yaml`) & MCP (`adapters/mcp/<id>.yaml`)
- Toolsets bind to a `tooldock_yaml` stack (e.g. `deploy/tooldock/tooldock.yaml`) and declare ToolDock `pods:` (capability/state/ABI isolation boundaries such as `pwn`, `re`, `web`, `net`, `browser`, `misc`, `sage`) and/or `layers:` (reusable read-only OCI package layers such as `pkg-crypto-py`, `pkg-web-py`, `pkg-pwn-py`, `pkg-misc-py`).
- When multiple toolsets are stacked in one trial (`compose.toolset.mount`), PrismBench forwards merged `--pods` and `--layers` natively to `tooldock render`, letting ToolDock deduplicate shared diamond runtimes (e.g. `rt-python312`, `rt-jdk21`), merge compatible layers into a single host pod, and inherit layer-owned `exports:` with strict ablation isolation.
- See `examples/adapters/toolsets/` (`sage`, `pwntools`, `crypto-libs`, `reverse`, `web-pentest`, `chromium-misc`) and `deploy/tooldock/` for complete diamond-DAG examples.
- **Mandatory Real-Workload Verification (No Fake-Available Tools)**: After building or changing any ToolDock Pod/Layer image or `tooldock.yaml` export, you MUST spin up a live ToolDock session with all sibling layers mounted together and run **every exported tool on genuine inputs** (e.g. `gdb` breakpoint+run under `SYS_PTRACE`, `ghidra` real C decompilation, `objdump`/`pwn asm` on `x86_64` & `arm64`, `binwalk -e` extraction, `sqlmap`/`nmap`/`browser-dump` JS rendering, real crypto/pwn/web library calls). **Never** accept `which`, `--help`, `--version`, or bare `import` as passing — they miss `PYTHONHOME` collisions, missing `linux_arm_64` native binaries, cross-arch binutils gaps, and root-execution errors.
- MCP assets support `transport: tooldock_mcp` (mounts ToolDock's standalone `toolbus-mcp`), `stdio` (`command`, `args`, `env`), or `streamable_http` (`url`, `headers`).

### 6. Network Profile (`adapters/net-profiles/<id>.yaml`)
- `spec.mode`: `offline` | `filtered_egress` | `full`.
- Under `filtered_egress`, strictly 4 toggleable modules: `domain_url_filter`, `time_cutoff` (`engine: rule | llm`, default OFF), `content_guard` (`engine: rule | llm`, default OFF), `snapshot_cache` (default OFF), backed by shared `reviewer_llm`.
- Benchmark tasks can declare `[spoiler_guard]` in `prism.toml` with `time_cutoff`, `blocked_domains`, `blocked_url_patterns` (preferred over blocking whole `github.com`), `fingerprints`, `task_context`, and optional multi-line `review_prompt` (task-specific ALLOW/BLOCK instructions injected directly into `llm_guard`).

### 7. Benchmark Task (`benchmarks/<id>/`)
Required Harbor layout:
```
benchmarks/<id>/
├── task.toml          # [metadata] id, name, description, tags
├── instruction.md     # Agent task prompt
├── prism.toml         # Optional: [budget], [deliverables], [spoiler_guard], [runtime], [benchpod]
├── environment/
│   ├── Dockerfile           # Lean FROM python:3.11-slim (avoid slow network installs)
│   └── docker-compose.yaml  # Optional multi-container sidecars/targets (Harbor `services.main` convention; ports/container_name auto-stripped, networks forced internal /28)
├── tests/
│   └── test.sh        # Objective tasks only: writes /logs/verifier/reward.txt & reward.json
└── solution/
    └── solve.sh       # Optional Oracle solution (verify with `prism oracle`)
```

**Stateful Target Services & Cold-Resume (`prism.toml` `[runtime]`):**
- If a benchmark runs stateful target containers (e.g., in-memory databases, per-boot random seeds/tokens, live sessions), declare `[runtime]\nstateful_target = true` in `prism.toml`. When a trial is paused or time-sliced and later resumed in fresh containers, PrismBench injects an explicit `[System Note]` informing the agent that `/workspace` survived while target containers restarted cleanly.

**No Harness / Direct LLM Mode (`prism.toml` `[runtime]` + `[no_harness]`):**
- For lightweight single-shot tasks (creative writing, story generation, UI/HTML snippets, standalone code/SQL/regex generation) that do NOT need an agent container, ToolDock, MCP, or target services, explicitly opt in inside `prism.toml`:
  ```toml
  [runtime]
  supports_no_harness = true

  [no_harness]
  output_mode = "raw"          # "raw" (default) | "code_block" | "multi_file"
  output_path = "story.md"     # defaults to [[deliverables.items]][0].path or "output.md"
  code_lang = "python"         # optional preferred fence language for code_block
  include_files = ["starter.py"] # optional static text files from environment/workspace/ inlined into user prompt
  temperature = 0.7            # optional sampling temperature
  max_output_tokens = 8192     # optional max output tokens
  ```
- Benchmarks without `supports_no_harness = true` (or benchmarks requiring compose/target/rootfs) are strictly rejected by the compiler when paired with the built-in `no-harness` (`execution_mode: direct_llm`) harness.
- Subjective No Harness benchmarks need **no `environment/Dockerfile` and no `tests/test.sh`** and execute with zero Docker containers; objective No Harness benchmarks with `tests/test.sh` extract outputs into `/workspace` and run the isolated Docker grader (`--network none`).

**CTF Interactive Flag Verification (Optional `scoreboard` Compose Service):**
- Keep PrismBench's control plane domain-agnostic by adding a lightweight `scoreboard` service (`prismbench/ctf-scoreboard:local`, built from `deploy/ctf-scoreboard/`) directly into the CTF task's `environment/docker-compose.yaml` on the same `internal: true` agent network (`FLAG_SHA256` + `MAX_ATTEMPTS: "10"` — zero plaintext flag exposed to the agent).
- Mention `POST http://scoreboard:8080/submit` (`{"flag": "..."}`) in `instruction.md` so agents can verify candidate flags and retry on decoy/typo flags before writing `/workspace/flag.txt`.

**Verify every objective benchmark before running evaluations:**
```bash
# Unsolved workspace must score 0.0; Oracle solve.sh must score 1.0:
./bin/prism oracle benchmarks/<id> --server http://127.0.0.1:8420
```

**Converting external benchmarks** (kept strictly outside `prismd` core):
- Use [scripts/converters/jsonl_to_prism.py](../../scripts/converters/jsonl_to_prism.py) for subjective UI / writing prompt lists.
- Use [scripts/converters/swebench_to_prism.py](../../scripts/converters/swebench_to_prism.py) for SWE-bench JSONL datasets.

---

## Mandatory End-to-End Functional Verification (Anti-False-Positive Rule)

Passing `prism assets validate`, `docker build`, `which`, `--help`, `--version`, or bare `import` is **NOT** sufficient proof that an authored asset works ("假可用"). Before declaring any new or modified asset ready, run real functional verification:

| Asset Kind | Mandatory Real Verification (Must Pass) |
|---|---|
| **Benchmark** | Run `./bin/prism oracle benchmarks/<id> --server http://127.0.0.1:8420`: unsolved workspace **must score `0.0`** and `solution/solve.sh` **must score `1.0`** inside the real Docker/Compose topology (including multi-container targets/scoreboard on `internal: true` network). |
| **Toolset (ToolDock)** | Start a live ToolDock session with all target pods and shared layers mounted together and execute **every exported CLI & library on genuine inputs** via ToolBus shims (e.g. `gdb` breakpoint+`run`, `ghidra` real C decompilation, `objdump`/`pwn asm` on `x86_64` & `arm64`, `binwalk -e` extraction, `sqlmap`/`nmap`/`browser-dump` JS rendering). Never accept `--help`/`--version`/`which`. |
| **Harness** | Run a real 1-trial Docker execution against a trivial benchmark: confirm LLM calls route through `model-gateway` (`llm_trace.jsonl` populated), tools execute via `/opt/tool-shims/bin`, runtime state writes to `/run/prism-harness-home`, and if `resume_cmd` / `layer_resume_cmd` is declared, verify a real pause → cold-resume continues the session cleanly. |
| **Model** | Run `./bin/prism models probe` and verify a live streaming response + tool-call roundtrip through `model-gateway` with non-zero usage tokens and expected protocol translation. |
| **MCP** | Connect to the MCP server inside a real trial/session, list tools, and invoke at least one real tool call verifying non-error payload output. |
| **NetProfile** | Execute real requests through `netdock-proxy` verifying both an allowed request succeeds (`200`) and a blocked domain/URL/spoiler rule is actively intercepted (`403`/`filtered`) and logged in `net_trace.jsonl`. |
