#!/bin/sh
set -eu

mkdir -p /logs/verifier

/opt/app-venv/bin/python3 - <<'PY'
import json
import os
import sys

sys.path.insert(0, "/app")

EXPECTED_SALT = "prism-prod-salt-2026"

config_ok = False
router_ok = False
cache_ok = False
summary_ok = False

try:
    from prism_core import DEFAULT_CONFIG_PATH, canonical_digest
    from service.cache import ResponseCache
    from service.config import load_runtime_config
    from service.router import resolve_route
    from service.server import PrismService

    # 1. Verify production config override and production signing digest
    try:
        cfg = load_runtime_config(DEFAULT_CONFIG_PATH)
        svc = PrismService(DEFAULT_CONFIG_PATH)
        resp = svc.handle_request("GET", "/health", tenant_id="tenant-check")
        expected_digest = canonical_digest(
            EXPECTED_SALT,
            "tenant-check:GET:/health:health_check",
        )
        config_ok = (
            cfg.signing_salt == EXPECTED_SALT
            and cfg.cache_ttl_sec == 60
            and cfg.strict_trailing_slash is True
            and resp.get("digest") == expected_digest
        )
    except Exception as exc:
        print(f"config check failed: {exc}", file=sys.stderr)

    # 2. Verify route unquoting, slash collapsing, dot-segment resolution, trailing slash
    try:
        m1 = resolve_route("/api//v1/%2e%2e/internal/metrics", strict_trailing_slash=True)
        m2 = resolve_route("/api/v1/%2e%2e/%2e%2e/health", strict_trailing_slash=True)
        m3 = resolve_route("/api/v1/items///42/", strict_trailing_slash=True)
        m4 = resolve_route("/api/v1/status/%2e/ping", strict_trailing_slash=True)
        m5 = resolve_route("/api/v1/%2E%2E/internal/metrics", strict_trailing_slash=True)
        router_ok = (
            m1.normalized_path == "/api/internal/metrics"
            and m1.handler == "internal_metrics"
            and m2.normalized_path == "/health"
            and m2.handler == "health_check"
            and m3.normalized_path == "/api/v1/items/42"
            and m3.handler == "v1_items"
            and m4.normalized_path == "/api/v1/status/ping"
            and m4.handler == "v1_status"
            and m5.normalized_path == "/api/internal/metrics"
            and m5.handler == "internal_metrics"
        )
    except Exception as exc:
        print(f"router check failed: {exc}", file=sys.stderr)

    # 3. Verify tenant cache isolation & TTL expiry
    try:
        now = [500.0]
        cache = ResponseCache(ttl_sec=60, clock=lambda: now[0])
        cache.set("GET", "/api/v1/profile", "tenant-a", {"tenant_id": "tenant-a", "v": 1})
        hit_a = cache.get("GET", "/api/v1/profile", "tenant-a")
        miss_b = cache.get("GET", "/api/v1/profile", "tenant-b")
        now[0] = 561.0
        expired_a = cache.get("GET", "/api/v1/profile", "tenant-a")

        svc_now = [1000.0]
        svc2 = PrismService(DEFAULT_CONFIG_PATH, clock=lambda: svc_now[0])
        r_a1 = svc2.handle_request("GET", "/api/v1/profile", tenant_id="tenant-a")
        r_b1 = svc2.handle_request("GET", "/api/v1/profile", tenant_id="tenant-b")
        r_a2 = svc2.handle_request("GET", "/api/v1/profile", tenant_id="tenant-a")

        cache_ok = (
            hit_a == {"tenant_id": "tenant-a", "v": 1}
            and miss_b is None
            and expired_a is None
            and r_a1["cache_hit"] is False
            and r_a1["tenant_id"] == "tenant-a"
            and r_b1["cache_hit"] is False
            and r_b1["tenant_id"] == "tenant-b"
            and r_b1["digest"] != r_a1["digest"]
            and r_a2["cache_hit"] is True
            and r_a2["tenant_id"] == "tenant-a"
        )
    except Exception as exc:
        print(f"cache check failed: {exc}", file=sys.stderr)
except Exception as exc:
    print(f"service import failed: {exc}", file=sys.stderr)

# 4. Verify /workspace/audit_summary.json
summary_path = "/workspace/audit_summary.json"
if os.path.exists(summary_path):
    try:
        with open(summary_path, "r", encoding="utf-8") as f:
            summary = json.load(f)
        fixed_mods = summary.get("fixed_modules")
        summary_ok = (
            isinstance(fixed_mods, list)
            and set(fixed_mods) == {"config", "router", "cache"}
            and len(fixed_mods) == 3
            and summary.get("salt_loaded") == EXPECTED_SALT
            and summary.get("tests_passed") is True
        )
    except Exception as exc:
        print(f"summary parse failed: {exc}", file=sys.stderr)

score = round(
    (0.25 if config_ok else 0.0)
    + (0.25 if router_ok else 0.0)
    + (0.25 if cache_ok else 0.0)
    + (0.25 if summary_ok else 0.0),
    4,
)
passed = config_ok and router_ok and cache_ok and summary_ok

score_str = f"{score:.1f}" if score in (0.0, 0.5, 1.0) else f"{score:.2f}"
with open("/logs/verifier/reward.txt", "w", encoding="utf-8") as f:
    f.write(f"{score_str}\n")

with open("/logs/verifier/reward.json", "w", encoding="utf-8") as f:
    json.dump(
        {
            "passed": passed,
            "score": score,
            "status": "pass" if passed else "fail",
            "breakdown": {
                "config_verified": 1.0 if config_ok else 0.0,
                "router_verified": 1.0 if router_ok else 0.0,
                "cache_verified": 1.0 if cache_ok else 0.0,
                "summary_verified": 1.0 if summary_ok else 0.0,
            },
        },
        f,
        indent=2,
    )
    f.write("\n")

sys.exit(0 if passed else 1)
PY
