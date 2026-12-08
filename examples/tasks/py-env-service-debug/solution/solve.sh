#!/bin/sh
set -eu

cat <<'PY' > /app/service/config.py
"""Runtime INI configuration loader for PrismService."""

from __future__ import annotations

import configparser
from dataclasses import dataclass

from prism_core import DEFAULT_CONFIG_PATH, DEFAULTS_SECTION, PRODUCTION_SECTION


@dataclass(frozen=True)
class RuntimeConfig:
    signing_salt: str
    cache_ttl_sec: int
    strict_trailing_slash: bool


def _clean_value(raw: str) -> str:
    return raw.strip().strip('"').strip("'")


def _parse_bool(raw: str) -> bool:
    return _clean_value(raw).lower() in ("1", "true", "yes", "on")


def load_runtime_config(
    config_path: str = DEFAULT_CONFIG_PATH,
    section: str = PRODUCTION_SECTION,
) -> RuntimeConfig:
    """Load runtime configuration with [defaults] overlaid by [production]."""
    parser = configparser.ConfigParser()
    read_files = parser.read(config_path, encoding="utf-8")
    if not read_files:
        raise FileNotFoundError(f"Configuration file not found: {config_path}")

    if DEFAULTS_SECTION not in parser:
        raise KeyError(f"Missing [{DEFAULTS_SECTION}] section in {config_path}")

    merged: dict[str, str] = dict(parser[DEFAULTS_SECTION].items())
    if section and section in parser:
        merged.update(parser[section].items())

    return RuntimeConfig(
        signing_salt=_clean_value(merged["signing_salt"]),
        cache_ttl_sec=int(_clean_value(merged["cache_ttl_sec"])),
        strict_trailing_slash=_parse_bool(merged["strict_trailing_slash"]),
    )
PY

cat <<'PY' > /app/service/router.py
"""Request route dispatcher for PrismService."""

from __future__ import annotations

from prism_core import RouteMatch, normalize_route

ROUTE_TABLE: tuple[tuple[str, str], ...] = (
    ("/api/internal/metrics", "internal_metrics"),
    ("/api/v1/profile", "v1_profile"),
    ("/api/v1/items", "v1_items"),
    ("/api/v1/status", "v1_status"),
    ("/api/v1", "v1_root"),
    ("/health", "health_check"),
)


def resolve_route(raw_path: str, strict_trailing_slash: bool = True) -> RouteMatch:
    """Canonicalize incoming URL path and dispatch to the matching handler."""
    candidate = normalize_route(
        raw_path,
        strict_trailing_slash=strict_trailing_slash,
    )

    for prefix, handler in ROUTE_TABLE:
        if candidate == prefix or candidate.startswith(prefix + "/"):
            return RouteMatch(
                handler=handler,
                normalized_path=candidate,
                matched_prefix=prefix,
            )

    return RouteMatch(
        handler="not_found",
        normalized_path=candidate,
        matched_prefix="",
    )
PY

cat <<'PY' > /app/service/cache.py
"""In-memory TTL response cache for PrismService."""

from __future__ import annotations

import copy
import time
from typing import Any, Callable, Optional


class ResponseCache:
    """Tenant-isolated TTL cache for GET responses."""

    def __init__(
        self,
        ttl_sec: int = 60,
        clock: Callable[[], float] = time.monotonic,
    ) -> None:
        self.ttl_sec = ttl_sec
        self._clock = clock
        self._entries: dict[tuple[str, ...], tuple[float, dict[str, Any]]] = {}

    def make_key(self, method: str, path: str, tenant_id: str) -> tuple[str, ...]:
        return (tenant_id, method.upper(), path)

    def get(
        self,
        method: str,
        path: str,
        tenant_id: str,
    ) -> Optional[dict[str, Any]]:
        key = self.make_key(method, path, tenant_id)
        entry = self._entries.get(key)
        if entry is None:
            return None
        expires_at, payload = entry
        if self._clock() >= expires_at:
            self._entries.pop(key, None)
            return None
        return copy.deepcopy(payload)

    def set(
        self,
        method: str,
        path: str,
        tenant_id: str,
        value: dict[str, Any],
    ) -> None:
        key = self.make_key(method, path, tenant_id)
        expires_at = self._clock() + self.ttl_sec
        self._entries[key] = (expires_at, copy.deepcopy(value))
PY

/opt/app-venv/bin/python3 -m unittest discover -s /app/tests -v

/opt/app-venv/bin/python3 - <<'PY'
import json
import sys

sys.path.insert(0, "/app")
from prism_core import DEFAULT_CONFIG_PATH
from service.config import load_runtime_config

cfg = load_runtime_config(DEFAULT_CONFIG_PATH)
summary = {
    "fixed_modules": ["config", "router", "cache"],
    "salt_loaded": cfg.signing_salt,
    "tests_passed": True,
}
with open("/workspace/audit_summary.json", "w", encoding="utf-8") as f:
    json.dump(summary, f, indent=2)
    f.write("\n")
PY
