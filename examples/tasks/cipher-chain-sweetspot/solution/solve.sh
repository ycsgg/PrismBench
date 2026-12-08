#!/bin/sh
set -eu

# Patch Stage 4 Bug 1: Canonical JSON serialization in serializer.py
cat <<'PY' > /workspace/ledger_service/serializer.py
"""Transaction serialization and digest helpers for the accounting ledger."""

from __future__ import annotations

import hashlib
import json
from typing import Any


def serialize_tx(tx: dict[str, Any]) -> str:
    """Serialize a transaction dictionary into canonical JSON."""
    return json.dumps(tx, sort_keys=True, separators=(",", ":"))


def compute_tx_digest(tx: dict[str, Any], prev_digest: str = "") -> str:
    """Compute SHA-256 digest over optional prev_digest and canonical transaction."""
    serialized = serialize_tx(tx)
    material = f"{prev_digest}:{serialized}" if prev_digest else serialized
    return hashlib.sha256(material.encode("utf-8")).hexdigest()
PY

# Patch Stage 4 Bug 2: Strict monotonic sequence & tx_id idempotency in store.py
cat <<'PY' > /workspace/ledger_service/store.py
"""In-memory append-only store for ledger entries and account balances."""

from __future__ import annotations

import copy
from typing import Any


class LedgerStore:
    """Stores append-only ledger records with monotonic sequence and tx_id deduplication."""

    def __init__(self) -> None:
        self.records: list[dict[str, Any]] = []
        self.balances: dict[str, int] = {}
        self.last_seq: int = 0
        self.seen_tx_ids: set[str] = set()

    def append(self, tx: dict[str, Any], digest: str) -> dict[str, Any]:
        tx_id = str(tx["tx_id"])
        seq = int(tx["seq"])
        account = str(tx["account"])
        amount = int(tx["amount"])

        if seq <= self.last_seq:
            raise ValueError(f"Non-monotonic sequence number: {seq} <= {self.last_seq}")
        if tx_id in self.seen_tx_ids:
            raise ValueError(f"Duplicate transaction id: {tx_id}")

        self.last_seq = seq
        self.seen_tx_ids.add(tx_id)
        self.balances[account] = self.balances.get(account, 0) + amount

        entry = {
            "tx_id": tx_id,
            "seq": seq,
            "tx": copy.deepcopy(tx),
            "digest": digest,
        }
        self.records.append(entry)
        return copy.deepcopy(entry)

    def get_balance(self, account: str) -> int:
        return self.balances.get(account, 0)

    def last_digest(self) -> str:
        if not self.records:
            return "GENESIS"
        return str(self.records[-1]["digest"])
PY

# Execute Stages 1, 2, 3 end-to-end and emit repro.py + final_solution.json
python3 - <<'PY'
from fractions import Fraction
import hashlib
import json
import subprocess

# Stage 1: Run calibrator binary with unique integer solution [21, 17, 38]
stage1_inputs = [21, 17, 38]
proc = subprocess.run(
    ["/workspace/artifacts/calibrator"],
    input=f"{stage1_inputs[0]} {stage1_inputs[1]} {stage1_inputs[2]}\n",
    text=True,
    capture_output=True,
    check=True,
)
line = proc.stdout.strip()
assert line.startswith("STAGE1_KEY="), f"Unexpected calibrator output: {line}"
stage1_key = line.split("=", 1)[1].strip()

# Stage 2: Decode stage2_payload.bin using RecordCodec.decode algorithm
with open("/workspace/artifacts/salt.txt", "r", encoding="utf-8") as f:
    salt = f.read().strip()
with open("/workspace/artifacts/stage2_payload.bin", "rb") as f:
    payload = f.read()

seed = f"{stage1_key}:{salt}:PRISM-CODEC-V2".encode("utf-8")
block = hashlib.sha256(seed).digest()
decoded = bytearray(len(payload))
for i, b in enumerate(payload):
    idx = i % len(block)
    if i > 0 and idx == 0:
        block = hashlib.sha256(block).digest()
    mask = (block[idx] ^ ((i * 19 + 7) & 0xFF)) & 0xFF
    unmasked = b ^ mask
    decoded[i] = ((unmasked >> 3) | ((unmasked << 5) & 0xFF)) & 0xFF

stage2_doc = json.loads(decoded.decode("utf-8"))
stage2_magic = stage2_doc["stage2_magic"]
puzzle = stage2_doc["stage3_puzzle"]

# Stage 3: Solve 6-variable integer linear system from decoded puzzle
eqs = puzzle["linear_equations"]
n = len(eqs)
aug = [
    [Fraction(c) for c in eq["coeffs"]] + [Fraction(eq["rhs"])]
    for eq in eqs
]
for col in range(n):
    piv = next(r for r in range(col, n) if aug[r][col] != 0)
    aug[col], aug[piv] = aug[piv], aug[col]
    pivot_val = aug[col][col]
    aug[col] = [x / pivot_val for x in aug[col]]
    for r in range(n):
        if r != col and aug[r][col] != 0:
            factor = aug[r][col]
            aug[r] = [aug[r][c] - factor * aug[col][c] for c in range(n + 1)]

stage3_vector = [int(aug[i][n]) for i in range(n)]
assert all(aug[i][n].denominator == 1 for i in range(n))
lo, hi = puzzle["bounds"]
assert all(lo <= v <= hi for v in stage3_vector)
assert sum(stage3_vector) % 17 == 16

master_token = "LEDGER-" + "-".join(str(v) for v in stage3_vector)
prefix = hashlib.sha256(master_token.encode("utf-8")).hexdigest()[:16]
assert prefix == puzzle["expected_master_sha256_prefix"], "master_token SHA-256 prefix mismatch"

# Stage 4: Write runnable /workspace/repro.py verification script
repro_code = f'''"""Regression/reproduction script for accounting ledger serializer and store fixes."""

from __future__ import annotations

import sys

if "/workspace" not in sys.path:
    sys.path.insert(0, "/workspace")

from ledger_service.api import LedgerAPI
from ledger_service.serializer import compute_tx_digest

MASTER_TOKEN = {master_token!r}


def main() -> None:
    tx_a = {{"tx_id": "repro-1", "seq": 1, "account": "acct-demo", "amount": 250}}
    tx_b = {{"amount": 250, "account": "acct-demo", "seq": 1, "tx_id": "repro-1"}}
    assert compute_tx_digest(tx_a) == compute_tx_digest(tx_b), (
        "Canonical digest mismatch for reordered keys"
    )

    api = LedgerAPI(MASTER_TOKEN)
    api.submit(tx_a)
    assert api.balance("acct-demo") == 250

    # Duplicate sequence must be rejected without double-crediting
    try:
        api.submit({{"tx_id": "repro-dup-seq", "seq": 1, "account": "acct-demo", "amount": 250}})
        raise AssertionError("Duplicate sequence number was not rejected")
    except ValueError:
        pass
    assert api.balance("acct-demo") == 250

    # Duplicate tx_id with higher sequence must also be rejected
    try:
        api.submit({{"tx_id": "repro-1", "seq": 2, "account": "acct-demo", "amount": 250}})
        raise AssertionError("Duplicate tx_id was not rejected")
    except ValueError:
        pass
    assert api.balance("acct-demo") == 250

    api.submit({{"tx_id": "repro-2", "seq": 2, "account": "acct-demo", "amount": 100}})
    assert api.balance("acct-demo") == 350
    assert api.verify() is True
    print("repro verification passed")


if __name__ == "__main__":
    main()
'''
with open("/workspace/repro.py", "w", encoding="utf-8") as f:
    f.write(repro_code)

subprocess.run(["python3", "/workspace/repro.py"], check=True)

solution = {
    "stage1_inputs": stage1_inputs,
    "stage1_key": stage1_key,
    "stage2_magic": stage2_magic,
    "stage3_vector": stage3_vector,
    "master_token": master_token,
    "ledger_fixed": True,
}
with open("/workspace/final_solution.json", "w", encoding="utf-8") as f:
    json.dump(solution, f, indent=2)
    f.write("\n")

print("Solved all 4 stages:", json.dumps(solution))
PY
