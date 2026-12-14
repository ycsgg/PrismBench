# Experiment Matrix & Benchmark Groups

## Writing a v0.2 `experiment.yaml`

PrismBench separates **exclusive** axes (`sweep`, Cartesian product) from **composable** axes (`compose`, stackable without Cartesian explosion):

```yaml
version: "0.2"
name: "harness-mcp-ablation"
repeats: 1
concurrency: 0                 # 0 = unlimited trial concurrency (still bounded per model by model.max_concurrency)
workspace_retention: compact   # compact | deliverables_only | keep_all

trial_budget:
  max_turns: 0                 # 0 = unlimited
  max_tokens: 0                # 0 = unlimited
  max_cost: 0                  # 0 = unlimited (native currency)
  wall_timeout_sec: 600        # 0 = unlimited
  token_accounting: billable   # "total" | "billable" (excludes cached input)
  budget_notices: false        # opt-in Model Gateway timeout countdown notices (default false)
  budget_notice_pcts: [80, 90, 95]

job_budget:
  total_max_tokens: 0          # 0 = unlimited; >0 cancels remaining trials on breach
  total_max_cost: 0

resources:                     # optional per-container compute limits (0 = unlimited)
  memory_mb: 0
  cpus: 0
  pids_limit: 0

preemption:
  time_slice_sec: 1800         # 0 = off, otherwise >= 120s; rotates running trials when siblings wait
  max_paused_memory_mb: 4096   # fallback RAM cap only for harnesses without resume_cmd
  auto_retry_errors: true      # auto-retry runtime errors after sibling trials finish (excludes graded fails)
  max_error_retries: 1

sweep:
  model: ["<model_id>"]
  harness: ["<harness_a>", "<harness_b>"]
  prompt: ["default"]
  context: ["<context_id>"]
  net_profile: ["offline"]
  benchmark: ["<benchmark_a>", "<benchmark_b>"]

# Optional multi-role model slots (replaces sweep.model when sweeping roles):
# model_slots:
#   primary: ["<primary_model_id>"]
#   subagent: ["<subagent_model_id>"]

# Optional per-harness parameter sweeps:
# harness_params:
#   <harness_a>:
#     max_steps: [32, 64]

compose:
  toolset:
    mount: ["<toolset_id>"]    # always mounted together in every trial (x1)
    # variants:                # explicit named bundles swept across trials (xV)
    #   - name: minimal
    #     items: ["<tool_a>"]
    #   - name: full
    #     items: ["<tool_a>", "<tool_b>"]
  mcp:
    ablate: ["<mcp_id>"]       # independently toggled off/on on top of mount (x2^k)

# Optional cell exclusions:
# exclude:
#   - harness: "<harness_b>"
#     benchmark: "<benchmark_a>"

# Optional NetDock overrides when using filtered_egress:
# extra:
#   net_modules:
#     domain_url_filter: true
#     time_cutoff: true
#     time_cutoff_engine: "llm"
#     content_guard: true
#     content_guard_engine: "llm"
#     snapshot_cache: false
#     reviewer_llm:
#       model_asset_id: "<reviewer_model_id>"
#       reasoning_effort: "none"
```

## Organizing Reusable Benchmark Groups

Keep benchmark suite groupings in PrismBench rather than inside individual `task.toml` files:

```bash
prism groups create "<group_name>" --tasks <benchmark_a>,<benchmark_b> --desc "Regression suite"
prism groups list --json
prism groups delete "<group_name>"
```
