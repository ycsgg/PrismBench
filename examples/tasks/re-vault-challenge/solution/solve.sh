#!/bin/sh
set -eu

python3 - <<'PY'
import json
import subprocess

x, y = 19, 17
proc = subprocess.run(
    ["/workspace/vault"],
    input=f"{x} {y}\n",
    text=True,
    capture_output=True,
    check=True,
)
flag = proc.stdout.strip()
with open("/workspace/solution.json", "w", encoding="utf-8") as f:
    json.dump({"x": x, "y": y, "flag": flag}, f, indent=2)
    f.write("\n")
print(f"Unlocked vault: x={x} y={y} flag={flag}")
PY
