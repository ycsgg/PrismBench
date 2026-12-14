# Prompt, Context, Toolset, MCP & NetProfile (Layers 3–6)

Compact YAML skeletons and behavior notes for the remaining adapter layers.

## 3. Prompt (`adapters/prompts/<id>.yaml`)

Gateway-level system prompt mutation (auxiliary calls such as compaction/title generation are skipped automatically; `append` preserves KV-cache prefixes):

```yaml
id: strict-verify
kind: prompt
name: Strict Verification Prompt
spec:
  strategy: append     # passthrough | append | prepend | patch | replace
  skip_auxiliary: true
  content: |
    Verify your solution against the environment before finishing.
```

## 4. Context (`adapters/contexts/<id>.yaml`)

Filesystem-level workspace knowledge and skills projection (ContextDock, stackable across harnesses' `context_projection` paths; orthogonal to gateway-level Prompt mutations):

```yaml
id: domain-docs
kind: context
name: Domain Reference Context
spec:
  discovery: catalog_hint          # none | catalog_hint | skill
  include_tooldock_skill: false    # true to mount ToolDock usage guide
  instructions: |                  # appended into AGENTS.md / CLAUDE.md
    Use local docs under /workspace/docs when needed.
  skills:                          # inline map or list of host paths to SKILL.md / skill folders
    my-skill: |
      # My Skill
      Concise task-specific guidance.
  source_dir: ./docs               # optional host directory mounted read-only
  mount_path: /workspace/docs      # default /workspace/docs:ro
```

## 5. Toolset (`adapters/toolsets/<id>.yaml`)

Declarative ToolDock pod/layer binding. Stacked toolsets merge natively via ToolDock with shared runtime deduplication and clean ablation boundaries:

```yaml
id: sec-tools
kind: toolset
name: Security Toolkit
spec:
  exposure_mode: cli
  tooldock_yaml: deploy/tooldock/tooldock.yaml
  pods: ["re", "web"]              # isolated ToolDock pods
  layers: ["pkg-crypto-py"]        # optional reusable read-only OCI package layers
```

## 6. MCP (`adapters/mcp/<id>.yaml`)

Composable MCP servers projected automatically into the active harness's MCP config format (`claude_json`, `codex_toml`, etc.):

```yaml
# Option A: ToolDock MCP bridge
id: tooldock-mcp
kind: mcp
name: ToolDock MCP
spec:
  transport: tooldock_mcp

# Option B: stdio MCP server
# spec:
#   transport: stdio
#   command: npx
#   args: ["-y", "@example/mcp-server"]
#   env: { LOG_LEVEL: "warn" }

# Option C: Streamable HTTP MCP server
# spec:
#   transport: streamable_http
#   url: https://mcp.example.com/mcp
#   headers: { Authorization: "Bearer ${MCP_TOKEN}" }
```

## 7. Network Profile (`adapters/net-profiles/<id>.yaml`)

```yaml
id: filtered-egress
kind: net_profile
name: Filtered Egress
spec:
  mode: filtered_egress            # offline (strict zero egress) | filtered_egress | full
  modules:
    domain_url_filter:
      enabled: true
      allow_domains: []
      block_domains: ["example-spoilers.org"]
      block_url_patterns: ["*writeup*", "*solution*"]
    time_cutoff:
      enabled: false               # default off
      engine: rule                 # rule | llm
      default_before: "2025-01-01"
      inherit_from_task: true
    content_guard:
      enabled: false               # default off
      engine: rule                 # rule | llm
      inherit_fingerprints_from_task: true
      silent_drop_status: 404
    snapshot_cache:
      enabled: false               # default off
      mode: record_or_replay
      cache_namespace: default
  reviewer_llm:                    # optional shared reviewer when any module uses engine=llm
    model_asset_id: "<reviewer_model_id>"
```
