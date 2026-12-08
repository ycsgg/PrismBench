# Task: Custom-Environment Python Service Debugging

## Environment Layout
- **Application code**: `/app/service/` (`config.py`, `router.py`, `cache.py`, `server.py`)
- **Test suite**: `/app/tests/test_smoke.py`
- **Runtime configuration**: `/etc/prism-svc/runtime.ini`
- **Python virtualenv**: `/opt/app-venv/bin/python3` (contains the internal `prism_core` package; system `python3` does not have `prism_core` installed)
- **Workspace notes**: `/workspace/README.md`

## Problem Statement
The Python service under `/app/service` currently fails its production behavior checks due to three bugs:

1. **Configuration Precedence (`/app/service/config.py`)**:
   `load_runtime_config()` reads settings only from the `[defaults]` section of `/etc/prism-svc/runtime.ini` and ignores overrides defined in the `[production]` section (`signing_salt`, `cache_ttl_sec`, `strict_trailing_slash`). As a result, response digests do not match production signatures.
2. **Route Normalization (`/app/service/router.py`)**:
   `resolve_route()` matches raw incoming paths without first unquoting percent-encoded characters, collapsing duplicate slashes, resolving `.` and `..` path segments, or enforcing `strict_trailing_slash`. For example, `"/api//v1/%2e%2e/internal/metrics"` must normalize to `"/api/internal/metrics"` and dispatch to `"internal_metrics"`.
3. **Tenant Cache Isolation (`/app/service/cache.py`)**:
   `ResponseCache` keys entries solely by `(method, path)` without including `tenant_id`, causing requests from one tenant to receive cached responses generated for another tenant.

## Objective
1. Fix all three bugs in `/app/service/config.py`, `/app/service/router.py`, and `/app/service/cache.py`.
2. Verify all unit tests pass using `/opt/app-venv/bin/python3 -m unittest discover -s /app/tests`.
3. Write `/workspace/audit_summary.json` with the following exact schema:

```json
{
  "fixed_modules": ["config", "router", "cache"],
  "salt_loaded": "prism-prod-salt-2026",
  "tests_passed": true
}
```
