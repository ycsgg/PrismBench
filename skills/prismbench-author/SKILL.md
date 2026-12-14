---
name: prismbench-author
description: Self-contained guide for creating, validating, and registering PrismBench assets across all 8 orthogonal layers (model, harness, prompt, context, toolset, mcp, net_profile, benchmark) using declarative YAML/Harbor layouts and the prism CLI.
---

# PrismBench Asset Authoring Guide

Use this skill when adding or updating PrismBench assets across the 8 orthogonal layers. These documents explain PrismBench's asset interfaces, schemas, and practical pitfalls — you are free to design internal implementations however best fits your task.

## Layer Overview & Quick Workflow

Assets follow a declarative workspace layout (`adapters/<folder>/<id>.yaml`, or `benchmarks/<id>/` for Harbor benchmarks) and are content-addressed by SHA-256 on compilation. Asset IDs use lowercase `[a-z0-9][a-z0-9._-]*`.

Commands below use `prism` (substitute `./bin/prism` if running from a local build; pass `--server <prismd_url>` when targeting a non-default daemon):

1. **Scaffold** a starting template (optional — hand-written YAML/Harbor directories work identically):
   ```bash
   prism assets init <kind> <id> [flags]
   # kinds: model | harness | prompt | context | toolset | mcp | net_profile | benchmark
   ```
2. **Validate & Sync** into a running `prismd`, or upload a `.zip`/`.tar.gz`/`.yaml` bundle directly:
   ```bash
   prism assets validate <path>
   prism assets sync
   prism assets upload ./my-bundle.zip --overwrite --json
   ```
3. **Verify end-to-end** before launching large experiments (see [references/verification.md](references/verification.md)).

## Topic Guides (Read What You Need)

| Topic | Reference | Covers |
|---|---|---|
| **Models & Harnesses (Layers 1–2)** | [references/adapters-core.md](references/adapters-core.md) | Asset YAML envelope, Model schema & probing, Harness schema (`layer_image` vs `image`, `model_slots`, `resume_cmd`, template vars, common pitfalls) |
| **Prompt / Context / Tools / MCP / Net (Layers 3–6)** | [references/adapters-layers.md](references/adapters-layers.md) | Concise YAML skeletons and behavior notes for Prompt, Context, Toolset (ToolDock), MCP, and NetProfile |
| **Benchmarks (Layer 7)** | [references/benchmarks.md](references/benchmarks.md) | Harbor layout, `task.toml`, `prism.toml`, `tests/test.sh` & v2 `reward.json` schema, Compose `services.main` dual-network example, `solve.sh`, No-Harness |
| **Live Observer & Range Judge** | [references/live-observer-and-judge.md](references/live-observer-and-judge.md) | Optional `[evaluation.live_observer]` file interface, snapshot JSON schema, security tips, and the optional `prismbench/range-judge:local` sidecar |
| **End-to-End Verification** | [references/verification.md](references/verification.md) | Recommended real-execution checks for each asset kind (`prism oracle`, live ToolDock tests, 1-trial smoke runs, `models probe`) |
