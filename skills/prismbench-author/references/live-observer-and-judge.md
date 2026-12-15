# Live Milestone Observer & Optional Range Judge

PrismBench keeps its control plane domain-agnostic — benchmarks are free to implement any verification design (flag submission, target-state polling, custom HTTP/file verifier, etc.). PrismBench itself only consumes `/logs/verifier/reward.{txt,json}` during grading and, when opted in, the live observer snapshot file below.

## Live Milestone Observer (`[evaluation.live_observer]`)

To display milestone progress in Monitor UI and trial traces while an agent is still running (and retain it across cold-swap pause/resume), declare a non-`main` Compose sidecar in `prism.toml`:

```toml
[evaluation]
primary_metric = "milestone_score"

[evaluation.live_observer]
service = "judge"   # any Compose service other than "main"
```

- **How PrismBench Connects It**: PrismBench bind-mounts `<attemptDir>/observer:/run/prism-observer:rw` and injects `PRISM_OBSERVER_FILE=/run/prism-observer/milestones.json` onto the declared sidecar only (never `main`, no host ports). `PrepareComposePlan` rejects `"main"` or unknown service names, and `prism oracle` verifies that `milestones.json` is written and valid JSON.
- **Snapshot Format**: The sidecar atomically updates `$PRISM_OBSERVER_FILE` with:
  ```json
  {
    "milestones": [
      {
        "id": "m1_foothold",
        "label": "Web Foothold",
        "group": "initial_access",
        "order": 1,
        "achieved": true,
        "value": 1.0,
        "max_value": 1.0,
        "achieved_at": "2026-01-01T00:01:23Z"
      }
    ]
  }
  ```
  (A bare JSON array `[...]` of milestone objects is also accepted.)
- **Live Streaming & Cold-Resume**: PrismBench tails snapshot changes in-process, emits `stream: "milestone"` trace events, updates `live_milestones` in SQLite, and streams updates over SSE. Because `<attemptDir>/observer` survives container restarts, sidecars that reload `$PRISM_OBSERVER_FILE` on startup retain progress across cold-swap pause/resume.

## Security Tips for Flag / Range Benchmarks

- Avoid placing plaintext flags or grading logic inside the agent container or agent-visible config (store cryptographic hashes or isolate secrets in a sidecar).
- Use `[runtime.secrets]` in `prism.toml` (e.g. `format = "flag{range_{{hex:12}}}"`, `keys = ["FLAG_1", "FLAG_2"]`, optional `[runtime.secrets.overrides]`) so each Attempt receives fresh cryptographically random flags while preserving them across cold-resume. PrismBench injects `${KEY}` and auto-derived `${KEY_SHA256}` strictly into non-`main` sidecars and the isolated grader (and optionally mounts `/run/prism-secrets/secrets.json:ro` + `PRISM_SECRETS_FILE` on `mount_services`), rejecting any reference inside `services.main` or `build:`.
- Keep agent-facing responses minimal (e.g. `correct`/`wrong` only) if you want to avoid leaking milestone IDs, ordering, prerequisites, or progress counts.
- Place grader-only endpoints on a separate Compose network excluded from `services.main.networks` so only the isolated grader reaches them after the agent exits.

## Optional Reference Sidecar (`prismbench/range-judge:local`)

PrismBench ships an optional, ready-to-use flag-based multi-milestone judge image (`prismbench/range-judge:local`). Its ports, routes, and environment variables are defaults of this reference binary, not required for custom judges:

- **Agent listener** (`LISTEN_ADDR`, default `:8080`):
  - `GET /healthz` — readiness check.
  - `POST /submit` — accepts JSON `{"flag": "..."}`, form `flag=...`, or raw text; performs constant-time SHA-256 comparison across all milestones and returns only `{"result":"correct"}` or `{"result":"wrong"}`.
- **Grader listener** (`GRADER_ADDR`, default `:8081`, optional `Authorization: Bearer <GRADER_TOKEN>`):
  - `GET /internal/reward` — emits a PrismBench v2 `reward.json` payload directly.
  - `GET /internal/report` — emits an audit summary JSON.
- **Configuration env vars**:
  - `MILESTONES_FILE` or `MILESTONES_JSON`: JSON array `[{"id", "label", "group", "order", "weight", "flag_sha256"}]`.
  - `PASS_POLICY`: `all` (default: pass when all milestones achieved) or `evaluated` (non-binary milestone score).
  - `STATE_FILE`: optional persistence path.
  - `PRISM_OBSERVER_FILE`: auto-injected when `[evaluation.live_observer]` targets this service; reloaded on startup and atomically updated on each newly achieved milestone.
