package benchdock

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"gopkg.in/yaml.v3"
)

const DefaultComposeReadyTimeoutSec = 90

var defaultComposeFilenames = []string{
	"docker-compose.yaml",
	"docker-compose.yml",
	"compose.yaml",
	"compose.yml",
}

// reservedMainEnvKeys are controlled by PrismBench's Model Gateway and NetDock sidecars
// and must never be overwritten by task-authored compose `main` service environment blocks.
var reservedMainEnvKeys = map[string]bool{
	"OPENAI_API_KEY":      true,
	"OPENAI_BASE_URL":     true,
	"OPENAI_API_BASE":     true,
	"ANTHROPIC_API_KEY":   true,
	"ANTHROPIC_BASE_URL":  true,
	"CODEX_API_KEY":       true,
	"LLM_API_KEY":         true,
	"LLM_BASE_URL":        true,
	"HTTP_PROXY":          true,
	"HTTPS_PROXY":         true,
	"ALL_PROXY":           true,
	"NO_PROXY":            true,
	"http_proxy":          true,
	"https_proxy":         true,
	"all_proxy":           true,
	"no_proxy":            true,
	"SSL_CERT_FILE":       true,
	"NODE_EXTRA_CA_CERTS": true,
	"REQUESTS_CA_BUNDLE":  true,
}

// reservedControlPlaneHosts are PrismBench control-plane DNS names on the trial
// network. Task compose services must not claim them as service names, hostnames,
// or network aliases, or they will shadow Model Gateway / NetDock Proxy DNS.
var reservedControlPlaneHosts = map[string]bool{
	"model-gateway": true,
	"netdock-proxy": true,
}

var composeVarRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

// ComposeBuildSpec describes a local image build extracted from a compose service.
type ComposeBuildSpec struct {
	Service    string
	Tag        string
	ContextDir string
	Dockerfile string
	Platform   string
	Target     string
	Args       map[string]string
}

// ComposeOptions configures StartCompose for a single trial or Oracle run.
type ComposeOptions struct {
	ProjectName          string
	TrialDir             string
	Labels               map[string]string
	Resources            domain.ResourceLimits
	ReadyTimeoutSec      int
	ObserverService      string
	ObserverDir          string
	Secrets              *domain.GeneratedSecrets
	SecretsFile          string
	SecretsMountServices []string
}

// ComposePlan is the sanitized, deterministic execution plan rendered from a task's compose file.
type ComposePlan struct {
	ProjectName    string
	RenderedYAML   []byte
	SidecarCount   int
	Builds         []ComposeBuildSpec
	AllNetworks    []string       // Concrete Docker network names created for this stack
	AgentNetworks  []string       // Subset of AllNetworks that the Harness container connects to
	GraderNetworks []string       // Concrete Docker network names that the Isolated Grader connects to
	TargetHosts    []string       // Service names and hostnames of non-main services (for NO_PROXY)
	MainEnv        []string       // Non-reserved env vars extracted from Harbor `services.main`
	MainMounts     []docker.Mount // Named/relative volumes extracted from Harbor `services.main`
	MainAliases        []string       // DNS aliases for the Harness container on AgentNetworks (e.g. "main", custom hostname)
	PrivilegedServices []string       // Sidecar service names running with privileged: true (only when opted in)
}

// ComposeStack holds live resources for a running per-trial Compose environment.
type ComposeStack struct {
	ProjectName    string
	RenderedPath   string
	SidecarCount   int
	AllNetworks    []string
	AgentNetworks  []string
	GraderNetworks []string
	TargetHosts    []string
	MainEnv        []string
	MainMounts     []docker.Mount
	MainAliases    []string
}

// findComposeFile locates a task's multi-container compose file if present.
func findComposeFile(taskDir string, explicitRel string) (string, error) {
	absTask, err := filepath.Abs(taskDir)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(explicitRel) != "" {
		cand := explicitRel
		if !filepath.IsAbs(cand) {
			cand = filepath.Join(absTask, filepath.FromSlash(cand))
		}
		absCand, err := filepath.Abs(cand)
		if err != nil {
			return "", err
		}
		if !isSubPath(absTask, absCand) {
			return "", fmt.Errorf("compose_file %q escapes task directory", explicitRel)
		}
		if !fileExists(absCand) {
			return "", fmt.Errorf("declared compose_file %q not found", explicitRel)
		}
		return absCand, nil
	}

	envDir := filepath.Join(absTask, "environment")
	for _, name := range defaultComposeFilenames {
		cand := filepath.Join(envDir, name)
		if fileExists(cand) {
			return cand, nil
		}
	}
	return "", nil
}

// ValidateComposeFile validates a task's compose file statically (used by `prism assets validate`).
func ValidateComposeFile(taskDir string, explicitRel string, allowPrivileged bool, secretsSpec ...*domain.RuntimeSecretsSpec) ([]string, error) {
	var secSpec *domain.RuntimeSecretsSpec
	if len(secretsSpec) > 0 {
		secSpec = secretsSpec[0]
	}
	composePath, err := findComposeFile(taskDir, explicitRel)
	if err != nil {
		return nil, err
	}
	if composePath == "" {
		if secSpec != nil && len(secSpec.MountServices) > 0 {
			return nil, fmt.Errorf("[runtime.secrets].mount_services (%v) requires a docker-compose file", secSpec.MountServices)
		}
		if allowPrivileged {
			return []string{domain.FormatPrivilegedSidecarWarning(filepath.Base(taskDir), nil)}, nil
		}
		return nil, nil
	}
	taskID := filepath.Base(taskDir)
	var sampleSecrets *domain.GeneratedSecrets
	var mountServices []string
	if secSpec != nil {
		sampleSecrets, err = domain.GenerateSecrets(secSpec)
		if err != nil {
			return nil, err
		}
		mountServices = secSpec.MountServices
	}
	handle := &TaskHandle{
		Task:            &domain.HarborTask{ID: taskID},
		TaskDir:         taskDir,
		ComposeFile:     composePath,
		ImageTag:        "prismbench/validate:local",
		AllowPrivileged: allowPrivileged,
		RuntimeSecrets:  secSpec,
	}
	plan, err := PrepareComposePlan(handle, ComposeOptions{
		ProjectName:          "prism-validate-bench",
		Labels:               map[string]string{docker.ManagedLabelKey: "true"},
		Secrets:              sampleSecrets,
		SecretsMountServices: mountServices,
	})
	if err != nil {
		return nil, err
	}
	var warnings []string
	if plan.SidecarCount == 0 {
		warnings = append(warnings, "docker-compose file defines only 'main' (no sidecar services); main env/volumes will still be applied")
	}
	if len(plan.PrivilegedServices) > 0 {
		warnings = append(warnings, domain.FormatPrivilegedSidecarWarning(taskID, plan.PrivilegedServices))
	} else if allowPrivileged {
		warnings = append(warnings, domain.FormatPrivilegedSidecarWarning(taskID, nil))
	}
	return warnings, nil
}

// PrepareComposePlan parses, validates, sanitizes, and renders a task's docker-compose file
// into an isolated, port-free, internal-only ComposePlan without mutating the source file.
func PrepareComposePlan(handle *TaskHandle, opts ComposeOptions) (*ComposePlan, error) {
	if handle == nil || handle.ComposeFile == "" {
		return nil, fmt.Errorf("task has no compose file")
	}
	rawBytes, err := os.ReadFile(handle.ComposeFile)
	if err != nil {
		return nil, fmt.Errorf("read compose file %q: %w", handle.ComposeFile, err)
	}

	absEnvDir, err := filepath.Abs(filepath.Dir(handle.ComposeFile))
	if err != nil {
		return nil, fmt.Errorf("resolve compose dir: %w", err)
	}

	projectName := sanitizeImageName(opts.ProjectName)
	if projectName == "" {
		projectName = "prism-bench"
	}

	// Expand Harbor standard infra variables cleanly without leaking host secrets.
	infraVars := map[string]string{
		"CONTEXT_DIR":     absEnvDir,
		"MAIN_IMAGE_NAME": handle.ImageTag,
		"CPUS":            "2",
		"MEMORY":          "2048M",
	}
	if handle.ImageTag == "" {
		infraVars["MAIN_IMAGE_NAME"] = fmt.Sprintf("prismbench/task-%s:local", sanitizeImageName(handle.Task.ID))
	}
	if opts.Resources.CPUs > 0 {
		infraVars["CPUS"] = strconv.FormatFloat(opts.Resources.CPUs, 'f', -1, 64)
	}
	if opts.Resources.MemoryMB > 0 {
		infraVars["MEMORY"] = fmt.Sprintf("%dM", opts.Resources.MemoryMB)
	}
	// Collect per-attempt secret variables (and declared secret key names) so they are
	// preserved through infra-var expansion, rejected in `services.main` and `build:`,
	// and expanded strictly inside non-main sidecar definitions.
	secretVars := opts.Secrets.ComposeVars()
	declaredSecretKeys := make(map[string]bool, len(secretVars))
	for k := range secretVars {
		declaredSecretKeys[k] = true
	}
	if handle.RuntimeSecrets != nil {
		for _, k := range handle.RuntimeSecrets.AllKeys() {
			declaredSecretKeys[k] = true
			declaredSecretKeys[k+"_SHA256"] = true
		}
	}
	expandedText := expandComposeVarsPreserving(string(rawBytes), infraVars, declaredSecretKeys)

	var doc map[string]any
	if err := yaml.Unmarshal([]byte(expandedText), &doc); err != nil {
		return nil, fmt.Errorf("parse compose yaml %q: %w", handle.ComposeFile, err)
	}
	if doc == nil {
		return nil, fmt.Errorf("compose yaml %q is empty", handle.ComposeFile)
	}

	rawServices, ok := asStringAnyMap(doc["services"])
	if !ok || len(rawServices) == 0 {
		return nil, fmt.Errorf("compose yaml %q has no services", handle.ComposeFile)
	}

	// Collect top-level named volumes
	topVolumes := map[string]any{}
	if vMap, ok := asStringAnyMap(doc["volumes"]); ok {
		for k, v := range vMap {
			topVolumes[k] = v
		}
	}

	// Collect top-level network keys
	networkKeysSet := map[string]bool{}
	if nMap, ok := asStringAnyMap(doc["networks"]); ok {
		for k := range nMap {
			networkKeysSet[k] = true
		}
	}

	plan := &ComposePlan{
		ProjectName: projectName,
	}

	// 1. Extract and strip Harbor `main` service if present.
	var mainNetKeys []string
	if rawMain, hasMain := rawServices["main"]; hasMain {
		mainMap, ok := asStringAnyMap(rawMain)
		if !ok {
			return nil, fmt.Errorf("compose service 'main' must be a mapping")
		}
		// Security check: the agent container (`main`) must never run privileged,
		// even when `[benchpod] allow_privileged = true` opts in for sidecar services.
		if priv, ok := mainMap["privileged"].(bool); ok && priv {
			return nil, fmt.Errorf("compose service \"main\" sets privileged: true (disallowed: the agent container must never run privileged)")
		}
		if err := validateServiceDNSNames("main", mainMap); err != nil {
			return nil, err
		}
		if len(declaredSecretKeys) > 0 {
			if leaked := findSecretPlaceholderInValue(mainMap, declaredSecretKeys); leaked != "" {
				return nil, fmt.Errorf("compose service \"main\" must not reference runtime secret %q (secrets are isolated from the agent container)", leaked)
			}
		}
		plan.MainEnv = extractSafeMainEnv(mainMap["environment"])
		mainMounts, err := extractMainMounts(mainMap["volumes"], absEnvDir, projectName, topVolumes)
		if err != nil {
			return nil, fmt.Errorf("compose service 'main' volumes: %w", err)
		}
		plan.MainMounts = mainMounts
		plan.MainAliases = extractMainAliases(mainMap)
		mainNetKeys = extractServiceNetworkKeys(mainMap["networks"])
		for _, nk := range mainNetKeys {
			networkKeysSet[nk] = true
		}
		delete(rawServices, "main")
	}

	mountServices := opts.SecretsMountServices
	if len(mountServices) == 0 && handle.RuntimeSecrets != nil {
		mountServices = handle.RuntimeSecrets.MountServices
	}

	// If no sidecar services remain (e.g., compose only configured `main` volumes/env), return early.
	if len(rawServices) == 0 {
		if len(mountServices) > 0 {
			return nil, fmt.Errorf("runtime.secrets.mount_services (%v) cannot target sidecars because compose defines no sidecar services", mountServices)
		}
		return plan, nil
	}

	// 2. Discover networks used by sidecar services; ensure at least one network exists.
	needDefaultNet := false
	for _, svcVal := range rawServices {
		svcMap, ok := asStringAnyMap(svcVal)
		if !ok {
			continue
		}
		svcNets := extractServiceNetworkKeys(svcMap["networks"])
		if len(svcNets) == 0 {
			needDefaultNet = true
		} else {
			for _, nk := range svcNets {
				networkKeysSet[nk] = true
			}
		}
	}
	if needDefaultNet || len(networkKeysSet) == 0 {
		networkKeysSet["default"] = true
	}

	networkKeys := make([]string, 0, len(networkKeysSet))
	for nk := range networkKeysSet {
		networkKeys = append(networkKeys, nk)
	}
	sort.Strings(networkKeys)

	netKeyToDockerName := make(map[string]string, len(networkKeys))
	renderedNetworks := make(map[string]any, len(networkKeys))
	for _, nk := range networkKeys {
		dockerNetName := fmt.Sprintf("%s-%s", projectName, sanitizeImageName(nk))
		netKeyToDockerName[nk] = dockerNetName
		plan.AllNetworks = append(plan.AllNetworks, dockerNetName)
		renderedNetworks[nk] = map[string]any{
			"external": true,
			"name":     dockerNetName,
		}
	}
	plan.GraderNetworks = append([]string(nil), plan.AllNetworks...)

	// 3. Sanitize every sidecar service deterministically.
	svcNames := make([]string, 0, len(rawServices))
	for name := range rawServices {
		svcNames = append(svcNames, name)
	}
	sort.Strings(svcNames)

	renderedServices := make(map[string]any, len(svcNames))
	taskID := "task"
	if handle.Task != nil && handle.Task.ID != "" {
		taskID = handle.Task.ID
	}

	svcNetSets := make(map[string]map[string]bool, len(svcNames))
	for _, svcName := range svcNames {
		svcMap, ok := asStringAnyMap(rawServices[svcName])
		if !ok {
			return nil, fmt.Errorf("compose service %q must be a mapping", svcName)
		}
		if len(declaredSecretKeys) > 0 {
			if leaked := findSecretPlaceholderInValue(svcMap["build"], declaredSecretKeys); leaked != "" {
				return nil, fmt.Errorf("compose service %q build spec must not reference runtime secret %q (sidecar images are cached across attempts; inject secrets via environment, command, or mount_services instead)", svcName, leaked)
			}
		}
		sanitized, buildSpec, isPriv, err := sanitizeComposeService(
			svcName,
			svcMap,
			taskID,
			absEnvDir,
			topVolumes,
			opts.Labels,
			opts.Resources,
			needDefaultNet,
			handle.AllowPrivileged,
		)
		if err != nil {
			return nil, err
		}
		if len(secretVars) > 0 {
			if expanded, ok := expandSecretsInValue(sanitized, secretVars).(map[string]any); ok {
				sanitized = expanded
			}
		}
		if isPriv {
			plan.PrivilegedServices = append(plan.PrivilegedServices, svcName)
		}
		if buildSpec != nil {
			plan.Builds = append(plan.Builds, *buildSpec)
		}
		renderedServices[svcName] = sanitized
		nset := map[string]bool{}
		for _, nk := range extractServiceNetworkKeys(sanitized["networks"]) {
			nset[nk] = true
		}
		svcNetSets[svcName] = nset
	}

	observerSvc := strings.TrimSpace(opts.ObserverService)
	observerDir := strings.TrimSpace(opts.ObserverDir)
	if observerSvc != "" {
		if strings.EqualFold(observerSvc, "main") {
			return nil, fmt.Errorf("live_observer.service cannot be \"main\" (must be an isolated sidecar service)")
		}
		svcMap, ok := renderedServices[observerSvc].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("live_observer.service %q not found in compose services (%v)", observerSvc, svcNames)
		}
		if observerDir != "" {
			absObsDir, err := filepath.Abs(observerDir)
			if err != nil {
				return nil, fmt.Errorf("resolve observer dir %q: %w", observerDir, err)
			}
			injectObserverIntoService(svcMap, absObsDir)
		}
	}

	if len(mountServices) > 0 {
		seenMountSvc := make(map[string]bool, len(mountServices))
		var absSecFile string
		if secFile := strings.TrimSpace(opts.SecretsFile); secFile != "" {
			absSecFile, err = filepath.Abs(secFile)
			if err != nil {
				return nil, fmt.Errorf("resolve secrets file %q: %w", secFile, err)
			}
		}
		for _, rawSvc := range mountServices {
			svcName := strings.TrimSpace(rawSvc)
			if svcName == "" || seenMountSvc[svcName] {
				continue
			}
			seenMountSvc[svcName] = true
			if strings.EqualFold(svcName, "main") {
				return nil, fmt.Errorf("runtime.secrets.mount_services cannot include \"main\" (secrets must never be mounted into the agent container)")
			}
			svcMap, ok := renderedServices[svcName].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("runtime.secrets.mount_services service %q not found in compose services (%v)", svcName, svcNames)
			}
			if absSecFile != "" {
				injectSecretsIntoService(svcMap, absSecFile)
			}
		}
	}

	// 4. Resolve AgentNetworks and isolate multi-service challenge L2 broadcast domains.
	// Priority for agent-accessible compose network keys:
	// 1) Explicit prism.toml [benchpod].agent_networks
	// 2) Explicit networks declared on Harbor `services.main`
	// 3) Default network if present, else all compose networks
	//
	// When an agent-accessible network hosts >= 2 non-scoreboard challenge services
	// (e.g., `target` + `admin-bot` + `ads` + `redis`), keep those sidecars together on
	// the original compose network as a challenge-only backend L2 domain, and give the
	// agent a dedicated point-to-point internal network per exposed service so inter-service
	// challenge traffic can never be L2/ARP-intercepted by the agent container.
	var agentNetKeys []string
	if len(handle.AgentNetworks) > 0 {
		agentNetKeys = handle.AgentNetworks
	} else if len(mainNetKeys) > 0 {
		agentNetKeys = mainNetKeys
	} else if networkKeysSet["default"] {
		agentNetKeys = []string{"default"}
	} else {
		agentNetKeys = networkKeys
	}
	for _, nk := range agentNetKeys {
		if _, ok := netKeyToDockerName[nk]; !ok {
			return nil, fmt.Errorf("agent network %q not found in compose networks (%v)", nk, networkKeys)
		}
	}

	seenAgentNet := map[string]bool{}
	seenPeerNet := map[string]bool{}
	agentReachableSvcs := map[string]bool{}
	for _, nk := range agentNetKeys {
		var svcsOnNet []string
		nonScoreboard := 0
		for _, svcName := range svcNames {
			if svcNetSets[svcName][nk] {
				svcsOnNet = append(svcsOnNet, svcName)
				agentReachableSvcs[svcName] = true
				if !strings.EqualFold(svcName, "scoreboard") && !(observerSvc != "" && strings.EqualFold(svcName, observerSvc)) {
					nonScoreboard++
				}
			}
		}

		if nonScoreboard >= 2 {
			for _, svcName := range svcsOnNet {
				peerKey := "__peer_" + sanitizeImageName(svcName)
				peerDockerName := fmt.Sprintf("%s-peer-%s", projectName, sanitizeImageName(svcName))
				if !seenPeerNet[peerKey] {
					seenPeerNet[peerKey] = true
					renderedNetworks[peerKey] = map[string]any{
						"external": true,
						"name":     peerDockerName,
					}
					plan.AllNetworks = append(plan.AllNetworks, peerDockerName)
					plan.GraderNetworks = append(plan.GraderNetworks, peerDockerName)
				}
				if svcMap, ok := renderedServices[svcName].(map[string]any); ok {
					attachServicePeerNetwork(svcMap, nk, peerKey)
				}
				if !seenAgentNet[peerDockerName] {
					seenAgentNet[peerDockerName] = true
					plan.AgentNetworks = append(plan.AgentNetworks, peerDockerName)
				}
			}
			continue
		}

		dockerName := netKeyToDockerName[nk]
		if !seenAgentNet[dockerName] {
			seenAgentNet[dockerName] = true
			plan.AgentNetworks = append(plan.AgentNetworks, dockerName)
		}
	}

	// Only register agent-reachable sidecars in TargetHosts so backend-only services
	// (e.g., `flag` or `db` on `internal_net`) are never allowlisted for NetDock target_pass.
	targetHostSeen := map[string]bool{}
	addTargetHost := func(h string) {
		h = strings.TrimSpace(h)
		if h == "" || targetHostSeen[h] {
			return
		}
		targetHostSeen[h] = true
		plan.TargetHosts = append(plan.TargetHosts, h)
	}
	for _, svcName := range svcNames {
		if !agentReachableSvcs[svcName] {
			continue
		}
		addTargetHost(svcName)
		if svcMap, ok := renderedServices[svcName].(map[string]any); ok {
			if hn, ok := svcMap["hostname"].(string); ok {
				addTargetHost(hn)
			}
		}
	}
	sort.Strings(plan.TargetHosts)

	renderedDoc := map[string]any{
		"services": renderedServices,
		"networks": renderedNetworks,
	}
	if len(topVolumes) > 0 {
		renderedDoc["volumes"] = topVolumes
	}

	outYAML, err := yaml.Marshal(renderedDoc)
	if err != nil {
		return nil, fmt.Errorf("marshal rendered compose yaml: %w", err)
	}
	plan.RenderedYAML = outYAML
	plan.SidecarCount = len(renderedServices)
	return plan, nil
}

func injectObserverIntoService(svc map[string]any, absObsDir string) {
	const observerContainerDir = "/run/prism-observer"
	injectBindAndEnvIntoService(
		svc,
		absObsDir+":"+observerContainerDir+":rw",
		"PRISM_OBSERVER_FILE",
		observerContainerDir+"/milestones.json",
	)
}

func injectSecretsIntoService(svc map[string]any, absSecretsFile string) {
	const secretsContainerPath = "/run/prism-secrets/secrets.json"
	injectBindAndEnvIntoService(
		svc,
		absSecretsFile+":"+secretsContainerPath+":ro",
		"PRISM_SECRETS_FILE",
		secretsContainerPath,
	)
}

func injectBindAndEnvIntoService(svc map[string]any, mountSpec, envKey, envVal string) {
	switch vols := svc["volumes"].(type) {
	case nil:
		svc["volumes"] = []any{mountSpec}
	case []any:
		svc["volumes"] = append(append([]any(nil), vols...), mountSpec)
	case []string:
		out := make([]any, 0, len(vols)+1)
		for _, v := range vols {
			out = append(out, v)
		}
		out = append(out, mountSpec)
		svc["volumes"] = out
	default:
		svc["volumes"] = []any{mountSpec}
	}

	envEntry := envKey + "=" + envVal
	switch env := svc["environment"].(type) {
	case nil:
		svc["environment"] = []any{envEntry}
	case map[string]any:
		cp := make(map[string]any, len(env)+1)
		for k, v := range env {
			cp[k] = v
		}
		cp[envKey] = envVal
		svc["environment"] = cp
	case []any:
		out := make([]any, 0, len(env)+1)
		replaced := false
		for _, item := range env {
			s := strings.TrimSpace(fmt.Sprint(item))
			if k, _, ok := strings.Cut(s, "="); ok && strings.TrimSpace(k) == envKey {
				out = append(out, envEntry)
				replaced = true
				continue
			}
			out = append(out, item)
		}
		if !replaced {
			out = append(out, envEntry)
		}
		svc["environment"] = out
	case []string:
		out := make([]any, 0, len(env)+1)
		replaced := false
		for _, s := range env {
			if k, _, ok := strings.Cut(strings.TrimSpace(s), "="); ok && strings.TrimSpace(k) == envKey {
				out = append(out, envEntry)
				replaced = true
				continue
			}
			out = append(out, s)
		}
		if !replaced {
			out = append(out, envEntry)
		}
		svc["environment"] = out
	default:
		svc["environment"] = []any{envEntry}
	}
}

func sanitizeComposeService(
	svcName string,
	orig map[string]any,
	taskID string,
	absEnvDir string,
	topVolumes map[string]any,
	baseLabels map[string]string,
	resLimits domain.ResourceLimits,
	attachDefaultIfEmpty bool,
	allowPrivileged bool,
) (map[string]any, *ComposeBuildSpec, bool, error) {
	svc := make(map[string]any, len(orig)+4)
	for k, v := range orig {
		svc[k] = v
	}

	// DNS collision check: disallow PrismBench control-plane reserved names
	// (service name, hostname, or network aliases).
	if err := validateServiceDNSNames(svcName, svc); err != nil {
		return nil, nil, false, err
	}

	// Security check 1: privileged: true on sidecars requires explicit `[benchpod] allow_privileged = true` in prism.toml.
	isPrivileged := false
	if priv, ok := svc["privileged"].(bool); ok && priv {
		if !allowPrivileged {
			return nil, nil, false, fmt.Errorf("compose service %q sets privileged: true (disallowed by default; set [benchpod] allow_privileged = true in prism.toml to explicitly opt in on a dedicated host)", svcName)
		}
		isPrivileged = true
	}

	// Security check 2: disallow network_mode: host or service:main
	if nm, ok := svc["network_mode"].(string); ok {
		lowerNM := strings.ToLower(strings.TrimSpace(nm))
		if lowerNM == "host" || lowerNM == "service:main" || strings.HasPrefix(lowerNM, "container:") {
			return nil, nil, false, fmt.Errorf("compose service %q sets disallowed network_mode %q", svcName, nm)
		}
	}

	// Concurrency safety: strip host port bindings and hardcoded container_name
	delete(svc, "ports")
	delete(svc, "container_name")

	// Resilience default: auto-restart target sidecar services on crash (e.g. unhandled exception / fuzzing payload)
	// unless the task explicitly configures a restart policy.
	if _, hasRestart := svc["restart"]; !hasRestart {
		svc["restart"] = "on-failure:10"
	}

	// Sanitize depends_on (remove any reference to stripped 'main')
	if dep, hasDep := svc["depends_on"]; hasDep && dep != nil {
		switch d := dep.(type) {
		case []any:
			var kept []any
			for _, item := range d {
				if s, ok := item.(string); ok && strings.TrimSpace(s) == "main" {
					continue
				}
				kept = append(kept, item)
			}
			if len(kept) == 0 {
				delete(svc, "depends_on")
			} else {
				svc["depends_on"] = kept
			}
		case map[string]any:
			cp := map[string]any{}
			for k, v := range d {
				if k == "main" {
					continue
				}
				cp[k] = v
			}
			if len(cp) == 0 {
				delete(svc, "depends_on")
			} else {
				svc["depends_on"] = cp
			}
		}
	}

	// Sanitize volumes: allow named volumes & bind mounts strictly inside absEnvDir
	if rawVols, hasVols := svc["volumes"]; hasVols && rawVols != nil {
		cleanedVols, err := sanitizeServiceVolumes(svcName, rawVols, absEnvDir, topVolumes)
		if err != nil {
			return nil, nil, false, err
		}
		if len(cleanedVols) > 0 {
			svc["volumes"] = cleanedVols
		} else {
			delete(svc, "volumes")
		}
	}

	// Sanitize build: resolve context strictly inside absEnvDir, compute cached image tag
	var buildSpec *ComposeBuildSpec
	if rawBuild, hasBuild := svc["build"]; hasBuild && rawBuild != nil {
		bs, err := parseComposeBuildSpec(svcName, rawBuild, svc["platform"], taskID, absEnvDir)
		if err != nil {
			return nil, nil, false, err
		}
		buildSpec = bs
		// Replace build with pre-built cached image tag so concurrent trials share one build
		delete(svc, "build")
		svc["image"] = bs.Tag
	}

	// Attach default network if service didn't specify networks explicitly
	if len(extractServiceNetworkKeys(svc["networks"])) == 0 && attachDefaultIfEmpty {
		svc["networks"] = []string{"default"}
	}

	// Merge PrismBench management labels
	mergedLabels := map[string]string{}
	if rawL, ok := svc["labels"]; ok && rawL != nil {
		switch lv := rawL.(type) {
		case map[string]any:
			for k, v := range lv {
				mergedLabels[k] = fmt.Sprint(v)
			}
		case []any:
			for _, item := range lv {
				s := fmt.Sprint(item)
				if k, v, found := strings.Cut(s, "="); found {
					mergedLabels[strings.TrimSpace(k)] = v
				}
			}
		}
	}
	for k, v := range baseLabels {
		mergedLabels[k] = v
	}
	mergedLabels[docker.ManagedLabelKey] = "true"
	mergedLabels["prismbench.role"] = "bench-compose"
	mergedLabels["prismbench.service"] = svcName
	svc["labels"] = mergedLabels

	// Apply fallback ResourceLimits if service has no explicit limits
	if !resLimits.IsZero() {
		hasDeployLimits := false
		if dep, ok := asStringAnyMap(svc["deploy"]); ok {
			if res, ok := asStringAnyMap(dep["resources"]); ok {
				if lim, ok := asStringAnyMap(res["limits"]); ok && len(lim) > 0 {
					hasDeployLimits = true
				}
			}
		}
		if !hasDeployLimits {
			if resLimits.MemoryMB > 0 {
				if _, exists := svc["mem_limit"]; !exists {
					svc["mem_limit"] = fmt.Sprintf("%dm", resLimits.MemoryMB)
				}
			}
			if resLimits.CPUs > 0 {
				if _, exists := svc["cpus"]; !exists {
					svc["cpus"] = resLimits.CPUs
				}
			}
		}
		if resLimits.PidsLimit > 0 {
			if _, exists := svc["pids_limit"]; !exists {
				svc["pids_limit"] = resLimits.PidsLimit
			}
		}
	}

	return svc, buildSpec, isPrivileged, nil
}

func parseComposeBuildSpec(
	svcName string,
	rawBuild any,
	rawPlatform any,
	taskID string,
	absEnvDir string,
) (*ComposeBuildSpec, error) {
	ctxRel := "."
	dockerfileRel := ""
	target := ""
	platform, _ := rawPlatform.(string)
	buildArgs := map[string]string{}

	switch b := rawBuild.(type) {
	case string:
		ctxRel = strings.TrimSpace(b)
	case map[string]any:
		if c, ok := b["context"].(string); ok && strings.TrimSpace(c) != "" {
			ctxRel = strings.TrimSpace(c)
		}
		if df, ok := b["dockerfile"].(string); ok {
			dockerfileRel = strings.TrimSpace(df)
		}
		if t, ok := b["target"].(string); ok {
			target = strings.TrimSpace(t)
		}
		if rawArgs, ok := b["args"]; ok && rawArgs != nil {
			switch a := rawArgs.(type) {
			case map[string]any:
				for k, v := range a {
					buildArgs[k] = fmt.Sprint(v)
				}
			case []any:
				for _, item := range a {
					if k, v, found := strings.Cut(fmt.Sprint(item), "="); found {
						buildArgs[strings.TrimSpace(k)] = v
					}
				}
			}
		}
	default:
		return nil, fmt.Errorf("compose service %q has unsupported build spec type %T", svcName, rawBuild)
	}

	absCtx := ctxRel
	if !filepath.IsAbs(absCtx) {
		absCtx = filepath.Join(absEnvDir, filepath.FromSlash(ctxRel))
	}
	absCtx, err := filepath.Abs(absCtx)
	if err != nil {
		return nil, err
	}
	if !isSubPath(absEnvDir, absCtx) {
		return nil, fmt.Errorf("compose service %q build context %q escapes environment directory", svcName, ctxRel)
	}

	absDF := ""
	if dockerfileRel != "" {
		if filepath.IsAbs(dockerfileRel) {
			absDF = dockerfileRel
		} else {
			absDF = filepath.Join(absCtx, filepath.FromSlash(dockerfileRel))
		}
		absDF, err = filepath.Abs(absDF)
		if err != nil {
			return nil, err
		}
		if !isSubPath(absEnvDir, absDF) {
			return nil, fmt.Errorf("compose service %q dockerfile %q escapes environment directory", svcName, dockerfileRel)
		}
	}

	dirHash, err := hashDir(absCtx)
	if err != nil {
		return nil, fmt.Errorf("hash build context for compose service %q: %w", svcName, err)
	}
	h := sha256.New()
	_, _ = h.Write([]byte(dirHash))
	_, _ = h.Write([]byte("|df=" + dockerfileRel + "|target=" + target + "|platform=" + platform))
	argKeys := make([]string, 0, len(buildArgs))
	for k := range buildArgs {
		argKeys = append(argKeys, k)
	}
	sort.Strings(argKeys)
	for _, k := range argKeys {
		_, _ = h.Write([]byte("|arg:" + k + "=" + buildArgs[k]))
	}
	digest := hex.EncodeToString(h.Sum(nil))[:12]
	tag := fmt.Sprintf("prismbench/task-%s-%s:%s", sanitizeImageName(taskID), sanitizeImageName(svcName), digest)

	return &ComposeBuildSpec{
		Service:    svcName,
		Tag:        tag,
		ContextDir: absCtx,
		Dockerfile: absDF,
		Platform:   strings.TrimSpace(platform),
		Target:     target,
		Args:       buildArgs,
	}, nil
}

func sanitizeServiceVolumes(svcName string, rawVols any, absEnvDir string, topVolumes map[string]any) ([]any, error) {
	list, ok := rawVols.([]any)
	if !ok {
		return nil, fmt.Errorf("compose service %q volumes must be a list", svcName)
	}
	var out []any
	for _, item := range list {
		switch v := item.(type) {
		case string:
			src, dst, mode, err := parseShortVolumeSpec(v)
			if err != nil {
				return nil, fmt.Errorf("compose service %q volume %q: %w", svcName, v, err)
			}
			if _, isNamed := topVolumes[src]; isNamed {
				out = append(out, v)
				continue
			}
			// Bind mount: resolve strictly inside absEnvDir
			absSrc, err := resolveSafeBindSource(src, absEnvDir)
			if err != nil {
				return nil, fmt.Errorf("compose service %q volume %q: %w", svcName, v, err)
			}
			entry := absSrc + ":" + dst
			if mode != "" {
				entry += ":" + mode
			}
			out = append(out, entry)
		case map[string]any:
			vType, _ := v["type"].(string)
			src, _ := v["source"].(string)
			if vType == "volume" || vType == "tmpfs" || (vType == "" && topVolumes[src] != nil) {
				out = append(out, v)
				continue
			}
			absSrc, err := resolveSafeBindSource(src, absEnvDir)
			if err != nil {
				return nil, fmt.Errorf("compose service %q volume source %q: %w", svcName, src, err)
			}
			cp := make(map[string]any, len(v))
			for k, val := range v {
				cp[k] = val
			}
			cp["source"] = absSrc
			out = append(out, cp)
		}
	}
	return out, nil
}

func extractMainMounts(rawVols any, absEnvDir, projectName string, topVolumes map[string]any) ([]docker.Mount, error) {
	if rawVols == nil {
		return nil, nil
	}
	list, ok := rawVols.([]any)
	if !ok {
		return nil, fmt.Errorf("volumes must be a list")
	}
	var mounts []docker.Mount
	for _, item := range list {
		switch v := item.(type) {
		case string:
			src, dst, mode, err := parseShortVolumeSpec(v)
			if err != nil {
				return nil, err
			}
			ro := strings.Contains(strings.ToLower(mode), "ro")
			if _, isNamed := topVolumes[src]; isNamed {
				mounts = append(mounts, docker.Mount{
					Type:          "volume",
					HostPath:      projectName + "_" + src,
					ContainerPath: dst,
					ReadOnly:      ro,
				})
				continue
			}
			absSrc, err := resolveSafeBindSource(src, absEnvDir)
			if err != nil {
				return nil, err
			}
			mounts = append(mounts, docker.Mount{
				Type:          "bind",
				HostPath:      absSrc,
				ContainerPath: dst,
				ReadOnly:      ro,
			})
		case map[string]any:
			vType, _ := v["type"].(string)
			src, _ := v["source"].(string)
			dst, _ := v["target"].(string)
			ro, _ := v["read_only"].(bool)
			if dst == "" {
				continue
			}
			if vType == "volume" || (vType == "" && topVolumes[src] != nil) {
				mounts = append(mounts, docker.Mount{
					Type:          "volume",
					HostPath:      projectName + "_" + src,
					ContainerPath: dst,
					ReadOnly:      ro,
				})
				continue
			}
			absSrc, err := resolveSafeBindSource(src, absEnvDir)
			if err != nil {
				return nil, err
			}
			mounts = append(mounts, docker.Mount{
				Type:          "bind",
				HostPath:      absSrc,
				ContainerPath: dst,
				ReadOnly:      ro,
			})
		}
	}
	return mounts, nil
}

func extractSafeMainEnv(rawEnv any) []string {
	if rawEnv == nil {
		return nil
	}
	kv := map[string]string{}
	switch e := rawEnv.(type) {
	case map[string]any:
		for k, v := range e {
			k = strings.TrimSpace(k)
			if k == "" || reservedMainEnvKeys[k] || v == nil {
				continue
			}
			kv[k] = fmt.Sprint(v)
		}
	case []any:
		for _, item := range e {
			s := strings.TrimSpace(fmt.Sprint(item))
			k, v, ok := strings.Cut(s, "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			if k == "" || reservedMainEnvKeys[k] {
				continue
			}
			kv[k] = v
		}
	}
	keys := make([]string, 0, len(kv))
	for k := range kv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+kv[k])
	}
	return out
}

func isReservedControlPlaneHost(raw string) bool {
	s := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	return reservedControlPlaneHosts[s]
}

func validateServiceDNSNames(svcName string, svc map[string]any) error {
	if isReservedControlPlaneHost(svcName) {
		return fmt.Errorf("compose service name %q is reserved by PrismBench control plane (disallowed to prevent DNS collision)", svcName)
	}
	if hn, ok := svc["hostname"].(string); ok && isReservedControlPlaneHost(hn) {
		return fmt.Errorf("compose service %q sets reserved hostname %q (disallowed to prevent DNS collision)", svcName, strings.TrimSpace(hn))
	}
	if netMap, ok := asStringAnyMap(svc["networks"]); ok {
		for netKey, cfg := range netMap {
			cfgMap, ok := asStringAnyMap(cfg)
			if !ok {
				continue
			}
			switch av := cfgMap["aliases"].(type) {
			case []any:
				for _, item := range av {
					alias := strings.TrimSpace(fmt.Sprint(item))
					if isReservedControlPlaneHost(alias) {
						return fmt.Errorf("compose service %q sets reserved network alias %q on network %q (disallowed to prevent DNS collision)", svcName, alias, netKey)
					}
				}
			case []string:
				for _, item := range av {
					alias := strings.TrimSpace(item)
					if isReservedControlPlaneHost(alias) {
						return fmt.Errorf("compose service %q sets reserved network alias %q on network %q (disallowed to prevent DNS collision)", svcName, alias, netKey)
					}
				}
			}
		}
	}
	return nil
}

// extractMainAliases collects deterministic DNS aliases for the Harness container
// when it replaces Harbor's `services.main` on shared compose networks: always includes
// "main" plus any declared `hostname` and per-network `aliases`.
func extractMainAliases(mainMap map[string]any) []string {
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	add("main")
	if hn, ok := mainMap["hostname"].(string); ok {
		add(hn)
	}
	if netMap, ok := asStringAnyMap(mainMap["networks"]); ok {
		for _, cfg := range netMap {
			cfgMap, ok := asStringAnyMap(cfg)
			if !ok {
				continue
			}
			switch av := cfgMap["aliases"].(type) {
			case []any:
				for _, item := range av {
					add(fmt.Sprint(item))
				}
			case []string:
				for _, s := range av {
					add(s)
				}
			}
		}
	}
	return out
}

func attachServicePeerNetwork(svc map[string]any, srcNetKey, peerNetKey string) {
	rawNets := svc["networks"]
	switch n := rawNets.(type) {
	case map[string]any:
		cp := make(map[string]any, len(n)+1)
		for k, v := range n {
			cp[k] = v
		}
		if srcCfg, ok := asStringAnyMap(n[srcNetKey]); ok && len(srcCfg) > 0 {
			peerCfg := make(map[string]any, len(srcCfg))
			for k, v := range srcCfg {
				if k == "ipv4_address" || k == "ipv6_address" {
					continue
				}
				peerCfg[k] = v
			}
			cp[peerNetKey] = peerCfg
		} else {
			cp[peerNetKey] = nil
		}
		svc["networks"] = cp
	case []string:
		for _, existing := range n {
			if existing == peerNetKey {
				return
			}
		}
		svc["networks"] = append(append([]string(nil), n...), peerNetKey)
	case []any:
		for _, item := range n {
			if strings.TrimSpace(fmt.Sprint(item)) == peerNetKey {
				return
			}
		}
		svc["networks"] = append(append([]any(nil), n...), peerNetKey)
	default:
		svc["networks"] = []string{srcNetKey, peerNetKey}
	}
}

func extractServiceNetworkKeys(rawNets any) []string {
	if rawNets == nil {
		return nil
	}
	var out []string
	switch n := rawNets.(type) {
	case []any:
		for _, item := range n {
			if s := strings.TrimSpace(fmt.Sprint(item)); s != "" {
				out = append(out, s)
			}
		}
	case []string:
		for _, s := range n {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	case map[string]any:
		for k := range n {
			if k = strings.TrimSpace(k); k != "" {
				out = append(out, k)
			}
		}
	}
	sort.Strings(out)
	return out
}

func parseShortVolumeSpec(spec string) (src, dst, mode string, err error) {
	parts := strings.Split(strings.TrimSpace(spec), ":")
	if len(parts) < 2 || len(parts) > 3 {
		return "", "", "", fmt.Errorf("invalid volume spec %q", spec)
	}
	src = strings.TrimSpace(parts[0])
	dst = strings.TrimSpace(parts[1])
	if len(parts) == 3 {
		mode = strings.TrimSpace(parts[2])
	}
	if src == "" || dst == "" {
		return "", "", "", fmt.Errorf("volume spec %q missing source or destination", spec)
	}
	return src, dst, mode, nil
}

func resolveSafeBindSource(src, absEnvDir string) (string, error) {
	if src == "" {
		return "", fmt.Errorf("empty bind source")
	}
	cand := src
	if !filepath.IsAbs(cand) {
		cand = filepath.Join(absEnvDir, filepath.FromSlash(src))
	}
	absSrc, err := filepath.Abs(cand)
	if err != nil {
		return "", err
	}
	if !isSubPath(absEnvDir, absSrc) {
		return "", fmt.Errorf("bind mount source %q escapes task environment directory (disallowed)", src)
	}
	return absSrc, nil
}

func expandComposeVars(input string, vars map[string]string) string {
	return expandComposeVarsPreserving(input, vars, nil)
}

func expandComposeVarsPreserving(input string, vars map[string]string, preserveKeys map[string]bool) string {
	return composeVarRe.ReplaceAllStringFunc(input, func(match string) string {
		sub := composeVarRe.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		name := sub[1]
		if preserveKeys[name] {
			return match
		}
		defVal := ""
		if len(sub) >= 3 {
			defVal = sub[2]
		}
		if v, ok := vars[name]; ok && v != "" {
			return v
		}
		return defVal
	})
}

func findSecretPlaceholderInValue(v any, secretKeys map[string]bool) string {
	if v == nil || len(secretKeys) == 0 {
		return ""
	}
	switch x := v.(type) {
	case string:
		for _, sub := range composeVarRe.FindAllStringSubmatch(x, -1) {
			if len(sub) >= 2 && secretKeys[sub[1]] {
				return sub[1]
			}
		}
	case []any:
		for _, item := range x {
			if hit := findSecretPlaceholderInValue(item, secretKeys); hit != "" {
				return hit
			}
		}
	case []string:
		for _, item := range x {
			if hit := findSecretPlaceholderInValue(item, secretKeys); hit != "" {
				return hit
			}
		}
	case map[string]any:
		for _, val := range x {
			if hit := findSecretPlaceholderInValue(val, secretKeys); hit != "" {
				return hit
			}
		}
	case map[string]string:
		for _, val := range x {
			if hit := findSecretPlaceholderInValue(val, secretKeys); hit != "" {
				return hit
			}
		}
	}
	return ""
}

func expandSecretsInString(input string, secretVars map[string]string) string {
	if len(secretVars) == 0 || !strings.Contains(input, "${") {
		return input
	}
	return composeVarRe.ReplaceAllStringFunc(input, func(match string) string {
		sub := composeVarRe.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		if v, ok := secretVars[sub[1]]; ok {
			// Escape literal '$' as '$$' so `docker compose` does not re-interpolate custom prefixes.
			return strings.ReplaceAll(v, "$", "$$")
		}
		return match
	})
}

func expandSecretsInValue(v any, secretVars map[string]string) any {
	if v == nil || len(secretVars) == 0 {
		return v
	}
	switch x := v.(type) {
	case string:
		return expandSecretsInString(x, secretVars)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = expandSecretsInValue(item, secretVars)
		}
		return out
	case []string:
		out := make([]string, len(x))
		for i, item := range x {
			out[i] = expandSecretsInString(item, secretVars)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = expandSecretsInValue(val, secretVars)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(x))
		for k, val := range x {
			out[k] = expandSecretsInString(val, secretVars)
		}
		return out
	default:
		return v
	}
}

func isSubPath(root, target string) bool {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

func asStringAnyMap(v any) (map[string]any, bool) {
	if m, ok := v.(map[string]any); ok {
		return m, true
	}
	return nil, false
}

// StartCompose prepares, builds (with tag-level caching), allocates internal /28 networks,
// and starts a multi-container Compose environment for a trial or Oracle run.
func (m *Manager) StartCompose(ctx context.Context, handle *TaskHandle, opts ComposeOptions) (*ComposeStack, error) {
	if handle == nil || handle.ComposeFile == "" {
		return nil, nil
	}
	plan, err := PrepareComposePlan(handle, opts)
	if err != nil {
		return nil, err
	}
	if len(plan.PrivilegedServices) > 0 {
		taskID := filepath.Base(handle.TaskDir)
		if handle.Task != nil && handle.Task.ID != "" {
			taskID = handle.Task.ID
		}
		log.Printf("[benchdock] %s", domain.FormatPrivilegedSidecarWarning(taskID, plan.PrivilegedServices))
	}

	stack := &ComposeStack{
		ProjectName:    plan.ProjectName,
		SidecarCount:   plan.SidecarCount,
		AllNetworks:    plan.AllNetworks,
		AgentNetworks:  plan.AgentNetworks,
		GraderNetworks: plan.GraderNetworks,
		TargetHosts:    plan.TargetHosts,
		MainEnv:        plan.MainEnv,
		MainMounts:     plan.MainMounts,
		MainAliases:    plan.MainAliases,
	}

	// Main-only compose file (no sidecars) -> nothing to run via docker compose!
	if plan.SidecarCount == 0 {
		return stack, nil
	}

	// 1. Pre-build service images with per-tag mutex so concurrent trials reuse one cached build.
	for _, b := range plan.Builds {
		if err := m.ensureServiceImage(ctx, b); err != nil {
			return nil, fmt.Errorf("build compose service %q: %w", b.Service, err)
		}
	}

	// 2. Write rendered sanitized compose YAML to <trialDir>/bench-compose.yaml
	trialDir := opts.TrialDir
	if trialDir == "" {
		var tmpErr error
		trialDir, tmpErr = os.MkdirTemp("", "prism-compose-*")
		if tmpErr != nil {
			return nil, tmpErr
		}
	}
	absTrialDir, err := filepath.Abs(trialDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(absTrialDir, 0o755); err != nil {
		return nil, err
	}
	renderedPath := filepath.Join(absTrialDir, "bench-compose.yaml")
	if err := os.WriteFile(renderedPath, plan.RenderedYAML, 0o644); err != nil {
		return nil, fmt.Errorf("write rendered compose file: %w", err)
	}
	stack.RenderedPath = renderedPath

	// 3. Create every compose network with --internal and a dedicated /28 subnet.
	netLabels := cloneMap(opts.Labels)
	netLabels[docker.ManagedLabelKey] = "true"
	netLabels["prismbench.role"] = "bench-compose-network"

	var createdNets []string
	rollback := func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = m.docker.ComposeProjectDown(cleanCtx, stack.ProjectName, stack.RenderedPath)
		for _, n := range createdNets {
			_ = m.docker.RemoveNetwork(cleanCtx, n)
		}
	}

	for _, netName := range stack.AllNetworks {
		if err := m.docker.CreateInternalNetwork(ctx, netName, netLabels); err != nil {
			rollback()
			return nil, fmt.Errorf("create compose internal network %q: %w", netName, err)
		}
		createdNets = append(createdNets, netName)
	}

	// 4. Launch compose stack and wait for service healthchecks / init containers.
	waitSec := opts.ReadyTimeoutSec
	if waitSec <= 0 {
		waitSec = handle.ReadyTimeoutSec
	}
	if waitSec <= 0 {
		waitSec = DefaultComposeReadyTimeoutSec
	}
	if err := m.docker.ComposeProjectUp(ctx, stack.ProjectName, stack.RenderedPath, waitSec); err != nil {
		rollback()
		return nil, err
	}

	return stack, nil
}

// StopCompose tears down a trial's Compose stack and recycles all allocated /28 subnets.
func (m *Manager) StopCompose(ctx context.Context, stack *ComposeStack) error {
	if stack == nil || stack.SidecarCount == 0 {
		return nil
	}
	var firstErr error
	if stack.RenderedPath != "" {
		if err := m.docker.ComposeProjectDown(ctx, stack.ProjectName, stack.RenderedPath); err != nil {
			firstErr = err
		}
	}
	for _, netName := range stack.AllNetworks {
		if err := m.docker.RemoveNetwork(ctx, netName); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (m *Manager) ensureServiceImage(ctx context.Context, b ComposeBuildSpec) error {
	if m.docker.ImageExists(ctx, b.Tag) {
		return nil
	}
	mu := m.lockForBuildTag(b.Tag)
	mu.Lock()
	defer mu.Unlock()
	if m.docker.ImageExists(ctx, b.Tag) {
		return nil
	}

	// Cross-process OS file lock prevents simultaneous docker builds of the same compose service
	// image across sibling detached prism-shim processes.
	unlockFile, flockErr := acquireBuildFileLock(ctx, b.Tag)
	if flockErr != nil {
		return fmt.Errorf("acquire build file lock for %q: %w", b.Tag, flockErr)
	}
	defer unlockFile()

	if m.docker.ImageExists(ctx, b.Tag) {
		return nil
	}
	return m.docker.BuildImageWithOptions(ctx, docker.BuildOptions{
		Tag:        b.Tag,
		ContextDir: b.ContextDir,
		Dockerfile: b.Dockerfile,
		Platform:   b.Platform,
		Target:     b.Target,
		Args:       b.Args,
	})
}
