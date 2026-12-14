# End-to-End Verification Guide

Static checks (`prism assets validate`, `docker build`, `which`, `--help`, `--version`, or bare `import`) often miss runtime wiring issues such as missing native libraries, `$PATH` shadowing, network isolation mismatches, or broken grader scripts. Running a real functional check before large experiments saves time and budget:

| Asset Kind | Recommended Real Verification |
|---|---|
| **Benchmark** | Run `prism oracle benchmarks/<id>`: confirm an unsolved workspace scores `0.0` and `solution/solve.sh` scores `1.0` inside the real Docker/Compose topology (including sidecar judges and `live_observer` snapshots when configured). |
| **Toolset (ToolDock)** | Start a live ToolDock session with all target pods and sibling layers mounted together, and exercise exported CLIs/libraries on genuine inputs through ToolBus shims (cross-arch binaries, native extensions, ptraced debuggers, headless runtimes as relevant). |
| **Harness** | Run a 1-trial Docker execution on a small benchmark: verify LLM requests flow through Model Gateway into traces, tools execute via ToolBus shims, runtime state stays under `/run/prism-harness-home`, and (if `resume_cmd` is configured) pause → cold-resume continues cleanly. |
| **Model** | Run `prism models probe` and verify a live streaming response + tool-call roundtrip through Model Gateway with non-zero token usage. |
| **MCP** | Connect to the MCP server inside a real session, list tools, and invoke at least one tool verifying a non-error result. |
| **NetProfile** | Send real requests through NetDock verifying both an allowed request succeeds and a blocked domain/URL/spoiler rule is intercepted and recorded in the `net` trace stream. |
