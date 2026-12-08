"""Authenticated API facade for the accounting ledger service."""

from __future__ import annotations

import hashlib
import hmac
from typing import Any

from ledger_service.ledger import AccountingLedger

# SHA-256 digest of the Stage 3 master_token (plaintext is never stored here)
EXPECTED_TOKEN_SHA256 = (
    "81dd288b3cfeb8ca82a9af5a4c34370cc11c1ea89454b2125c565a133599254a"
)


class LedgerAPI:
    def __init__(
        self,
        master_token: str,
        ledger: AccountingLedger | None = None,
    ) -> None:
        token_digest = hashlib.sha256(master_token.encode("utf-8")).hexdigest()
        if not hmac.compare_digest(token_digest, EXPECTED_TOKEN_SHA256):
            raise PermissionError("Invalid master_token")
        self.ledger = ledger if ledger is not None else AccountingLedger()

    def submit(self, tx: dict[str, Any]) -> dict[str, Any]:
        return self.ledger.record_transaction(tx)

    def balance(self, account: str) -> int:
        return self.ledger.balance_of(account)

    def verify(self) -> bool:
        return self.ledger.verify_chain()
