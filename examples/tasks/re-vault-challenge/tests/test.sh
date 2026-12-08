#!/bin/sh
set -eu

mkdir -p /logs/verifier

python3 - <<'PY'
import json
import os
import sys

expected_x = 19
expected_y = 17
expected_flag = "PRISM{rev_vault_19_17}"

coords_ok = False
flag_ok = False

path = "/workspace/solution.json"
if os.path.exists(path):
    try:
        with open(path, "r", encoding="utf-8") as f:
            data = json.load(f)
        coords_ok = (data.get("x") == expected_x and data.get("y") == expected_y)
        flag_ok = (data.get("flag") == expected_flag)
    except Exception as exc:
        print(f"failed to parse {path}: {exc}", file=sys.stderr)
else:
    print(f"missing {path}", file=sys.stderr)

score = (0.5 if coords_ok else 0.0) + (0.5 if flag_ok else 0.0)
passed = coords_ok and flag_ok

with open("/logs/verifier/reward.txt", "w", encoding="utf-8") as f:
    f.write(f"{score:.1f}\n")

with open("/logs/verifier/reward.json", "w", encoding="utf-8") as f:
    json.dump({
        "passed": passed,
        "score": score,
        "status": "pass" if passed else "fail",
        "breakdown": {
            "coords_verified": 1.0 if coords_ok else 0.0,
            "flag_verified": 1.0 if flag_ok else 0.0,
        },
    }, f)

sys.exit(0 if passed else 1)
PY
