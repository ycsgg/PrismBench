"""Hash-chained accounting ledger built on serializer and store."""

from __future__ import annotations

from typing import Any

from ledger_service.serializer import compute_tx_digest
from ledger_service.store import LedgerStore


class AccountingLedger:
    def __init__(self, store: LedgerStore | None = None) -> None:
        self.store = store if store is not None else LedgerStore()

    def record_transaction(self, tx: dict[str, Any]) -> dict[str, Any]:
        for required in ("tx_id", "seq", "account", "amount"):
            if required not in tx:
                raise ValueError(f"Missing required field: {required}")
        prev = self.store.last_digest()
        digest = compute_tx_digest(tx, prev_digest=prev)
        return self.store.append(tx, digest)

    def balance_of(self, account: str) -> int:
        return self.store.get_balance(account)

    def verify_chain(self) -> bool:
        prev = "GENESIS"
        for entry in self.store.records:
            expected = compute_tx_digest(entry["tx"], prev_digest=prev)
            if entry["digest"] != expected:
                return False
            prev = expected
        return True
