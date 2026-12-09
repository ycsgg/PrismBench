package runtime

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/api"
	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
	"github.com/prismbench/prismbench/internal/runtime/contextdock"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/runtime/harness"
	"github.com/prismbench/prismbench/internal/runtime/mcpdock"
	"github.com/prismbench/prismbench/internal/runtime/tooldock"
	"github.com/prismbench/prismbench/internal/store"
	"github.com/prismbench/prismbench/internal/telemetry"
	"gopkg.in/yaml.v3"
)

const (
	DefaultGatewayImage = "prismbench/model-gateway:local"
	DefaultNetDockImage = "prismbench/netdock-proxy:local"
)

// DockerRunnerConfig configures DockerTrialRunner.
type DockerRunnerConfig struct {
	Store               *store.Store
	Artifacts           *store.ArtifactStore
	DataDir             string
	WorkspaceDir        string
	Docker              *docker.Client
	GatewayImage        string
	NetDockImage        string
	ToolDockBin         string
	ToolDockStack       string
	ToolBusMCPBin       string
	SidecarReadyTimeout time.Duration
	DefaultWallTimeout  time.Duration
	HealthCheckClient   *http.Client
	CoordinatorURL      string
	OnTrialCleanup      func(trialID string)
}

// DockerTrialRunner executes trials inside real isolated Docker sandboxes following
// the PrismBench sandwich topology:
//
//	[Model Gateway Sidecar (dual-NIC)]  <-- internal:true -->  [Harness Container] <-- ToolBus --> [ToolDock]
//	[NetDock Egress Sidecar (dual-NIC)] <-- internal:true -->  [Harness Container]
//	(post-trial, after Harness removed)                        [Isolated Grader]   --> reward.json
type DockerTrialRunner struct {
	store               *store.Store
	artifacts           *store.ArtifactStore
	dataDir             string
	workspaceDir        string
	docker              *docker.Client
	tooldock            *tooldock.Manager
	benchdock           *benchdock.Manager
	toolBusMCPBin       string
	gatewayImage        string
	netDockImage        string
	sidecarReadyTimeout time.Duration
	defaultWallTimeout  time.Duration
	healthClient        *http.Client
	coordinatorURL      string
	onTrialCleanup      func(trialID string)
}

// NewDockerTrialRunner constructs a DockerTrialRunner implementing api.TrialRunner.
func NewDockerTrialRunner(cfg DockerRunnerConfig) *DockerTrialRunner {
	cli := cfg.Docker
	if cli == nil {
		cli = docker.NewClient()
	}
	gwImg := cfg.GatewayImage
	if gwImg == "" {
		gwImg = DefaultGatewayImage
	}
	ndImg := cfg.NetDockImage
	if ndImg == "" {
		ndImg = DefaultNetDockImage
	}
	readyTimeout := cfg.SidecarReadyTimeout
	if readyTimeout <= 0 {
		readyTimeout = 20 * time.Second
	}
	wallTimeout := cfg.DefaultWallTimeout
	if wallTimeout <= 0 {
		wallTimeout = 15 * time.Minute
	}
	dataDir := cfg.DataDir
	if dataDir == "" && cfg.Artifacts != nil {
		dataDir = filepath.Dir(cfg.Artifacts.RootDir())
	}
	return &DockerTrialRunner{
		store:        cfg.Store,
		artifacts:    cfg.Artifacts,
		dataDir:      dataDir,
		workspaceDir: cfg.WorkspaceDir,
		docker:       cli,
		tooldock: tooldock.NewManager(tooldock.Config{
			ToolDockBin:      cfg.ToolDockBin,
			DefaultStackPath: cfg.ToolDockStack,
			WorkspaceDir:     cfg.WorkspaceDir,
			Docker:           cli,
		}),
		benchdock:           benchdock.NewManager(cli, cfg.WorkspaceDir),
		toolBusMCPBin:       cfg.ToolBusMCPBin,
		gatewayImage:        gwImg,
		netDockImage:        ndImg,
		sidecarReadyTimeout: readyTimeout,
		defaultWallTimeout:  wallTimeout,
		healthClient:        cfg.HealthCheckClient,
		coordinatorURL:      strings.TrimRight(strings.TrimSpace(cfg.CoordinatorURL), "/"),
		onTrialCleanup:      cfg.OnTrialCleanup,
	}
}

// BenchDock exposes the underlying Harbor BenchDock manager (e.g. for Oracle runs).
func (r *DockerTrialRunner) BenchDock() *benchdock.Manager {
	return r.benchdock
}

// ReapJob removes any leftover managed Docker containers and networks for a specific jobID
// (or all managed resources when jobID is empty).
func (r *DockerTrialRunner) ReapJob(ctx context.Context, jobID string) (*docker.ReapResult, error) {
	if r == nil || r.docker == nil {
		return nil, nil
	}
	filter := map[string]string{}
	if strings.TrimSpace(jobID) != "" {
		filter["prismbench.job"] = strings.TrimSpace(jobID)
	}
	return r.docker.ReapManaged(ctx, filter)
}

// RunTrial implements api.TrialRunner using real Docker networks and containers.
func (r *DockerTrialRunner) RunTrial(
	ctx context.Context,
	job *domain.Job,
	trial *domain.Trial,
	emit func(domain.TraceEvent),
) (*api.TrialRunResult, error) {
	startTime := time.Now()

	// 1. Resolve declarative assets (including multi-model slots, stacked toolsets, contexts & MCP servers) from Store.
	slotModels, slotModelIDs, harnessAsset, promptAssets, contextAssets, toolsetAssets, mcpAssets, netAsset, benchAsset, err := r.resolveAssets(ctx, trial)
	if err != nil {
		return nil, err
	}
	adapter, err := harness.FromAsset(harnessAsset)
	if err != nil {
		return nil, fmt.Errorf("load harness adapter: %w", err)
	}

	// 2. Prepare host trial directories (must be absolute paths for Docker -v).
	trialDir := trial.ArtifactDir
	if trialDir == "" && r.artifacts != nil {
		trialDir = r.artifacts.TrialDir(job.ID, trial.ID)
	}
	absTrialDir, err := filepath.Abs(trialDir)
	if err != nil {
		return nil, fmt.Errorf("resolve trial dir: %w", err)
	}
	configsDir := filepath.Join(absTrialDir, "configs")
	logsDir := filepath.Join(absTrialDir, "logs")
	workspaceDir := filepath.Join(absTrialDir, "workspace")
	harnessStateDir := filepath.Join(absTrialDir, "harness-state")
	caDir := filepath.Join(absTrialDir, "ca")
	verifierDir := filepath.Join(absTrialDir, "verifier")
	for _, d := range []string{configsDir, logsDir, workspaceDir, harnessStateDir, caDir, verifierDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, fmt.Errorf("mkdir %s: %w", d, err)
		}
	}

	absNetCacheDir, err := filepath.Abs(filepath.Join(r.dataDir, "netcache"))
	if err != nil {
		return nil, fmt.Errorf("resolve netcache dir: %w", err)
	}
	if err := os.MkdirAll(absNetCacheDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir netcache: %w", err)
	}

	// 3. Build & persist sidecar configs (gateway.yaml + optional netdock.yaml).
	ndCfg, netEnabled := BuildNetDockConfig(trial, netAsset, benchAsset)
	var ndSecretEnv []string
	if netEnabled && ndCfg != nil {
		if job != nil && job.Manifest != nil {
			ApplyNetModuleOverrides(ndCfg, job.Manifest.Extra)
		}
		if r.store != nil {
			ndSecretEnv = ResolveReviewerLLMAsset(ctx, ndCfg, r.store.GetAsset)
		}
	}
	netMode := "offline"
	if netEnabled && ndCfg != nil {
		netMode = ndCfg.Mode
	}

	gwCfg, gwSecretEnv, err := BuildMultiSlotGatewayConfig(job, trial, slotModels, slotModelIDs, promptAssets, netMode)
	if err != nil {
		return nil, fmt.Errorf("build gateway config: %w", err)
	}
	if r.coordinatorURL != "" && gatewayHasConcurrencyLimit(gwCfg) {
		gwCfg.CoordinatorURL = r.coordinatorURL
	}

	gwConfigPath := filepath.Join(configsDir, "gateway.yaml")
	gwYAML, err := yaml.Marshal(gwCfg)
	if err != nil {
		return nil, fmt.Errorf("marshal gateway.yaml: %w", err)
	}
	if err := os.WriteFile(gwConfigPath, gwYAML, 0o644); err != nil {
		return nil, fmt.Errorf("write gateway.yaml: %w", err)
	}

	// 4. Deterministic resource names & management labels.
	slug := sanitizeDockerName(trial.ID)
	netName := fmt.Sprintf("prism-%s-net", slug)
	gwName := fmt.Sprintf("prism-%s-gw", slug)
	ndName := fmt.Sprintf("prism-%s-netdock", slug)
	targetName := fmt.Sprintf("prism-%s-target", slug)
	harnessName := fmt.Sprintf("prism-%s-harness", slug)

	labels := map[string]string{
		docker.ManagedLabelKey: "true",
		"prismbench.job":       job.ID,
		"prismbench.trial":     trial.ID,
	}

	var createdContainers []string
	var networkCreated bool
	var tdCleanup func(context.Context) error
	var composeStack *benchdock.ComposeStack

	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		// Remove in reverse order (harness -> sidecars -> single target -> tooldock pods -> benchmark compose -> internal network).
		// ToolDock pods MUST be stopped BEFORE benchmark compose / internal network removal because pods attach to those networks.
		for i := len(createdContainers) - 1; i >= 0; i-- {
			_ = r.docker.RemoveContainer(cleanCtx, createdContainers[i], true)
		}
		if tdCleanup != nil {
			_ = tdCleanup(cleanCtx)
		}
		if composeStack != nil {
			_ = r.benchdock.StopCompose(cleanCtx, composeStack)
		}
		if networkCreated {
			_ = r.docker.RemoveNetwork(cleanCtx, netName)
		}
		if r.onTrialCleanup != nil {
			r.onTrialCleanup(trial.ID)
		}
	}()

	// 4b. BenchDock Harbor setup: build/cache task image & seed /workspace BEFORE Harness starts.
	// tests/ and solution/ are NEVER mounted or copied into /workspace.
	var taskHandle *benchdock.TaskHandle
	if r.benchdock != nil && benchAsset != nil && benchAsset.SourcePath != "" {
		if th, resolveErr := r.benchdock.ResolveTask(benchAsset.SourcePath); resolveErr == nil {
			taskHandle = th
			if _, err := r.benchdock.EnsureImage(ctx, taskHandle); err != nil {
				return nil, fmt.Errorf("benchdock ensure image: %w", err)
			}
			if err := r.benchdock.SeedWorkspace(ctx, taskHandle.ImageTag, workspaceDir); err != nil {
				return nil, fmt.Errorf("benchdock seed workspace: %w", err)
			}
		}
	}

	needsRootfs := taskHandle != nil && taskHandle.BenchPodMode == benchdock.BenchPodModeInjectHarness
	if needsRootfs && !adapter.SupportsLayerInjection() {
		return nil, fmt.Errorf("incompatible pair: benchmark %q requires rootfs injection (needs_rootfs / inject_harness), but harness %q only defines a monolithic image (no spec.layer_image)", taskHandle.Task.ID, adapter.ID)
	}
	// Single-mode Harness: if adapter defines ONLY layer_image (no monolithic image), automatically use layer injection.
	useModeB := needsRootfs || (!adapter.HasMonolithicImage() && adapter.SupportsLayerInjection())
	baseModeBImage := harness.DefaultBaseImage
	if taskHandle != nil && taskHandle.ImageTag != "" {
		baseModeBImage = taskHandle.ImageTag
	}

	// 5. Create internal:true trial network (kernel-level zero external route).
	if err := r.docker.CreateInternalNetwork(ctx, netName, labels); err != nil {
		return nil, err
	}
	networkCreated = true

	// Resolve effective container resource limits: experiment-level overrides task prism.toml [runtime] defaults.
	effectiveResources := resolveEffectiveResources(job, trial, taskHandle)

	// 5b. Start optional Harbor multi-container Compose environment OR single target container
	// (kept alive on internal-only networks until AFTER Isolated Grader finishes).
	if taskHandle != nil {
		if !effectiveResources.IsZero() {
			taskHandle.Resources = effectiveResources
		}
		if taskHandle.ComposeFile != "" {
			cs, err := r.benchdock.StartCompose(ctx, taskHandle, benchdock.ComposeOptions{
				ProjectName:     fmt.Sprintf("prism-%s-bench", slug),
				TrialDir:        absTrialDir,
				Labels:          labels,
				Resources:       effectiveResources,
				ReadyTimeoutSec: taskHandle.ReadyTimeoutSec,
			})
			if err != nil {
				return nil, fmt.Errorf("start benchmark compose stack: %w", err)
			}
			composeStack = cs
		} else {
			started, err := r.benchdock.StartTarget(ctx, taskHandle, netName, targetName, labels)
			if err != nil {
				return nil, err
			}
			if started {
				createdContainers = append(createdContainers, targetName)
			}
		}
	}

	// 6. Launch Model Gateway Sidecar (dual-NIC: external bridge + internal net alias "model-gateway").
	gwLabels := cloneLabels(labels, "prismbench.role", "model-gateway")
	if _, err := r.docker.RunDetached(ctx, docker.RunOptions{
		Name:         gwName,
		Image:        r.gatewayImage,
		PublishPorts: []string{"127.0.0.1:0:8080"},
		ExtraHosts:   []string{"host.docker.internal:host-gateway"},
		Labels:       gwLabels,
		Env:          gwSecretEnv,
		Mounts: []docker.Mount{
			{HostPath: gwConfigPath, ContainerPath: "/etc/gateway/config.yaml", ReadOnly: true},
			{HostPath: logsDir, ContainerPath: "/logs", ReadOnly: false},
		},
		Cmd: []string{"--config", "/etc/gateway/config.yaml"},
	}); err != nil {
		return nil, fmt.Errorf("start model-gateway sidecar: %w", err)
	}
	createdContainers = append(createdContainers, gwName)

	if err := r.docker.ConnectNetwork(ctx, netName, gwName, "model-gateway"); err != nil {
		return nil, fmt.Errorf("attach model-gateway to internal net: %w", err)
	}
	gwHostAddr, err := r.docker.Port(ctx, gwName, "8080/tcp")
	if err != nil {
		return nil, fmt.Errorf("lookup model-gateway port: %w", err)
	}
	readyCtx, readyCancel := context.WithTimeout(ctx, r.sidecarReadyTimeout)
	err = docker.WaitForHTTPHealth(readyCtx, r.healthClient, "http://"+gwHostAddr+"/healthz", 100*time.Millisecond)
	readyCancel()
	if err != nil {
		gwLogs, _ := r.docker.Logs(context.Background(), gwName)
		_ = os.WriteFile(filepath.Join(logsDir, "gateway.log"), []byte(gwLogs), 0o644)
		return nil, fmt.Errorf("model-gateway failed healthz: %w", err)
	}

	// 7. Launch NetDock Egress Sidecar (ONLY when net_profile mode != offline).
	proxyURL := ""
	caHostPath := ""
	caContainerPath := ""
	var harnessMounts []docker.Mount
	harnessMounts = append(harnessMounts,
		docker.Mount{
			HostPath:      workspaceDir,
			ContainerPath: "/workspace",
			ReadOnly:      false,
		},
		docker.Mount{
			HostPath:      harnessStateDir,
			ContainerPath: harness.DefaultIsolatedHomeDir,
			ReadOnly:      false,
		},
	)

	// Collect benchmark target hostnames so NetDock can split-route & audit agent <-> target HTTP traffic
	// without applying spoiler/time/LLM filters or VCR caching to the live challenge target.
	var targetHosts []string
	if composeStack != nil {
		targetHosts = append(targetHosts, composeStack.TargetHosts...)
	}
	if taskHandle != nil && (taskHandle.ComposeFile != "" || len(taskHandle.TargetCmd) > 0) {
		targetHosts = append(targetHosts, "target")
	}

	var ndConfigPath string
	if netEnabled && ndCfg != nil {
		ndCfg.TargetHosts = targetHosts
		ndConfigPath = filepath.Join(configsDir, "netdock.yaml")
		ndYAML, err := yaml.Marshal(ndCfg)
		if err != nil {
			return nil, fmt.Errorf("marshal netdock.yaml: %w", err)
		}
		if err := os.WriteFile(ndConfigPath, ndYAML, 0o644); err != nil {
			return nil, fmt.Errorf("write netdock.yaml: %w", err)
		}
	}

	if netEnabled && ndConfigPath != "" {
		ndLabels := cloneLabels(labels, "prismbench.role", "netdock-proxy")
		if _, err := r.docker.RunDetached(ctx, docker.RunOptions{
			Name:         ndName,
			Image:        r.netDockImage,
			PublishPorts: []string{"127.0.0.1:0:8081"},
			ExtraHosts:   []string{"host.docker.internal:host-gateway"},
			Labels:       ndLabels,
			Env:          ndSecretEnv,
			Mounts: []docker.Mount{
				{HostPath: ndConfigPath, ContainerPath: "/etc/netdock/config.yaml", ReadOnly: true},
				{HostPath: logsDir, ContainerPath: "/logs", ReadOnly: false},
				{HostPath: caDir, ContainerPath: "/ca", ReadOnly: false},
				{HostPath: absNetCacheDir, ContainerPath: "/cache", ReadOnly: false},
			},
			Cmd: []string{"--config", "/etc/netdock/config.yaml"},
		}); err != nil {
			return nil, fmt.Errorf("start netdock-proxy sidecar: %w", err)
		}
		createdContainers = append(createdContainers, ndName)

		if err := r.docker.ConnectNetwork(ctx, netName, ndName, "netdock-proxy"); err != nil {
			return nil, fmt.Errorf("attach netdock-proxy to internal net: %w", err)
		}
		// Attach netdock-proxy to benchmark agent target networks so all HTTP/HTTPS traffic
		// to benchmark targets (hostname or internal IP) routes through NetDock for full auditing.
		if composeStack != nil {
			for _, agentNet := range composeStack.AgentNetworks {
				if err := r.docker.ConnectNetwork(ctx, agentNet, ndName, ""); err != nil {
					return nil, fmt.Errorf("attach netdock-proxy to target net %q: %w", agentNet, err)
				}
			}
		}
		ndHostAddr, err := r.docker.Port(ctx, ndName, "8081/tcp")
		if err != nil {
			return nil, fmt.Errorf("lookup netdock-proxy port: %w", err)
		}
		ndReadyCtx, ndReadyCancel := context.WithTimeout(ctx, r.sidecarReadyTimeout)
		err = docker.WaitForHTTPHealth(ndReadyCtx, r.healthClient, "http://"+ndHostAddr+"/healthz", 100*time.Millisecond)
		ndReadyCancel()
		if err != nil {
			ndLogs, _ := r.docker.Logs(context.Background(), ndName)
			_ = os.WriteFile(filepath.Join(logsDir, "netdock.log"), []byte(ndLogs), 0o644)
			return nil, fmt.Errorf("netdock-proxy failed healthz: %w", err)
		}
		proxyURL = "http://netdock-proxy:8081"

		// Wait briefly for NetDock MITM CA cert (if generated by NetDock) and mount read-only into Harness
		caHostPath = filepath.Join(caDir, "netdock-ca.crt")
		caCtx, caCancel := context.WithTimeout(ctx, 3*time.Second)
		caErr := docker.WaitForFile(caCtx, caHostPath, 100*time.Millisecond)
		caCancel()
		if caErr == nil {
			caContainerPath = "/etc/prismbench/netdock-ca.crt"
			harnessMounts = append(harnessMounts, docker.Mount{
				HostPath:      caHostPath,
				ContainerPath: caContainerPath,
				ReadOnly:      true,
			})
		} else {
			caHostPath = ""
		}
	}

	// 7b. ToolDock setup: attach ephemeral pods ONLY to internal:true networks (default internal + trial net +
	// benchmark agent target networks), wire NetDock proxy/CA when enabled, and mount /logs for tool_trace.jsonl.
	// Note: NO_PROXY stays strictly control-plane only ("model-gateway,localhost,127.0.0.1") so HTTP/HTTPS
	// interactions with benchmark targets also flow through NetDock (split-routed via target_pass).
	var tdAttach *tooldock.Attachment
	if r.tooldock != nil && len(toolsetAssets) > 0 {
		tdExtNets := []string{netName}
		if composeStack != nil {
			tdExtNets = append(tdExtNets, composeStack.AgentNetworks...)
		}
		tdPodEnv := map[string]string{
			"TOOLBUS_TRACE_FILE": "/logs/tool_trace.jsonl",
			"TOOLBUS_TRIAL_ID":   trial.ID,
		}
		if proxyURL != "" {
			noProxy := harness.BuildNoProxyCSV(nil)
			tdPodEnv["HTTP_PROXY"] = proxyURL
			tdPodEnv["HTTPS_PROXY"] = proxyURL
			tdPodEnv["http_proxy"] = proxyURL
			tdPodEnv["https_proxy"] = proxyURL
			tdPodEnv["NO_PROXY"] = noProxy
			tdPodEnv["no_proxy"] = noProxy
		}
		tdPodMounts := []docker.Mount{
			{HostPath: logsDir, ContainerPath: "/logs", ReadOnly: false},
		}
		if caHostPath != "" && caContainerPath != "" {
			tdPodEnv["SSL_CERT_FILE"] = caContainerPath
			tdPodEnv["REQUESTS_CA_BUNDLE"] = caContainerPath
			tdPodEnv["NODE_EXTRA_CA_CERTS"] = caContainerPath
			tdPodEnv["CURL_CA_BUNDLE"] = caContainerPath
			tdPodEnv["PIP_CERT"] = caContainerPath
			tdPodEnv["GIT_SSL_CAINFO"] = caContainerPath
			tdPodMounts = append(tdPodMounts, docker.Mount{
				HostPath:      caHostPath,
				ContainerPath: caContainerPath,
				ReadOnly:      true,
			})
		}

		att, err := r.tooldock.PrepareWithOptions(ctx, trial.ID, absTrialDir, toolsetAssets, tooldock.PrepareOptions{
			DefaultNetInternal: true,
			ExternalNetworks:   tdExtNets,
			PodEnv:             tdPodEnv,
			PodMounts:          tdPodMounts,
		})
		if err != nil {
			return nil, fmt.Errorf("tooldock prepare: %w", err)
		}
		tdAttach = att
		tdCleanup = att.Cleanup
	}

	// 7c. ContextDock projection: tool discovery (none / catalog_hint / skill), skills, & preloaded corpus (:ro).
	catalogPath := ""
	if tdAttach != nil {
		catalogPath = tdAttach.CatalogPath
	}
	ctxProj, err := contextdock.Prepare(absTrialDir, contextAssets, adapter, catalogPath)
	if err != nil {
		return nil, fmt.Errorf("contextdock prepare: %w", err)
	}

	// 8. Render & launch Blackbox Harness Container (attached ONLY to internal:true network!).
	instruction := ""
	if benchAsset != nil && benchAsset.Spec != nil {
		instruction = getString(benchAsset.Spec, "instruction")
	}
	if instruction == "" {
		instruction = fmt.Sprintf("Complete benchmark task %s in /workspace.", trial.Axes[domain.AssetKindBenchmark])
	}

	slotAliases := make(map[string]string, len(slotModelIDs))
	for slot := range slotModelIDs {
		slotAliases[slot] = "slot/" + slot
	}
	primaryAlias := slotAliases["primary"]
	if primaryAlias == "" {
		primaryAlias = trial.Axes[domain.AssetKindModel]
	}

	extraEnv := collectHarnessExtraEnv(job, trial)
	toolDockActive := tdAttach != nil && tdAttach.Mode != tooldock.ModeNone
	if tdAttach != nil {
		for k, v := range tdAttach.Env {
			if useModeB && k == "PATH" {
				// Mode B preserves BenchPod native PATH first; suffix hook handles ToolDock shims.
				continue
			}
			if _, exists := extraEnv[k]; !exists {
				extraEnv[k] = v
			}
		}
		for _, m := range tdAttach.Mounts {
			if useModeB && m.ContainerPath == "/etc/profile.d/tooldock.sh" {
				// Mode B mounts a suffix profile hook instead of ToolDock's prefix hook.
				continue
			}
			harnessMounts = append(harnessMounts, m)
		}
	}

	// Render Harness invocation (Mode A external container vs Mode B inject_harness layer into BenchPod)
	workDir := "/workspace"
	nativePath := ""
	if useModeB {
		if taskHandle != nil && taskHandle.BenchPodWorkDir != "" {
			workDir = taskHandle.BenchPodWorkDir
		}
		if imgEnv, err := r.docker.InspectImageEnv(ctx, baseModeBImage); err == nil {
			nativePath = imgEnv["PATH"]
		}
	}

	inv, err := adapter.Render(harness.RenderContext{
		JobID:               job.ID,
		TrialID:             trial.ID,
		ModelID:             primaryAlias,
		SlotAliases:         slotAliases,
		Instruction:         instruction,
		WorkspaceDir:        workDir,
		GatewayURL:          "http://model-gateway:8080",
		ProxyURL:            proxyURL,
		CACertContainerPath: caContainerPath,
		ExtraEnv:            extraEnv,
		InjectLayer:         useModeB,
		NativePath:          nativePath,
		ToolDockEnabled:     toolDockActive,
		IsolatedHomeDir:     harness.DefaultIsolatedHomeDir,
	})
	if err != nil {
		return nil, fmt.Errorf("render harness invocation: %w", err)
	}

	// 8b. MCPDock projection: resolve composable MCP servers, bind-mount toolbus-mcp when ToolDock is attached,
	// and project or merge into the Harness's native MCP config (claude_json / codex_toml / lancer_json).
	if len(mcpAssets) > 0 {
		mcpProj, err := mcpdock.Prepare(mcpdock.PrepareOptions{
			TrialDir:        absTrialDir,
			TrialID:         trial.ID,
			WorkspaceDir:    r.workspaceDir,
			MCPAssets:       mcpAssets,
			Adapter:         adapter,
			ToolDockActive:  toolDockActive,
			ToolDockCatalog: catalogPath,
			ToolBusMCPBin:   r.toolBusMCPBin,
			ExistingConfig:  inv.ConfigFile,
			IsolatedHomeDir: harness.DefaultIsolatedHomeDir,
		})
		if err != nil {
			return nil, fmt.Errorf("mcpdock prepare: %w", err)
		}
		if mcpProj.MergedIntoBase && inv.ConfigFile != nil {
			inv.ConfigFile.Content = mcpProj.MergedContent
		}
		if len(mcpProj.Mounts) > 0 {
			harnessMounts = append(harnessMounts, mcpProj.Mounts...)
		}
	}

	if useModeB {
		// Mount read-only Harness OCI image layer (`--mount type=image,...,readonly`)
		harnessMounts = append(harnessMounts, docker.Mount{
			Type:          "image",
			HostPath:      inv.LayerImage,
			ContainerPath: inv.LayerMount,
			ReadOnly:      true,
		})
		// Write suffix login-shell PATH hook so `/bin/bash -lc` NEVER lets ToolDock shadow BenchPod native bins!
		suffixEntries := []string{}
		if inv.LayerBinDir != "" {
			suffixEntries = append(suffixEntries, inv.LayerBinDir)
		}
		if toolDockActive {
			suffixEntries = append(suffixEntries, "/opt/tool-shims/bin")
		}
		if len(suffixEntries) > 0 {
			suffixScript := fmt.Sprintf("export PATH=\"$PATH:%s\"\n", strings.Join(suffixEntries, ":"))
			suffixPath := filepath.Join(configsDir, "tooldock-suffix.sh")
			if err := os.WriteFile(suffixPath, []byte(suffixScript), 0o644); err != nil {
				return nil, fmt.Errorf("write tooldock-suffix.sh: %w", err)
			}
			harnessMounts = append(harnessMounts, docker.Mount{
				HostPath:      suffixPath,
				ContainerPath: "/etc/profile.d/tooldock.sh",
				ReadOnly:      true,
			})
		}
	}

	if ctxProj != nil && len(ctxProj.Mounts) > 0 {
		for _, m := range ctxProj.Mounts {
			if useModeB {
				m = adaptContextMountForModeB(m, workDir, harness.DefaultIsolatedHomeDir)
			}
			harnessMounts = append(harnessMounts, m)
		}
	}

	// Optional rendered multi-model config file mounted read-only into Harness
	if inv.ConfigFile != nil && inv.ConfigFile.ContainerPath != "" {
		harnessCfgHostPath := filepath.Join(configsDir, "harness-model.conf")
		if err := os.WriteFile(harnessCfgHostPath, []byte(inv.ConfigFile.Content), 0o644); err != nil {
			return nil, fmt.Errorf("write harness model config: %w", err)
		}
		cfgTarget := inv.ConfigFile.ContainerPath
		if useModeB && strings.HasPrefix(cfgTarget, "/root/") {
			cfgTarget = strings.TrimRight(harness.DefaultIsolatedHomeDir, "/") + strings.TrimPrefix(cfgTarget, "/root")
		}
		harnessMounts = append(harnessMounts, docker.Mount{
			HostPath:      harnessCfgHostPath,
			ContainerPath: cfgTarget,
			ReadOnly:      true,
		})
	}

	var wallTimeout time.Duration
	var runCtx context.Context
	var runCancel context.CancelFunc
	if gwCfg.Budget.WallTimeoutSec > 0 {
		wallTimeout = time.Duration(gwCfg.Budget.WallTimeoutSec) * time.Second
		runCtx, runCancel = context.WithTimeout(ctx, wallTimeout)
	} else {
		// WallTimeoutSec <= 0 means unlimited wall-clock time (cancelled only when parent context cancels).
		runCtx, runCancel = context.WithCancel(ctx)
	}
	defer runCancel()

	hLabels := cloneLabels(labels, "prismbench.role", "harness")
	runImage := inv.Image
	runEntrypoint := inv.Entrypoint
	runCmd := inv.Cmd
	if useModeB {
		hLabels["prismbench.benchpod_mode"] = benchdock.BenchPodModeInjectHarness
		runImage = baseModeBImage
		// Override BenchPod's native ENTRYPOINT with the injected Harness layer binary
		if len(inv.Cmd) > 0 {
			bin := inv.Cmd[0]
			if !strings.HasPrefix(bin, "/") && inv.LayerBinDir != "" {
				bin = strings.TrimRight(inv.LayerBinDir, "/") + "/" + bin
			}
			runEntrypoint = []string{bin}
			runCmd = inv.Cmd[1:]
		}
	} else {
		hLabels["prismbench.benchpod_mode"] = benchdock.BenchPodModeExternal
	}

	var harnessExtraNets []string
	harnessEnv := append([]string(nil), inv.Env...)
	if composeStack != nil {
		harnessExtraNets = composeStack.AgentNetworks
		harnessMounts = append(harnessMounts, composeStack.MainMounts...)
		// Prepend non-reserved Harbor main env vars so PrismBench's gateway/proxy env vars take precedence.
		harnessEnv = append(append([]string(nil), composeStack.MainEnv...), harnessEnv...)
	}

	if _, err := r.docker.RunDetached(runCtx, docker.RunOptions{
		Name:          harnessName,
		Image:         runImage,
		Network:       netName, // ONLY the internal:true network!
		ExtraNetworks: harnessExtraNets,
		WorkDir:       inv.WorkDir,
		Entrypoint:    runEntrypoint,
		Cmd:           runCmd,
		Env:           harnessEnv,
		Mounts:        harnessMounts,
		Labels:        hLabels,
		AutoRemove:    false,
		MemoryMB:      effectiveResources.MemoryMB,
		CPUs:          effectiveResources.CPUs,
		PidsLimit:     effectiveResources.PidsLimit,
	}); err != nil {
		return nil, fmt.Errorf("start harness container: %w", err)
	}
	createdContainers = append(createdContainers, harnessName)

	tailer := newLiveTraceTailer(logsDir, trial.ID, emit)
	stopTailer := tailer.Start(runCtx, 400*time.Millisecond)
	defer stopTailer()

	exitCode, waitErr := r.docker.WaitContainer(runCtx, harnessName)
	timedOut := runCtx.Err() == context.DeadlineExceeded

	// Capture Harness logs. In Mode A, remove Harness immediately BEFORE grading;
	// in Mode B, CommitAndGrade commits the stopped container first, then removes it BEFORE grading!
	logCtx, logCancel := context.WithTimeout(context.Background(), 5*time.Second)
	harnessLogs, _ := r.docker.Logs(logCtx, harnessName)
	_ = os.WriteFile(filepath.Join(logsDir, "harness.log"), []byte(harnessLogs), 0o644)
	if !useModeB {
		_ = r.docker.RemoveContainer(logCtx, harnessName, true)
	}

	// Gracefully stop sidecars so they flush JSONL trace buffers cleanly
	_ = r.docker.StopContainer(logCtx, gwName, 2)
	if netEnabled {
		_ = r.docker.StopContainer(logCtx, ndName, 2)
	}
	logCancel()

	// 9. Halt background live trace tailer cleanly and flush any remaining unread JSONL lines (zero duplicates).
	stopTailer()
	allEvents := tailer.FlushFinal()
	res := &api.TrialRunResult{
		DurationMS: time.Since(startTime).Milliseconds(),
	}

	// 9b. Collect declared or fallback deliverables into <trialDir>/deliverables/ BEFORE teardown!
	deliverables, _ := CollectDeliverables(absTrialDir, workspaceDir, logsDir, job.ID, trial.ID, benchAsset)
	res.Deliverables = deliverables

	if ctx.Err() != nil {
		summary := telemetry.AnalyzeTrial(allEvents, nil)
		applyTelemetrySummary(res, summary)
		return res, ctx.Err()
	}

	// 10. Post-trial Isolated Grader (Harbor tests/test.sh):
	//   - If task has tests/test.sh:
	//     - Mode B (with rootfs commit): CommitAndGrade snapshots full BenchPod rootfs -> grades snapshot -> rmi snapshot
	//     - Mode A: Grade runs directly from taskImage + /workspace
	//   - If task exists WITHOUT tests/test.sh (subjective UI / writing task):
	//     - Complete cleanly with status "pending_evaluation" so it enters Blind Arena / Human / LLM Observation!
	//   - Otherwise (smoke run without Harbor task): Stage 1 exit-code check.
	if taskHandle != nil && taskHandle.HasTestsScript {
		var graderExtraNets []string
		if composeStack != nil {
			graderExtraNets = composeStack.GraderNetworks
		}
		gradeOpts := benchdock.GradeOptions{
			JobID:         job.ID,
			TrialID:       trial.ID,
			NetworkName:   netName,
			ExtraNetworks: graderExtraNets,
			WorkspaceDir:  workspaceDir,
			VerifierDir:   verifierDir,
			Labels:        labels,
			Resources:     effectiveResources,
		}
		var reward *domain.Reward
		var gradeErr error
		if useModeB {
			reward, gradeErr = r.benchdock.CommitAndGrade(ctx, taskHandle, harnessName, gradeOpts)
		} else {
			reward, gradeErr = r.benchdock.Grade(ctx, taskHandle, gradeOpts)
		}
		if gradeErr != nil {
			res.Reward = &domain.Reward{
				Passed:         false,
				Score:          0.0,
				Status:         "grader_error",
				VerifierOutput: fmt.Sprintf("isolated grader error: %v", gradeErr),
				GradedAt:       time.Now().UTC(),
				Extra:          map[string]any{"mode": "docker", "exit_code": exitCode, "timed_out": timedOut},
			}
		} else {
			if reward.Extra == nil {
				reward.Extra = map[string]any{}
			}
			reward.Extra["mode"] = "docker"
			reward.Extra["benchpod_mode"] = taskHandle.BenchPodMode
			reward.Extra["harness_exit_code"] = exitCode
			reward.Extra["timed_out"] = timedOut
			res.Reward = reward
		}
	} else if taskHandle != nil && !taskHandle.HasTestsScript {
		// Subjective / open-ended task without automated test.sh: complete cleanly for Blind Arena / Observations!
		if useModeB {
			_ = r.docker.RemoveContainer(context.Background(), harnessName, true)
		}
		status := "pending_evaluation"
		verifierOut := "no tests/test.sh; deliverables collected for Blind Arena or human/LLM observation"
		if timedOut {
			status = "timeout"
			verifierOut = fmt.Sprintf("harness exceeded wall_timeout (%s)", wallTimeout)
		}
		res.Reward = &domain.Reward{
			Passed:         false,
			Score:          0.0,
			Status:         status,
			VerifierOutput: verifierOut,
			GradedAt:       time.Now().UTC(),
			Extra: map[string]any{
				"mode":              "docker",
				"benchpod_mode":     taskHandle.BenchPodMode,
				"harness_exit_code": exitCode,
				"timed_out":         timedOut,
				"subjective":        true,
			},
		}
	} else {
		passed := waitErr == nil && exitCode == 0 && !timedOut
		score := 0.0
		status := "fail"
		verifierOut := fmt.Sprintf("harness exited with code %d", exitCode)
		if timedOut {
			status = "timeout"
			verifierOut = fmt.Sprintf("harness exceeded wall_timeout (%s)", wallTimeout)
		} else if waitErr != nil {
			verifierOut = fmt.Sprintf("harness wait error: %v", waitErr)
		} else if passed {
			score = 1.0
			status = "pass"
			verifierOut = "harness exited 0 (stage 1 runtime check)"
		}

		res.Reward = &domain.Reward{
			Passed:         passed,
			Score:          score,
			Status:         status,
			Breakdown:      map[string]float64{"harness_exit_ok": score},
			VerifierOutput: verifierOut,
			GradedAt:       time.Now().UTC(),
			Extra: map[string]any{
				"mode":      "docker",
				"exit_code": exitCode,
				"timed_out": timedOut,
			},
		}
	}

	// 11. Align three-stream telemetry & compute behavioral ablation metrics (incl. PostSearchAbandoned).
	summary := telemetry.AnalyzeTrial(allEvents, res.Reward)
	applyTelemetrySummary(res, summary)

	if waitErr != nil && !timedOut {
		return res, waitErr
	}
	return res, nil
}

func (r *DockerTrialRunner) resolveAssets(ctx context.Context, trial *domain.Trial) (
	slotModels map[string]*domain.Asset,
	slotModelIDs map[string]string,
	harnessAsset *domain.Asset,
	promptAssets []*domain.Asset,
	contextAssets []*domain.Asset,
	toolsetAssets []*domain.Asset,
	mcpAssets []*domain.Asset,
	netAsset *domain.Asset,
	benchAsset *domain.Asset,
	err error,
) {
	if r.store == nil {
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, fmt.Errorf("docker runner requires non-nil store")
	}

	slotModels = map[string]*domain.Asset{}
	slotModelIDs = map[string]string{}

	if len(trial.ModelSlots) > 0 {
		for slot, mid := range trial.ModelSlots {
			slotModelIDs[slot] = mid
			asset, _ := r.store.GetAsset(ctx, domain.AssetKindModel, mid)
			slotModels[slot] = asset
		}
	} else if id := trial.Axes[domain.AssetKindModel]; id != "" {
		asset, _ := r.store.GetAsset(ctx, domain.AssetKindModel, id)
		if stratSlots := asset.ModelSlotsSpec(); len(stratSlots) > 0 {
			for slot, mid := range stratSlots {
				slotModelIDs[slot] = mid
				slotAsset, _ := r.store.GetAsset(ctx, domain.AssetKindModel, mid)
				slotModels[slot] = slotAsset
			}
		} else {
			slotModelIDs["primary"] = id
			slotModels["primary"] = asset
		}
	}

	harnessID := trial.Axes[domain.AssetKindHarness]
	if harnessID == "" {
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, fmt.Errorf("trial %s missing harness axis", trial.ID)
	}
	harnessAsset, err = r.store.GetAsset(ctx, domain.AssetKindHarness, harnessID)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, fmt.Errorf("lookup harness %q: %w", harnessID, err)
	}
	if harnessAsset == nil {
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, fmt.Errorf("harness asset %q not found in registry", harnessID)
	}

	// Stacked prompts (v0.2 compose Mounted["prompt"] or v0.1 single Axes["prompt"])
	promptIDs := trial.Mounted[domain.AssetKindPrompt]
	if len(promptIDs) == 0 {
		if single := trial.Axes[domain.AssetKindPrompt]; single != "" && single != "none" {
			promptIDs = []string{single}
		}
	}
	for _, pid := range promptIDs {
		if pa, _ := r.store.GetAsset(ctx, domain.AssetKindPrompt, pid); pa != nil {
			promptAssets = append(promptAssets, pa)
		}
	}

	// Stacked contexts (v0.2 compose Mounted["context"|"skills"] or v0.1 single Axes["context"])
	contextIDs := trial.Mounted[domain.AssetKindContext]
	if len(contextIDs) == 0 {
		contextIDs = trial.Mounted["skills"]
	}
	if len(contextIDs) == 0 {
		if single := trial.Axes[domain.AssetKindContext]; single != "" && single != "none" {
			contextIDs = []string{single}
		}
	}
	for _, cid := range contextIDs {
		if ca, _ := r.store.GetAsset(ctx, domain.AssetKindContext, cid); ca != nil {
			contextAssets = append(contextAssets, ca)
		}
	}

	// Stacked toolsets (v0.2 compose Mounted["toolset"|"tools"] or v0.1 single Axes["toolset"|"tools"])
	toolsetIDs := trial.Mounted[domain.AssetKindToolset]
	if len(toolsetIDs) == 0 {
		toolsetIDs = trial.Mounted["tools"]
	}
	if len(toolsetIDs) == 0 {
		single := trial.Axes[domain.AssetKindToolset]
		if single == "" {
			single = trial.Axes["tools"]
		}
		if single != "" && single != "none" {
			toolsetIDs = []string{single}
		}
	}
	for _, tid := range toolsetIDs {
		if ta, _ := r.store.GetAsset(ctx, domain.AssetKindToolset, tid); ta != nil {
			toolsetAssets = append(toolsetAssets, ta)
		}
	}

	// Stacked MCP servers (v0.2 compose Mounted["mcp"|"mcp_servers"] or sweep Axes["mcp"|"mcp_servers"])
	mcpIDs := trial.Mounted[mcpdock.AssetKindMCP]
	if len(mcpIDs) == 0 {
		mcpIDs = trial.Mounted["mcp_servers"]
	}
	if len(mcpIDs) == 0 {
		single := trial.Axes[mcpdock.AssetKindMCP]
		if single == "" {
			single = trial.Axes["mcp_servers"]
		}
		if single != "" && single != "none" {
			mcpIDs = []string{single}
		}
	}
	for _, mid := range mcpIDs {
		if ma, _ := r.store.GetAsset(ctx, mcpdock.AssetKindMCP, mid); ma != nil {
			mcpAssets = append(mcpAssets, ma)
		}
	}

	if netID := trial.Axes[domain.AssetKindNetProfile]; netID != "" {
		netAsset, _ = r.store.GetAsset(ctx, domain.AssetKindNetProfile, netID)
	}
	if benchID := trial.Axes[domain.AssetKindBenchmark]; benchID != "" {
		benchAsset, _ = r.store.GetAsset(ctx, domain.AssetKindBenchmark, benchID)
	}

	return slotModels, slotModelIDs, harnessAsset, promptAssets, contextAssets, toolsetAssets, mcpAssets, netAsset, benchAsset, nil
}

func applyTelemetrySummary(res *api.TrialRunResult, s telemetry.Summary) {
	res.Turns = s.Turns
	res.InputTokens = s.InputTokens
	res.OutputTokens = s.OutputTokens
	res.CachedTokens = s.CachedTokens
	res.CostNative = s.CostNative
	res.Currency = s.Currency
	res.CostUSD = s.CostUSD
	res.AvgTTFTMS = s.AvgTTFTMS
	res.TPS = s.TPS
	res.ToolCalls = s.ToolCalls
	res.NetRequests = s.NetRequests
	res.PostSearchAbandoned = s.PostSearchAbandoned
}

func collectHarnessExtraEnv(job *domain.Job, trial *domain.Trial) map[string]string {
	out := map[string]string{}
	// Allow optional smoke test env vars from host environment or job/trial Extra maps
	for _, key := range []string{"PRISM_SMOKE_DIRECT_URL", "PRISM_SMOKE_PROXY_URLS", "PRISM_SMOKE_PROMPT"} {
		if v := os.Getenv(key); v != "" {
			out[key] = v
		}
	}
	applyEnvMap := func(extra map[string]any) {
		if extra == nil {
			return
		}
		if m, ok := asMap(extra["harness_env"]); ok {
			for k, v := range m {
				if v != nil {
					out[k] = fmt.Sprint(v)
				}
			}
		}
	}
	if job != nil {
		if job.Manifest != nil {
			applyEnvMap(job.Manifest.Extra)
		}
		applyEnvMap(job.Extra)
	}
	if trial != nil {
		applyEnvMap(trial.Extra)
	}
	return out
}

func adaptContextMountForModeB(m docker.Mount, workDir, isolatedHome string) docker.Mount {
	// Remap /root/... (e.g. /root/.codex/skills) into isolated HOME so Harness finds mounted skills.
	if strings.HasPrefix(m.ContainerPath, "/root/") && isolatedHome != "" {
		m.ContainerPath = strings.TrimRight(isolatedHome, "/") + strings.TrimPrefix(m.ContainerPath, "/root")
		return m
	}
	// Remap instruction file (e.g. /workspace/AGENTS.md -> /app/service/AGENTS.md) when BenchPod workdir differs.
	if workDir != "" && workDir != "/workspace" && strings.HasPrefix(m.ContainerPath, "/workspace/") {
		base := filepath.Base(m.ContainerPath)
		if base == "AGENTS.md" || base == "CLAUDE.md" {
			m.ContainerPath = strings.TrimRight(workDir, "/") + "/" + base
		}
	}
	return m
}

func resolveEffectiveResources(job *domain.Job, trial *domain.Trial, taskHandle *benchdock.TaskHandle) domain.ResourceLimits {
	var res domain.ResourceLimits
	if taskHandle != nil {
		res = taskHandle.Resources
	}
	apply := func(override domain.ResourceLimits) {
		if override.MemoryMB > 0 {
			res.MemoryMB = override.MemoryMB
		}
		if override.CPUs > 0 {
			res.CPUs = override.CPUs
		}
		if override.PidsLimit > 0 {
			res.PidsLimit = override.PidsLimit
		}
	}
	if job != nil && job.Manifest != nil {
		apply(job.Manifest.Resources)
	}
	if trial != nil {
		apply(trial.Resources)
	}
	return res
}

func cloneLabels(base map[string]string, k, v string) map[string]string {
	cp := make(map[string]string, len(base)+1)
	for bk, bv := range base {
		cp[bk] = bv
	}
	cp[k] = v
	return cp
}

func sanitizeDockerName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "trial"
	}
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}
