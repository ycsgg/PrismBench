"""Main request processor integrating config, routing, signing, and caching."""

from __future__ import annotations

import time
from typing import Any, Callable

from prism_core import DEFAULT_CONFIG_PATH, canonical_digest

from service.cache import ResponseCache
from service.config import RuntimeConfig, load_runtime_config
from service.router import resolve_route


class PrismService:
    def __init__(
        self,
        config_path: str = DEFAULT_CONFIG_PATH,
        clock: Callable[[], float] = time.monotonic,
    ) -> None:
        self.config: RuntimeConfig = load_runtime_config(config_path)
        self.cache = ResponseCache(ttl_sec=self.config.cache_ttl_sec, clock=clock)

    def handle_request(
        self,
        method: str,
        raw_path: str,
        tenant_id: str,
    ) -> dict[str, Any]:
        verb = method.upper()
        match = resolve_route(
            raw_path,
            strict_trailing_slash=self.config.strict_trailing_slash,
        )

        if verb == "GET":
            cached = self.cache.get(verb, match.normalized_path, tenant_id)
            if cached is not None:
                cached["cache_hit"] = True
                return cached

        status = 200 if match.handler != "not_found" else 404
        digest_input = f"{tenant_id}:{verb}:{match.normalized_path}:{match.handler}"
        response = {
            "status": status,
            "handler": match.handler,
            "path": match.normalized_path,
            "tenant_id": tenant_id,
            "digest": canonical_digest(self.config.signing_salt, digest_input),
            "cache_hit": False,
        }

        if verb == "GET" and status == 200:
            self.cache.set(verb, match.normalized_path, tenant_id, response)

        return response
