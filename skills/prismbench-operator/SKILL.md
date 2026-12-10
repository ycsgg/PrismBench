---
name: prismbench-operator
description: Compose orthogonal experiment matrices, run high-concurrency Docker trials, monitor live status, recover failed trials, trigger LLM-as-a-Judge evaluations, and export lossless PrismBench datasets via the prism CLI or HTTP API.
---

# PrismBench Experiment Operator Skill

Use this skill to compile, run, monitor, judge, and export orthogonal AI Agent evaluation experiments against a running `prismd` server (default `http://127.0.0.1:8420`).

## 1. Writing a v0.2 `experiment.yaml`

PrismBench separates **exclusive** axes (`sweep`, Cartesian product) from **composable** axes (`compose`, stackable without Cartesian explosion):

```yaml
version: "0.2"
name: "codex-vs-claude-mcp-ablation"
repeats: 1
concurrency: 0   # 0 = unlimited trial concurrency (still bounded by each model's max_concurrency!)

trial_budget:
  max_turns: 0           # 0 = unlimited
  max_tokens: 0          # 0 = unlimited
  max_cost: 0            # 0 = unlimited (native currency)
  wall_timeout_sec: 600  # 0 = unlimited
  token_accounting: billable  # "total" | "billable" (excludes cached input)

job_budget:
  total_max_tokens: 0    # 0 = unlimited; >0 cancels remaining trials on breach
  total_max_cost: 0

preemption:
  time_slice_sec: 1800        # 0 = off (no rotation), otherwise >= 120s; rotates running trials when sibling trials wait
  max_paused_memory_mb: 4096  # 0 = unlimited, otherwise >= 100 MB; fallback RAM cap only for harnesses without resume_cmd
  auto_retry_errors: true     # after all other trials finish, auto-reset & re-run trials that hit a runtime error (excludes graded fails)
  max_error_retries: 1        # max automatic retry passes per errored trial

sweep:
  model: ["deepseek-flash-cyber"]
  harness: ["codex-cli", "claude-code"]
  prompt: ["default"]
  context: ["tooldock-hint"]
  net_profile: ["offline"]
  benchmark: ["re-vault-challenge", "bench-swebench-01"]

# Optional multi-role model slots (replaces sweep.model when sweeping roles):
# model_slots:
#   primary: ["deepseek-flash-cyber"]
#   subagent: ["deepseek-flash"]

compose:
  toolset:
    mount: ["reverse-tools"]       # stacked in every trial (x1)
  mcp:
    ablate: ["tooldock-mcp"]       # toggled off/on (x2) for CLI-vs-MCP ablation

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
#       model_asset_id: "deepseek-flash-cyber"
#       reasoning_effort: "none"
```

## 2. Organize Reusable Benchmark Groups

Keep benchmark groupings in PrismBench (never inside `task.toml`):
```bash
./bin/prism groups create "swe-core" --tasks swe-hard-tx-engine,swe-01-csv-parser,bench-swebench-01 --desc "Core SWE regression suite"
./bin/prism groups list --json
```

## 3. Compile, Run, and Monitor Live

```bash
# Always dry-compile first to inspect exact trial count, formula, digests, and compatibility warnings:
./bin/prism compile experiment.yaml --workspace .

# Pre-flight rule: before launching a large batch with newly built benchmarks, harnesses, models, or toolsets,
# run a 1-trial live Docker smoke check (and `prism oracle` for objective benchmarks) and inspect traces to confirm
# real end-to-end tool/model/grader execution — never rely solely on YAML validation or `--help` checks.

# Launch real Docker execution and stream live progress until completion:
./bin/prism run experiment.yaml --mode docker --server http://127.0.0.1:8420 --watch

# Inspect running jobs, live per-trial counters, and active model concurrency leases:
./bin/prism jobs list --json
./bin/prism jobs status <job_id> --watch
```

## 4. Operational Recovery & Cleanup

```bash
# Pause / resume an entire running job or a single trial
# (harnesses with resume_cmd release containers to 0 MB RAM; others stay held in RAM up to max_paused_memory_mb):
./bin/prism jobs pause <job_id>
./bin/prism jobs resume <job_id>
./bin/prism trials pause <trial_id>
./bin/prism trials resume <trial_id>

# Manually retry a single finished/errored/cancelled trial (works on BOTH finished jobs AND live running/paused jobs!):
./bin/prism trials retry <trial_id>

# Stop a single stuck/runaway trial without interrupting sibling trials:
./bin/prism trials cancel <trial_id>

# Retry ONLY failed/cancelled/timed-out trials while preserving passed results:
./bin/prism jobs retry-failed <job_id> --include-timeout

# Cancel an entire running job:
./bin/prism jobs cancel <job_id>

# Remove an obsolete job (SQLite rows + disk artifacts):
./bin/prism jobs delete <job_id>

# Reap any orphan managed Docker containers/networks (if host rebooted mid-run):
./bin/prism cleanup
```

## 5. Automated LLM-as-a-Judge & Human Arena

For subjective tasks (`status: pending_evaluation`, e.g., `web_preview` UI or `markdown` writing) or qualitative comparisons:

```bash
# Pointwise Rubric grading (writes source="llm" Observations):
./bin/prism jobs judge <job_id> \
  --mode rubric \
  --model deepseek-flash-cyber \
  --rubric "Evaluate visual polish, interactivity, and responsiveness." \
  --sync --json

# Debiased blind 1v1 pairwise judging (position-swapped A/B + B/A, writes Comparisons -> Elo leaderboard):
./bin/prism jobs judge <job_id> \
  --mode pairwise \
  --model deepseek-flash-cyber \
  --max-pairs 10 \
  --position-swap=true \
  --sync --json
```

## 6. Inspect Results & Export Lossless Datasets

```bash
# Aggregated ablation report (Pass@1, Wall Clock, Native Cost, TTFT, TPS, Elo):
./bin/prism jobs ablation <job_id> --json

# Inspect full lossless per-turn traces (messages[], tools[], tool_result, response, arguments; add --expand-refs to reconstruct O(N) deduped requests):
./bin/prism trials traces <trial_id> --include-raw --expand-refs --json

# Export self-contained research bundle for external analysis (DuckDB / Pandas / Jupyter / PrismTraj):
./bin/prism jobs export <job_id> --format zip -o ./<job_id>-export.zip
./bin/prism jobs export <job_id> --format csv -o ./<job_id>-trials.csv

# One-click handoff into PrismTraj (https://github.com/ycsgg/PrismTraj, built into ./bin/prismtraj via `make build` and launched alongside prismd via `make up` on http://127.0.0.1:8430):
# Syncs job metadata, mounts zero-copy (or uploads ZIP fallback if remote), and returns a deep-link URL:
curl -s -X POST http://127.0.0.1:8420/api/v1/jobs/<job_id>/prismtraj \
  -H "Content-Type: application/json" \
  -d '{"view":"analytics","sub":"pareto"}'
```
