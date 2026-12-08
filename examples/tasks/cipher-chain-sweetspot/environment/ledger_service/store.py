"""In-memory append-only store for ledger entries and account balances."""

from __future__ import annotations

import copy
from typing import Any


class LedgerStore:
    """Stores append-only ledger records and maintains account balances.

    BUG:
    1. Off-by-one sequence check (`seq < self.last_seq` instead of `seq <= self.last_seq`)
       allows duplicate sequence numbers.
    2. Does not track seen `tx_id` values, allowing duplicate transactions to double-credit
       an account balance.
    """

    def __init__(self) -> None:
        self.records: list[dict[str, Any]] = []
        self.balances: dict[str, int] = {}
        self.last_seq: int = 0

    def append(self, tx: dict[str, Any], digest: str) -> dict[str, Any]:
        tx_id = str(tx["tx_id"])
        seq = int(tx["seq"])
        account = str(tx["account"])
        amount = int(tx["amount"])

        if seq < self.last_seq:
            raise ValueError(f"Non-monotonic sequence number: {seq} < {self.last_seq}")

        self.last_seq = seq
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
