# PrismBench Standalone Task Converters

External, zero-dependency Python 3 scripts that convert common dataset formats into standard **Harbor / PrismBench** task directories (`task.toml`, `instruction.md`, optional `prism.toml`, `environment/`, `tests/`).

These scripts are intentionally external to the Go control plane so dataset-specific adapters never bloat `prismd` or `prism`.

## 1. Subjective / UI / Writing JSONL → PrismBench Tasks

```bash
python3 scripts/converters/jsonl_to_prism.py \
  --input my-prompts.jsonl \
  --output-dir examples/tasks/imported \
  --default-deliverable web_preview
```

Expected JSONL row fields (all optional except `prompt`/`instruction`):
- `id` (auto-slugged if omitted)
- `name`, `description`, `tags`
- `prompt` or `instruction`
- `deliverables` (optional list of `{name, kind, path, root}`)
- `budget` (optional `{max_turns, max_tokens, max_cost, wall_timeout_sec}`)

## 2. SWE-bench Lite / Verified JSONL → PrismBench Tasks

```bash
python3 scripts/converters/swebench_to_prism.py \
  --input swebench_lite.jsonl \
  --output-dir benchmarks/swebench \
  --limit 10
```

Generates Harbor task directories with `task.toml`, `instruction.md`, `environment/Dockerfile`, `tests/test.sh`, and `prism.toml` (`[runtime] needs_rootfs = true`, `workdir = "/testbed"`).
