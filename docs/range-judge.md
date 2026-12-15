# Reference Range Judge (`cmd/range-judge`)

`cmd/range-judge` (packaged via [deploy/Dockerfile.range-judge](../deploy/Dockerfile.range-judge) as `prismbench/range-judge:local`) is an **optional reference sidecar** for flag-based multi-milestone benchmarks (such as pentest ranges).

Benchmarks are completely free to implement their own verification services or grading logic — PrismBench itself only consumes `/logs/verifier/reward.{txt,json}` during grading and, when `[evaluation.live_observer]` is configured, the JSON snapshot at `$PRISM_OBSERVER_FILE` (see [docs/contracts.md](contracts.md)).

## Building the Image

```bash
docker build -f deploy/Dockerfile.range-judge -t prismbench/range-judge:local .
```

## Endpoints (Reference Defaults)

Ports and route paths below are defaults of this reference binary and can be overridden via environment variables:

- **Agent listener** (`LISTEN_ADDR`, default `:8080`):
  - `GET /healthz` — readiness check (`200 ok`).
  - `POST /submit` — accepts JSON `{"flag": "..."}`, form `flag=...`, or plain text. Checks SHA-256 hashes in constant time across all configured milestones and returns only `{"result":"correct"}` or `{"result":"wrong"}` without leaking milestone IDs, order, or progress.
- **Grader listener** (`GRADER_ADDR`, default `:8081`, optional `Authorization: Bearer <GRADER_TOKEN>`):
  - `GET /internal/reward` — returns a PrismBench v2 `reward.json` payload directly (`milestone_score`, `milestones_achieved`, and `milestones[]` with `achieved_at` timestamps).
  - `GET /internal/report` — returns an audit summary (`achieved_count`, `total_count`, `attempts_total`, `milestones`).
  - In Compose topologies, attach this sidecar's grader network separately from `services.main.networks` so only the isolated grader reaches it after the agent exits.

## Configuration Environment Variables

| Variable | Description |
|---|---|
| `MILESTONES_FILE` / `MILESTONES_JSON` | JSON array of milestone entries: `[{"id", "label", "group", "order", "weight", "flag_sha256"}]`. |
| `LISTEN_ADDR` | Agent HTTP bind address (default `:8080`). |
| `GRADER_ADDR` | Grader HTTP bind address (default `:8081`). |
| `GRADER_TOKEN` | Optional Bearer token required on `/internal/reward` and `/internal/report`. |
| `PASS_POLICY` | `all` (default: `status="pass"` when all milestones achieved, else `"fail"`) or `evaluated` (non-binary milestone score). |
| `STATE_FILE` | Optional JSON file for persisting judge state across restarts. |
| `PRISM_OBSERVER_FILE` | Automatically injected by PrismBench when `[evaluation.live_observer]` targets this service; reloaded on startup for cold-resume persistence and atomically updated on each newly achieved milestone. |

## Pairing with Per-Attempt Random Flags (`[runtime.secrets]`)

To avoid static or guessable flags across stages, declare `[runtime.secrets]` in `prism.toml` and reference `${FLAG_1}` in target sidecars while passing the auto-derived `${FLAG_1_SHA256}` into `range-judge`:

```yaml
services:
  target:
    image: my-target:local
    environment:
      FLAG_1: ${FLAG_1}
  judge:
    image: prismbench/range-judge:local
    environment:
      MILESTONES_JSON: '[{"id":"m1","label":"Stage 1","order":1,"weight":1,"flag_sha256":"${FLAG_1_SHA256}"}]'
```

PrismBench automatically expands `${FLAG_1}` / `${FLAG_1_SHA256}` strictly in non-`main` sidecars, keeps secrets out of `services.main`, and preserves the generated values across cold-resume within the same Attempt.
