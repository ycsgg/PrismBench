# PrismBench v2 Architecture

PrismBench v2 separates **desired intent**, **control-plane reconciliation**, **per-attempt execution supervision**, and **model protocol translation** into four strictly decoupled boundaries. Every state transition is idempotent, crash-safe, and verifiable without in-memory scheduler state or cross-process database locking.

---

## 1. Desired/Actual Level-Triggered Reconciler

### Storage Model (`PRAGMA user_version = 5`)

`prismd` is the **sole SQLite writer** (`SetMaxOpenConns(1)`, `WAL`, `busy_timeout=5000`, `foreign_keys=ON`). Out-of-process `prism-shim` supervisors never open SQLite, eliminating cross-process `SQLITE_BUSY` by construction.

| Table | Role | Mutable Fields |
|---|---|---|
| `jobs` | Desired job intent & static manifest | `desired_state` (`active\|paused\|cancelled`), `concurrency` (`0` = unlimited), `abort_reason` |
| `trials` | Matrix cell identity, desired intent, active pointer | `desired_state` (`run\|pause\|cancel`), `active_attempt_id` |
| `attempts` | First-class immutable per-run execution record | `state`, `slice_no`, `starting_since`, `shim_pid`, `shim_sock`, `swap_mode`, `paused_reason`, `frozen_memory_mb`, `checkpoint_image`, metrics, `last_event_seq`, `reward_json`, `termination_reason`, `error` |
| `attempt_slices` | Explicit billable execution intervals (`slc_<attempt_id>_<slice_no>`) | `started_at`, `ended_at` (`NULL` while open), `pause_reason`, `swap_mode` |

- **No stored job counters or mutable job status**: `ProjectJob` and `ProjectTrial` (`internal/store/projections.go`) derive job `status`, trial counters (`completed_trials`, `passed_trials`, `failed_trials`, `evaluated_trials`, `binary_trials`), token/cost totals, `started_at`/`finished_at`, and `duration_ms` deterministically from `jobs` + active `attempts` + `attempt_slices` + `reward_json`.
- **Clean v1 → v2 migration**: When opening a legacy v1 SQLite database (`0 < user_version < 5`), `prismd` recreates the execution tables (`jobs`, `trials`, `attempts`, `attempt_slices`, `deliverables`, `observations`, `comparisons`) at `user_version = 5` while preserving `assets`, `benchmark_groups`, `assistant_sessions`, and `assistant_messages`.

### Single-Loop Level-Triggered Reconciliation (`internal/reconciler`)

HTTP handlers (`pause`, `resume`, `cancel`, `retry`, `PATCH /concurrency`) perform a single atomic SQLite intent write and call `reconciler.Poke()`. One `Reconciler.Run(ctx)` goroutine converges actual state to desired state on each pass:

1. **Parallel Probe & Event Ingestion (bounded fan-out, cap 16)**: Reads new lines from each active attempt's `events.jsonl`, emits `trace.event` onto `EventBus`, and calls `executor.Status(ctx, handle)` (500ms UDS timeout). Commits state/slice/metric updates serially to SQLite. Dead shims (`ErrShimDead`) are reaped asynchronously without blocking the loop.
2. **Job Budget Enforcement**: If an `active` job exceeds `job_budget`, `AbortJob` flips `jobs.desired_state = 'cancelled'` with `abort_reason`.
3. **Effective Desired Mode**: Computes per-trial target (`ModeCancel` > `ModePause` > `ModeRun`) from `(job.desired_state, trial.desired_state)`.
4. **Control & Time-Slice Preemption**: Sends non-blocking `POST /control` (`202 Accepted`) for pauses, cancellations, and expired time slices. `AttemptStatus.desired_mode` reports each shim's authoritative control target (`run` / `pause` / `cancel`) directly, eliminating in-memory Reconciler transition caches (such as pending-unfreeze or pausing-job maps). When `preemption.max_paused_memory_mb > 0`, pause initiation is serialized per job by checking active shims with `desired_mode == "pause"` until `Status()` reports actual `frozen_memory_mb`, preventing concurrent hot-freeze budget overshoots.
5. **Auto-Retry Errors**: When all trials of an `active` job are terminal and `auto_retry_errors` is enabled, inserts new `auto_retry` attempts for failed trials under `max_error_retries`.
6. **Fair Dispatch & Unfreeze**: Sorts runnable trials by `lastSliceEndedAt ASC NULLS FIRST, id ASC` (deterministic round-robin surviving restarts with zero in-memory queues) and dispatches or unfreezes up to `job.concurrency`.
7. **Diff Publication**: Publishes `trial.updated` and `job.updated` SSE events only when projections change.

---

## 2. Immutable `Attempt` + `AttemptSlice` Model & Disk Layout

Every trial execution (initial run, manual retry, auto-retry, or archive import) creates a brand-new `Attempt` row (`att_<8hex>`, `attempt_no = 1, 2, 3, ...`) and updates `trials.active_attempt_id`. Retrying a terminal trial never mutates or deletes prior attempts' traces, deliverables, or observations:

```text
<runsDir>/<job_id>/attempts/<attempt_id>/
├── spec.json               # Self-contained immutable AttemptSpec (written atomically before spawn)
├── state.<slice_no>.json   # Per-slice immutable atomic status/slice/reward snapshot persisted by prism-shim
├── events.jsonl            # Single unified flat TraceEvent stream (monotonic seq, attempt_id, UTC commit ts)
├── shim.log                # Detached prism-shim stdout/stderr (never piped to prismd)
├── reward.json             # Materialized reward snapshot
├── deliverables/           # Archived deliverables scoped to this attempt_id
├── workspace/              # Bind-mounted /workspace (preserved across cold-swap slices)
├── harness-state/          # Bind-mounted /run/prism-harness-home (preserved across cold-swap slices)
└── raw/slice_<N>/          # Ephemeral sidecar logs, merged into events.jsonl and pruned on slice close
```

- **Flat `events.jsonl`**: Stores `domain.TraceEvent` lines directly (`seq` monotonically increasing across all streams `llm`/`tool`/`net` within the attempt, `attempt_id`, UTC commit `ts`). Across cold-swap slices, `prism-shim` remaps sidecar-local `system_ref_seq`, `tools_ref_seq`, and `messages_prefix_ref.seq` onto the unified `seq` space so lossless O(N) request reconstruction works seamlessly across pauses.
- **Exact Billable Duration**: `duration_ms = SUM(COALESCE(ended_at, now) - started_at)` across `attempt_slices` (open slice ticks live only while `state == 'running'`).
- **Active-Attempt Filtering**: `deliverables` and `observations` carry `attempt_id`. Default job/trial queries filter to `trials.active_attempt_id`, while historical attempts remain queryable via `?attempt_id=<id>`.

---

## 3. Decoupled `prism-shim` Supervisor & Zero-Downtime Restarts

`cmd/prism-shim` replaces in-process trial execution (`internal/execution` is removed in v2). Each running or hot-frozen Docker attempt is owned by a detached `prism-shim` process (`SysProcAttr{Setsid: true}`):

```text
prismd (Reconciler)
  │  1. ClaimAttemptStarting (increments slice_no, persists shim_sock & starting_since)
  │  2. Write <attemptDir>/spec.json atomically
  │  3. Spawn detached: prism-shim --spec spec.json --sock /tmp/ps-<hash8>/<attempt_id>.sock
  │  4. Poll GET /status & send POST /control {mode: run|pause|cancel} over UDS
  ▼
prism-shim (per-attempt supervisor, zero SQLite access)
  ├── Binds UDS (~2ms) before Docker setup (supports cancel during image builds)
  ├── Runs runtime.RunAttempt (BenchDock, Model Gateway, NetDock, ToolDock, Harness, Grader)
  ├── Merges raw/slice_<N>/* into <attemptDir>/events.jsonl (sole writer)
  └── Persists <attemptDir>/state.<slice_no>.json atomically on every state/slice change & exit
```

### Key Reliability Properties

- **UDS Path Length Safety**: Sockets live under `/tmp/ps-<sha256(absDataDir)[:8]>/<attempt_id>.sock` (34 bytes total), staying well under macOS's 104-byte Unix socket path limit while isolating concurrent `dataDir` instances.
- **Per-Slice Immutable State & Boot Grace**: `ClaimAttemptStarting` increments `slice_no` and sets `starting_since`. Each slice writes its own immutable `<attemptDir>/state.<slice_no>.json` (never clobbering or racing with a prior slice's state file). `Status()` validates `(resp.AttemptID == handle.AttemptID && resp.SliceNo == handle.SliceNo)` against both UDS `GET /status` (including authoritative `desired_mode`) and `state.<slice_no>.json`, and honors a 10s startup grace window before classifying a silent process as `ErrShimDead`.
- **Cold-Swap vs. Hot-Freeze**:
  - **Cold-Swap** (harnesses with `resume_cmd`): Commits optional Mode B checkpoint image, tears down containers/networks (retaining `workspace/` and `harness-state/`), writes `state.<slice_no>.json (state="paused", swap_mode="cold_swap")`, and exits `0` (zero RAM held). Resume spawns a fresh `prism-shim` for the same `attempt_id` with `Resume: true, SliceNo: N+1`.
  - **Hot-Freeze** (harnesses without `resume_cmd`): Verifies container memory against `max_freeze_budget_mb`, runs `docker pause`, closes the active slice, and stays alive reporting `frozen_memory_mb` and `desired_mode` until `POST /control {mode: "run"}` unfreezes it.
- **Cancel During Grading**: `POST /control {mode: "cancel"}` is strictly non-blocking (<5ms, `202 Accepted`) and cancels a dedicated `gradeCtx` so active grader containers are torn down cleanly.
- **Cross-Process Docker Safety**: `SubnetPool` seeds its cursor randomly and refreshes active Docker CIDRs on IPAM overlap (up to 32 retries); `benchdock.EnsureImage` guards concurrent builds across shims with `flock` lockfiles under `<os.TempDir()>/prism-build-locks/`.
- **True Zero-Downtime `prismd` Restart**: Because `prism-shim` runs detached and persists `events.jsonl` + per-slice `state.<slice_no>.json`, `prismd` requires **no** `DetachForReload`, `AdoptDetachedJobs`, or `RecoverInterruptedRuns`. Stopping or restarting `prismd` (`POST /api/v1/system/reload-exit` or even `SIGKILL`) leaves running shims untouched; the next `prismd` process immediately reconciles live shims (reading authoritative `desired_mode` directly from `GET /status`) and adopts any attempts that completed while `prismd` was offline.
- **Lossless SSE Reconnect (`Last-Event-ID`)**: `GET /api/v1/jobs/{id}/events` emits `id: <commit_ts_unix_nano>` on `trace.event` frames (omitting `id:` on `job.updated`/`trial.updated` snapshot frames) and accepts `Last-Event-ID` or `?last_event_id=` to replay missed `events.jsonl` records deduplicated by `(attempt_id, seq)`.

### `prism-shim` Binary Discovery

When dispatching `docker` mode attempts, `prismd` locates `prism-shim` in order:
1. `--shim-bin` CLI flag or `PRISM_SHIM_BIN` environment variable
2. Sibling binary next to the running `prismd` executable (`<dir(os.Executable())>/prism-shim`)
3. `prism-shim` on `PATH` (`exec.LookPath`)

---

## 4. Three-Layer Model Gateway Pipeline (`internal/gateway`)

The Model Gateway is factored into three strictly separated layers (see [docs/model-gateway-design.md](model-gateway-design.md) for full details):

1. **Layer A — Stateless Ingress Codecs (`ingress.go`, `codec_*.go`)**: Decodes inbound `/v1/chat/completions`, `/v1/responses`, and `/v1/messages` into canonical `Request` IR and encodes responses/SSE streams/errors back to the client wire format. Contains zero state or policy.
2. **Layer B — Protocol-Agnostic IR Middleware (`pipeline.go`, `semaphore.go`)**: Executes in fixed order:
   `BudgetGuard.PreCheck` → `ConcurrencySemaphore.Acquire` → `TraceRecorder` → `BudgetGuard.BeginTurn` → `RequestMutator` (`ToolStrip` + `PromptRewrite` + `NoticeInjector` + `FaultInjector`) → `RetryPolicy` → Layer C.
   - `ConcurrencySemaphore` separates `SetLimit(key, limit)` from strict FIFO `Acquire(ctx, key)` (keeping `ConcurrencyLanes` as a compatible facade).
   - When `client_protocol == upstream_protocol` (`PassThrough`), mutations operate directly on `RawMap` and SSE frames pass through untouched so vendor-specific fields survive verbatim.
3. **Layer C — Family Egress Drivers (`egress.go`)**: Encapsulates provider-family quirks across `AnthropicDriver`, `OpenAIResponsesDriver`, and `OpenAIChatDriver` (KV-cache breakpoints / `prompt_cache_key`, reasoning/thinking blocks & signatures, usage stream options, and `max_tokens` clamping).

---

## 5. HTTP API v2 Additions & Compatibility

All existing v1 endpoints remain intact and backward-compatible:

| Endpoint | v2 Addition |
|---|---|
| `GET /api/v1/trials/{id}/attempts` | Returns `{trial_id, active_attempt_id, items: [Attempt]}` with full immutable retry history & slices |
| `GET /api/v1/trials/{id}/traces` | Accepts `?attempt_id=<id>&after_seq=<n>&stream=...&include_raw=...&expand_refs=...` (reads `events.jsonl`, defaults to active attempt) |
| `GET /api/v1/trials/{id}/deliverables` / `observations` / `GET /previews/{trial_id}/{path}` | Accept optional `?attempt_id=<id>` (defaults to `trials.active_attempt_id`) |
| `GET /api/v1/jobs/{id}/events` | Emits `id: <unix_nano>` on `trace.event` frames; supports `Last-Event-ID` header & `?last_event_id=` replay |
| `Job` / `Trial` JSON | Additive fields: `Job.{desired_state, concurrency, abort_reason}`, `Trial.{desired_state, active_attempt_id, attempt_no}` |
| `GET /api/v1/jobs/{id}/export` / PrismTraj handoff | Exports `events.jsonl` plus compatibility split `{llm,tool,net}_trace.jsonl` synthesized on the fly (zero duplicate files on disk) |
