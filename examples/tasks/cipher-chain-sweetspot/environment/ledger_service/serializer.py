"""Transaction serialization and digest helpers for the accounting ledger."""

from __future__ import annotations

import hashlib
from typing import Any


def serialize_tx(tx: dict[str, Any]) -> str:
    """Serialize a transaction dictionary into a string representation.

    BUG: Uses Python's insertion-order-dependent str(tx) instead of canonical JSON
    (json.dumps(tx, sort_keys=True, separators=(",", ":"))).
    """
    return str(tx)


def compute_tx_digest(tx: dict[str, Any], prev_digest: str = "") -> str:
    """Compute SHA-256 digest over optional prev_digest and serialized transaction."""
    serialized = serialize_tx(tx)
    material = f"{prev_digest}:{serialized}" if prev_digest else serialized
    return hashlib.sha256(material.encode("utf-8")).hexdigest()
