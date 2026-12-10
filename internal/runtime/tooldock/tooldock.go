package tooldock

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"gopkg.in/yaml.v3"
)

const (
	ModeNone           = "none"
	ModeSharedPool     = "shared_pool"
	ModeEphemeralStack = "ephemeral_stack"

	DefaultToolBusPath = "/opt/tool-shims/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
)

// CommandRunner abstracts invoking the external `tooldock` CLI binary for unit testing.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) (stdout, stderr string, err error)
}

type execCommandRunner struct{}

func (execCommandRunner) Run(ctx context.Context, name string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

// Config configures the ToolDock bridge manager.
type Config struct {
	ToolDockBin      string         // Explicit path to `tooldock` binary (auto-discovers if empty)
	DefaultStackPath string         // Optional default `tooldock.yaml` stack path
	WorkspaceDir     string         // Workspace root for resolving relative paths in toolset specs
	Docker           *docker.Client // Docker client for `docker compose up/down`
	Runner           CommandRunner  // Optional command runner override (tests)
}

// Manager prepares ToolDock mounts/env for Harness containers in either Shared Pool
// Attach Mode or Per-Trial Ephemeral Stack Mode.
type Manager struct {
	toolDockBin      string
	defaultStackPath string
	workspaceDir     string
	docker           *docker.Client
	runner           CommandRunner
}

// Attachment describes the Docker mounts, env vars, and cleanup hook to attach a
// ToolDock stack or shared pool to a Harness container.
type Attachment struct {
	Mode        string
	Project     string
	Pods        []string
	CatalogPath string
	Mounts      []docker.Mount
	Env         map[string]string
	Cleanup     func(ctx context.Context) error
	Notes       []string
}

// NewManager creates a ToolDock Manager.
func NewManager(cfg Config) *Manager {
	runner := cfg.Runner
	if runner == nil {
		runner = execCommandRunner{}
	}
	cli := cfg.Docker
	if cli == nil {
		cli = docker.NewClient()
	}
	return &Manager{
		toolDockBin:      cfg.ToolDockBin,
		defaultStackPath: cfg.DefaultStackPath,
		workspaceDir:     cfg.WorkspaceDir,
		docker:           cli,
		runner:           runner,
	}
}

// PrepareOptions controls sandbox networking, proxy/CA injection, and trace logging
// for per-trial ephemeral ToolDock pods.
type PrepareOptions struct {
	// DefaultNetInternal marks ToolDock's own `networks.default` as `internal: true`
	// so pods have kernel-level zero direct internet route (all external traffic must
	// go through NetDock proxy when enabled, and offline mode has zero escape).
	DefaultNetInternal bool
	// ExternalNetworks lists existing Docker networks (e.g. trial internal net with
	// netdock-proxy + benchmark target networks) to attach every ToolDock pod to.
	ExternalNetworks []string
	// PodEnv lists extra environment variables injected into every ToolDock pod
	// (e.g. HTTP_PROXY/HTTPS_PROXY/NO_PROXY/SSL_CERT_FILE, TOOLBUS_TRACE_FILE).
	PodEnv map[string]string
	// PodMounts lists extra bind mounts injected into every ToolDock pod
	// (e.g. NetDock CA cert :ro, trial logs dir :/logs).
	PodMounts []docker.Mount
	// Labels lists Docker labels attached to every ToolDock pod service
	// (e.g. prismbench.managed=true, prismbench.trial=<trialID>).
	Labels map[string]string
}

// Prepare inspects stacked toolset assets and prepares ToolDock mounts + env for the trial.
// Returns a clean no-op Attachment when toolset assets are metadata-only (neither `project`
// nor `tooldock_yaml` specified) so Stage 1 trials continue seamlessly.
func (m *Manager) Prepare(
	ctx context.Context,
	trialID string,
	trialDir string,
	toolsetAssets []*domain.Asset,
) (*Attachment, error) {
	return m.PrepareWithOptions(ctx, trialID, trialDir, toolsetAssets, PrepareOptions{})
}

// PrepareWithOptions is Prepare with explicit per-trial sandbox networking, proxy/CA,
// and trace-log injection options for ephemeral ToolDock stacks.
func (m *Manager) PrepareWithOptions(
	ctx context.Context,
	trialID string,
	trialDir string,
	toolsetAssets []*domain.Asset,
	opts PrepareOptions,
) (*Attachment, error) {
	noop := &Attachment{
		Mode:    ModeNone,
		Env:     map[string]string{},
		Cleanup: func(context.Context) error { return nil },
	}
	if len(toolsetAssets) == 0 {
		return noop, nil
	}

	var sharedProject, sharedOutDir string
	var stackYAMLPath string
	var mergedPods []string
	var mergedLayers []string

	for _, asset := range toolsetAssets {
		if asset == nil || asset.Spec == nil {
			continue
		}
		if p := getString(asset.Spec, "project"); p != "" && sharedProject == "" {
			sharedProject = p
			sharedOutDir = getString(asset.Spec, "out_dir")
		}
		if y := getString(asset.Spec, "tooldock_yaml"); y != "" && stackYAMLPath == "" {
			stackYAMLPath = y
		}
		mergedPods = mergeUnique(mergedPods, getStringSlice(asset.Spec, "pods"))
		mergedLayers = mergeUnique(mergedLayers, getStringSlice(asset.Spec, "layers"))
		mergedLayers = mergeUnique(mergedLayers, getStringSlice(asset.Spec, "python_layers"))
	}

	// Mode 1: Shared Pool Attach Mode (when `spec.project` is provided without ephemeral `tooldock_yaml`)
	if sharedProject != "" && stackYAMLPath == "" {
		return m.prepareSharedPool(trialID, sharedProject, sharedOutDir), nil
	}

	// Mode 2: Per-Trial Ephemeral Stack Mode (explicit `tooldock_yaml`, or defaultStackPath + pods/layers)
	if stackYAMLPath == "" && m.defaultStackPath != "" && (len(mergedPods) > 0 || len(mergedLayers) > 0) {
		stackYAMLPath = m.defaultStackPath
	}
	if stackYAMLPath != "" {
		return m.prepareEphemeralStack(ctx, trialID, trialDir, stackYAMLPath, mergedPods, mergedLayers, opts)
	}

	// Metadata-only starter toolset adapter (e.g. cyber-basic.yaml without live stack binding)
	noop.Notes = append(noop.Notes, "toolset assets specify neither tooldock project nor tooldock_yaml; skipping ToolDock mount")
	return noop, nil
}

func (m *Manager) prepareSharedPool(trialID, project, outDir string) *Attachment {
	mounts := []docker.Mount{
		{HostPath: project + "-toolbus-bus", ContainerPath: "/run/toolbus", ReadOnly: true},
		{HostPath: project + "-toolbus-shims", ContainerPath: "/opt/tool-shims/bin", ReadOnly: true},
	}

	var notes []string
	catalogPath := ""
	if outDir != "" {
		resolvedOut := m.resolvePath(outDir)
		profilePath := filepath.Join(resolvedOut, "tooldock-profile.sh")
		if info, err := os.Stat(profilePath); err == nil && !info.IsDir() {
			mounts = append(mounts, docker.Mount{
				HostPath:      profilePath,
				ContainerPath: "/etc/profile.d/tooldock.sh",
				ReadOnly:      true,
			})
		} else {
			notes = append(notes, fmt.Sprintf("tooldock-profile.sh not found at %s (skipping profile hook)", profilePath))
		}
		candidateCatalog := filepath.Join(resolvedOut, "catalog.json")
		if info, err := os.Stat(candidateCatalog); err == nil && !info.IsDir() {
			catalogPath = candidateCatalog
		}
	}

	return &Attachment{
		Mode:        ModeSharedPool,
		Project:     project,
		CatalogPath: catalogPath,
		Mounts:      mounts,
		Env:         BuildToolBusEnv(trialID),
		Cleanup:     func(context.Context) error { return nil }, // Never tear down shared pool!
		Notes:       notes,
	}
}

func (m *Manager) prepareEphemeralStack(
	ctx context.Context,
	trialID string,
	trialDir string,
	stackYAMLPath string,
	pods []string,
	layers []string,
	opts PrepareOptions,
) (*Attachment, error) {
	bin, err := m.resolveToolDockBin()
	if err != nil {
		return nil, err
	}

	absStack := m.resolvePath(stackYAMLPath)
	rawStack, err := os.ReadFile(absStack)
	if err != nil {
		return nil, fmt.Errorf("read tooldock stack %q: %w", absStack, err)
	}

	absTrialDir, err := filepath.Abs(trialDir)
	if err != nil {
		return nil, err
	}
	tdOutDir := filepath.Join(absTrialDir, "tooldock")
	if err := os.MkdirAll(tdOutDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir %s: %w", tdOutDir, err)
	}

	projectName := fmt.Sprintf("prism-%s-td", sanitizeName(trialID))
	trialWorkspace := filepath.Join(absTrialDir, "workspace")

	// Rewrite only `project` and `workspace.host_path` into a trial-scoped copy so concurrent
	// trials get isolated Docker volumes and matching /workspace mounts. All layer DAG
	// composition, diamond deduplication, and host pod placement are delegated natively to ToolDock.
	rewritten, err := rewriteTrialStackYAML(rawStack, projectName, trialWorkspace)
	if err != nil {
		return nil, fmt.Errorf("prepare trial tooldock stack: %w", err)
	}
	trialStackPath := filepath.Join(tdOutDir, "stack.yaml")
	if err := os.WriteFile(trialStackPath, rewritten, 0o644); err != nil {
		return nil, fmt.Errorf("write %s: %w", trialStackPath, err)
	}

	renderArgs := []string{"render", "-f", trialStackPath, "-o", tdOutDir}
	if len(pods) > 0 {
		renderArgs = append(renderArgs, "--pods", strings.Join(pods, ","))
	} else if len(layers) > 0 {
		// Layer-only selection: pass --pods none so ToolDock auto-activates only the compatible fallback host pod(s).
		renderArgs = append(renderArgs, "--pods", "none")
	}
	if len(layers) > 0 {
		renderArgs = append(renderArgs, "--layers", strings.Join(layers, ","))
	}
	renderArgs = append(renderArgs, "--no-harness")

	if _, stderr, err := m.runner.Run(ctx, bin, renderArgs...); err != nil {
		return nil, fmt.Errorf("tooldock render failed: %w (%s)", err, strings.TrimSpace(stderr))
	}

	composePath := filepath.Join(tdOutDir, "docker-compose.generated.yml")
	var releaseSubnet func()
	if info, statErr := os.Stat(composePath); statErr == nil && !info.IsDir() {
		const maxAttempts = 8
		pool := m.docker.SubnetPool()
		var collidedReleases []func()
		releaseCollided := func() {
			for _, rel := range collidedReleases {
				rel()
			}
		}

		var upErr error
		for attempt := 0; attempt < maxAttempts; attempt++ {
			cidr, rel, allocErr := pool.Allocate()
			if allocErr != nil {
				releaseCollided()
				return nil, fmt.Errorf("allocate tooldock compose subnet: %w", allocErr)
			}
			if injErr := patchGeneratedCompose(composePath, cidr, opts); injErr != nil {
				rel()
				releaseCollided()
				return nil, fmt.Errorf("patch tooldock compose sandbox: %w", injErr)
			}
			upErr = m.docker.ComposeUp(ctx, composePath)
			if upErr == nil {
				releaseSubnet = rel
				break
			}
			if docker.IsSubnetOverlapError(upErr.Error()) {
				collidedReleases = append(collidedReleases, rel)
				continue
			}
			rel()
			releaseCollided()
			return nil, fmt.Errorf("start ephemeral tooldock stack: %w", upErr)
		}
		releaseCollided()
		if upErr != nil {
			return nil, fmt.Errorf("start ephemeral tooldock stack: %w", upErr)
		}
	} else {
		if err := m.docker.ComposeUp(ctx, composePath); err != nil {
			return nil, fmt.Errorf("start ephemeral tooldock stack: %w", err)
		}
	}

	mounts := []docker.Mount{
		{HostPath: projectName + "-toolbus-bus", ContainerPath: "/run/toolbus", ReadOnly: true},
		{HostPath: projectName + "-toolbus-shims", ContainerPath: "/opt/tool-shims/bin", ReadOnly: true},
	}
	profilePath := filepath.Join(tdOutDir, "tooldock-profile.sh")
	if info, err := os.Stat(profilePath); err == nil && !info.IsDir() {
		mounts = append(mounts, docker.Mount{
			HostPath:      profilePath,
			ContainerPath: "/etc/profile.d/tooldock.sh",
			ReadOnly:      true,
		})
	}

	catalogPath := ""
	candidateCatalog := filepath.Join(tdOutDir, "catalog.json")
	if info, err := os.Stat(candidateCatalog); err == nil && !info.IsDir() {
		catalogPath = candidateCatalog
	}

	cleanup := func(cleanCtx context.Context) error {
		err := m.docker.ComposeDown(cleanCtx, composePath, true)
		if releaseSubnet != nil {
			releaseSubnet()
		}
		return err
	}

	return &Attachment{
		Mode:        ModeEphemeralStack,
		Project:     projectName,
		Pods:        pods,
		CatalogPath: catalogPath,
		Mounts:      mounts,
		Env:         BuildToolBusEnv(trialID),
		Cleanup:     cleanup,
	}, nil
}

// BuildToolBusEnv returns the exact ToolDock Playbook B/D environment variables.
func BuildToolBusEnv(trialID string) map[string]string {
	return map[string]string{
		"TOOLBUS_SOCKET_DIR": "/run/toolbus",
		"TOOLBUS_CLIENT_ID":  trialID,
		"PATH":               DefaultToolBusPath,
	}
}

// MergePodLists merges unique pod names across stacked toolset assets preserving order.
func MergePodLists(toolsetAssets []*domain.Asset) []string {
	var merged []string
	for _, asset := range toolsetAssets {
		if asset == nil || asset.Spec == nil {
			continue
		}
		merged = mergeUnique(merged, getStringSlice(asset.Spec, "pods"))
	}
	return merged
}

func (m *Manager) resolveToolDockBin() (string, error) {
	if m.toolDockBin != "" {
		return m.toolDockBin, nil
	}
	if p, err := exec.LookPath("tooldock"); err == nil {
		return p, nil
	}
	candidates := []string{
		filepath.Join(m.workspaceDir, "..", "ToolDock", "bin", "tooldock"),
		"../ToolDock/bin/tooldock",
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			abs, err := filepath.Abs(c)
			if err == nil {
				return abs, nil
			}
			return c, nil
		}
	}
	return "", fmt.Errorf("tooldock binary not found (set --tooldock-bin or add tooldock to PATH)")
}

func (m *Manager) resolvePath(p string) string {
	if filepath.IsAbs(p) || m.workspaceDir == "" {
		abs, err := filepath.Abs(p)
		if err == nil {
			return abs
		}
		return p
	}
	joined := filepath.Join(m.workspaceDir, p)
	abs, err := filepath.Abs(joined)
	if err == nil {
		return abs
	}
	return joined
}

func rewriteTrialStackYAML(raw []byte, projectName, workspaceHostPath string) ([]byte, error) {
	doc := map[string]any{}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	doc["project"] = projectName
	ws, ok := doc["workspace"].(map[string]any)
	if !ok || ws == nil {
		ws = map[string]any{}
	}
	ws["host_path"] = workspaceHostPath
	if _, hasMount := ws["mount_path"]; !hasMount {
		ws["mount_path"] = "/workspace"
	}
	doc["workspace"] = ws
	return yaml.Marshal(doc)
}

// injectComposeDefaultSubnet merges a compact /28 IPAM subnet into `networks.default`
// inside a generated docker-compose YAML file without disturbing existing services or networks.
func injectComposeDefaultSubnet(composePath, subnet string) error {
	return patchGeneratedCompose(composePath, subnet, PrepareOptions{})
}

// patchGeneratedCompose patches a ToolDock-rendered docker-compose.generated.yml in place:
//   - assigns a compact /28 IPAM subnet to `networks.default` (and marks it `internal: true` when requested)
//   - declares any ExternalNetworks (trial NetDock net + benchmark target nets) as `external: true`
//   - attaches every ToolDock pod service to `default` + ExternalNetworks
//   - injects PodEnv (proxy, NO_PROXY, CA cert env, TOOLBUS_TRACE_FILE) and PodMounts (CA cert, /logs)
func patchGeneratedCompose(composePath, subnet string, opts PrepareOptions) error {
	raw, err := os.ReadFile(composePath)
	if err != nil {
		return fmt.Errorf("read compose file %q: %w", composePath, err)
	}
	doc := map[string]any{}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parse compose file %q: %w", composePath, err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	networks, ok := doc["networks"].(map[string]any)
	if !ok || networks == nil {
		networks = map[string]any{}
	}
	defNet, ok := networks["default"].(map[string]any)
	if !ok || defNet == nil {
		defNet = map[string]any{}
	}
	if subnet != "" {
		defNet["ipam"] = map[string]any{
			"config": []map[string]any{
				{"subnet": subnet},
			},
		}
	}
	if opts.DefaultNetInternal {
		defNet["internal"] = true
	}
	networks["default"] = defNet

	extNets := mergeUnique(nil, opts.ExternalNetworks)
	for _, netName := range extNets {
		networks[netName] = map[string]any{
			"external": true,
		}
	}
	doc["networks"] = networks

	// Patch pod services with external networks, proxy/CA/trace env, and CA/logs mounts.
	if services, ok := doc["services"].(map[string]any); ok && services != nil {
		for svcName, rawSvc := range services {
			if svcName == "tool-broker" {
				continue
			}
			svc, ok := rawSvc.(map[string]any)
			if !ok || svc == nil {
				continue
			}

			if len(extNets) > 0 {
				var svcNets []string
				switch existing := svc["networks"].(type) {
				case []any:
					for _, item := range existing {
						if s, ok := item.(string); ok {
							svcNets = append(svcNets, s)
						}
					}
				case []string:
					svcNets = append(svcNets, existing...)
				case map[string]any:
					for k := range existing {
						svcNets = append(svcNets, k)
					}
				}
				svcNets = mergeUnique(append([]string{"default"}, svcNets...), extNets)
				svc["networks"] = svcNets
			}

			if len(opts.Labels) > 0 {
				lblMap := map[string]string{}
				switch existing := svc["labels"].(type) {
				case map[string]any:
					for k, v := range existing {
						lblMap[k] = fmt.Sprint(v)
					}
				case []any:
					for _, item := range existing {
						if s, ok := item.(string); ok {
							if k, v, found := strings.Cut(s, "="); found {
								lblMap[k] = v
							}
						}
					}
				case []string:
					for _, s := range existing {
						if k, v, found := strings.Cut(s, "="); found {
							lblMap[k] = v
						}
					}
				}
				for k, v := range opts.Labels {
					lblMap[k] = v
				}
				svc["labels"] = lblMap
			}

			if len(opts.PodEnv) > 0 {
				envMap := map[string]string{}
				switch existing := svc["environment"].(type) {
				case map[string]any:
					for k, v := range existing {
						envMap[k] = fmt.Sprint(v)
					}
				case []any:
					for _, item := range existing {
						if s, ok := item.(string); ok {
							if k, v, found := strings.Cut(s, "="); found {
								envMap[k] = v
							}
						}
					}
				case []string:
					for _, s := range existing {
						if k, v, found := strings.Cut(s, "="); found {
							envMap[k] = v
						}
					}
				}
				for k, v := range opts.PodEnv {
					envMap[k] = v
				}
				svc["environment"] = envMap
			}

			if len(opts.PodMounts) > 0 {
				var vols []any
				switch existing := svc["volumes"].(type) {
				case []any:
					vols = append(vols, existing...)
				case []string:
					for _, s := range existing {
						vols = append(vols, s)
					}
				}
				seenTarget := map[string]bool{}
				for _, v := range vols {
					switch x := v.(type) {
					case string:
						parts := strings.Split(x, ":")
						if len(parts) >= 2 {
							seenTarget[parts[1]] = true
						}
					case map[string]any:
						if tgt, ok := x["target"].(string); ok {
							seenTarget[tgt] = true
						}
					}
				}
				for _, m := range opts.PodMounts {
					if m.HostPath == "" || m.ContainerPath == "" || seenTarget[m.ContainerPath] {
						continue
					}
					seenTarget[m.ContainerPath] = true
					spec := m.HostPath + ":" + m.ContainerPath
					if m.ReadOnly {
						spec += ":ro"
					}
					vols = append(vols, spec)
				}
				svc["volumes"] = vols
			}

			services[svcName] = svc
		}
		doc["services"] = services
	}

	out, err := yaml.Marshal(doc)
	if err != nil {
		return fmt.Errorf("marshal compose file %q: %w", composePath, err)
	}
	return os.WriteFile(composePath, out, 0o644)
}

func getString(m map[string]any, key string) string {
	if s, ok := m[key].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func getStringSlice(m map[string]any, key string) []string {
	raw, ok := m[key]
	if !ok || raw == nil {
		return nil
	}
	switch s := raw.(type) {
	case []string:
		return s
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
		return out
	default:
		return nil
	}
}

func mergeUnique(base, extra []string) []string {
	seen := make(map[string]bool, len(base)+len(extra))
	out := make([]string, 0, len(base)+len(extra))
	for _, list := range [][]string{base, extra} {
		for _, item := range list {
			t := strings.TrimSpace(item)
			if t == "" || seen[t] {
				continue
			}
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

func sanitizeName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "trial"
	}
	if len(out) > 32 {
		out = out[:32]
	}
	return out
}
