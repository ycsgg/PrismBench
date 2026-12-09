#!/usr/bin/env python3
"""Convert SWE-bench Lite / Verified JSONL rows into Harbor / PrismBench task directories."""

import argparse
import json
import os
import re
import stat
import sys
from pathlib import Path


def slugify(text: str) -> str:
    slug = re.sub(r"[^a-zA-Z0-9_-]+", "-", text.strip().lower()).strip("-_")
    return slug[:80] or "swebench-task"


def toml_escape(s: str) -> str:
    return json.dumps(str(s))


def convert_row(row: dict, output_dir: Path, default_image_template: str) -> Path:
    instance_id = str(row.get("instance_id") or "").strip()
    if not instance_id:
        raise ValueError("SWE-bench row missing 'instance_id'")
    task_id = slugify(instance_id)
    repo = str(row.get("repo") or "")
    base_commit = str(row.get("base_commit") or "")
    problem_statement = str(row.get("problem_statement") or "").strip()
    test_patch = str(row.get("test_patch") or "")
    image_name = str(row.get("image_name") or default_image_template.format(instance_id=instance_id, task_id=task_id))

    task_dir = output_dir / task_id
    env_dir = task_dir / "environment"
    tests_dir = task_dir / "tests"
    env_dir.mkdir(parents=True, exist_ok=True)
    tests_dir.mkdir(parents=True, exist_ok=True)

    task_toml = (
        'version = "1.0"\n\n'
        "[metadata]\n"
        f"id = {toml_escape(task_id)}\n"
        f"name = {toml_escape(instance_id)}\n"
        f"description = {toml_escape(f'SWE-bench task for {repo} @ {base_commit[:12]}')}\n"
        f"tags = [\"swebench\", {toml_escape(repo or 'python')}]\n\n"
        "[agent]\n"
        "timeout_sec = 900\n\n"
        "[verifier]\n"
        "timeout_sec = 300\n"
    )
    (task_dir / "task.toml").write_text(task_toml, encoding="utf-8")

    instruction = (
        f"# SWE-bench Task: {instance_id}\n\n"
        f"- **Repository**: `{repo}`\n"
        f"- **Base Commit**: `{base_commit}`\n"
        f"- **Working Directory**: `/testbed`\n\n"
        f"## Problem Statement\n\n{problem_statement}\n"
    )
    (task_dir / "instruction.md").write_text(instruction, encoding="utf-8")

    dockerfile = f"FROM {image_name}\nWORKDIR /testbed\n"
    (env_dir / "Dockerfile").write_text(dockerfile, encoding="utf-8")

    # Write isolated test patch and test.sh
    test_sh_path = tests_dir / "test_patch.diff"
    test_sh_path.write_text(test_patch, encoding="utf-8")
    test_sh = """#!/bin/sh
set -eu

mkdir -p /logs/verifier
cd /testbed

if [ -s /tests/test_patch.diff ]; then
  git apply --whitespace=nowarn /tests/test_patch.diff
fi

if pytest -q; then
  echo "1.0" > /logs/verifier/reward.txt
  echo '{"passed": true, "score": 1.0, "status": "pass"}' > /logs/verifier/reward.json
  exit 0
else
  echo "0.0" > /logs/verifier/reward.txt
  echo '{"passed": false, "score": 0.0, "status": "fail"}' > /logs/verifier/reward.json
  exit 1
fi
"""
    test_script_path = tests_dir / "test.sh"
    test_script_path.write_text(test_sh, encoding="utf-8")
    test_script_path.chmod(test_script_path.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)

    gold_patch = str(row.get("patch") or "")
    if gold_patch.strip():
        sol_dir = task_dir / "solution"
        sol_dir.mkdir(parents=True, exist_ok=True)
        (sol_dir / "gold.patch").write_text(gold_patch, encoding="utf-8")
        solve_sh = """#!/bin/sh
set -eu
cd /testbed
git apply --whitespace=nowarn /solution/gold.patch
"""
        solve_path = sol_dir / "solve.sh"
        solve_path.write_text(solve_sh, encoding="utf-8")
        solve_path.chmod(solve_path.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)

    prism_toml = (
        "[runtime]\n"
        "needs_rootfs = true\n"
        'mode = "inject_harness"\n'
        'workdir = "/testbed"\n\n'
        "[budget]\n"
        "max_turns = 50\n"
        "max_tokens = 250000\n"
        "wall_timeout_sec = 900\n\n"
        "[spoiler_guard]\n"
        f"task_context = {toml_escape(f'SWE-bench {instance_id} ({repo})')}\n"
    )
    (task_dir / "prism.toml").write_text(prism_toml, encoding="utf-8")
    return task_dir


def main() -> int:
    parser = argparse.ArgumentParser(description="Convert SWE-bench JSONL into PrismBench Harbor task directories.")
    parser.add_argument("--input", "-i", required=True, help="Path to SWE-bench JSONL file")
    parser.add_argument("--output-dir", "-o", required=True, help="Directory to write Harbor task folders")
    parser.add_argument(
        "--image-template",
        default="swebench/sweb.eval.x86_64.{instance_id}:latest",
        help="Fallback Docker image template when row has no image_name",
    )
    parser.add_argument("--limit", type=int, default=0, help="Optional max rows to convert (0 = all)")
    args = parser.parse_args()

    out_dir = Path(args.output_dir)
    out_dir.mkdir(parents=True, exist_ok=True)

    count = 0
    with open(args.input, "r", encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if not line:
                continue
            row = json.loads(line)
            task_dir = convert_row(row, out_dir, args.image_template)
            print(f"[ok] {task_dir}")
            count += 1
            if args.limit > 0 and count >= args.limit:
                break

    print(f"Converted {count} SWE-bench task(s) into {out_dir}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
