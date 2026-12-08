package harness

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
	"gopkg.in/yaml.v3"
)

// ModelBinding describes how a blackbox Harness CLI connects to the Model Gateway Sidecar.
type ModelBinding struct {
	Protocol    string `yaml:"protocol" json:"protocol"`
	BaseURLEnv  string `yaml:"base_url_env" json:"base_url_env"`
	APIKeyEnv   string `yaml:"api_key_env" json:"api_key_env"`
	ModelEnv    string `yaml:"model_env" json:"model_env"`
	BaseURLPath string `yaml:"base_url_path,omitempty" json:"base_url_path,omitempty"`
}

// ContextProjection describes where ContextDock assets (instructions, skills, MCP config) mount.
type ContextProjection struct {
	InstructionFile string `yaml:"instruction_file,omitempty" json:"instruction_file,omitempty"`
	SkillsDir       string `yaml:"skills_dir,omitempty" json:"skills_dir,omitempty"`
	MCPConfigPath   string `yaml:"mcp_config_path,omitempty" json:"mcp_config_path,omitempty"`
}

// ToolbusAttach describes ToolDock Unix socket and shim mount points.
type ToolbusAttach struct {
	SocketMount string `yaml:"socket_mount,omitempty" json:"socket_mount,omitempty"`
	ShimsBin    string `yaml:"shims_bin,omitempty" json:"shims_bin,omitempty"`
	ProfileHook string `yaml:"profile_hook,omitempty" json:"profile_hook,omitempty"`
}

// AdapterSpec mirrors the declarative `spec:` block of adapters/harnesses/*.yaml.
type AdapterSpec struct {
	Image             string            `yaml:"image" json:"image"`
	WorkDir           string            `yaml:"work_dir,omitempty" json:"work_dir,omitempty"`
	Entrypoint        []string          `yaml:"entrypoint,omitempty" json:"entrypoint,omitempty"`
	ModelBinding      ModelBinding      `yaml:"model_binding" json:"model_binding"`
	ContextProjection ContextProjection `yaml:"context_projection,omitempty" json:"context_projection,omitempty"`
	ToolbusAttach     ToolbusAttach     `yaml:"toolbus_attach,omitempty" json:"toolbus_attach,omitempty"`
	InvokeCmd         []string          `yaml:"invoke_cmd,omitempty" json:"invoke_cmd,omitempty"`
	Env               map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	Extra             map[string]any    `yaml:"extra,omitempty" json:"extra,omitempty"`
}

// Adapter is a parsed HarnessDock declarative adapter.
type Adapter struct {
	ID   string
	Name string
	Spec AdapterSpec
}

// LoadFile loads a Harness Adapter directly from a YAML file.
func LoadFile(path string) (*Adapter, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read harness adapter %q: %w", path, err)
	}
	var asset domain.Asset
	if err := yaml.Unmarshal(raw, &asset); err != nil {
		return nil, fmt.Errorf("parse harness adapter %q: %w", path, err)
	}
	return FromAsset(&asset)
}

// FromAsset parses a domain.Asset of kind "harness" into an Adapter.
func FromAsset(asset *domain.Asset) (*Adapter, error) {
	if asset == nil {
		return nil, fmt.Errorf("harness asset is nil")
	}
	raw, err := yaml.Marshal(asset.Spec)
	if err != nil {
		return nil, fmt.Errorf("marshal harness %q spec: %w", asset.ID, err)
	}
	var spec AdapterSpec
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		return nil, fmt.Errorf("decode harness %q spec: %w", asset.ID, err)
	}
	if spec.WorkDir == "" {
		spec.WorkDir = "/workspace"
	}
	return &Adapter{
		ID:   asset.ID,
		Name: asset.Name,
		Spec: spec,
	}, nil
}

// RenderContext supplies runtime parameters for rendering a Harness container invocation.
type RenderContext struct {
	JobID               string
	TrialID             string
	ModelID             string
	Instruction         string
	WorkspaceDir        string // Container workspace path, default "/workspace"
	GatewayURL          string // Default "http://model-gateway:8080"
	ProxyURL            string // Empty when offline; "http://netdock-proxy:8081" when NetDock active
	CACertContainerPath string // e.g. "/etc/prismbench/netdock-ca.crt" when NetDock MITM CA exists
	ExtraEnv            map[string]string
}

// RenderedInvocation is the concrete Docker container specification produced by Adapter.Render.
type RenderedInvocation struct {
	Image      string
	WorkDir    string
	Entrypoint []string
	Cmd        []string
	Env        []string
	EnvMap     map[string]string
}

// Render resolves env vars, model binding, proxy/CA wiring, and invoke_cmd templates.
func (a *Adapter) Render(rctx RenderContext) (*RenderedInvocation, error) {
	if a == nil {
		return nil, fmt.Errorf("adapter is nil")
	}
	if strings.TrimSpace(a.Spec.Image) == "" {
		return nil, fmt.Errorf("harness %q has empty spec.image", a.ID)
	}

	wsDir := rctx.WorkspaceDir
	if wsDir == "" {
		wsDir = a.Spec.WorkDir
	}
	if wsDir == "" {
		wsDir = "/workspace"
	}

	gwURL := strings.TrimRight(rctx.GatewayURL, "/")
	if gwURL == "" {
		gwURL = "http://model-gateway:8080"
	}

	envMap := map[string]string{
		"PRISM_TRIAL_ID": rctx.TrialID,
		"PRISM_JOB_ID":   rctx.JobID,
	}

	// Static adapter env defaults
	for k, v := range a.Spec.Env {
		envMap[k] = v
	}

	// Model binding: NEVER inject real upstream API keys into Harness!
	mb := a.Spec.ModelBinding
	baseURL := computeGatewayBaseURL(gwURL, mb)
	if mb.BaseURLEnv != "" {
		envMap[mb.BaseURLEnv] = baseURL
	}
	if mb.APIKeyEnv != "" {
		envMap[mb.APIKeyEnv] = "prism-trial-" + rctx.TrialID
	}
	if mb.ModelEnv != "" && rctx.ModelID != "" {
		envMap[mb.ModelEnv] = rctx.ModelID
	}

	// NetDock proxy & CA wiring (only when NetDock sidecar is active)
	if rctx.ProxyURL != "" {
		envMap["HTTP_PROXY"] = rctx.ProxyURL
		envMap["HTTPS_PROXY"] = rctx.ProxyURL
		envMap["http_proxy"] = rctx.ProxyURL
		envMap["https_proxy"] = rctx.ProxyURL
		envMap["NO_PROXY"] = "model-gateway,localhost,127.0.0.1"
		envMap["no_proxy"] = "model-gateway,localhost,127.0.0.1"
	}
	if rctx.CACertContainerPath != "" {
		envMap["SSL_CERT_FILE"] = rctx.CACertContainerPath
		envMap["NODE_EXTRA_CA_CERTS"] = rctx.CACertContainerPath
		envMap["REQUESTS_CA_BUNDLE"] = rctx.CACertContainerPath
		envMap["CURL_CA_BUNDLE"] = rctx.CACertContainerPath
	}

	// Caller-supplied extra env (e.g. smoke harness test URLs)
	for k, v := range rctx.ExtraEnv {
		envMap[k] = v
	}

	// Render invoke_cmd placeholders
	replacer := strings.NewReplacer(
		"{{instruction}}", rctx.Instruction,
		"{{model}}", rctx.ModelID,
		"{{trial_id}}", rctx.TrialID,
		"{{workspace}}", wsDir,
	)
	cmd := make([]string, 0, len(a.Spec.InvokeCmd))
	for _, arg := range a.Spec.InvokeCmd {
		cmd = append(cmd, replacer.Replace(arg))
	}

	keys := make([]string, 0, len(envMap))
	for k := range envMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	envSlice := make([]string, 0, len(keys))
	for _, k := range keys {
		envSlice = append(envSlice, k+"="+envMap[k])
	}

	return &RenderedInvocation{
		Image:      a.Spec.Image,
		WorkDir:    wsDir,
		Entrypoint: a.Spec.Entrypoint,
		Cmd:        cmd,
		Env:        envSlice,
		EnvMap:     envMap,
	}, nil
}

func computeGatewayBaseURL(gatewayURL string, mb ModelBinding) string {
	if mb.BaseURLPath != "" {
		return gatewayURL + "/" + strings.TrimLeft(mb.BaseURLPath, "/")
	}
	switch strings.ToLower(strings.TrimSpace(mb.Protocol)) {
	case "openai_chat", "openai_responses", "openai":
		return gatewayURL + "/v1"
	case "anthropic_messages", "anthropic":
		return gatewayURL
	default:
		return gatewayURL + "/v1"
	}
}
