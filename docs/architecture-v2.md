# PrismBench v2 Architecture (Single-Process)

PrismBench v2 uses a **simplified single-process architecture** built around one control-plane and execution binary (`prismd`). `make build` produces `bin/prismd`, `bin/prism`, `bin/smoke-harness`, and `bin/prismtraj`. Desired intent, single-actor reconciliation, in-process execution, and model protocol translation are cleanly separated without external supervisor processes or Unix domain socket IPC.

---

## 1. Desired/Actual Level-Triggered Reconciler

### Storage Model (`PRAGMA user_version = 5`)

`prismd` is the **sole SQLite writer** (`SetMaxOpenConns(1)`, `WAL`, `busy_timeout=15000`, `foreign_keys=ON`), eliminating cross-process database contention by construction.

| Table | Role | Mutable Fields |
|---|---|---|
| `jobs` | Desired job intent & static manifest | `desired_state` (`active\|paused\|cancelled`), `concurrency` (`0` = unlimited), `abort_reason` |
| `trials` | Matrix cell identity, desired intent, active pointer | `desired_state` (`run\|pause\|cancel`), `active_attempt_id` |
| `attempts` | First-class immutable per-run execution record | `state`, `slice_no`, `swap_mode`, `paused_reason`, `frozen_memory_mb`, `checkpoint_image`, metrics, `last_event_seq`, `reward_json`, `termination_reason`, `error` |
| `attempt_slices` | Explicit billable execution intervals (`slc_<attempt_id>_<slice_no>`) | `started_at`, `ended_at` (`NULL` while open), `pause_reason`, `swap_mode` |

- **Pure SQLite Projections**: `ProjectJob` and `ProjectTrial` (`internal/store/projections.go`) derive job `status`, trial counters (`completed_trials`, `passed_trials`, `failed_trials`, `evaluated_trials`, `binary_trials`), token/cost totals, `started_at`/`finished_at`, and billable `duration_ms` deterministically from `jobs` + active `attempts` + `attempt_slices` + `reward_json`.
- **Clean v1 → v2 Migration**: When opening a legacy v1 SQLite database (`0 < user_version < 5`), `prismd` recreates the execution tables (`jobs`, `trials`, `attempts`, `attempt_slices`, `deliverables`, `observations`, `comparisons`) at `user_version = 5` while preserving `assets`, `benchmark_groups`, `assistant_sessions`, and `assistant_messages`.

### Clean 7-State Attempt Model

Every `Attempt` moves through strictly **7 states**:

```text
pending ──► running ◄──► paused (cold_swap | hot_freeze)
               │
               ▼
            grading ──► completed | failed | cancelled
```

- `pending`: Queued waiting for a job concurrency slot.
- `running`: Actively executing inside `InProcessExecutor` with an open `AttemptSlice`.
- `paused`: Suspended via **Cold-Swap** (`swap_mode = "cold_swap"`, 0 RAM held) or **Hot-Freeze** (`swap_mode = "hot_freeze"`, container frozen in RAM).
- `grading`: Harness execution finished; isolated verifier (`tests/test.sh`) and deliverable archival are running.
- `completed` | `failed` | `cancelled`: Terminal states. Failed/cancelled attempts can either be **cold-resumed** in place (`SliceNo++`) or superseded by a brand-new **Retry** attempt (`Attempt #N+1`).

### Single-Actor Level-Triggered Reconciliation (`internal/reconciler`)

HTTP handlers (`pause`, `resume`, `cancel`, `retry`, `resume-failed`, `retry-failed`, `PATCH /concurrency`) perform a single atomic SQLite intent write and call `reconciler.Poke()`. One `Reconciler.Run(ctx)` actor goroutine converges actual state to desired state on each pass:

1. **In-Process Status Observation**: Reads live attempt state directly from `InProcessExecutor` in memory (zero UDS IPC polling) and commits state, slice, metric, and reward updates serially to SQLite.
2. **Job Budget Enforcement**: If an `active` job exceeds `job_budget`, `AbortJob` flips `jobs.desired_state = 'cancelled'` with `abort_reason`.
3. **Effective Desired Mode**: Computes per-trial target (`ModeCancel` > `ModePause` > `ModeRun`) from `(job.desired_state, trial.desired_state)`.
4. **Control & Time-Slice Preemption**: Sends non-blocking in-process control signals (`run` / `pause` / `cancel`) for pauses, cancellations (including cancelling `gradeCtx` during `grading`), and expired time slices. When `preemption.max_paused_memory_mb > 0`, hot-freeze initiation is serialized per job until actual `frozen_memory_mb` is observed, preventing memory budget overshoots.
5. **Auto-Retry Errors**: When all trials of an `active` job are terminal and `auto_retry_errors` is enabled, inserts new `auto_retry` attempts for failed trials under `max_error_retries`.
6. **Fair Dispatch & Unfreeze**: Sorts runnable trials by `lastSliceEndedAt ASC NULLS FIRST, id ASC` (deterministic round-robin with zero in-memory queues) and dispatches or unfreezes up to `job.concurrency`.
7. **Diff Publication**: Publishes `trial.updated` and `job.updated` SSE events only when projected state changes.

---

## 2. Immutable `Attempt` + `AttemptSlice` Model & Disk Layout

Every trial execution (initial run, manual retry, auto-retry, or archive import) creates a brand-new `Attempt` row (`att_<8hex>`, `attempt_no = 1, 2, 3, ...`) and updates `trials.active_attempt_id`. Full retries never mutate or delete prior attempts' traces, deliverables, or observations:

```text
<runsDir>/<job_id>/attempts/<attempt_id>/
├── events.jsonl            # Single unified flat TraceEvent stream (monotonic seq, attempt_id, UTC commit ts)
├── reward.json             # Materialized reward snapshot
├── secrets.json            # Optional per-attempt [runtime.secrets] (outside /workspace, never exposed to main)
├── observer/milestones.json# Optional [evaluation.live_observer] snapshot (persisted across cold-swap slices)
├── deliverables/           # Archived deliverables scoped to this attempt_id
├── workspace/              # Bind-mounted /workspace (preserved across cold-swap slices & cold-resume)
├── harness-state/          # Bind-mounted /run/prism-harness-home (preserved across cold-swap slices & cold-resume)
└── raw/slice_<N>/          # Ephemeral sidecar logs, merged into events.jsonl and pruned on slice close
```

- **Flat `events.jsonl` & Direct Broadcast**: Stores `domain.TraceEvent` lines directly (`seq` monotonically increasing across `llm`/`tool`/`net`/`milestone` streams within the attempt, `attempt_id`, UTC commit `ts`). Across cold-swap slices and cold-resumed attempts, sidecar-local `system_ref_seq`, `tools_ref_seq`, and `messages_prefix_ref.seq` are remapped onto the unified `seq` space so lossless O(N) request reconstruction works seamlessly across pauses and resumes.
- **Exact Billable Duration**: `duration_ms = SUM(COALESCE(ended_at, now) - started_at)` across `attempt_slices` (open slice ticks live only while `state == 'running'`).
- **Active-Attempt Filtering**: `deliverables` and `observations` carry `attempt_id`. Default job/trial queries filter to `trials.active_attempt_id`, while historical attempts remain queryable via `?attempt_id=<id>`.

---

## 3. Direct `InProcessExecutor`, Startup Recovery & Resume vs. Retry

Both `docker` and `dry_run` modes run directly inside `prismd` via `InProcessExecutor`:

```text
prismd
  ├── HTTP / SSE Server & EventBus (id: <ts_nano> on trace.event only)
  ├── SQLite Store (sole writer, user_version = 5)
  ├── LeaseManager (global FIFO model concurrency with acquire/renew/release)
  └── Reconciler (single-actor control loop)
        │  direct in-process calls (zero UDS IPC)
        ▼
      InProcessExecutor (docker | dry_run)
        ├── Launches one goroutine per active slice (runtime.RunAttempt or dry_run)
        ├── Appends merged TraceEvents directly to <attemptDir>/events.jsonl
        ├── Broadcasts trace.event directly onto EventBus
        └── Handles non-blocking pause / unfreeze / cancel signals in-process
```

### Key Execution & Reliability Properties

- **Shared Trial Agent Pod NetNS (`trial-net-pause`)**: Before starting the Harness or ToolDock pods, each trial launches a tiny pause holder (`prismbench/model-gateway:local --pause`) that owns the trial network attachments and DNS aliases. Both the Harness container and all ephemeral ToolDock pods (eager and lazy broker-mounted) attach via `network_mode: container:<trial-net-pause>`, so `127.0.0.1` tunnels (`ssh -L`/`-D`, local servers) work transparently across tools while `model-gateway` and `netdock-proxy` keep independent network namespaces.
- **Cold-Swap vs. Hot-Freeze**:
  - **Cold-Swap** (harnesses declaring `resume_cmd` / `layer_resume_cmd`): Commits optional Mode B checkpoint image, tears down containers/networks while preserving `workspace/` and `harness-state/`, closes the active slice (`state = "paused"`, `swap_mode = "cold_swap"`), and holds zero container RAM. Resume dispatches a fresh slice (`SliceNo++`) on the same `attempt_id`.
  - **Hot-Freeze** (harnesses without `resume_cmd`): Checks container memory against `max_freeze_budget_mb`, runs `docker pause`, closes the active slice, reports `frozen_memory_mb`, and stays paused until unfreeze is requested.
- **Startup Recovery (`RecoverInterrupted`)**:
  - On `prismd` startup, `RecoverInterrupted` scans SQLite for attempts left in `running` or `grading` from a prior stop or crash, marks them `failed` with `termination_reason = "interrupted"` (closing open `attempt_slices`), and reaps leftover PrismBench-managed Docker containers/networks in parallel.
  - Because `workspace/` and `harness-state/` remain intact on disk, interrupted Docker trials can be continued directly via **Resume Failed/Cancelled** instead of restarting from turn 0.
- **Docker Concurrency Safety**: `SubnetPool` seeds its cursor randomly and refreshes active Docker CIDRs on IPAM overlap (up to 32 retries); `benchdock.EnsureImage` serializes concurrent image builds with `flock` lockfiles under `<os.TempDir()>/prism-build-locks/`.
- **Lossless SSE Reconnect (`Last-Event-ID`)**: `GET /api/v1/jobs/{id}/events` emits `id: <commit_ts_unix_nano>` exclusively on `trace.event` frames (never on `job.updated`/`trial.updated` snapshot frames) and accepts `Last-Event-ID` or `?last_event_id=` to replay missed `events.jsonl` records deduplicated by `(attempt_id, seq)`.

### Resume Failed/Cancelled vs. Full Retry

PrismBench v2 explicitly separates **in-place cold-resume** from **clean full retry**:

| Action | Endpoints | Attempt & Slice Behavior | Workspace / Session State | When to Use |
|---|---|---|---|---|
| **Resume** (paused, failed, or cancelled) | `POST /api/v1/trials/{id}/resume`<br>`POST /api/v1/jobs/{id}/resume-failed` | Reopens the **same `Attempt`** and runs the next slice (`SliceNo++`) | Continues from preserved `workspace/` + `harness-state/` (requires harness `resume_cmd` / `layer_resume_cmd` in `docker` mode) | Recovering `interrupted` / `failed` / `cancelled` trials without losing prior turns or workspace progress (`resume-failed` works both on finished jobs and while sibling trials are running) |
| **Full Retry** | `POST /api/v1/trials/{id}/retry`<br>`POST /api/v1/jobs/{id}/retry-failed` | Creates a **brand-new immutable `Attempt #N+1`** (`att_<8hex>`) | Starts cleanly from turn 0 in a fresh attempt directory; prior attempts' traces, deliverables, and observations remain intact | Re-running from scratch for a clean evaluation or retrying non-resumable harnesses / timed-out trials (`include_timeout`) |

---

## 4. Three-Layer Model Gateway Pipeline (`internal/gateway`)

The Model Gateway is factored into three strictly separated layers (see [docs/model-gateway-design.md](model-gateway-design.md) for full details):

1. **Layer A — Stateless Ingress Codecs (`ingress.go`, `codec_*.go`)**: Decodes inbound `/v1/chat/completions`, `/v1/responses`, and `/v1/messages` into canonical `Request` IR and encodes responses/SSE streams/errors back to the client wire format. Contains zero state or policy.
2. **Layer B — Protocol-Agnostic IR Middleware (`pipeline.go`, `semaphore.go`)**: Executes in fixed order:
   `BudgetGuard.PreCheck` → `ConcurrencySemaphore.Acquire` → `TraceRecorder` → `BudgetGuard.BeginTurn` → `RequestMutator` (`ToolStrip` + `PromptRewrite` + `NoticeInjector` + `FaultInjector`) → `RetryPolicy` → Layer C.
   - `ConcurrencySemaphore` separates `SetLimit(key, limit)` from strict FIFO `Acquire(ctx, key)` (keeping `ConcurrencyLanes` as a compatible facade).
   - Across Docker sidecars, Model Gateway coordinates global per-model leases against `prismd` (`/api/v1/runtime/model-leases/acquire`, `/renew`, `/release`) with exponential-backoff acquire retries, periodic `TTL/3` renewal heartbeats for long-running turns, and bounded release retries.
   - When `client_protocol == upstream_protocol` (`PassThrough`), mutations operate directly on `RawMap` and SSE frames pass through untouched so vendor-specific fields survive verbatim.
3. **Layer C — Family Egress Drivers (`egress.go`)**: Encapsulates provider-family quirks across `AnthropicDriver`, `OpenAIResponsesDriver`, and `OpenAIChatDriver` (KV-cache breakpoints / `prompt_cache_key`, reasoning/thinking blocks & signatures, usage stream options, and `max_tokens` clamping).

---

## 5. HTTP API v2 Endpoints & Compatibility

All existing v1 endpoints remain intact and backward-compatible:

| Endpoint | v2 Behavior / Addition |
|---|---|
| `POST /api/v1/trials/{id}/resume` | Resumes a paused trial, or cold-resumes a `failed`/`cancelled` trial on the same `Attempt` (`SliceNo++`) from preserved `workspace/` + `harness-state/` |
| `POST /api/v1/jobs/{id}/resume-failed` | Batch cold-resumes resumable `failed`/`cancelled` trials (optional `{"trial_ids": [...]}`), works while sibling trials are running; returns `{job, resumed_trial_ids, skipped_trial_ids}` |
| `POST /api/v1/trials/{id}/retry` | Creates a brand-new immutable `Attempt #N+1` from turn 0 while preserving prior attempt history |
| `POST /api/v1/jobs/{id}/retry-failed` | Batch creates new immutable attempts for terminal failed/cancelled (or `include_timeout` / explicit `trial_ids`) trials on a finished job; returns `{job, retried_trial_ids}` |
| `POST /api/v1/runtime/model-leases/renew` | Extends an active global model concurrency lease's TTL (`{lease_id, ttl_sec}` → `{renewed, lease_id}`) during long-running LLM turns |
| `GET /api/v1/trials/{id}/attempts` | Returns `{trial_id, active_attempt_id, items: [Attempt]}` with full immutable retry history & slices |
| `GET /api/v1/trials/{id}/traces` | Accepts `?attempt_id=<id>&after_seq=<n>&stream=...&include_raw=...&expand_refs=...` (reads `events.jsonl`, defaults to active attempt) |
| `GET /api/v1/trials/{id}/deliverables` / `observations` / `GET /previews/{trial_id}/{path}` | Accept optional `?attempt_id=<id>` (defaults to `trials.active_attempt_id`) |
| `GET /api/v1/jobs/{id}/events` | Emits `id: <unix_nano>` exclusively on `trace.event` frames; supports `Last-Event-ID` header & `?last_event_id=` replay |
| `Job` / `Trial` JSON | Additive fields: `Job.{desired_state, concurrency, abort_reason}`, `Trial.{desired_state, active_attempt_id, attempt_no}` |
| `GET /api/v1/jobs/{id}/export` / PrismTraj handoff | Exports `events.jsonl` plus compatibility split `{llm,tool,net}_trace.jsonl` synthesized on the fly (zero duplicate files on disk) |
| `GET /api/v1/system/metrics` | Cross-platform host resource telemetry (RAM, CPU, Docker container count, disk usage) for the Overview monitor |
| `GET /api/v1/assistant/figures/{id}` | Serves AI Assistant Python-sandbox generated Plotly specs (`plt_*`) and Matplotlib PNG figures (`fig_*`) |
