---
name: prismbench-operator
description: Self-contained guide for composing orthogonal experiment matrices, running Docker trials, monitoring live progress, recovering failed trials, running LLM-as-a-Judge evaluations, and exporting lossless PrismBench datasets via the prism CLI or HTTP API.
---

# PrismBench Experiment Operator Guide

Use this skill to discover registered assets, compile and run orthogonal evaluation experiments, monitor live progress, recover failed trials, run LLM/Arena judging, and export lossless datasets against a running `prismd` server.

Commands below use `prism` (substitute `./bin/prism` if running from a local build; pass `--server <prismd_url>` when targeting a non-default daemon).

## Standard Experiment Lifecycle

1. **Discover available assets & groups** registered on `prismd`:
   ```bash
   prism assets list --json
   prism assets list --kind benchmark --json
   prism groups list --json
   ```
2. **Dry-compile** to verify trial count, expansion formula, asset digests, and compatibility warnings:
   ```bash
   prism compile experiment.yaml --workspace .
   ```
3. **Pre-flight check** (recommended before large batches with new benchmarks, harnesses, models, or toolsets): run a 1-trial live Docker smoke test (plus `prism oracle` for objective benchmarks) and inspect traces.
4. **Launch & watch**:
   ```bash
   prism run experiment.yaml --mode docker --watch
   prism jobs status <job_id> --watch
   ```
5. **Recover / Judge / Export** as needed via CLI, WebUI, or REST API.

## Topic Guides (Read What You Need)

| Topic | Reference | Covers |
|---|---|---|
| **Experiment Matrix & Groups** | [references/experiment-matrix.md](references/experiment-matrix.md) | `experiment.yaml` v0.2 (`sweep`, `compose` mount/ablate/variants, `model_slots`, `exclude`, budgets & countdown notices, resources, preemption) and `prism groups` |
| **Operations, Judging & Export** | [references/operations-and-eval.md](references/operations-and-eval.md) | Trial lifecycle states, live monitoring (`live_milestones`, host metrics), Pause/Resume vs Retry, LLM-as-a-Judge & Arena, Traces, Export & PrismTraj handoff |
