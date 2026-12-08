"""In-memory TTL response cache for PrismService."""

from __future__ import annotations

import copy
import time
from typing import Any, Callable, Optional


class ResponseCache:
    """Simple TTL cache for GET responses.

    BUG: Cache keys omit tenant_id, causing cross-tenant response leakage.
    """

    def __init__(
        self,
        ttl_sec: int = 60,
        clock: Callable[[], float] = time.monotonic,
    ) -> None:
        self.ttl_sec = ttl_sec
        self._clock = clock
        self._entries: dict[tuple[str, ...], tuple[float, dict[str, Any]]] = {}

    def make_key(self, method: str, path: str, tenant_id: str) -> tuple[str, ...]:
        return (method.upper(), path)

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
