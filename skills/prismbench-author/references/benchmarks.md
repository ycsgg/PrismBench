# Authoring Benchmarks (Layer 7)

This guide covers PrismBench's Harbor-compatible benchmark layout, `task.toml` / `prism.toml` fields, `tests/test.sh` & v2 `reward.json` outputs, and multi-container Compose topologies.

## Directory Layout

```
benchmarks/<id>/
├── task.toml          # Required: metadata (id, name, description, tags)
├── instruction.md     # Agent task prompt
├── prism.toml         # Optional: budget, evaluation, deliverables, spoiler_guard, runtime, benchpod, no_harness
├── environment/
│   ├── Dockerfile           # Optional lean base image (defaults to debian:bookworm-slim if omitted)
│   └── docker-compose.yaml  # Optional multi-container targets/sidecars (Harbor `services.main` convention)
├── tests/
│   └── test.sh        # Objective tasks: writes /logs/verifier/reward.txt and/or reward.json
└── solution/
    └── solve.sh       # Optional Oracle reference solution (runs inside env; tested via `prism oracle`)
```

Manage benchmark suite memberships via `prism groups` or WebUI rather than inside `task.toml`.

## `task.toml` & `prism.toml` Reference

```toml
# task.toml
version = "1.0"

[metadata]
id = "my-task"
name = "My Benchmark Task"
description = "Concise task summary"
tags = ["coding", "security"]
```

```toml
# prism.toml (all sections optional)
[budget]
max_turns = 30
max_tokens = 150000
wall_timeout_sec = 600

[evaluation]
primary_metric = "milestone_score"     # optional for multi-metric / milestone tasks

# [evaluation.live_observer]           # optional real-time milestone streaming (see live-observer-and-judge.md)
# service = "judge"

# Subjective / artifact deliverables (archived per attempt for WebUI preview & LLM/Arena judging):
# [[deliverables.items]]
# name = "primary_output"
# kind = "web_preview"                 # web_preview | markdown | text | code | diff | image | file
# path = "index.html"
# root = "."

[spoiler_guard]                        # optional NetDock task-level overrides
time_cutoff = "2025-01-01"
blocked_domains = []
blocked_url_patterns = ["*my-task-writeup*"]
fingerprints = []
task_context = "Short context for LLM content guard"

[runtime]
stateful_target = false                # true: notifies agent on cold-resume that targets restarted cleanly
supports_no_harness = false            # true: opts into direct-LLM `no-harness` mode (no containers/targets)

# [runtime.secrets]                    # optional per-attempt random flags/secrets (never exposed to `main`)
# format = "flag{prefix_{{hex:12}}}"   # tokens: {{hex}} (16B), {{hex:N}} (6..64B), {{uuid}}
# keys = ["FLAG_1", "FLAG_2"]          # auto-derives ${KEY} and ${KEY_SHA256} for sidecars & isolated grader
# mount_services = ["judge"]           # optional: mounts secrets.json (:ro) + PRISM_SECRETS_FILE on sidecars
#
# [runtime.secrets.overrides]
# FLAG_2 = "flag{root_{{hex:12}}}"

# [no_harness]                         # only when supports_no_harness = true
# output_mode = "raw"                  # raw | code_block | multi_file
# output_path = "output.md"
# include_files = ["starter.py"]
```

## Grading (`tests/test.sh` & v2 `reward.json`)

- **Objective tasks**: After the agent exits, PrismBench runs `tests/test.sh` inside an isolated grader container with `/workspace` mounted and `/logs/verifier` writable.
  - Minimal binary grading: write `1.0` or `0.0` to `/logs/verifier/reward.txt`.
  - Structured v2 grading (metrics / milestones / non-binary scores): write `/logs/verifier/reward.json`:
    ```json
    {
      "passed": true,
      "score": 1.0,
      "status": "pass",
      "primary_metric": "milestone_score",
      "metrics": {
        "milestone_score": { "kind": "number", "number": 1.0, "unit": "ratio", "direction": "higher", "min": 0, "max": 1 }
      },
      "milestones": [
        { "id": "m1", "label": "Stage 1", "group": "recon", "order": 1, "achieved": true, "value": 1, "max_value": 1, "achieved_at": "2026-01-01T00:01:00Z" }
      ]
    }
    ```
    (`status` may be `"pass"`, `"fail"`, or `"evaluated"` when there is no binary pass/fail gate.)
- **Subjective tasks**: Omit `tests/test.sh` and declare `[[deliverables.items]]`; completed trials enter `pending_evaluation` until judged via Rubric LLM Judge or Arena.
- **Oracle (`solution/solve.sh`)**: Runs inside the real benchmark container against `/workspace` and target services. `prism oracle benchmarks/<id>` verifies unsolved = `0.0` and `solve.sh` = `1.0`.

## Multi-Container Compose (`environment/docker-compose.yaml`)

PrismBench follows Harbor's `services.main` convention:
- Non-reserved `environment`, `volumes`, and `networks` from `services.main` are merged onto the Harness/BenchPod container; all other services start with `--wait`.
- Host `ports:` and `container_name:` are stripped automatically; all networks are forced `internal: true` on isolated `/28` subnets; `network_mode: host`, `..` bind-mount escapes, and `privileged: true` on `services.main` are rejected. Non-`main` sidecars reject `privileged: true` by default, or can explicitly opt in with `[benchpod] allow_privileged = true` in `prism.toml` (surfacing prominent warnings at validate/compile/job creation; use on dedicated/isolated hosts only).
- **Dual-Network Isolation**: The Harness attaches only to `services.main.networks` (or `[benchpod].agent_networks`), while the isolated Grader attaches to **all** compose networks after the Harness exits:

```yaml
services:
  main:
    build: .
    networks: [agent_net]
  target:
    image: my-target:local
    networks: [agent_net]
  judge:
    image: my-judge:local
    networks: [agent_net, grader_net]   # agent sees agent_net only; grader reaches grader_net too

networks:
  agent_net: {}
  grader_net: {}
```

For real-time milestone streaming (`[evaluation.live_observer]`) and the optional built-in `range-judge` sidecar, see [live-observer-and-judge.md](live-observer-and-judge.md).
