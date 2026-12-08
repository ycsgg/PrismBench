"""Shared core primitives installed exclusively inside /opt/app-venv."""

from __future__ import annotations

import hashlib
import hmac
import posixpath
import re
from typing import NamedTuple
from urllib.parse import unquote

DEFAULT_CONFIG_PATH = "/etc/prism-svc/runtime.ini"
DEFAULTS_SECTION = "defaults"
PRODUCTION_SECTION = "production"


class RouteMatch(NamedTuple):
    handler: str
    normalized_path: str
    matched_prefix: str


def canonical_digest(secret: str, payload: str) -> str:
    """Compute a deterministic HMAC-SHA256 hex digest."""
    return hmac.new(
        secret.encode("utf-8"),
        payload.encode("utf-8"),
        hashlib.sha256,
    ).hexdigest()


def normalize_route(path: str, strict_trailing_slash: bool = True) -> str:
    """Unquote percent-encoding, collapse slashes, and resolve dot segments."""
    raw = (path or "/").split("?", 1)[0].strip()
    if not raw:
        return "/"
    decoded = unquote(raw)
    if not decoded.startswith("/"):
        decoded = "/" + decoded
    had_trailing_slash = decoded.endswith("/")
    collapsed = re.sub(r"/+", "/", decoded)
    normalized = posixpath.normpath(collapsed)
    if not normalized.startswith("/"):
        normalized = "/" + normalized
    while normalized.startswith("//"):
        normalized = normalized[1:]
    if not strict_trailing_slash and had_trailing_slash and normalized != "/":
        normalized = normalized + "/"
    return normalized
