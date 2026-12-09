#!/usr/bin/env python3
"""Convert a JSONL file of subjective / UI / writing prompts into PrismBench Harbor task directories."""

import argparse
import json
import os
import re
import sys
from pathlib import Path


def slugify(text: str) -> str:
    slug = re.sub(r"[^a-zA-Z0-9_-]+", "-", text.strip().lower()).strip("-_")
    return slug[:64] or "task"


def toml_escape(s: str) -> str:
    return json.dumps(str(s))


def write_task(row: dict, idx: int, output_dir: Path, default_deliverable: str) -> Path:
    task_id = slugify(str(row.get("id") or row.get("task_id") or f"task-{idx:04d}"))
    name = str(row.get("name") or row.get("title") or task_id)
    description = str(row.get("description") or f"Converted subjective task {name}")
    tags = row.get("tags") or ["imported", "subjective"]
    if isinstance(tags, str):
        tags = [t.strip() for t in tags.split(",") if t.strip()]
    instruction = str(row.get("instruction") or row.get("prompt") or "").strip()
    if not instruction:
        raise ValueError(f"row {idx} ({task_id}) missing 'prompt' or 'instruction'")

    task_dir = output_dir / task_id
    task_dir.mkdir(parents=True, exist_ok=True)

    tags_toml = ", ".join(toml_escape(t) for t in tags)
    task_toml = (
        'version = "1.0"\n\n'
        "[metadata]\n"
        f"id = {toml_escape(task_id)}\n"
        f"name = {toml_escape(name)}\n"
        f"description = {toml_escape(description)}\n"
        f"tags = [{tags_toml}]\n\n"
        "[agent]\n"
        f"timeout_sec = {int(row.get('timeout_sec') or 300)}\n"
    )
    (task_dir / "task.toml").write_text(task_toml, encoding="utf-8")
    (task_dir / "instruction.md").write_text(instruction + "\n", encoding="utf-8")

    # Build prism.toml with [budget] and [[deliverables.items]]
    prism_parts = []
    budget = row.get("budget") or {}
    if budget:
        lines = ["[budget]"]
        for key in ("max_turns", "max_tokens", "wall_timeout_sec"):
            if key in budget and budget[key]:
                lines.append(f"{key} = {int(budget[key])}")
        if "max_cost" in budget and budget["max_cost"]:
            lines.append(f"max_cost = {float(budget['max_cost'])}")
        if "token_accounting" in budget and budget["token_accounting"]:
            lines.append(f"token_accounting = {toml_escape(budget['token_accounting'])}")
        prism_parts.append("\n".join(lines))

    deliverables = row.get("deliverables")
    if not deliverables:
        if default_deliverable == "web_preview":
            deliverables = [{"name": "preview", "kind": "web_preview", "path": "index.html", "root": "."}]
        elif default_deliverable == "markdown":
            deliverables = [{"name": "report", "kind": "markdown", "path": "output.md"}]
        else:
            deliverables = [{"name": "output", "kind": default_deliverable, "path": "output.txt"}]

    for item in deliverables:
        lines = ["[[deliverables.items]]"]
        lines.append(f"name = {toml_escape(item.get('name', 'output'))}")
        lines.append(f"kind = {toml_escape(item.get('kind', 'text'))}")
        lines.append(f"path = {toml_escape(item.get('path', 'output.txt'))}")
        if item.get("root"):
            lines.append(f"root = {toml_escape(item['root'])}")
        prism_parts.append("\n".join(lines))

    (task_dir / "prism.toml").write_text("\n\n".join(prism_parts) + "\n", encoding="utf-8")
    return task_dir


def main() -> int:
    parser = argparse.ArgumentParser(description="Convert subjective JSONL prompts into PrismBench Harbor tasks.")
    parser.add_argument("--input", "-i", required=True, help="Path to input JSONL file")
    parser.add_argument("--output-dir", "-o", required=True, help="Directory to write Harbor task folders")
    parser.add_argument(
        "--default-deliverable",
        default="markdown",
        choices=["web_preview", "markdown", "text", "code"],
        help="Default deliverable kind when not specified per row",
    )
    parser.add_argument("--limit", type=int, default=0, help="Optional max rows to convert (0 = all)")
    args = parser.parse_args()

    out_dir = Path(args.output_dir)
    out_dir.mkdir(parents=True, exist_ok=True)

    count = 0
    with open(args.input, "r", encoding="utf-8") as f:
        for idx, line in enumerate(f, start=1):
            line = line.strip()
            if not line:
                continue
            row = json.loads(line)
            task_dir = write_task(row, idx, out_dir, args.default_deliverable)
            print(f"[ok] {task_dir}")
            count += 1
            if args.limit > 0 and count >= args.limit:
                break

    print(f"Converted {count} task(s) into {out_dir}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
