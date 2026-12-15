package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
	"github.com/prismbench/prismbench/internal/store"
	"gopkg.in/yaml.v3"
)

var validAssetIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

func runAssets(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: prism assets <list|sync|init|validate|upload|delete> [flags]")
	}
	switch args[0] {
	case "list":
		return runAssetsList(args[1:])
	case "sync":
		return runAssetsSync(args[1:])
	case "init":
		return runAssetsInit(args[1:])
	case "validate":
		return runAssetsValidate(args[1:])
	case "upload":
		return runAssetsUpload(args[1:])
	case "delete":
		return runAssetsDelete(args[1:])
	default:
		return fmt.Errorf("unknown assets subcommand %q (expected list, sync, init, validate, upload, or delete)", args[0])
	}
}

func runAssetsList(args []string) error {
	fs := flag.NewFlagSet("assets list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	kind := fs.String("kind", "", "Filter by asset kind (model, harness, prompt, context, toolset, mcp, net_profile, benchmark)")
	q := fs.String("q", "", "Case-insensitive keyword filter matching id, name, description, or tags")
	tag := fs.String("tag", "", "Filter by exact tag (case-insensitive)")
	workspace := fs.String("workspace", ".", "Workspace directory to scan when --server is not provided")
	serverURL := fs.String("server", "", "Query a running prismd server instead of local workspace")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	if _, err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	var items []domain.Asset
	if *serverURL != "" {
		u, err := url.Parse(strings.TrimRight(*serverURL, "/") + "/api/v1/assets")
		if err != nil {
			return err
		}
		qv := u.Query()
		if *kind != "" {
			qv.Set("kind", *kind)
		}
		if *q != "" {
			qv.Set("q", *q)
		}
		if *tag != "" {
			qv.Set("tag", *tag)
		}
		u.RawQuery = qv.Encode()
		var body struct {
			Items []domain.Asset `json:"items"`
		}
		if _, err := doAPIJSON(http.MethodGet, u.String(), nil, &body); err != nil {
			return err
		}
		items = body.Items
	} else {
		assetMap, _, err := store.LoadWorkspaceResolver(*workspace)
		if err != nil {
			return err
		}
		qLower := strings.ToLower(strings.TrimSpace(*q))
		tagFilter := strings.TrimSpace(*tag)
		for k, byID := range assetMap {
			if *kind != "" && k != *kind {
				continue
			}
			for _, a := range byID {
				if qLower != "" {
					hay := strings.ToLower(a.ID + " " + a.Name + " " + a.Description + " " + a.Kind + " " + strings.Join(a.Tags, " "))
					if !strings.Contains(hay, qLower) {
						continue
					}
				}
				if tagFilter != "" && !hasTagFold(a.Tags, tagFilter) {
					continue
				}
				items = append(items, *a)
			}
		}
		sort.Slice(items, func(i, j int) bool {
			if items[i].Kind != items[j].Kind {
				return items[i].Kind < items[j].Kind
			}
			return items[i].ID < items[j].ID
		})
	}
	if items == nil {
		items = []domain.Asset{}
	}

	if *jsonOut {
		return printJSON(items)
	}

	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "KIND\tID\tNAME\tSHA256\tSOURCE")
	for _, a := range items {
		shortSHA := a.SHA256
		if len(shortSHA) > 12 {
			shortSHA = shortSHA[:12]
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", a.Kind, a.ID, a.Name, shortSHA, a.SourcePath)
	}
	return tw.Flush()
}

func hasTagFold(tags []string, want string) bool {
	for _, t := range tags {
		if strings.EqualFold(t, want) {
			return true
		}
	}
	return false
}

func runAssetsSync(args []string) error {
	fs := flag.NewFlagSet("assets sync", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	if _, err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/assets/sync"
	var res map[string]any
	if _, err := doAPIJSON(http.MethodPost, endpoint, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(res)
	}
	fmt.Fprintf(stdout, "Synced workspace assets via %s: assets_loaded=%v tasks_loaded=%v\n",
		*serverURL, res["assets_loaded"], res["tasks_loaded"])
	return nil
}

func runAssetsInit(args []string) error {
	fs := flag.NewFlagSet("assets init", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	workspace := fs.String("workspace", ".", "Workspace root directory")
	force := fs.Bool("force", false, "Overwrite existing file/directory if present")
	jsonOut := fs.Bool("json", false, "Output JSON summary")
	name := fs.String("name", "", "Human-readable display name")
	desc := fs.String("description", "", "Short description")
	tagsRaw := fs.String("tags", "", "Comma-separated tags")

	// model flags
	baseURL := fs.String("base-url", "https://api.openai.com/v1", "Model provider base URL")
	protocol := fs.String("protocol", "openai_chat", "Wire protocol (openai_chat|openai_responses|anthropic_messages)")
	upstreamModel := fs.String("upstream-model", "", "Upstream provider model name")
	apiKey := fs.String("api-key", "", "Inline API key (optional)")
	apiKeyEnv := fs.String("api-key-env", "OPENAI_API_KEY", "Host env var holding API key")
	maxConcurrency := fs.Int("max-concurrency", 0, "Max concurrent in-flight requests (0 = unlimited)")
	maxOutputTokens := fs.Int("max-output-tokens", 0, "Optional max output tokens hint")
	currency := fs.String("currency", "USD", "Pricing native currency (e.g. USD, CNY)")
	priceInput := fs.Float64("price-input", 0, "Input price per 1M tokens")
	priceOutput := fs.Float64("price-output", 0, "Output price per 1M tokens")
	priceCacheRead := fs.Float64("price-cache-read", 0, "Cache read price per 1M tokens")

	// harness flags
	image := fs.String("image", "", "Monolithic container image (Mode A)")
	layerImage := fs.String("layer-image", "", "Read-only Harness layer image (Mode B, preferred)")
	mcpFormat := fs.String("mcp-format", "claude_json", "MCP projection format (claude_json|codex_toml|lancer_json)")
	multiSlot := fs.Bool("multi-slot", false, "Enable multi-model role slots in harness adapter")

	// prompt flags
	strategy := fs.String("strategy", "append", "Prompt mutation strategy (append|prepend|patch|replace)")
	content := fs.String("content", "", "Prompt content text")

	// context flags
	discovery := fs.String("discovery", "none", "Tool discovery projection mode (none|catalog_hint)")
	corpus := fs.String("corpus", "", "Preloaded corpus host path or inline text")
	instruction := fs.String("instruction", "", "Context instruction text")

	// toolset flags
	podsRaw := fs.String("pods", "", "Comma-separated ToolDock pod names (e.g. re,web,crypto)")

	// mcp flags
	transport := fs.String("transport", "stdio", "MCP transport (tooldock_mcp|stdio|streamable_http)")
	command := fs.String("command", "python3", "Stdio MCP server command")
	mcpArgsRaw := fs.String("args", "", "Comma-separated command arguments for stdio MCP")
	mcpURL := fs.String("url", "", "Streamable HTTP MCP server URL")
	prefix := fs.String("prefix", "", "Optional tool name prefix")

	// net_profile flags
	netMode := fs.String("mode", "offline", "NetDock mode (offline|filtered_egress|full)")
	timeCutoffEngine := fs.String("time-cutoff-engine", "rule", "Time cutoff engine (rule|llm)")
	contentGuardEngine := fs.String("content-guard-engine", "rule", "Content guard engine (rule|llm)")

	// benchmark flags
	benchDir := fs.String("dir", "", "Override output directory for benchmark task")
	grading := fs.String("grading", "objective", "Benchmark grading mode (objective|subjective)")
	deliverableKind := fs.String("deliverable-kind", "web_preview", "Subjective deliverable kind (web_preview|markdown)")
	deliverablePath := fs.String("deliverable-path", "", "Subjective deliverable path (default index.html or output.md)")

	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return fmt.Errorf("usage: prism assets init <kind> <id> [flags]\n  kinds: model, harness, prompt, context, toolset, mcp, net_profile, benchmark")
	}
	kind := strings.ToLower(strings.TrimSpace(pos[0]))
	id := strings.ToLower(strings.TrimSpace(pos[1]))
	if !validAssetIDRe.MatchString(id) {
		return fmt.Errorf("invalid asset id %q (must match ^[a-z0-9][a-z0-9._-]*$)", id)
	}
	displayName := strings.TrimSpace(*name)
	if displayName == "" {
		displayName = id
	}
	tags := splitCSV(*tagsRaw)

	if kind == "benchmark" {
		return scaffoldBenchmarkTask(benchmarkScaffoldOpts{
			workspace:       *workspace,
			dirOverride:     *benchDir,
			id:              id,
			name:            displayName,
			description:     *desc,
			tags:            tags,
			grading:         strings.ToLower(strings.TrimSpace(*grading)),
			deliverableKind: strings.ToLower(strings.TrimSpace(*deliverableKind)),
			deliverablePath: strings.TrimSpace(*deliverablePath),
			force:           *force,
			jsonOut:         *jsonOut,
		})
	}

	var subdir string
	spec := map[string]any{}
	switch kind {
	case "model":
		subdir = "models"
		proto := strings.ToLower(strings.TrimSpace(*protocol))
		if !gateway.Protocol(proto).Valid() {
			return fmt.Errorf("invalid --protocol %q (expected openai_chat, openai_responses, or anthropic_messages)", *protocol)
		}
		um := strings.TrimSpace(*upstreamModel)
		if um == "" {
			um = id
		}
		spec["provider"] = "openai-compatible"
		if proto == string(gateway.ProtocolAnthropicMessages) {
			spec["provider"] = "anthropic"
		}
		spec["upstream_protocol"] = proto
		spec["base_url"] = strings.TrimSpace(*baseURL)
		spec["upstream_model"] = um
		if strings.TrimSpace(*apiKey) != "" {
			spec["api_key"] = strings.TrimSpace(*apiKey)
		} else if strings.TrimSpace(*apiKeyEnv) != "" {
			spec["api_key_env"] = strings.TrimSpace(*apiKeyEnv)
		}
		if *maxConcurrency > 0 {
			spec["max_concurrency"] = *maxConcurrency
		}
		if *maxOutputTokens > 0 {
			spec["max_output_tokens"] = *maxOutputTokens
		}
		pricing := map[string]any{
			"currency":   strings.ToUpper(strings.TrimSpace(*currency)),
			"per_tokens": 1000000,
			"input":      *priceInput,
			"output":     *priceOutput,
		}
		if *priceCacheRead > 0 {
			pricing["cache_read"] = *priceCacheRead
		}
		spec["pricing"] = pricing
		if len(tags) == 0 {
			tags = []string{"model", proto}
		}

	case "harness":
		subdir = "harnesses"
		li := strings.TrimSpace(*layerImage)
		img := strings.TrimSpace(*image)
		if li == "" && img == "" {
			li = fmt.Sprintf("prismbench/harness-layer-%s:local", id)
		}
		if li != "" {
			spec["layer_image"] = li
			spec["layer_mount"] = "/opt/prism-harness"
			spec["layer_bin_dir"] = "/opt/prism-harness/bin"
		}
		if img != "" {
			spec["image"] = img
		}
		spec["client_protocol"] = strings.ToLower(strings.TrimSpace(*protocol))
		spec["mcp"] = map[string]any{
			"format": strings.ToLower(strings.TrimSpace(*mcpFormat)),
		}
		if *multiSlot {
			spec["model_slots"] = map[string]any{
				"primary":  "slot/primary",
				"subagent": "slot/subagent",
			}
		}
		spec["invoke"] = map[string]any{
			"workdir": "/workspace",
			"cmd":     []string{id, "--prompt", "{{.Instruction}}"},
		}
		if len(tags) == 0 {
			tags = []string{"harness"}
		}

	case "prompt":
		subdir = "prompts"
		strat := strings.ToLower(strings.TrimSpace(*strategy))
		switch strat {
		case "append", "prepend", "patch", "replace":
		default:
			return fmt.Errorf("invalid --strategy %q (expected append, prepend, patch, or replace)", *strategy)
		}
		txt := *content
		if strings.TrimSpace(txt) == "" {
			txt = "Always verify your final output before stopping."
		}
		spec["strategy"] = strat
		spec["target"] = "system"
		spec["content"] = txt
		if len(tags) == 0 {
			tags = []string{"prompt", strat}
		}

	case "context":
		subdir = "contexts"
		disc := strings.ToLower(strings.TrimSpace(*discovery))
		if disc != "none" && disc != "catalog_hint" {
			return fmt.Errorf("invalid --discovery %q (expected none or catalog_hint)", *discovery)
		}
		spec["discovery"] = disc
		if strings.TrimSpace(*corpus) != "" {
			spec["corpus"] = strings.TrimSpace(*corpus)
		}
		if strings.TrimSpace(*instruction) != "" {
			spec["instruction"] = strings.TrimSpace(*instruction)
		}
		if len(tags) == 0 {
			tags = []string{"context", disc}
		}

	case "toolset":
		subdir = "toolsets"
		pods := splitCSV(*podsRaw)
		if len(pods) == 0 {
			pods = []string{"common"}
		}
		spec["pods"] = pods
		if len(tags) == 0 {
			tags = append([]string{"toolset"}, pods...)
		}

	case "mcp":
		subdir = "mcp"
		tr := strings.ToLower(strings.TrimSpace(*transport))
		switch tr {
		case "tooldock_mcp":
			spec["transport"] = "tooldock_mcp"
			spec["socket"] = "/run/toolbus"
			spec["catalog"] = "/opt/tool-shims/catalog.json"
		case "stdio":
			spec["transport"] = "stdio"
			spec["command"] = strings.TrimSpace(*command)
			if a := splitCSV(*mcpArgsRaw); len(a) > 0 {
				spec["args"] = a
			}
		case "streamable_http":
			spec["transport"] = "streamable_http"
			u := strings.TrimSpace(*mcpURL)
			if u == "" {
				u = "http://host.docker.internal:8090/mcp"
			}
			spec["url"] = u
		default:
			return fmt.Errorf("invalid --transport %q (expected tooldock_mcp, stdio, or streamable_http)", *transport)
		}
		if strings.TrimSpace(*prefix) != "" {
			spec["prefix"] = strings.TrimSpace(*prefix)
		}
		if len(tags) == 0 {
			tags = []string{"mcp", tr}
		}

	case "net_profile":
		subdir = "net-profiles"
		nm := strings.ToLower(strings.TrimSpace(*netMode))
		if nm != "offline" && nm != "filtered_egress" && nm != "full" {
			return fmt.Errorf("invalid --mode %q (expected offline, filtered_egress, or full)", *netMode)
		}
		spec["mode"] = nm
		if nm == "filtered_egress" {
			tce := strings.ToLower(strings.TrimSpace(*timeCutoffEngine))
			cge := strings.ToLower(strings.TrimSpace(*contentGuardEngine))
			if tce != "rule" && tce != "llm" {
				return fmt.Errorf("invalid --time-cutoff-engine %q (expected rule or llm)", *timeCutoffEngine)
			}
			if cge != "rule" && cge != "llm" {
				return fmt.Errorf("invalid --content-guard-engine %q (expected rule or llm)", *contentGuardEngine)
			}
			spec["modules"] = map[string]any{
				"time_cutoff":   map[string]any{"enabled": true, "engine": tce},
				"content_guard": map[string]any{"enabled": true, "engine": cge},
			}
		}
		if len(tags) == 0 {
			tags = []string{"net_profile", nm}
		}

	default:
		return fmt.Errorf("unsupported asset kind %q (expected model, harness, prompt, context, toolset, mcp, net_profile, or benchmark)", kind)
	}

	targetPath := filepath.Join(*workspace, "adapters", subdir, id+".yaml")
	if !*force {
		if _, err := os.Stat(targetPath); err == nil {
			return fmt.Errorf("file already exists: %s (pass --force to overwrite)", targetPath)
		}
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return err
	}

	doc := struct {
		ID          string         `yaml:"id"`
		Kind        string         `yaml:"kind"`
		Name        string         `yaml:"name"`
		Description string         `yaml:"description,omitempty"`
		Tags        []string       `yaml:"tags,omitempty"`
		Spec        map[string]any `yaml:"spec"`
	}{
		ID:          id,
		Kind:        kind,
		Name:        displayName,
		Description: strings.TrimSpace(*desc),
		Tags:        tags,
		Spec:        spec,
	}
	raw, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	if err := os.WriteFile(targetPath, raw, 0o644); err != nil {
		return err
	}

	if *jsonOut {
		return printJSON(map[string]any{
			"created": true,
			"kind":    kind,
			"id":      id,
			"path":    targetPath,
		})
	}
	fmt.Fprintf(stdout, "Created %s asset %q at %s\n", kind, id, targetPath)
	return nil
}

type benchmarkScaffoldOpts struct {
	workspace       string
	dirOverride     string
	id              string
	name            string
	description     string
	tags            []string
	grading         string
	deliverableKind string
	deliverablePath string
	force           bool
	jsonOut         bool
}

func scaffoldBenchmarkTask(opts benchmarkScaffoldOpts) error {
	if opts.grading != "objective" && opts.grading != "subjective" {
		return fmt.Errorf("invalid --grading %q (expected objective or subjective)", opts.grading)
	}
	taskDir := opts.dirOverride
	if taskDir == "" {
		taskDir = filepath.Join(opts.workspace, "benchmarks", opts.id)
	}
	if !opts.force {
		if _, err := os.Stat(filepath.Join(taskDir, "task.toml")); err == nil {
			return fmt.Errorf("benchmark already exists at %s (pass --force to overwrite)", taskDir)
		}
	}
	if err := os.MkdirAll(filepath.Join(taskDir, "environment"), 0o755); err != nil {
		return err
	}

	desc := opts.description
	if desc == "" {
		desc = fmt.Sprintf("PrismBench %s benchmark task: %s", opts.grading, opts.name)
	}
	tags := opts.tags
	if len(tags) == 0 {
		tags = []string{"benchmark", opts.grading}
	}
	quotedTags := make([]string, len(tags))
	for i, t := range tags {
		quotedTags[i] = fmt.Sprintf("%q", t)
	}

	taskTOML := fmt.Sprintf(`version = "1.0"

[metadata]
id = %q
name = %q
description = %q
tags = [%s]

[agent]
timeout_sec = 600

[verifier]
timeout_sec = 120
`, opts.id, opts.name, desc, strings.Join(quotedTags, ", "))
	if err := os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte(taskTOML), 0o644); err != nil {
		return err
	}

	dockerfile := "FROM python:3.11-slim\nWORKDIR /workspace\n"
	if err := os.WriteFile(filepath.Join(taskDir, "environment", "Dockerfile"), []byte(dockerfile), 0o644); err != nil {
		return err
	}

	var createdFiles []string
	createdFiles = append(createdFiles, "task.toml", "instruction.md", "prism.toml", "environment/Dockerfile")

	if opts.grading == "subjective" {
		dk := opts.deliverableKind
		if dk != "web_preview" && dk != "markdown" {
			return fmt.Errorf("invalid --deliverable-kind %q (expected web_preview or markdown)", dk)
		}
		dp := opts.deliverablePath
		if dp == "" {
			if dk == "markdown" {
				dp = "output.md"
			} else {
				dp = "index.html"
			}
		}
		instruction := fmt.Sprintf("# %s\n\nCreate `%s` inside `/workspace` fulfilling the task requirements.\n", opts.name, dp)
		if err := os.WriteFile(filepath.Join(taskDir, "instruction.md"), []byte(instruction), 0o644); err != nil {
			return err
		}
		prismTOML := fmt.Sprintf(`[budget]
max_turns = 25
max_tokens = 120000
wall_timeout_sec = 300

[[deliverables.items]]
name = "primary_output"
kind = %q
path = %q
root = "."
`, dk, dp)
		if err := os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte(prismTOML), 0o644); err != nil {
			return err
		}
	} else {
		instruction := fmt.Sprintf("# %s\n\nSolve the task and write the final result to `/workspace/answer.txt`.\n", opts.name)
		if err := os.WriteFile(filepath.Join(taskDir, "instruction.md"), []byte(instruction), 0o644); err != nil {
			return err
		}
		prismTOML := `[budget]
max_turns = 30
max_tokens = 150000
wall_timeout_sec = 600
`
		if err := os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte(prismTOML), 0o644); err != nil {
			return err
		}

		if err := os.MkdirAll(filepath.Join(taskDir, "tests"), 0o755); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(taskDir, "solution"), 0o755); err != nil {
			return err
		}

		testSH := `#!/bin/sh
set -eu
mkdir -p /logs/verifier
if [ -f /workspace/answer.txt ] && grep -q "SOLVED" /workspace/answer.txt; then
  echo "1.0" > /logs/verifier/reward.txt
  echo '{"passed": true, "score": 1.0, "status": "pass"}' > /logs/verifier/reward.json
  exit 0
else
  echo "0.0" > /logs/verifier/reward.txt
  echo '{"passed": false, "score": 0.0, "status": "fail"}' > /logs/verifier/reward.json
  exit 1
fi
`
		if err := os.WriteFile(filepath.Join(taskDir, "tests", "test.sh"), []byte(testSH), 0o755); err != nil {
			return err
		}
		solveSH := `#!/bin/sh
set -eu
echo "SOLVED" > /workspace/answer.txt
`
		if err := os.WriteFile(filepath.Join(taskDir, "solution", "solve.sh"), []byte(solveSH), 0o755); err != nil {
			return err
		}
		createdFiles = append(createdFiles, "tests/test.sh", "solution/solve.sh")
	}

	if opts.jsonOut {
		return printJSON(map[string]any{
			"created": true,
			"kind":    "benchmark",
			"id":      opts.id,
			"grading": opts.grading,
			"path":    taskDir,
			"files":   createdFiles,
		})
	}
	fmt.Fprintf(stdout, "Created %s benchmark task %q at %s (%d files)\n", opts.grading, opts.id, taskDir, len(createdFiles))
	return nil
}

type validationReport struct {
	Valid    bool     `json:"valid"`
	Path     string   `json:"path"`
	Kind     string   `json:"kind,omitempty"`
	ID       string   `json:"id,omitempty"`
	Errors   []string `json:"errors,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

func runAssetsValidate(args []string) error {
	fs := flag.NewFlagSet("assets validate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	jsonOut := fs.Bool("json", false, "Output JSON validation report")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: prism assets validate <path> [--json]")
	}
	target := pos[0]
	info, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("stat %s: %w", target, err)
	}

	var rep validationReport
	if info.IsDir() {
		rep = validateBenchmarkDir(target)
	} else {
		rep = validateAssetYAML(target)
	}

	if *jsonOut {
		_ = printJSON(rep)
	} else if rep.Valid {
		fmt.Fprintf(stdout, "VALID [%s] %s (%s)\n", rep.Kind, rep.ID, rep.Path)
		for _, w := range rep.Warnings {
			fmt.Fprintf(stdout, "  warning: %s\n", w)
		}
	} else {
		fmt.Fprintf(stdout, "INVALID %s\n", rep.Path)
		for _, e := range rep.Errors {
			fmt.Fprintf(stdout, "  error: %s\n", e)
		}
		for _, w := range rep.Warnings {
			fmt.Fprintf(stdout, "  warning: %s\n", w)
		}
	}
	if !rep.Valid {
		return fmt.Errorf("validation failed for %s: %s", target, strings.Join(rep.Errors, "; "))
	}
	return nil
}

func validateBenchmarkDir(dir string) validationReport {
	rep := validationReport{Path: dir, Kind: domain.AssetKindBenchmark}
	ht, err := domain.LoadHarborTask(dir)
	if err != nil {
		rep.Errors = append(rep.Errors, err.Error())
		return rep
	}
	rep.ID = ht.ID
	if strings.TrimSpace(ht.ID) == "" {
		rep.Errors = append(rep.Errors, "benchmark id is empty")
	}
	if strings.TrimSpace(ht.Instruction) == "" {
		rep.Errors = append(rep.Errors, "instruction.md is empty or missing")
	}
	if ht.HasTests {
		testPath := filepath.Join(dir, "tests", "test.sh")
		if info, statErr := os.Stat(testPath); statErr == nil && info.Mode()&0o111 == 0 {
			rep.Warnings = append(rep.Warnings, "tests/test.sh is not executable (chmod +x recommended)")
		}
	} else {
		rep.Warnings = append(rep.Warnings, "no tests/test.sh found (treated as subjective / pending_evaluation task)")
	}
	composeRel := ""
	if ht.PrismConfig != nil {
		if bp, ok := ht.PrismConfig["benchpod"].(map[string]any); ok {
			if cf, ok := bp["compose_file"].(string); ok {
				composeRel = strings.TrimSpace(cf)
			}
		}
	}
	secSpec, secErr := ht.RuntimeSecretsSpec()
	if secErr != nil {
		rep.Errors = append(rep.Errors, "runtime.secrets: "+secErr.Error())
	}
	if warnings, cerr := benchdock.ValidateComposeFile(dir, composeRel, ht.AllowsPrivileged(), secSpec); cerr != nil {
		rep.Errors = append(rep.Errors, "docker-compose: "+cerr.Error())
	} else if len(warnings) > 0 {
		rep.Warnings = append(rep.Warnings, warnings...)
	}
	rep.Valid = len(rep.Errors) == 0
	return rep
}

func validateAssetYAML(path string) validationReport {
	rep := validationReport{Path: path}
	raw, err := os.ReadFile(path)
	if err != nil {
		rep.Errors = append(rep.Errors, err.Error())
		return rep
	}
	var asset domain.Asset
	if err := yaml.Unmarshal(raw, &asset); err != nil {
		rep.Errors = append(rep.Errors, "invalid YAML: "+err.Error())
		return rep
	}
	rep.Kind = strings.TrimSpace(asset.Kind)
	rep.ID = strings.TrimSpace(asset.ID)

	if rep.ID == "" {
		rep.Errors = append(rep.Errors, "missing required field 'id'")
	} else if !validAssetIDRe.MatchString(rep.ID) {
		rep.Errors = append(rep.Errors, fmt.Sprintf("invalid id %q (must match ^[a-z0-9][a-z0-9._-]*$)", rep.ID))
	}
	if rep.Kind == "" {
		rep.Errors = append(rep.Errors, "missing required field 'kind'")
	}

	switch rep.Kind {
	case domain.AssetKindModel:
		if asset.Spec == nil {
			rep.Errors = append(rep.Errors, "model asset missing 'spec'")
		} else {
			if _, hasSlots := asset.Spec["slots"]; !hasSlots {
				if p, _ := asset.Spec["upstream_protocol"].(string); p != "" && !gateway.Protocol(p).Valid() {
					rep.Errors = append(rep.Errors, fmt.Sprintf("invalid spec.upstream_protocol %q", p))
				}
				if u, _ := asset.Spec["base_url"].(string); strings.TrimSpace(u) == "" {
					rep.Warnings = append(rep.Warnings, "spec.base_url not set (will use provider default)")
				}
			}
		}
	case domain.AssetKindHarness:
		li, _ := asset.Spec["layer_image"].(string)
		img, _ := asset.Spec["image"].(string)
		if strings.TrimSpace(li) == "" && strings.TrimSpace(img) == "" {
			rep.Errors = append(rep.Errors, "harness asset must specify spec.layer_image or spec.image")
		}
	case domain.AssetKindPrompt:
		strat, _ := asset.Spec["strategy"].(string)
		if strat == "" {
			rep.Errors = append(rep.Errors, "prompt asset missing spec.strategy")
		}
	case domain.AssetKindNetProfile:
		mode, _ := asset.Spec["mode"].(string)
		if mode != "offline" && mode != "filtered_egress" && mode != "full" {
			rep.Errors = append(rep.Errors, fmt.Sprintf("net_profile asset has invalid spec.mode %q", mode))
		}
	case "mcp":
		tr, _ := asset.Spec["transport"].(string)
		switch tr {
		case "tooldock_mcp":
		case "stdio":
			if cmd, _ := asset.Spec["command"].(string); strings.TrimSpace(cmd) == "" {
				rep.Errors = append(rep.Errors, "stdio mcp asset missing spec.command")
			}
		case "streamable_http":
			if u, _ := asset.Spec["url"].(string); strings.TrimSpace(u) == "" {
				rep.Errors = append(rep.Errors, "streamable_http mcp asset missing spec.url")
			}
		default:
			rep.Errors = append(rep.Errors, fmt.Sprintf("mcp asset has invalid spec.transport %q", tr))
		}
	}

	rep.Valid = len(rep.Errors) == 0
	return rep
}

func runAssetsUpload(args []string) error {
	fs := flag.NewFlagSet("assets upload", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	kind := fs.String("kind", "auto", "Asset kind hint (auto|benchmark|context|model|harness|prompt|toolset|mcp|net_profile)")
	id := fs.String("id", "", "Optional asset id override")
	name := fs.String("name", "", "Optional display name override")
	overwrite := fs.Bool("overwrite", false, "Overwrite existing assets with matching kind/id")
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: prism assets upload <archive.zip|tar.gz|yaml> [--kind auto] [--id ...] [--overwrite] [--server ...] [--json]")
	}

	archivePath := pos[0]
	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("open archive %q: %w", archivePath, err)
	}
	defer f.Close()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", filepath.Base(archivePath))
	if err != nil {
		return err
	}
	if _, err := io.Copy(fw, f); err != nil {
		return err
	}
	_ = mw.WriteField("kind", *kind)
	if *id != "" {
		_ = mw.WriteField("id", *id)
	}
	if *name != "" {
		_ = mw.WriteField("name", *name)
	}
	if *overwrite {
		_ = mw.WriteField("overwrite", "true")
	}
	if err := mw.Close(); err != nil {
		return err
	}

	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/assets/upload"
	req, err := http.NewRequest(http.MethodPost, endpoint, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("upload request failed: %w", err)
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if *jsonOut {
		if resp.StatusCode >= 300 {
			fmt.Fprintln(stdout, string(rawResp))
			return fmt.Errorf("HTTP %d from %s", resp.StatusCode, endpoint)
		}
		var parsed any
		if err := json.Unmarshal(rawResp, &parsed); err == nil {
			return printJSON(parsed)
		}
		fmt.Fprintln(stdout, string(rawResp))
		return nil
	}
	if resp.StatusCode >= 300 {
		var errBody struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(rawResp, &errBody)
		if errBody.Error != "" {
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, errBody.Error)
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
	}

	var result struct {
		Imported []struct {
			Kind   string `json:"kind"`
			ID     string `json:"id"`
			Name   string `json:"name"`
			Path   string `json:"path"`
			Action string `json:"action"`
		} `json:"imported"`
		Skipped []struct {
			Kind   string `json:"kind"`
			ID     string `json:"id"`
			Reason string `json:"reason"`
		} `json:"skipped"`
		Warnings     []string `json:"warnings"`
		AssetsLoaded int      `json:"assets_loaded"`
		TasksLoaded  int      `json:"tasks_loaded"`
	}
	if err := json.Unmarshal(rawResp, &result); err != nil {
		return fmt.Errorf("parse response: %w", err)
	}
	for _, it := range result.Imported {
		fmt.Fprintf(stdout, "[%s] %s/%s -> %s\n", it.Action, it.Kind, it.ID, it.Path)
	}
	for _, sk := range result.Skipped {
		fmt.Fprintf(stdout, "[skipped] %s/%s (%s)\n", sk.Kind, sk.ID, sk.Reason)
	}
	for _, w := range result.Warnings {
		fmt.Fprintf(stdout, "warning: %s\n", w)
	}
	fmt.Fprintf(stdout, "Synced workspace: %d declarative assets, %d benchmark tasks\n", result.AssetsLoaded, result.TasksLoaded)
	return nil
}

func runAssetsDelete(args []string) error {
	fs := flag.NewFlagSet("assets delete", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return fmt.Errorf("usage: prism assets delete <kind> <id> [--server ...] [--json]")
	}
	kind := strings.TrimSpace(pos[0])
	id := strings.TrimSpace(pos[1])
	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/assets/" + url.PathEscape(kind) + "/" + url.PathEscape(id)
	var out map[string]any
	if _, err := doAPIJSON(http.MethodDelete, endpoint, nil, &out); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(out)
	}
	fmt.Fprintf(stdout, "Deleted asset %s/%s\n", kind, id)
	return nil
}
