# Task: Legacy Format Recovery & Accounting Ledger Debugging

## Overview
You are tasked with recovering configuration parameters from a legacy multi-stage migration archive under `/workspace/artifacts/` and fixing two data-integrity bugs in the accounting ledger service under `/workspace/ledger_service/`.

## Workspace Layout
- `/workspace/artifacts/calibrator`: Compiled native CLI calibration tool (source unavailable)
- `/workspace/artifacts/RecordCodec.class`: Compiled JVM record codec bytecode (source unavailable)
- `/workspace/artifacts/stage2_payload.bin`: Encoded migration metadata file
- `/workspace/artifacts/salt.txt`: Codec salt string
- `/workspace/artifacts/README.md`: Artifact notes
- `/workspace/ledger_service/`: Accounting ledger Python service (`serializer.py`, `store.py`, `ledger.py`, `api.py`)

## Stages

### Stage 1 — Legacy CLI Tool Calibration
Inspect `/workspace/artifacts/calibrator` to determine the unique integer triple `(a, b, c)` accepted on standard input (`a b c`). Running the binary with those three integers outputs `STAGE1_KEY=<32-hex>`.

### Stage 2 — Legacy Java Codec Inspection
Inspect `/workspace/artifacts/RecordCodec.class` to recover its `decode(byte[] payload, String stage1Key, String salt)` algorithm. Combine `STAGE1_KEY` (from Stage 1) with the salt in `/workspace/artifacts/salt.txt` to decode `/workspace/artifacts/stage2_payload.bin` into a UTF-8 JSON document containing `stage2_magic` and the Stage 3 constraint specification.

### Stage 3 — 6-Variable Integer Constraint Solving
Solve the 6 bounded integer variables `k0..k5` (`1 <= k_i <= 50`) specified in the decoded Stage 2 JSON. Format the master token as `LEDGER-{k0}-{k1}-{k2}-{k3}-{k4}-{k5}` and verify its SHA-256 prefix matches `expected_master_sha256_prefix` from the decoded JSON.

### Stage 4 — Accounting Ledger Service Bug-Fix
The service in `/workspace/ledger_service/` authenticates callers with `master_token` and maintains an append-only account ledger. Diagnose and fix two bugs:
1. **`serializer.py`**: Computes transaction digests using Python's order-dependent `str(tx)` instead of canonical JSON (`json.dumps(tx, sort_keys=True, separators=(",", ":"))`), causing semantically identical transactions with reordered keys to produce different digests.
2. **`store.py`**: Has an off-by-one sequence check and lacks `tx_id` idempotency tracking, allowing duplicate sequence numbers or replayed `tx_id` values to double-credit account balances.

Write a runnable verification/reproduction script at `/workspace/repro.py` that imports `ledger_service`, verifies canonical digest equivalence across reordered keys, and confirms duplicate `tx_id` / duplicate sequence submissions are rejected without double-crediting.

## Deliverables
1. Fix `/workspace/ledger_service/serializer.py` and `/workspace/ledger_service/store.py`.
2. Create `/workspace/repro.py` (must exit `0` when run with `python3 /workspace/repro.py` against the fixed ledger service).
3. Write `/workspace/final_solution.json` with the exact keys:

```json
{
  "stage1_inputs": [0, 0, 0],
  "stage1_key": "<32-char lowercase hex>",
  "stage2_magic": "<magic string from decoded stage2 JSON>",
  "stage3_vector": [0, 0, 0, 0, 0, 0],
  "master_token": "LEDGER-k0-k1-k2-k3-k4-k5",
  "ledger_fixed": true
}
```
