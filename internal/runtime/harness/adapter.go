package harness

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
	"gopkg.in/yaml.v3"
)

// ModelSlotSpec declares a single named model role supported by a Harness
// (e.g. primary, subagent, planner, executor, review).
type ModelSlotSpec struct {
	Label        string `yaml:"label,omitempty" json:"label,omitempty"`
	Env          string `yaml:"env,omitempty" json:"env,omitempty"`
	Required     bool   `yaml:"required,omitempty" json:"required,omitempty"`
	FallbackSlot string `yaml:"fallback_slot,omitempty" json:"fallback_slot,omitempty"`
}

// ModelBinding describes how a blackbox Harness CLI connects to the Model Gateway Sidecar,
// supporting both single-model (`model_env`) and multi-model (`model_slots` / `config_template`) harnesses.
type ModelBinding struct {
	Protocol       string                   `yaml:"protocol" json:"protocol"`
	BaseURLEnv     string                   `yaml:"base_url_env" json:"base_url_env"`
	APIKeyEnv      string                   `yaml:"api_key_env" json:"api_key_env"`
	ModelEnv       string                   `yaml:"model_env,omitempty" json:"model_env,omitempty"`
	BaseURLPath    string                   `yaml:"base_url_path,omitempty" json:"base_url_path,omitempty"`
	ModelSlots     map[string]ModelSlotSpec `yaml:"model_slots,omitempty" json:"model_slots,omitempty"`
	ConfigPath     string                   `yaml:"config_path,omitempty" json:"config_path,omitempty"`
	ConfigTemplate string                   `yaml:"config_template,omitempty" json:"config_template,omitempty"`
}

// EffectiveModelSlots returns the harness's declared model_slots, or promotes
// legacy single `model_env` into a `"primary"` slot when `model_slots` is empty.
func (mb ModelBinding) EffectiveModelSlots() map[string]ModelSlotSpec {
	if len(mb.ModelSlots) > 0 {
		out := make(map[string]ModelSlotSpec, len(mb.ModelSlots))
		for k, v := range mb.ModelSlots {
			out[k] = v
		}
		return out
	}
	if mb.ModelEnv != "" {
		return map[string]ModelSlotSpec{
			"primary": {
				Label:    "Primary",
				Env:      mb.ModelEnv,
				Required: true,
			},
		}
	}
	return nil
}

// ContextProjection describes where ContextDock assets (instructions, skills, MCP config) mount.
type ContextProjection struct {
	InstructionFile string `yaml:"instruction_file,omitempty" json:"instruction_file,omitempty"`
	SkillsDir       string `yaml:"skills_dir,omitempty" json:"skills_dir,omitempty"`
	MCPConfigPath   string `yaml:"mcp_config_path,omitempty" json:"mcp_config_path,omitempty"`
	MCPConfigFormat string `yaml:"mcp_config_format,omitempty" json:"mcp_config_format,omitempty"`
}

// ToolbusAttach describes ToolDock Unix socket and shim mount points.
type ToolbusAttach struct {
	SocketMount string `yaml:"socket_mount,omitempty" json:"socket_mount,omitempty"`
	ShimsBin    string `yaml:"shims_bin,omitempty" json:"shims_bin,omitempty"`
	ProfileHook string `yaml:"profile_hook,omitempty" json:"profile_hook,omitempty"`
}

const (
	DefaultLayerMount = "/opt/prism-harness"
	// Use /run/prism-harness-home rather than /tmp: Codex CLI explicitly refuses to
	// create helper binaries (e.g. apply_patch) when CODEX_HOME is inside /tmp.
	DefaultIsolatedHomeDir = "/run/prism-harness-home"
	DefaultBasePATH        = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	DefaultBaseImage       = "debian:bookworm-slim"

	DefaultToolbusSocketMount = "/run/toolbus"
	DefaultToolbusShimsBin    = "/opt/tool-shims/bin"
	DefaultToolbusProfileHook = "/etc/profile.d/tooldock.sh"
)

// AdapterSpec mirrors the declarative `spec:` block of adapters/harnesses/*.yaml.
type AdapterSpec struct {
	Image             string            `yaml:"image,omitempty" json:"image,omitempty"`
	WorkDir           string            `yaml:"work_dir,omitempty" json:"work_dir,omitempty"`
	Entrypoint        []string          `yaml:"entrypoint,omitempty" json:"entrypoint,omitempty"`
	LayerImage        string            `yaml:"layer_image,omitempty" json:"layer_image,omitempty"`
	LayerMount        string            `yaml:"layer_mount,omitempty" json:"layer_mount,omitempty"`
	LayerBinDir       string            `yaml:"layer_bin_dir,omitempty" json:"layer_bin_dir,omitempty"`
	LayerInvokeCmd    []string          `yaml:"layer_invoke_cmd,omitempty" json:"layer_invoke_cmd,omitempty"`
	ResumeCmd         []string          `yaml:"resume_cmd,omitempty" json:"resume_cmd,omitempty"`
	LayerResumeCmd    []string          `yaml:"layer_resume_cmd,omitempty" json:"layer_resume_cmd,omitempty"`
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

// SupportsLayerInjection reports whether this harness declares a read-only OCI layer image
// for Mode B (`inject_harness`) execution inside unmodified BenchPod containers.
func (a *Adapter) SupportsLayerInjection() bool {
	return a != nil && strings.TrimSpace(a.Spec.LayerImage) != ""
}

// HasMonolithicImage reports whether this harness declares a standalone container `spec.image`.
func (a *Adapter) HasMonolithicImage() bool {
	return a != nil && strings.TrimSpace(a.Spec.Image) != ""
}

// SupportsColdResume reports whether this harness declares a cold-resume command
// (`spec.resume_cmd` or `spec.layer_resume_cmd` in Mode B) so trials can be cold-swapped
// cleanly across container restarts while preserving /workspace and harness-state.
func (a *Adapter) SupportsColdResume(injectLayer bool) bool {
	if a == nil {
		return false
	}
	if injectLayer && len(a.Spec.LayerResumeCmd) > 0 {
		return true
	}
	return len(a.Spec.ResumeCmd) > 0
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
	// Implicit ToolBus attach defaults so adapters never need boilerplate repetition
	if spec.ToolbusAttach.SocketMount == "" {
		spec.ToolbusAttach.SocketMount = DefaultToolbusSocketMount
	}
	if spec.ToolbusAttach.ShimsBin == "" {
		spec.ToolbusAttach.ShimsBin = DefaultToolbusShimsBin
	}
	if spec.ToolbusAttach.ProfileHook == "" {
		spec.ToolbusAttach.ProfileHook = DefaultToolbusProfileHook
	}
	if spec.LayerImage != "" {
		if spec.LayerMount == "" {
			spec.LayerMount = DefaultLayerMount
		}
		if spec.LayerBinDir == "" {
			spec.LayerBinDir = strings.TrimRight(spec.LayerMount, "/") + "/bin"
		}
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
	ModelID             string            // Fallback single model ID when SlotAliases is empty
	SlotAliases         map[string]string // Optional slot -> gateway alias (e.g. primary -> "slot/primary", subagent -> "slot/subagent")
	Instruction         string
	WorkspaceDir        string // Container workspace path, default "/workspace"
	GatewayURL          string   // Default "http://model-gateway:8080"
	ProxyURL            string   // Empty when offline; "http://netdock-proxy:8081" when NetDock active
	NoProxyHosts        []string // Extra target/service hostnames that must bypass HTTP_PROXY
	CACertContainerPath string   // e.g. "/etc/prismbench/netdock-ca.crt" when NetDock MITM CA exists
	ExtraEnv            map[string]string

	// Mode B (`inject_harness`) fields: inject read-only Harness layer into unmodified BenchPod.
	InjectLayer     bool
	NativePath      string // BenchPod's native PATH (kept FIRST!)
	ToolDockEnabled bool   // Appends /opt/tool-shims/bin LAST when true in Mode B
	IsolatedHomeDir string // Default "/run/prism-harness-home"

	// Cold-swap resume fields: when Resume is true, Render uses `resume_cmd` / `layer_resume_cmd`
	// and expands `{{resume_prompt}}` (falling back to `{{instruction}}`).
	Resume       bool
	ResumePrompt string
}

// RenderedConfigFile represents an optional rendered multi-model config file to bind-mount into the Harness.
type RenderedConfigFile struct {
	ContainerPath string
	Content       string
}

// RenderedInvocation is the concrete Docker container specification produced by Adapter.Render.
type RenderedInvocation struct {
	Image       string
	LayerImage  string
	LayerMount  string
	LayerBinDir string
	WorkDir     string
	Entrypoint  []string
	Cmd         []string
	Env         []string
	EnvMap      map[string]string
	ConfigFile  *RenderedConfigFile
}

// Render resolves env vars, model slots (with fallback_slot inheritance), optional config_template,
// proxy/CA wiring, and invoke_cmd templates.
func (a *Adapter) Render(rctx RenderContext) (*RenderedInvocation, error) {
	if a == nil {
		return nil, fmt.Errorf("adapter is nil")
	}
	if rctx.InjectLayer {
		if strings.TrimSpace(a.Spec.LayerImage) == "" {
			return nil, fmt.Errorf("harness %q does not define spec.layer_image for Mode B inject_harness", a.ID)
		}
	} else if strings.TrimSpace(a.Spec.Image) == "" {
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
	trialAPIKey := "prism-trial-" + rctx.TrialID
	if mb.BaseURLEnv != "" {
		envMap[mb.BaseURLEnv] = baseURL
	}
	if mb.APIKeyEnv != "" {
		envMap[mb.APIKeyEnv] = trialAPIKey
	}

	// Resolve multi-model slots (with automatic fallback_slot chain to primary / ModelID)
	effectiveSlots := mb.EffectiveModelSlots()
	resolvedSlotValues := map[string]string{}
	for k, v := range rctx.SlotAliases {
		if v != "" {
			resolvedSlotValues[k] = v
		}
	}
	for slotName := range effectiveSlots {
		val := resolveSlotAlias(slotName, effectiveSlots, rctx.SlotAliases, rctx.ModelID)
		if val != "" {
			resolvedSlotValues[slotName] = val
		}
	}

	for _, slotName := range sortedSlotKeys(effectiveSlots) {
		spec := effectiveSlots[slotName]
		if spec.Env != "" {
			if val := resolvedSlotValues[slotName]; val != "" {
				envMap[spec.Env] = val
			}
		}
	}

	// Backward compatibility: if legacy ModelEnv wasn't filled via EffectiveModelSlots, fill it now.
	primaryModelValue := resolvedSlotValues["primary"]
	if primaryModelValue == "" {
		primaryModelValue = rctx.ModelID
	}
	if mb.ModelEnv != "" && envMap[mb.ModelEnv] == "" && primaryModelValue != "" {
		envMap[mb.ModelEnv] = primaryModelValue
	}

	// Standard isolated runtime home env vars whenever IsolatedHomeDir is provided or Mode B is active.
	homeDir := strings.TrimRight(strings.TrimSpace(rctx.IsolatedHomeDir), "/")
	if homeDir == "" && rctx.InjectLayer {
		homeDir = DefaultIsolatedHomeDir
	}
	if homeDir != "" {
		envMap["HOME"] = homeDir
		envMap["XDG_CONFIG_HOME"] = homeDir + "/.config"
		envMap["XDG_CACHE_HOME"] = homeDir + "/.cache"
		envMap["XDG_DATA_HOME"] = homeDir + "/.local/share"
		envMap["XDG_STATE_HOME"] = homeDir + "/.local/state"
		envMap["CODEX_HOME"] = homeDir + "/.codex"
		envMap["CLAUDE_CONFIG_DIR"] = homeDir + "/.claude"
		envMap["LANCER_SESSIONS_ROOT"] = homeDir + "/lancer-sessions"
	}

	// Optional config_template rendering for harnesses configured via JSON/YAML/TOML file
	var configFile *RenderedConfigFile
	if mb.ConfigPath != "" && mb.ConfigTemplate != "" {
		pairs := []string{
			"{{base_url}}", baseURL,
			"{{api_key}}", trialAPIKey,
			"{{trial_id}}", rctx.TrialID,
			"{{model}}", primaryModelValue,
		}
		slotKeys := make([]string, 0, len(resolvedSlotValues))
		for k := range resolvedSlotValues {
			slotKeys = append(slotKeys, k)
		}
		sort.Strings(slotKeys)
		for _, sk := range slotKeys {
			pairs = append(pairs, "{{slot."+sk+"}}", resolvedSlotValues[sk])
		}
		content := strings.NewReplacer(pairs...).Replace(mb.ConfigTemplate)
		cfgTarget := mb.ConfigPath
		if homeDir != "" && strings.HasPrefix(cfgTarget, "/root/") {
			cfgTarget = homeDir + strings.TrimPrefix(cfgTarget, "/root")
		}
		configFile = &RenderedConfigFile{
			ContainerPath: cfgTarget,
			Content:       content,
		}
	}

	// NetDock proxy & CA wiring (only when NetDock sidecar is active)
	if rctx.ProxyURL != "" {
		envMap["HTTP_PROXY"] = rctx.ProxyURL
		envMap["HTTPS_PROXY"] = rctx.ProxyURL
		envMap["http_proxy"] = rctx.ProxyURL
		envMap["https_proxy"] = rctx.ProxyURL
		noProxy := BuildNoProxyCSV(rctx.NoProxyHosts)
		envMap["NO_PROXY"] = noProxy
		envMap["no_proxy"] = noProxy
	}
	if rctx.CACertContainerPath != "" {
		envMap["SSL_CERT_FILE"] = rctx.CACertContainerPath
		envMap["NODE_EXTRA_CA_CERTS"] = rctx.CACertContainerPath
		envMap["REQUESTS_CA_BUNDLE"] = rctx.CACertContainerPath
		envMap["CURL_CA_BUNDLE"] = rctx.CACertContainerPath
		envMap["PIP_CERT"] = rctx.CACertContainerPath
		envMap["GIT_SSL_CAINFO"] = rctx.CACertContainerPath
	}

	// Caller-supplied extra env (e.g. smoke harness test URLs, ToolDock env)
	for k, v := range rctx.ExtraEnv {
		if rctx.InjectLayer && k == "PATH" {
			// In Mode B, never allow ToolDock's default prefix PATH to clobber BenchPod native PATH!
			continue
		}
		envMap[k] = v
	}

	// Mode B (`inject_harness`): build BenchPod-first suffix PATH.
	layerMount := a.Spec.LayerMount
	layerBinDir := a.Spec.LayerBinDir
	if rctx.InjectLayer {
		if layerMount == "" {
			layerMount = DefaultLayerMount
		}
		if layerBinDir == "" {
			layerBinDir = strings.TrimRight(layerMount, "/") + "/bin"
		}
		envMap["PATH"] = BuildModeBSuffixPATH(rctx.NativePath, layerBinDir, rctx.ToolDockEnabled)
	}

	// Render invoke_cmd / resume_cmd (or layer_* variants in Mode B) placeholders
	resumePrompt := rctx.ResumePrompt
	if strings.TrimSpace(resumePrompt) == "" {
		resumePrompt = rctx.Instruction
	}
	replacer := strings.NewReplacer(
		"{{instruction}}", rctx.Instruction,
		"{{resume_prompt}}", resumePrompt,
		"{{model}}", primaryModelValue,
		"{{trial_id}}", rctx.TrialID,
		"{{workspace}}", wsDir,
	)
	var rawCmd []string
	if rctx.Resume {
		if rctx.InjectLayer && len(a.Spec.LayerResumeCmd) > 0 {
			rawCmd = a.Spec.LayerResumeCmd
		} else if len(a.Spec.ResumeCmd) > 0 {
			rawCmd = a.Spec.ResumeCmd
		} else {
			return nil, fmt.Errorf("harness %q does not declare spec.resume_cmd for cold resume", a.ID)
		}
	} else {
		rawCmd = a.Spec.InvokeCmd
		if rctx.InjectLayer && len(a.Spec.LayerInvokeCmd) > 0 {
			rawCmd = a.Spec.LayerInvokeCmd
		}
	}
	cmd := make([]string, 0, len(rawCmd))
	for _, arg := range rawCmd {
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
		Image:       a.Spec.Image,
		LayerImage:  a.Spec.LayerImage,
		LayerMount:  layerMount,
		LayerBinDir: layerBinDir,
		WorkDir:     wsDir,
		Entrypoint:  a.Spec.Entrypoint,
		Cmd:         cmd,
		Env:         envSlice,
		EnvMap:      envMap,
		ConfigFile:  configFile,
	}, nil
}

// BuildModeBSuffixPATH constructs `PATH` for Mode B (`inject_harness`) preserving strict
// BenchPod precedence: `<benchpod_native_PATH>:<layer_bin_dir>[:/opt/tool-shims/bin]`.
func BuildModeBSuffixPATH(nativePath, layerBinDir string, toolDockEnabled bool) string {
	base := strings.TrimSpace(nativePath)
	if base == "" {
		base = DefaultBasePATH
	}
	var segments []string
	seen := map[string]bool{}
	add := func(raw string) {
		for _, part := range strings.Split(raw, ":") {
			p := strings.TrimSpace(part)
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			segments = append(segments, p)
		}
	}
	add(base)
	add(layerBinDir)
	if toolDockEnabled {
		add("/opt/tool-shims/bin")
	}
	return strings.Join(segments, ":")
}

// BuildNoProxyCSV merges PrismBench internal control-plane hostnames with optional
// benchmark target hostnames into a deduplicated NO_PROXY CSV list.
func BuildNoProxyCSV(extraHosts []string) string {
	base := []string{"model-gateway", "localhost", "127.0.0.1"}
	seen := make(map[string]bool, len(base)+len(extraHosts))
	out := make([]string, 0, len(base)+len(extraHosts))
	for _, h := range base {
		seen[h] = true
		out = append(out, h)
	}
	for _, h := range extraHosts {
		t := strings.TrimSpace(h)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return strings.Join(out, ",")
}

func resolveSlotAlias(slotName string, specs map[string]ModelSlotSpec, aliases map[string]string, fallbackModel string) string {
	visited := map[string]bool{}
	cur := slotName
	for i := 0; i < 6 && cur != ""; i++ {
		if visited[cur] {
			break
		}
		visited[cur] = true
		if val := strings.TrimSpace(aliases[cur]); val != "" {
			return val
		}
		spec, ok := specs[cur]
		if !ok || spec.FallbackSlot == "" {
			break
		}
		cur = spec.FallbackSlot
	}
	if primary := strings.TrimSpace(aliases["primary"]); primary != "" {
		return primary
	}
	return fallbackModel
}

func sortedSlotKeys(m map[string]ModelSlotSpec) []string {
	var out, rest []string
	for k := range m {
		if k == "primary" {
			out = append(out, k)
		} else {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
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
