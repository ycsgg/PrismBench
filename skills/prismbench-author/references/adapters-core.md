# Models & Harnesses (Layers 1–2)

Every adapter asset YAML shares the same top-level envelope (`id`, `kind`, `name`, optional `description` & `tags`, and `spec`). Asset `id` must match `^[a-z0-9][a-z0-9._-]*$`.

## 1. Model (`adapters/models/<id>.yaml`)

```yaml
id: my-model
kind: model
name: My Model
tags: ["reasoning"]
spec:
  protocol: openai_chat              # openai_chat | openai_responses | anthropic_messages
  base_url: https://api.example.com/v1
  api_key_env: MY_API_KEY            # or inline api_key (stays on host; never enters Harness containers)
  upstream_model: provider/model-id
  max_concurrency: 0                 # 0 = unlimited; >0 enforces global cross-trial FIFO queue
  max_output_tokens: 0               # 0 = pass-through
  reasoning_effort: ""               # optional default reasoning effort
  pricing:                           # native currency only (no FX conversion)
    currency: USD
    per_tokens: 1000000
    input: 1.0
    output: 4.0
    cache_read: 0.1
    cache_write: 0.0
    cache_write_1h: 0.0
```

- **Discovery & Probing**: Use `prism models discover --base-url <url> --api-key-env <ENV>` and `prism models probe --base-url <url> --model <id> --api-key-env <ENV>` to verify endpoints and supported wire protocols before authoring YAML.
- **Loopback Rewriting**: `127.0.0.1` / `localhost` in `base_url` is rewritten automatically for Docker trials; `host.docker.internal` is rewritten to `127.0.0.1` for host probes.

## 2. Harness (`adapters/harnesses/<id>.yaml`)

PrismBench is agnostic to how a Harness image is built (upstream release, wrapper, or custom fork) — it interacts purely through the Layer 2 YAML fields:

```yaml
id: my-harness
kind: harness
name: My Agent Harness
spec:
  layer_image: my-org/harness-layer:local   # preferred: read-only OCI layer at /opt/prism-harness:ro
  # image: my-org/harness-full:local        # alternative monolithic image (only one is required)
  env:
    MY_AGENT_HOME: "{{isolated_home}}/.my-agent"
  model_binding:
    protocol: openai_responses              # wire protocol spoken by the harness client
    base_url_env: OPENAI_BASE_URL
    api_key_env: OPENAI_API_KEY
    model_env: OPENAI_MODEL
    config_path: /root/.my-agent/config.toml   # remapped into /run/prism-harness-home when isolated
    config_template: |
      model = "{{slot.primary}}"
      base_url = "{{base_url}}"
    model_slots:                            # optional multi-role model routing
      primary:
        label: Primary Agent
        env: OPENAI_MODEL
        required: true
      subagent:
        label: Subagent
        env: SUBAGENT_MODEL
        fallback_slot: primary
  context_projection:
    instruction_file: /workspace/AGENTS.md
    mcp_config_path: /root/.my-agent/config.toml
    mcp_config_format: codex_toml           # claude_json | codex_toml
  layer_invoke_cmd: ["/opt/prism-harness/bin/my-agent", "run"]
  layer_resume_cmd: ["/opt/prism-harness/bin/my-agent", "resume", "{{resume_prompt}}"]
  # invoke_cmd / resume_cmd are used when running monolithic `image` mode
```

- **Template Variables**: `{{instruction}}`, `{{resume_prompt}}`, `{{isolated_home}}`, `{{base_url}}`, `{{api_key}}`, `{{slot.<name>}}`.
- **Runtime State Isolation**: PrismBench mounts writable harness state at `/run/prism-harness-home:rw` (`HOME` and `XDG_*` point there automatically). Map tool-specific state dirs via `{{isolated_home}}` so `/workspace` stays clean and state survives container recreation.
- **Cold-Swap Pause & Resume**: Declaring `resume_cmd` / `layer_resume_cmd` allows paused or time-sliced trials to release containers (`0 MB` RAM) and resume in fresh containers with `/workspace` and `/run/prism-harness-home` intact. Without it, pauses fall back to container freeze capped by `max_paused_memory_mb`.
- **Headless Single-Shot Execution**: For daemon/SDK-based agents without a one-shot CLI, wrap them in a small runner entrypoint that executes one task against `/workspace` and exits cleanly.
- **Two Common Pitfalls**:
  - **Prompt text in process `argv`**: Passing `{{instruction}}` or `{{resume_prompt}}` on a command line can cause agent commands like `pkill -f <keyword>` to match the harness's own `/proc/<pid>/cmdline` and terminate it. Delivering prompts via stdin or a staged file avoids this.
  - **ToolDock `$PATH` precedence**: ToolDock prepends remote tool shims to `$PATH`. Script-based harness entrypoints using `#!/usr/bin/env <interp>` or bare interpreter names may accidentally dispatch the harness script into a remote ToolDock pod; pinning an absolute container-local interpreter path avoids this while keeping agent shell commands routed through ToolDock.
