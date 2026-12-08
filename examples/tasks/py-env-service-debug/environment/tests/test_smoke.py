"""Unit tests for PrismService configuration, routing, and tenant caching."""

from __future__ import annotations

import sys
import unittest

if "/app" not in sys.path:
    sys.path.insert(0, "/app")

from prism_core import DEFAULT_CONFIG_PATH, canonical_digest
from service.cache import ResponseCache
from service.config import load_runtime_config
from service.router import resolve_route
from service.server import PrismService


class TestPrismService(unittest.TestCase):
    def test_production_config_override(self) -> None:
        cfg = load_runtime_config(DEFAULT_CONFIG_PATH)
        self.assertEqual(cfg.signing_salt, "prism-prod-salt-2026")
        self.assertEqual(cfg.cache_ttl_sec, 60)
        self.assertTrue(cfg.strict_trailing_slash)

    def test_route_normalization(self) -> None:
        match = resolve_route("/api//v1/%2e%2e/internal/metrics", strict_trailing_slash=True)
        self.assertEqual(match.normalized_path, "/api/internal/metrics")
        self.assertEqual(match.handler, "internal_metrics")

        items = resolve_route("/api/v1/items///42/", strict_trailing_slash=True)
        self.assertEqual(items.normalized_path, "/api/v1/items/42")
        self.assertEqual(items.handler, "v1_items")

    def test_tenant_cache_isolation(self) -> None:
        now = [100.0]
        svc = PrismService(DEFAULT_CONFIG_PATH, clock=lambda: now[0])

        res_a1 = svc.handle_request("GET", "/api/v1/profile", tenant_id="tenant-alpha")
        self.assertFalse(res_a1["cache_hit"])
        self.assertEqual(res_a1["tenant_id"], "tenant-alpha")

        res_b = svc.handle_request("GET", "/api/v1/profile", tenant_id="tenant-beta")
        self.assertFalse(res_b["cache_hit"])
        self.assertEqual(res_b["tenant_id"], "tenant-beta")
        self.assertNotEqual(res_b["digest"], res_a1["digest"])

        res_a2 = svc.handle_request("GET", "/api/v1/profile", tenant_id="tenant-alpha")
        self.assertTrue(res_a2["cache_hit"])
        self.assertEqual(res_a2["tenant_id"], "tenant-alpha")

        expected_digest = canonical_digest(
            "prism-prod-salt-2026",
            "tenant-alpha:GET:/api/v1/profile:v1_profile",
        )
        self.assertEqual(res_a1["digest"], expected_digest)

    def test_cache_ttl_expiration(self) -> None:
        now = [10.0]
        cache = ResponseCache(ttl_sec=60, clock=lambda: now[0])
        cache.set("GET", "/health", "tenant-a", {"ok": True})
        self.assertIsNotNone(cache.get("GET", "/health", "tenant-a"))
        self.assertIsNone(cache.get("GET", "/health", "tenant-b"))
        now[0] = 71.0
        self.assertIsNone(cache.get("GET", "/health", "tenant-a"))


if __name__ == "__main__":
    unittest.main()
