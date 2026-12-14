# Operations, Recovery, Judging & Export

## Trial Lifecycle & Evaluation States

When inspecting `prism jobs status <job_id> --json`, distinguish execution lifecycle status from grading outcome:
- **Execution status (7 states)**: `pending` → `running` ↔ `paused` (`cold_swap` | `hot_freeze`) → `grading` → `completed` | `failed` | `cancelled`.
  - `failed` means a runtime/infrastructure error or interruption — NOT a low benchmark score.
- **Evaluation display state on `completed`**:
  - `passed` / `failed` — binary objective grading result.
  - `evaluated` — non-binary metric/milestone evaluation without a binary pass/fail gate.
  - `pending_evaluation` — subjective task (no `tests/test.sh`), excluded from objective Pass@1 failure denominator until judged.

## Live Monitoring

```bash
prism jobs list --json
prism jobs status <job_id> --watch
```

- **Live Milestones**: Tasks declaring `[evaluation.live_observer]` stream real-time milestone progress (`live_milestones` and `stream: "milestone"` trace events) into Monitor UI, SSE (`GET /api/v1/jobs/<job_id>/events`), and job status responses.
- **Host Health & Model Leases**: Inspect host RAM, CPU, Disk, and Docker container counts via the WebUI Overview panel or `GET /api/v1/system/metrics`, and active cross-trial model concurrency leases via `GET /api/v1/runtime/model-leases/status`.
- **Concurrency Tuning**: Live trial concurrency can be adjusted mid-job via `PATCH /api/v1/jobs/<job_id>/concurrency` without mutating the compiled manifest.

## Recovery & Lifecycle Actions

Pick between resuming in place and starting a fresh attempt depending on whether you want to keep prior workspace and session state:

- **Pause / Resume**: Harnesses with `resume_cmd` cold-swap to `0 MB` RAM; others stay frozen in RAM up to `max_paused_memory_mb`.
  ```bash
  prism jobs pause <job_id>
  prism jobs resume <job_id>
  prism trials pause <trial_id>
  prism trials resume <trial_id>
  ```
- **In-Place Cold-Resume** (`prism trials resume <trial_id>` or `POST /api/v1/jobs/<job_id>/resume-failed`): Reopens a `failed` or `cancelled` trial on the **same Attempt** (`SliceNo++`), reusing preserved `/workspace`, harness state, and `live_observer` state (requires `resume_cmd` and preserved state). Safe while sibling trials are running.
- **Full Retry** (`prism trials retry <trial_id>` or `prism jobs retry-failed <job_id> [--include-timeout]`): Creates a **new immutable Attempt #N+1** from turn 0 while keeping prior attempts' traces, deliverables, and observations intact (`GET /api/v1/trials/<trial_id>/attempts`), without touching passed trials.
- **Cancel, Delete & Cleanup**:
  ```bash
  prism trials cancel <trial_id>   # stop a single runaway trial without affecting siblings
  prism jobs cancel <job_id>
  prism jobs delete <job_id>       # removes SQLite rows and disk artifacts
  prism cleanup                    # reaps orphan managed Docker containers/networks
  ```

## Automated LLM-as-a-Judge & Human Arena

For subjective tasks (`pending_evaluation`, e.g., `web_preview` or `markdown`) or qualitative comparisons:

```bash
# Pointwise Rubric grading (writes source="llm" Observations):
prism jobs judge <job_id> \
  --mode rubric \
  --model <judge_model_id> \
  --rubric "<grading_criteria>" \
  --sync --json

# Debiased blind 1v1 pairwise judging (position-swapped A/B + B/A -> Elo leaderboard):
prism jobs judge <job_id> \
  --mode pairwise \
  --model <judge_model_id> \
  --max-pairs 10 \
  --position-swap=true \
  --sync --json
```

## Results, Traces & Export

```bash
# Aggregated ablation report (Pass@1, Wall Clock, Native Cost, TTFT, TPS, Elo):
prism jobs ablation <job_id> --json

# Full lossless per-turn traces (--expand-refs reconstructs O(N) deduped requests):
prism trials traces <trial_id> --include-raw --expand-refs --json

# Self-contained lossless export bundle (prismbench.export.v1):
prism jobs export <job_id> --format zip -o ./<job_id>-export.zip
prism jobs export <job_id> --format csv -o ./<job_id>-trials.csv
```

- **External Trajectory Analysis (PrismTraj)**: When a PrismTraj instance is configured, use the WebUI handoff button or `POST /api/v1/jobs/<job_id>/prismtraj` to mount/sync the job and open a deep-link directly.
