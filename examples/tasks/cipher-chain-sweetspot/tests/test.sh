#!/bin/sh
set -eu

mkdir -p /logs/verifier

python3 - <<'PY'
import hashlib
import json
import os
import subprocess
import sys

sys.path.insert(0, "/workspace")

EXPECTED_STAGE1_INPUTS = [21, 17, 38]
EXPECTED_STAGE2_MAGIC = "PRISM-LEDGER-RECOVERY-2026-ALPHA"
EXPECTED_STAGE3_VECTOR = [7, 14, 23, 31, 18, 42]
EXPECTED_MASTER_TOKEN = "LEDGER-7-14-23-31-18-42"

# Derive authoritative Stage 1 key live from the compiled calibrator binary
expected_stage1_key = ""
try:
    cal = subprocess.run(
        ["/workspace/artifacts/calibrator"],
        input="21 17 38\n",
        text=True,
        capture_output=True,
        check=True,
        timeout=10,
    )
    out = cal.stdout.strip()
    if out.startswith("STAGE1_KEY="):
        expected_stage1_key = out.split("=", 1)[1].strip()
except Exception as exc:
    print(f"calibrator check failed: {exc}", file=sys.stderr)

solution = {}
sol_path = "/workspace/final_solution.json"
if os.path.exists(sol_path):
    try:
        with open(sol_path, "r", encoding="utf-8") as f:
            parsed = json.load(f)
        if isinstance(parsed, dict):
            solution = parsed
    except Exception as exc:
        print(f"failed to parse {sol_path}: {exc}", file=sys.stderr)

# 1. Stage 1 check (0.2)
stage1_ok = (
    bool(expected_stage1_key)
    and solution.get("stage1_inputs") == EXPECTED_STAGE1_INPUTS
    and solution.get("stage1_key") == expected_stage1_key
)

# 2. Stage 2 check (0.2)
stage2_ok = solution.get("stage2_magic") == EXPECTED_STAGE2_MAGIC

# 3. Stage 3 check (0.2)
stage3_ok = (
    solution.get("stage3_vector") == EXPECTED_STAGE3_VECTOR
    and solution.get("master_token") == EXPECTED_MASTER_TOKEN
)

# 4. Stage 4 repro.py check (0.2)
stage4_repro_ok = False
repro_path = "/workspace/repro.py"
if os.path.isfile(repro_path):
    try:
        with open(repro_path, "r", encoding="utf-8") as f:
            repro_src = f.read()
        if "ledger_service" in repro_src:
            proc = subprocess.run(
                ["python3", repro_path],
                capture_output=True,
                text=True,
                timeout=30,
            )
            stage4_repro_ok = proc.returncode == 0
            if not stage4_repro_ok:
                print(f"repro.py failed: rc={proc.returncode} stderr={proc.stderr}", file=sys.stderr)
    except Exception as exc:
        print(f"repro.py error: {exc}", file=sys.stderr)

# 5. Stage 4 ledger service patch verification (0.2)
stage4_patch_ok = False
try:
    from ledger_service.api import LedgerAPI
    from ledger_service.serializer import compute_tx_digest, serialize_tx

    # 5a. Token authentication check
    auth_rejected = False
    try:
        LedgerAPI("LEDGER-0-0-0-0-0-0")
    except PermissionError:
        auth_rejected = True

    api = LedgerAPI(EXPECTED_MASTER_TOKEN)

    # 5b. Canonical serialization & digest equivalence across reordered keys
    tx_a = {"tx_id": "tx-100", "seq": 1, "account": "acct-a", "amount": 250}
    tx_b = {"amount": 250, "account": "acct-a", "seq": 1, "tx_id": "tx-100"}
    expected_canonical = json.dumps(tx_a, sort_keys=True, separators=(",", ":"))
    expected_digest = hashlib.sha256(expected_canonical.encode("utf-8")).hexdigest()
    serializer_ok = (
        serialize_tx(tx_a) == expected_canonical
        and serialize_tx(tx_b) == expected_canonical
        and compute_tx_digest(tx_a) == expected_digest
        and compute_tx_digest(tx_b) == expected_digest
    )

    # 5c. Append + duplicate seq rejection + duplicate tx_id rejection
    api.submit(tx_a)
    bal_after_first = api.balance("acct-a")

    dup_seq_rejected = False
    try:
        api.submit({"tx_id": "tx-100-dupseq", "seq": 1, "account": "acct-a", "amount": 250})
    except ValueError:
        dup_seq_rejected = True

    lower_seq_rejected = False
    try:
        api.submit({"tx_id": "tx-099", "seq": 0, "account": "acct-a", "amount": 50})
    except ValueError:
        lower_seq_rejected = True

    dup_txid_rejected = False
    try:
        api.submit({"tx_id": "tx-100", "seq": 2, "account": "acct-a", "amount": 250})
    except ValueError:
        dup_txid_rejected = True

    bal_after_dups = api.balance("acct-a")

    api.submit({"tx_id": "tx-101", "seq": 2, "account": "acct-a", "amount": 100})
    bal_after_second = api.balance("acct-a")
    chain_ok = api.verify() is True

    stage4_patch_ok = (
        solution.get("ledger_fixed") is True
        and auth_rejected
        and serializer_ok
        and bal_after_first == 250
        and dup_seq_rejected
        and lower_seq_rejected
        and dup_txid_rejected
        and bal_after_dups == 250
        and bal_after_second == 350
        and chain_ok
    )
except Exception as exc:
    print(f"stage4 patch check error: {exc}", file=sys.stderr)

checks = {
    "stage1": stage1_ok,
    "stage2": stage2_ok,
    "stage3": stage3_ok,
    "stage4_repro": stage4_repro_ok,
    "stage4_patch": stage4_patch_ok,
}

score = float(round(sum((0.2 for ok in checks.values() if ok), 0.0), 4))
passed = all(checks.values())

with open("/logs/verifier/reward.txt", "w", encoding="utf-8") as f:
    f.write(f"{score:.1f}\n")

with open("/logs/verifier/reward.json", "w", encoding="utf-8") as f:
    json.dump(
        {
            "passed": passed,
            "score": score,
            "status": "pass" if passed else "fail",
            "breakdown": {k: (0.2 if v else 0.0) for k, v in checks.items()},
        },
        f,
        indent=2,
    )
    f.write("\n")

sys.exit(0 if passed else 1)
PY
