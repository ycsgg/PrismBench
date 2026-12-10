package mcpdock

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/runtime/harness"
	"gopkg.in/yaml.v3"
)

const (
	AssetKindMCP = "mcp"

	TransportStdio          = "stdio"
	TransportStreamableHTTP = "streamable_http"
	TransportToolDockMCP    = "tooldock_mcp"

	FormatClaudeJSON = "claude_json"
	FormatCodexTOML  = "codex_toml"
	FormatLancerJSON = "lancer_json"

	DefaultToolBusMCPContainerBin     = "/opt/prism-mcp/bin/toolbus-mcp"
	DefaultToolBusMCPCatalogContainer = "/opt/tool-shims/catalog.json"
	DefaultToolBusSocketDir           = "/run/toolbus"
)

// ServerSpec represents a parsed declarative `kind: mcp` asset specification.
type ServerSpec struct {
	ID          string            `yaml:"-" json:"id"`
	Name        string            `yaml:"name,omitempty" json:"name,omitempty"`
	Transport   string            `yaml:"transport" json:"transport"` // stdio | streamable_http | tooldock_mcp
	Command     string            `yaml:"command,omitempty" json:"command,omitempty"`
	Args        []string          `yaml:"args,omitempty" json:"args,omitempty"`
	Env         map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	URL         string            `yaml:"url,omitempty" json:"url,omitempty"`
	Headers     map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	ToolPrefix  string            `yaml:"tool_prefix,omitempty" json:"tool_prefix,omitempty"`
	SocketPath  string            `yaml:"socket,omitempty" json:"socket,omitempty"`
	CatalogPath string            `yaml:"catalog,omitempty" json:"catalog,omitempty"`
}

// PrepareOptions supplies runtime inputs for projecting composable MCP servers into a Harness.
type PrepareOptions struct {
	TrialDir        string
	TrialID         string
	WorkspaceDir    string
	MCPAssets       []*domain.Asset
	Adapter         *harness.Adapter
	ToolDockActive  bool
	ToolDockCatalog string                      // Optional host path to ToolDock catalog.json
	ToolBusMCPBin   string                      // Optional explicit host path to toolbus-mcp binary
	ExistingConfig  *harness.RenderedConfigFile // Optional rendered harness config_template (e.g. Codex config.toml or Lancer config.json)
	IsolatedHomeDir string                      // Optional isolated home directory for remapping /root/...
}

// Projection holds the resolved MCP servers, rendered config, and read-only Docker mounts.
type Projection struct {
	Servers          []ServerSpec
	Format           string
	ConfigHostPath   string
	ConfigTargetPath string
	MergedIntoBase   bool
	MergedContent    string
	Mounts           []docker.Mount
	Notes            []string
}

// ParseAsset decodes and validates a declarative `kind: mcp` domain.Asset into a ServerSpec.
func ParseAsset(asset *domain.Asset) (*ServerSpec, error) {
	if asset == nil {
		return nil, fmt.Errorf("mcp asset is nil")
	}
	raw, err := yaml.Marshal(asset.Spec)
	if err != nil {
		return nil, fmt.Errorf("marshal mcp asset %q spec: %w", asset.ID, err)
	}
	var spec ServerSpec
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		return nil, fmt.Errorf("decode mcp asset %q spec: %w", asset.ID, err)
	}
	spec.ID = strings.TrimSpace(asset.ID)
	spec.Name = strings.TrimSpace(spec.Name)
	if spec.Name == "" {
		spec.Name = sanitizeServerName(spec.ID)
	}
	spec.Transport = normalizeTransport(spec.Transport)
	spec.Command = strings.TrimSpace(spec.Command)
	spec.URL = strings.TrimSpace(spec.URL)
	spec.ToolPrefix = strings.TrimSpace(spec.ToolPrefix)
	spec.SocketPath = strings.TrimSpace(spec.SocketPath)
	spec.CatalogPath = strings.TrimSpace(spec.CatalogPath)

	switch spec.Transport {
	case TransportStdio:
		if spec.Command == "" {
			return nil, fmt.Errorf("mcp asset %q (stdio) requires non-empty spec.command", asset.ID)
		}
	case TransportStreamableHTTP:
		if spec.URL == "" {
			return nil, fmt.Errorf("mcp asset %q (streamable_http) requires non-empty spec.url", asset.ID)
		}
	case TransportToolDockMCP:
		// Resolved automatically at Prepare time against ToolDock mounts.
	default:
		return nil, fmt.Errorf("mcp asset %q has unsupported transport %q (expected stdio, streamable_http, or tooldock_mcp)", asset.ID, spec.Transport)
	}

	return &spec, nil
}

// Prepare resolves composable MCP assets, wires ToolDock MCP bridge mounts if active,
// and projects the native MCP config into the target Harness format.
func Prepare(opts PrepareOptions) (*Projection, error) {
	proj := &Projection{}
	if len(opts.MCPAssets) == 0 {
		return proj, nil
	}

	var parsed []ServerSpec
	seenIdx := map[string]int{}
	needsToolBusBin := false
	catalogContainerTargets := map[string]bool{}

	for _, asset := range opts.MCPAssets {
		if asset == nil {
			continue
		}
		spec, err := ParseAsset(asset)
		if err != nil {
			return nil, err
		}

		if spec.Transport == TransportToolDockMCP {
			if !opts.ToolDockActive {
				proj.Notes = append(proj.Notes, fmt.Sprintf("tooldock_mcp server %q skipped: ToolDock is not attached", spec.Name))
				continue
			}
			socketPath := spec.SocketPath
			if socketPath == "" {
				socketPath = DefaultToolBusSocketDir
			}
			catalogPath := spec.CatalogPath
			if catalogPath == "" {
				catalogPath = DefaultToolBusMCPCatalogContainer
			}
			cmdPath := spec.Command
			if cmdPath == "" {
				cmdPath = DefaultToolBusMCPContainerBin
			}
			args := []string{"--socket", socketPath, "--catalog", catalogPath}
			if spec.ToolPrefix != "" {
				args = append(args, "--prefix", spec.ToolPrefix)
			}
			if len(spec.Args) > 0 {
				args = append(args, spec.Args...)
			}
			env := map[string]string{}
			for k, v := range spec.Env {
				env[k] = v
			}
			if _, ok := env["TOOLBUS_SOCKET_DIR"]; !ok {
				if strings.HasSuffix(socketPath, ".sock") {
					env["TOOLBUS_SOCKET_DIR"] = filepath.Dir(socketPath)
				} else {
					env["TOOLBUS_SOCKET_DIR"] = socketPath
				}
			}
			if opts.TrialID != "" {
				if _, ok := env["TOOLBUS_CLIENT_ID"]; !ok {
					env["TOOLBUS_CLIENT_ID"] = opts.TrialID
				}
			}

			spec.Transport = TransportStdio
			spec.Command = cmdPath
			spec.Args = args
			spec.Env = env
			needsToolBusBin = true
			catalogContainerTargets[catalogPath] = true
		}

		if idx, exists := seenIdx[spec.Name]; exists {
			parsed[idx] = *spec
		} else {
			seenIdx[spec.Name] = len(parsed)
			parsed = append(parsed, *spec)
		}
	}

	if len(parsed) == 0 {
		return proj, nil
	}

	proj.Servers = parsed

	// Bind-mount toolbus-mcp binary and ToolDock catalog.json when tooldock_mcp is active.
	if needsToolBusBin {
		binPath := ResolveToolBusMCPBin(opts.ToolBusMCPBin, opts.WorkspaceDir)
		if binPath != "" {
			proj.Mounts = append(proj.Mounts, docker.Mount{
				HostPath:      binPath,
				ContainerPath: DefaultToolBusMCPContainerBin,
				ReadOnly:      true,
			})
		} else {
			proj.Notes = append(proj.Notes, "toolbus-mcp binary not found on host; assuming toolbus-mcp is preinstalled in container")
		}
		if opts.ToolDockCatalog != "" {
			if info, err := os.Stat(opts.ToolDockCatalog); err == nil && !info.IsDir() {
				absCatalog, err := filepath.Abs(opts.ToolDockCatalog)
				if err != nil {
					absCatalog = opts.ToolDockCatalog
				}
				targets := make([]string, 0, len(catalogContainerTargets))
				for t := range catalogContainerTargets {
					targets = append(targets, t)
				}
				sort.Strings(targets)
				for _, target := range targets {
					proj.Mounts = append(proj.Mounts, docker.Mount{
						HostPath:      absCatalog,
						ContainerPath: target,
						ReadOnly:      true,
					})
				}
			}
		}
	}

	format := ResolveFormat(opts.Adapter, opts.ExistingConfig)
	targetPath := ResolveTargetPath(opts.Adapter, opts.ExistingConfig, format, opts.IsolatedHomeDir)
	proj.Format = format
	proj.ConfigTargetPath = targetPath

	existingPath := ""
	existingContent := ""
	if opts.ExistingConfig != nil {
		existingPath = remapRootPath(opts.ExistingConfig.ContainerPath, opts.IsolatedHomeDir)
		existingContent = opts.ExistingConfig.Content
	}

	mergeIntoBase := opts.ExistingConfig != nil && targetPath != "" && existingPath == targetPath
	baseInput := ""
	if mergeIntoBase {
		baseInput = existingContent
	}

	rendered, err := RenderConfig(format, parsed, baseInput)
	if err != nil {
		return nil, fmt.Errorf("render mcp config (%s): %w", format, err)
	}

	// Persist rendered MCP config under <trialDir>/mcp/ for mount and auditability.
	var hostPath string
	if strings.TrimSpace(opts.TrialDir) != "" {
		absTrialDir, err := filepath.Abs(opts.TrialDir)
		if err != nil {
			return nil, fmt.Errorf("resolve trial dir: %w", err)
		}
		mcpDir := filepath.Join(absTrialDir, "mcp")
		if err := os.MkdirAll(mcpDir, 0o755); err != nil {
			return nil, fmt.Errorf("mkdir mcp dir: %w", err)
		}
		hostPath = filepath.Join(mcpDir, defaultConfigFilename(format))
		if err := os.WriteFile(hostPath, []byte(rendered), 0o644); err != nil {
			return nil, fmt.Errorf("write rendered mcp config: %w", err)
		}
		proj.ConfigHostPath = hostPath
	}

	if mergeIntoBase {
		proj.MergedIntoBase = true
		proj.MergedContent = rendered
	} else if targetPath != "" && hostPath != "" {
		proj.Mounts = append(proj.Mounts, docker.Mount{
			HostPath:      hostPath,
			ContainerPath: targetPath,
			ReadOnly:      true,
		})
	} else if targetPath == "" {
		proj.Notes = append(proj.Notes, "harness adapter does not specify mcp_config_path; rendered MCP config saved on host only")
	}

	return proj, nil
}

// RenderConfig projects MCP servers into the requested native harness format.
// When existingContent is non-empty, servers are merged cleanly into the existing config.
func RenderConfig(format string, servers []ServerSpec, existingContent string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case FormatClaudeJSON, "":
		return renderClaudeJSON(servers, existingContent)
	case FormatCodexTOML:
		return renderCodexTOML(servers, existingContent)
	case FormatLancerJSON:
		return renderLancerJSON(servers, existingContent)
	default:
		return "", fmt.Errorf("unsupported mcp_config_format %q", format)
	}
}

func renderClaudeJSON(servers []ServerSpec, existingContent string) (string, error) {
	doc := map[string]any{}
	if strings.TrimSpace(existingContent) != "" {
		if err := json.Unmarshal([]byte(existingContent), &doc); err != nil {
			return "", fmt.Errorf("parse existing claude json config: %w", err)
		}
	}
	mcpServers, ok := doc["mcpServers"].(map[string]any)
	if !ok || mcpServers == nil {
		mcpServers = map[string]any{}
	}

	for _, s := range servers {
		entry := map[string]any{}
		switch s.Transport {
		case TransportStreamableHTTP:
			entry["type"] = "http"
			entry["url"] = s.URL
			if len(s.Headers) > 0 {
				entry["headers"] = cloneStringMap(s.Headers)
			}
		default:
			entry["command"] = s.Command
			if len(s.Args) > 0 {
				entry["args"] = append([]string(nil), s.Args...)
			}
			if len(s.Env) > 0 {
				entry["env"] = cloneStringMap(s.Env)
			}
		}
		mcpServers[s.Name] = entry
	}
	doc["mcpServers"] = mcpServers

	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	return string(out) + "\n", nil
}

func renderCodexTOML(servers []ServerSpec, existingContent string) (string, error) {
	var b strings.Builder
	base := strings.TrimRight(existingContent, "\n")
	if base != "" {
		b.WriteString(base)
		b.WriteString("\n\n")
	}

	sorted := append([]ServerSpec(nil), servers...)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Name < sorted[j].Name
	})

	for i, s := range sorted {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "[mcp_servers.%s]\n", formatTOMLKey(s.Name))
		switch s.Transport {
		case TransportStreamableHTTP:
			fmt.Fprintf(&b, "url = %s\n", strconv.Quote(s.URL))
			if len(s.Headers) > 0 {
				fmt.Fprintf(&b, "http_headers = %s\n", formatTOMLInlineTable(s.Headers))
			}
		default:
			fmt.Fprintf(&b, "command = %s\n", strconv.Quote(s.Command))
			if len(s.Args) > 0 {
				fmt.Fprintf(&b, "args = %s\n", formatTOMLStringArray(s.Args))
			}
			if len(s.Env) > 0 {
				fmt.Fprintf(&b, "env = %s\n", formatTOMLInlineTable(s.Env))
			}
		}
	}
	return b.String(), nil
}

func renderLancerJSON(servers []ServerSpec, existingContent string) (string, error) {
	doc := map[string]any{}
	if strings.TrimSpace(existingContent) != "" {
		if err := json.Unmarshal([]byte(existingContent), &doc); err != nil {
			return "", fmt.Errorf("parse existing lancer json config: %w", err)
		}
	}
	mcpObj, ok := doc["mcp"].(map[string]any)
	if !ok || mcpObj == nil {
		mcpObj = map[string]any{}
	}
	serversObj, ok := mcpObj["servers"].(map[string]any)
	if !ok || serversObj == nil {
		serversObj = map[string]any{}
	}

	for _, s := range servers {
		entry := map[string]any{}
		switch s.Transport {
		case TransportStreamableHTTP:
			entry["transport"] = TransportStreamableHTTP
			entry["url"] = s.URL
			if len(s.Headers) > 0 {
				entry["headers"] = cloneStringMap(s.Headers)
			}
		default:
			entry["transport"] = TransportStdio
			entry["command"] = s.Command
			if len(s.Args) > 0 {
				entry["args"] = append([]string(nil), s.Args...)
			}
			if len(s.Env) > 0 {
				entry["env"] = cloneStringMap(s.Env)
			}
		}
		serversObj[s.Name] = entry
	}
	mcpObj["servers"] = serversObj
	doc["mcp"] = mcpObj

	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	return string(out) + "\n", nil
}

// ResolveFormat determines the MCP config format for a Harness adapter, preferring
// declarative `spec.context_projection.mcp_config_format`, then falling back to
// config file extension or structural inspection of an existing rendered JSON config.
func ResolveFormat(adapter *harness.Adapter, existing *harness.RenderedConfigFile) string {
	if adapter != nil {
		if f := strings.ToLower(strings.TrimSpace(adapter.Spec.ContextProjection.MCPConfigFormat)); f != "" {
			return f
		}
	}
	checkPath := ""
	if adapter != nil && strings.TrimSpace(adapter.Spec.ContextProjection.MCPConfigPath) != "" {
		checkPath = adapter.Spec.ContextProjection.MCPConfigPath
	} else if existing != nil {
		checkPath = existing.ContainerPath
	}
	if strings.HasSuffix(strings.ToLower(checkPath), ".toml") {
		return FormatCodexTOML
	}
	if existing != nil && strings.TrimSpace(existing.Content) != "" {
		var probe map[string]any
		if json.Unmarshal([]byte(existing.Content), &probe) == nil {
			if mcpVal, ok := probe["mcp"].(map[string]any); ok {
				if _, hasServers := mcpVal["servers"]; hasServers {
					return FormatLancerJSON
				}
			}
		}
	}
	return FormatClaudeJSON
}

// ResolveTargetPath determines the container path where the MCP config should be mounted or merged.
func ResolveTargetPath(adapter *harness.Adapter, existing *harness.RenderedConfigFile, format, isolatedHome string) string {
	target := ""
	if adapter != nil {
		target = strings.TrimSpace(adapter.Spec.ContextProjection.MCPConfigPath)
	}
	if target == "" && existing != nil && (format == FormatLancerJSON || format == FormatCodexTOML) {
		target = strings.TrimSpace(existing.ContainerPath)
	}
	return remapRootPath(target, isolatedHome)
}

// ResolveToolBusMCPBin locates the host `toolbus-mcp` binary (preferring static Linux builds for Docker containers).
func ResolveToolBusMCPBin(explicit, workspaceDir string) string {
	if p := strings.TrimSpace(explicit); p != "" {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			if abs, err := filepath.Abs(p); err == nil {
				return abs
			}
			return p
		}
	}

	arch := runtime.GOARCH
	if arch != "arm64" && arch != "amd64" {
		arch = "amd64"
	}
	linuxArchName := "toolbus-mcp-linux-" + arch

	var candidates []string
	if workspaceDir != "" {
		candidates = append(candidates,
			filepath.Join(workspaceDir, "..", "ToolDock", "bin", linuxArchName),
			filepath.Join(workspaceDir, "..", "ToolDock", "bin", "toolbus-mcp"),
		)
	}
	candidates = append(candidates,
		filepath.Join("..", "ToolDock", "bin", linuxArchName),
		filepath.Join("..", "ToolDock", "bin", "toolbus-mcp"),
	)
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			if abs, err := filepath.Abs(c); err == nil {
				return abs
			}
			return c
		}
	}
	if p, err := exec.LookPath("toolbus-mcp"); err == nil {
		return p
	}
	return ""
}

func remapRootPath(path, isolatedHome string) string {
	p := strings.TrimSpace(path)
	home := strings.TrimRight(strings.TrimSpace(isolatedHome), "/")
	if home != "" && strings.HasPrefix(p, "/root/") {
		return home + strings.TrimPrefix(p, "/root")
	}
	return p
}

func defaultConfigFilename(format string) string {
	switch format {
	case FormatCodexTOML:
		return "config.toml"
	case FormatLancerJSON:
		return "config.json"
	default:
		return "mcp.json"
	}
}

func normalizeTransport(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "stdio":
		return TransportStdio
	case "streamable_http", "http", "streamable-http":
		return TransportStreamableHTTP
	case "tooldock_mcp", "tooldock-mcp", "tooldock":
		return TransportToolDockMCP
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func sanitizeServerName(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "mcp-server"
	}
	return out
}

func formatTOMLKey(k string) string {
	if k == "" {
		return `""`
	}
	bare := true
	for _, r := range k {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			bare = false
			break
		}
	}
	if bare {
		return k
	}
	return strconv.Quote(k)
}

func formatTOMLStringArray(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = strconv.Quote(s)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func formatTOMLInlineTable(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s = %s", formatTOMLKey(k), strconv.Quote(m[k])))
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

func cloneStringMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
