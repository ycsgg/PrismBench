package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/execution"
	"github.com/prismbench/prismbench/internal/gateway"
	"github.com/prismbench/prismbench/internal/netdock"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
	"github.com/prismbench/prismbench/internal/runtime/contextdock"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/runtime/harness"
	"github.com/prismbench/prismbench/internal/runtime/mcpdock"
	"github.com/prismbench/prismbench/internal/runtime/tooldock"
	"gopkg.in/yaml.v3"
)

// trialSession holds per-trial state across the setup, preemption/wait, grading, and teardown phases.
type trialSession struct {
	runner       *DockerTrialRunner
	job          *domain.Job
	trial        *domain.Trial
	ctrl         *execution.TrialControl
	emit         func(domain.TraceEvent)
	startTime         time.Time
	isColdResume      bool
	isAdopt           bool
	resumeCount       int
	detachedForReload bool

	// Resolved declarative assets
	slotModels    map[string]*domain.Asset
	slotModelIDs  map[string]string
	harnessAsset  *domain.Asset
	adapter       *harness.Adapter
	promptAssets  []*domain.Asset
	contextAssets []*domain.Asset
	toolsetAssets []*domain.Asset
	mcpAssets     []*domain.Asset
	netAsset      *domain.Asset
	benchAsset    *domain.Asset

	// Host directories
	absTrialDir     string
	configsDir      string
	logsDir         string
	workspaceDir    string
	harnessStateDir string
	caDir           string
	verifierDir     string

	// Sidecar configs & env
	gwCfg       *gateway.Config
	gwConfigDir string
	gwSecretEnv []string
	ndCfg        *netdock.Config
	ndSecretEnv  []string
	netEnabled   bool
	wallTimeout  time.Duration

	// Deterministic Docker resource names & labels
	slug        string
	netName     string
	gwName      string
	ndName      string
	targetName  string
	harnessName string
	labels      map[string]string

	// Runtime state & Mode B tracking
	taskHandle         *benchdock.TaskHandle
	useModeB           bool
	baseModeBImage     string
	prevCheckpointImg  string
	keepCheckpointImg  string
	effectiveResources domain.ResourceLimits
	composeStack       *benchdock.ComposeStack
	proxyURL           string
	caHostPath         string
	caContainerPath    string
	harnessMounts      []docker.Mount

	// Live cleanup resources
	createdContainers []string
	networkCreated    bool
	tdCleanup         func(context.Context) error
	tailer            *liveTraceTailer
	stopTailer        func()
	firstLLMCh        chan time.Time
}

func (r *DockerTrialRunner) newTrialSession(
	job *domain.Job,
	trial *domain.Trial,
	ctrl *execution.TrialControl,
	emit func(domain.TraceEvent),
) *trialSession {
	isColdResume := ctrl != nil && ctrl.IsColdResume()
	isAdopt := ctrl != nil && ctrl.IsAdopt()
	resumeCount := 0
	if ctrl != nil {
		resumeCount = ctrl.ResumeCount()
	}

	slug := sanitizeDockerName(trial.ID)
	prevCheckpointImg := ""
	if isColdResume && trial != nil {
		if trial.Runtime != nil && trial.Runtime.ModeBCheckpointImage != "" {
			prevCheckpointImg = trial.Runtime.ModeBCheckpointImage
		} else if trial.Extra != nil {
			prevCheckpointImg, _ = trial.Extra["mode_b_checkpoint_image"].(string)
		}
	}

	return &trialSession{
		runner:       r,
		job:          job,
		trial:        trial,
		ctrl:         ctrl,
		emit:         emit,
		startTime:    time.Now(),
		isColdResume: isColdResume,
		isAdopt:      isAdopt,
		resumeCount:  resumeCount,
		slug:         slug,
		netName:      fmt.Sprintf("prism-%s-net", slug),
		gwName:       fmt.Sprintf("prism-%s-gw", slug),
		ndName:       fmt.Sprintf("prism-%s-netdock", slug),
		targetName:   fmt.Sprintf("prism-%s-target", slug),
		harnessName:  fmt.Sprintf("prism-%s-harness", slug),
		labels: map[string]string{
			docker.ManagedLabelKey: "true",
			"prismbench.job":       job.ID,
			"prismbench.trial":     trial.ID,
		},
		prevCheckpointImg: prevCheckpointImg,
		firstLLMCh:        make(chan time.Time, 1),
	}
}

func (s *trialSession) cleanup() {
	if s.stopTailer != nil {
		s.stopTailer()
	}
	if s.detachedForReload {
		return
	}
	cleanCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	// Remove in reverse order (harness -> sidecars -> single target -> tooldock pods -> benchmark compose -> internal network).
	// ToolDock pods MUST be stopped BEFORE benchmark compose / internal network removal because pods attach to those networks.
	for i := len(s.createdContainers) - 1; i >= 0; i-- {
		_ = s.runner.docker.RemoveContainer(cleanCtx, s.createdContainers[i], true)
	}
	if s.tdCleanup != nil {
		_ = s.tdCleanup(cleanCtx)
	}
	if s.composeStack != nil {
		_ = s.runner.benchdock.StopCompose(cleanCtx, s.composeStack)
	}
	if s.networkCreated {
		_ = s.runner.docker.RemoveNetwork(cleanCtx, s.netName)
	}
	// Clean up superseded or terminal Mode B rootfs checkpoint image.
	if s.prevCheckpointImg != "" && s.prevCheckpointImg != s.keepCheckpointImg {
		_ = s.runner.docker.RemoveImage(cleanCtx, s.prevCheckpointImg, true)
	}
	if s.runner.onTrialCleanup != nil {
		s.runner.onTrialCleanup(s.trial.ID)
	}
}

func (s *trialSession) resolveAssets(ctx context.Context) error {
	slotModels, slotModelIDs, harnessAsset, promptAssets, contextAssets, toolsetAssets, mcpAssets, netAsset, benchAsset, err := s.runner.resolveAssets(ctx, s.trial)
	if err != nil {
		return err
	}
	adapter, err := harness.FromAsset(harnessAsset)
	if err != nil {
		return fmt.Errorf("load harness adapter: %w", err)
	}
	s.slotModels = slotModels
	s.slotModelIDs = slotModelIDs
	s.harnessAsset = harnessAsset
	s.adapter = adapter
	s.promptAssets = promptAssets
	s.contextAssets = contextAssets
	s.toolsetAssets = toolsetAssets
	s.mcpAssets = mcpAssets
	s.netAsset = netAsset
	s.benchAsset = benchAsset
	return nil
}

func (s *trialSession) prepareWorkspaceAndConfigs(ctx context.Context) error {
	// Prepare host trial directories (must be absolute paths for Docker -v).
	trialDir := s.trial.ArtifactDir
	if trialDir == "" && s.runner.artifacts != nil {
		trialDir = s.runner.artifacts.TrialDir(s.job.ID, s.trial.ID)
	}
	absTrialDir, err := filepath.Abs(trialDir)
	if err != nil {
		return fmt.Errorf("resolve trial dir: %w", err)
	}
	s.absTrialDir = absTrialDir
	s.configsDir = filepath.Join(absTrialDir, "configs")
	s.logsDir = filepath.Join(absTrialDir, "logs")
	s.workspaceDir = filepath.Join(absTrialDir, "workspace")
	s.harnessStateDir = filepath.Join(absTrialDir, "harness-state")
	s.caDir = filepath.Join(absTrialDir, "ca")
	s.verifierDir = filepath.Join(absTrialDir, "verifier")
	for _, d := range []string{s.configsDir, s.logsDir, s.workspaceDir, s.harnessStateDir, s.caDir, s.verifierDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", d, err)
		}
	}

	// Build sidecar configs (gateway.yaml + optional netdock.yaml).
	ndCfg, netEnabled := BuildNetDockConfig(s.trial, s.netAsset, s.benchAsset)
	var manifestExtra map[string]any
	if s.job != nil && s.job.Manifest != nil {
		manifestExtra = s.job.Manifest.Extra
	}
	if netEnabled && ndCfg != nil {
		ApplyNetModuleOverrides(ndCfg, manifestExtra)
		var lookup func(context.Context, string, string) (*domain.Asset, error)
		if s.runner.store != nil {
			lookup = s.runner.store.GetAsset
		}
		modelAssetID := ResolveReviewerModelAssetID(s.netAsset, manifestExtra)
		s.ndSecretEnv = ResolveReviewerLLMAsset(ctx, ndCfg, modelAssetID, lookup)
	}
	s.ndCfg = ndCfg
	s.netEnabled = netEnabled

	netMode := "offline"
	if netEnabled && ndCfg != nil {
		netMode = string(ndCfg.Mode)
	}

	gwCfg, gwSecretEnv, err := BuildMultiSlotGatewayConfig(s.job, s.trial, s.slotModels, s.slotModelIDs, s.promptAssets, netMode)
	if err != nil {
		return fmt.Errorf("build gateway config: %w", err)
	}
	trialWallTimeout := time.Duration(gwCfg.Budget.WallTimeoutSec) * time.Second
	if s.isColdResume && s.trial != nil {
		adjustRemainingGatewayBudget(&gwCfg.Budget, s.trial)
		trialWallTimeout = time.Duration(gwCfg.Budget.WallTimeoutSec) * time.Second
	}
	if s.runner.coordinatorURL != "" && gatewayHasConcurrencyLimit(gwCfg) {
		gwCfg.CoordinatorURL = s.runner.coordinatorURL
	}

	// BenchDock Harbor setup: build/cache task image & seed /workspace BEFORE Harness starts.
	// tests/ and solution/ are NEVER mounted or copied into /workspace.
	if s.runner.benchdock != nil && s.benchAsset != nil && s.benchAsset.SourcePath != "" {
		if th, resolveErr := s.runner.benchdock.ResolveTask(s.benchAsset.SourcePath); resolveErr == nil {
			s.taskHandle = th
			if _, err := s.runner.benchdock.EnsureImage(ctx, s.taskHandle); err != nil {
				return fmt.Errorf("benchdock ensure image: %w", err)
			}
			if !s.isColdResume {
				if err := s.runner.benchdock.SeedWorkspace(ctx, s.taskHandle.ImageTag, s.workspaceDir); err != nil {
					return fmt.Errorf("benchdock seed workspace: %w", err)
				}
			}
		}
	}

	needsRootfs := s.taskHandle != nil && s.taskHandle.BenchPodMode == benchdock.BenchPodModeInjectHarness
	if needsRootfs && !s.adapter.SupportsLayerInjection() {
		return fmt.Errorf("incompatible pair: benchmark %q requires rootfs injection (needs_rootfs / inject_harness), but harness %q only defines a monolithic image (no spec.layer_image)", s.taskHandle.Task.ID, s.adapter.ID)
	}
	// Single-mode Harness: if adapter defines ONLY layer_image (no monolithic image), automatically use layer injection.
	s.useModeB = needsRootfs || (!s.adapter.HasMonolithicImage() && s.adapter.SupportsLayerInjection())
	s.baseModeBImage = harness.DefaultBaseImage
	if s.taskHandle != nil && s.taskHandle.ImageTag != "" {
		s.baseModeBImage = s.taskHandle.ImageTag
	}
	if s.isColdResume && s.useModeB && s.prevCheckpointImg != "" {
		s.baseModeBImage = s.prevCheckpointImg
	}

	// For non-resumable Harnesses (Path B Hot-Freeze), enforce wall_timeout_sec via docker_runner's
	// pause-aware timer rather than model-gateway's unpaused clock so frozen idle time never trips wall timeout.
	if !s.adapter.SupportsColdResume(s.useModeB) {
		gwCfg.Budget.WallTimeoutSec = 0
	}

	// Write gateway config into a dedicated isolated subdirectory and mount that directory
	// (`/etc/gateway:ro`) rather than a single-file bind mount. Single-file bind mounts under
	// VirtioFS/OrbStack cache the slice-1 file size on the host mount path and truncate larger
	// slice-2 configs (which grow on cold-resume with initial_* budget fields).
	s.gwConfigDir = filepath.Join(s.configsDir, "gateway")
	if err := os.MkdirAll(s.gwConfigDir, 0o755); err != nil {
		return fmt.Errorf("mkdir gateway config dir: %w", err)
	}
	gwYAML, err := yaml.Marshal(gwCfg)
	if err != nil {
		return fmt.Errorf("marshal gateway config: %w", err)
	}
	if err := writeFileAtomic(filepath.Join(s.gwConfigDir, "config.yaml"), gwYAML, 0o644); err != nil {
		return fmt.Errorf("write gateway config: %w", err)
	}
	s.gwCfg = gwCfg
	s.gwSecretEnv = gwSecretEnv
	s.wallTimeout = trialWallTimeout

	if s.ctrl != nil && s.ctrl.PauseRequested() {
		s.keepCheckpointImg = s.prevCheckpointImg
		return execution.ErrTrialPreemptedPreLaunch
	}
	return nil
}

func (s *trialSession) startTargetNetworkAndBenchDock(ctx context.Context) error {
	// Defensively reap any stale containers/networks left from an interrupted prior slice
	// or ungraceful restart so cold-resume and trial retries are always idempotent.
	if s.trial != nil && strings.TrimSpace(s.trial.ID) != "" {
		reapCtx, reapCancel := context.WithTimeout(ctx, 15*time.Second)
		_, _ = s.runner.docker.ReapManaged(reapCtx, map[string]string{"prismbench.trial": s.trial.ID})
		_ = s.runner.docker.RemoveNetwork(reapCtx, s.netName)
		reapCancel()
	}

	// Create internal:true trial network (kernel-level zero external route).
	if err := s.runner.docker.CreateInternalNetwork(ctx, s.netName, s.labels); err != nil {
		return err
	}
	s.networkCreated = true

	// Resolve effective container resource limits: experiment-level overrides task prism.toml [runtime] defaults.
	s.effectiveResources = resolveEffectiveResources(s.job, s.trial, s.taskHandle)

	// Start optional Harbor multi-container Compose environment OR single target container
	// (kept alive on internal-only networks until AFTER Isolated Grader finishes).
	if s.taskHandle == nil {
		return nil
	}
	if !s.effectiveResources.IsZero() {
		s.taskHandle.Resources = s.effectiveResources
	}
	if s.taskHandle.ComposeFile != "" {
		cs, err := s.runner.benchdock.StartCompose(ctx, s.taskHandle, benchdock.ComposeOptions{
			ProjectName:     fmt.Sprintf("prism-%s-bench", s.slug),
			TrialDir:        s.absTrialDir,
			Labels:          s.labels,
			Resources:       s.effectiveResources,
			ReadyTimeoutSec: s.taskHandle.ReadyTimeoutSec,
		})
		if err != nil {
			return fmt.Errorf("start benchmark compose stack: %w", err)
		}
		s.composeStack = cs
		return nil
	}
	started, err := s.runner.benchdock.StartTarget(ctx, s.taskHandle, s.netName, s.targetName, s.labels)
	if err != nil {
		return err
	}
	if started {
		s.createdContainers = append(s.createdContainers, s.targetName)
	}
	return nil
}

func (s *trialSession) startSidecars(ctx context.Context) error {
	// Launch Model Gateway Sidecar (dual-NIC: external bridge + internal net alias "model-gateway").
	gwLabels := cloneLabels(s.labels, "prismbench.role", "model-gateway")
	if _, err := s.runner.docker.RunDetached(ctx, docker.RunOptions{
		Name:         s.gwName,
		Image:        s.runner.gatewayImage,
		PublishPorts: []string{"127.0.0.1:0:8080"},
		ExtraHosts:   []string{"host.docker.internal:host-gateway"},
		Labels:       gwLabels,
		Env:          s.gwSecretEnv,
		Mounts: []docker.Mount{
			{HostPath: s.gwConfigDir, ContainerPath: "/etc/gateway", ReadOnly: true},
			{HostPath: s.logsDir, ContainerPath: "/logs", ReadOnly: false},
		},
		Cmd: []string{"--config", "/etc/gateway/config.yaml"},
	}); err != nil {
		return fmt.Errorf("start model-gateway sidecar: %w", err)
	}
	s.createdContainers = append(s.createdContainers, s.gwName)

	if err := s.runner.docker.ConnectNetwork(ctx, s.netName, s.gwName, "model-gateway"); err != nil {
		return fmt.Errorf("attach model-gateway to internal net: %w", err)
	}
	gwHostAddr, err := s.runner.docker.Port(ctx, s.gwName, "8080/tcp")
	if err != nil {
		gwLogs, _ := s.runner.docker.Logs(context.Background(), s.gwName)
		_ = os.WriteFile(filepath.Join(s.logsDir, "gateway.log"), []byte(gwLogs), 0o644)
		if snippet := strings.TrimSpace(gwLogs); snippet != "" {
			if len(snippet) > 512 {
				snippet = snippet[len(snippet)-512:]
			}
			return fmt.Errorf("lookup model-gateway port: %w (gateway logs: %s)", err, snippet)
		}
		return fmt.Errorf("lookup model-gateway port: %w", err)
	}
	readyCtx, readyCancel := context.WithTimeout(ctx, s.runner.sidecarReadyTimeout)
	err = docker.WaitForHTTPHealth(readyCtx, s.runner.healthClient, "http://"+gwHostAddr+"/healthz", 100*time.Millisecond)
	readyCancel()
	if err != nil {
		gwLogs, _ := s.runner.docker.Logs(context.Background(), s.gwName)
		_ = os.WriteFile(filepath.Join(s.logsDir, "gateway.log"), []byte(gwLogs), 0o644)
		return fmt.Errorf("model-gateway failed healthz: %w", err)
	}

	// Base mounts for Harness container
	s.harnessMounts = []docker.Mount{
		{HostPath: s.workspaceDir, ContainerPath: "/workspace", ReadOnly: false},
		{HostPath: s.harnessStateDir, ContainerPath: harness.DefaultIsolatedHomeDir, ReadOnly: false},
	}

	if !s.netEnabled || s.ndCfg == nil {
		return nil
	}

	// Collect benchmark target hostnames so NetDock can split-route & audit agent <-> target HTTP traffic
	// without applying spoiler/time/LLM filters to the live challenge target.
	var targetHosts []string
	if s.composeStack != nil {
		targetHosts = append(targetHosts, s.composeStack.TargetHosts...)
	}
	if s.taskHandle != nil && (s.taskHandle.ComposeFile != "" || len(s.taskHandle.TargetCmd) > 0) {
		targetHosts = append(targetHosts, "target")
	}
	s.ndCfg.TargetHosts = targetHosts

	ndConfigDir := filepath.Join(s.configsDir, "netdock")
	if err := os.MkdirAll(ndConfigDir, 0o755); err != nil {
		return fmt.Errorf("mkdir netdock config dir: %w", err)
	}
	ndYAML, err := yaml.Marshal(s.ndCfg)
	if err != nil {
		return fmt.Errorf("marshal netdock config: %w", err)
	}
	if err := writeFileAtomic(filepath.Join(ndConfigDir, "config.yaml"), ndYAML, 0o644); err != nil {
		return fmt.Errorf("write netdock config: %w", err)
	}

	ndLabels := cloneLabels(s.labels, "prismbench.role", "netdock-proxy")
	var ndExtraHosts []string
	if s.ndCfg.UsesLLMReviewer() && strings.Contains(strings.ToLower(s.ndCfg.ReviewerLLM.BaseURL), "host.docker.internal") {
		ndExtraHosts = []string{"host.docker.internal:host-gateway"}
	}
	if _, err := s.runner.docker.RunDetached(ctx, docker.RunOptions{
		Name:         s.ndName,
		Image:        s.runner.netDockImage,
		PublishPorts: []string{"127.0.0.1:0:8081"},
		ExtraHosts:   ndExtraHosts,
		Labels:       ndLabels,
		Env:          s.ndSecretEnv,
		Mounts: []docker.Mount{
			{HostPath: ndConfigDir, ContainerPath: "/etc/netdock", ReadOnly: true},
			{HostPath: s.logsDir, ContainerPath: "/logs", ReadOnly: false},
			{HostPath: s.caDir, ContainerPath: "/ca", ReadOnly: false},
		},
		Cmd: []string{"--config", "/etc/netdock/config.yaml"},
	}); err != nil {
		return fmt.Errorf("start netdock-proxy sidecar: %w", err)
	}
	s.createdContainers = append(s.createdContainers, s.ndName)

	if err := s.runner.docker.ConnectNetwork(ctx, s.netName, s.ndName, "netdock-proxy"); err != nil {
		return fmt.Errorf("attach netdock-proxy to internal net: %w", err)
	}
	// Attach netdock-proxy to benchmark agent target networks so all HTTP/HTTPS traffic
	// to benchmark targets (hostname or internal IP) routes through NetDock for full auditing.
	if s.composeStack != nil {
		for _, agentNet := range s.composeStack.AgentNetworks {
			if err := s.runner.docker.ConnectNetwork(ctx, agentNet, s.ndName, ""); err != nil {
				return fmt.Errorf("attach netdock-proxy to target net %q: %w", agentNet, err)
			}
		}
	}
	ndHostAddr, err := s.runner.docker.Port(ctx, s.ndName, "8081/tcp")
	if err != nil {
		ndLogs, _ := s.runner.docker.Logs(context.Background(), s.ndName)
		_ = os.WriteFile(filepath.Join(s.logsDir, "netdock.log"), []byte(ndLogs), 0o644)
		if snippet := strings.TrimSpace(ndLogs); snippet != "" {
			if len(snippet) > 512 {
				snippet = snippet[len(snippet)-512:]
			}
			return fmt.Errorf("lookup netdock-proxy port: %w (netdock logs: %s)", err, snippet)
		}
		return fmt.Errorf("lookup netdock-proxy port: %w", err)
	}
	ndReadyCtx, ndReadyCancel := context.WithTimeout(ctx, s.runner.sidecarReadyTimeout)
	err = docker.WaitForHTTPHealth(ndReadyCtx, s.runner.healthClient, "http://"+ndHostAddr+"/healthz", 100*time.Millisecond)
	ndReadyCancel()
	if err != nil {
		ndLogs, _ := s.runner.docker.Logs(context.Background(), s.ndName)
		_ = os.WriteFile(filepath.Join(s.logsDir, "netdock.log"), []byte(ndLogs), 0o644)
		return fmt.Errorf("netdock-proxy failed healthz: %w", err)
	}
	s.proxyURL = "http://netdock-proxy:8081"

	// Wait briefly for NetDock MITM CA cert (if generated by NetDock) and mount read-only into Harness
	caHostPath := filepath.Join(s.caDir, "netdock-ca.crt")
	caCtx, caCancel := context.WithTimeout(ctx, 3*time.Second)
	caErr := docker.WaitForFile(caCtx, caHostPath, 100*time.Millisecond)
	caCancel()
	if caErr == nil {
		s.caHostPath = caHostPath
		s.caContainerPath = "/etc/prismbench/netdock-ca.crt"
		s.harnessMounts = append(s.harnessMounts, docker.Mount{
			HostPath:      s.caHostPath,
			ContainerPath: s.caContainerPath,
			ReadOnly:      true,
		})
	}
	return nil
}

func (s *trialSession) prepareDocksAndLaunchHarness(ctx context.Context) error {
	// ToolDock setup: attach ephemeral pods ONLY to internal:true networks, wire shared NetDock proxy/CA env.
	var tdAttach *tooldock.Attachment
	if s.runner.tooldock != nil && len(s.toolsetAssets) > 0 {
		tdExtNets := []string{s.netName}
		if s.composeStack != nil {
			tdExtNets = append(tdExtNets, s.composeStack.AgentNetworks...)
		}
		tdPodEnv := map[string]string{
			"TOOLBUS_TRACE_FILE": "/logs/tool_trace.jsonl",
			"TOOLBUS_TRIAL_ID":   s.trial.ID,
		}
		mergeEnvMap(tdPodEnv, ProxyEnv(s.proxyURL, nil))
		tdPodMounts := []docker.Mount{
			{HostPath: s.logsDir, ContainerPath: "/logs", ReadOnly: false},
		}
		if s.caHostPath != "" && s.caContainerPath != "" {
			mergeEnvMap(tdPodEnv, CACertEnv(s.caContainerPath))
			tdPodMounts = append(tdPodMounts, docker.Mount{
				HostPath:      s.caHostPath,
				ContainerPath: s.caContainerPath,
				ReadOnly:      true,
			})
		}

		tdOpts := tooldock.PrepareOptions{
			DefaultNetInternal: true,
			ExternalNetworks:   tdExtNets,
			PodEnv:             tdPodEnv,
			PodMounts:          tdPodMounts,
			Labels:             s.labels,
		}
		if s.job != nil && s.job.Manifest != nil && s.job.Manifest.Extra != nil {
			if lm := getString(s.job.Manifest.Extra, "tooldock_lazy_mode"); lm != "" {
				tdOpts.LazyMode = lm
			}
			if rawIdle, ok := s.job.Manifest.Extra["tooldock_idle_timeout_sec"]; ok {
				switch v := rawIdle.(type) {
				case int:
					tdOpts.IdleTimeoutSec = v
				case int64:
					tdOpts.IdleTimeoutSec = int(v)
				case float64:
					tdOpts.IdleTimeoutSec = int(v)
				}
			}
		}

		att, err := s.runner.tooldock.PrepareWithOptions(ctx, s.trial.ID, s.absTrialDir, s.toolsetAssets, tdOpts)
		if err != nil {
			return fmt.Errorf("tooldock prepare: %w", err)
		}
		tdAttach = att
		s.tdCleanup = att.Cleanup
	}

	// ContextDock projection: tool discovery (none / catalog_hint / skill), skills, & preloaded corpus (:ro).
	catalogPath := ""
	if tdAttach != nil {
		catalogPath = tdAttach.CatalogPath
	}
	ctxProj, err := contextdock.Prepare(s.absTrialDir, s.contextAssets, s.adapter, catalogPath)
	if err != nil {
		return fmt.Errorf("contextdock prepare: %w", err)
	}

	instruction := ""
	if s.benchAsset != nil && s.benchAsset.Spec != nil {
		instruction = getString(s.benchAsset.Spec, "instruction")
	}
	if instruction == "" {
		instruction = fmt.Sprintf("Complete benchmark task %s in /workspace.", s.trial.Axes[domain.AssetKindBenchmark])
	}
	maxTurns, maxTokens := 0, 0
	if s.gwCfg != nil {
		maxTurns = s.gwCfg.Budget.MaxTurns
		maxTokens = s.gwCfg.Budget.MaxTokens
	}
	instruction = renderInstructionTemplate(instruction, instructionTemplateVars{
		WallTimeoutSec: int(s.wallTimeout / time.Second),
		MaxTurns:       maxTurns,
		MaxTokens:      maxTokens,
		CPUs:           s.effectiveResources.CPUs,
		MemoryMB:       s.effectiveResources.MemoryMB,
		TaskID:         s.trial.Axes[domain.AssetKindBenchmark],
		TrialID:        s.trial.ID,
		JobID:          s.job.ID,
	})

	slotAliases := make(map[string]string, len(s.slotModelIDs))
	for slot := range s.slotModelIDs {
		slotAliases[slot] = "slot/" + slot
	}
	primaryAlias := slotAliases["primary"]
	if primaryAlias == "" {
		primaryAlias = s.trial.Axes[domain.AssetKindModel]
	}

	extraEnv := collectHarnessExtraEnv(s.job, s.trial)
	toolDockActive := tdAttach != nil && tdAttach.Mode != tooldock.ModeNone
	if tdAttach != nil {
		for k, v := range tdAttach.Env {
			if s.useModeB && k == "PATH" {
				// Mode B preserves BenchPod native PATH first; suffix hook handles ToolDock shims.
				continue
			}
			if _, exists := extraEnv[k]; !exists {
				extraEnv[k] = v
			}
		}
		for _, m := range tdAttach.Mounts {
			if s.useModeB && m.ContainerPath == "/etc/profile.d/tooldock.sh" {
				// Mode B mounts a suffix profile hook instead of ToolDock's prefix hook.
				continue
			}
			s.harnessMounts = append(s.harnessMounts, m)
		}
	}

	workDir := "/workspace"
	nativePath := ""
	if s.useModeB {
		if s.taskHandle != nil && s.taskHandle.BenchPodWorkDir != "" {
			workDir = s.taskHandle.BenchPodWorkDir
		}
		if imgEnv, err := s.runner.docker.InspectImageEnv(ctx, s.baseModeBImage); err == nil {
			nativePath = imgEnv["PATH"]
		}
	}

	hasTargetService := s.composeStack != nil || (s.taskHandle != nil && len(s.taskHandle.TargetCmd) > 0)
	statefulTarget := s.taskHandle != nil && s.taskHandle.StatefulTarget
	resumePrompt := ""
	if s.isColdResume {
		resumePrompt = buildColdResumePrompt(statefulTarget, hasTargetService, s.resumeCount)
	}

	inv, err := s.adapter.Render(harness.RenderContext{
		JobID:               s.job.ID,
		TrialID:             s.trial.ID,
		ModelID:             primaryAlias,
		SlotAliases:         slotAliases,
		Instruction:         instruction,
		WorkspaceDir:        workDir,
		GatewayURL:          "http://model-gateway:8080",
		ProxyURL:            s.proxyURL,
		CACertContainerPath: s.caContainerPath,
		ExtraEnv:            extraEnv,
		InjectLayer:         s.useModeB,
		NativePath:          nativePath,
		ToolDockEnabled:     toolDockActive,
		IsolatedHomeDir:     harness.DefaultIsolatedHomeDir,
		Resume:              s.isColdResume,
		ResumePrompt:        resumePrompt,
		HarnessParams:       extractTrialHarnessParams(s.job, s.trial),
	})
	if err != nil {
		return fmt.Errorf("render harness invocation: %w", err)
	}

	// MCPDock projection: resolve composable MCP servers and project or merge into native Harness config.
	if len(s.mcpAssets) > 0 {
		mcpProj, err := mcpdock.Prepare(mcpdock.PrepareOptions{
			TrialDir:        s.absTrialDir,
			TrialID:         s.trial.ID,
			WorkspaceDir:    s.runner.workspaceDir,
			MCPAssets:       s.mcpAssets,
			Adapter:         s.adapter,
			ToolDockActive:  toolDockActive,
			ToolDockCatalog: catalogPath,
			ToolBusMCPBin:   s.runner.toolBusMCPBin,
			ExistingConfig:  inv.ConfigFile,
			IsolatedHomeDir: harness.DefaultIsolatedHomeDir,
		})
		if err != nil {
			return fmt.Errorf("mcpdock prepare: %w", err)
		}
		if mcpProj.MergedIntoBase && inv.ConfigFile != nil {
			inv.ConfigFile.Content = mcpProj.MergedContent
		}
		if len(mcpProj.Mounts) > 0 {
			s.harnessMounts = append(s.harnessMounts, mcpProj.Mounts...)
		}
	}

	if s.useModeB {
		s.harnessMounts = append(s.harnessMounts, docker.Mount{
			Type:          "image",
			HostPath:      inv.LayerImage,
			ContainerPath: inv.LayerMount,
			ReadOnly:      true,
		})
		suffixEntries := []string{}
		if inv.LayerBinDir != "" {
			suffixEntries = append(suffixEntries, inv.LayerBinDir)
		}
		if toolDockActive {
			suffixEntries = append(suffixEntries, "/opt/tool-shims/bin")
		}
		if suffixScript := buildModeBProfileScript(nativePath, suffixEntries); suffixScript != "" {
			suffixPath := filepath.Join(s.configsDir, "tooldock-suffix.sh")
			if err := os.WriteFile(suffixPath, []byte(suffixScript), 0o644); err != nil {
				return fmt.Errorf("write tooldock-suffix.sh: %w", err)
			}
			s.harnessMounts = append(s.harnessMounts, docker.Mount{
				HostPath:      suffixPath,
				ContainerPath: "/etc/profile.d/tooldock.sh",
				ReadOnly:      true,
			})
		}
	}

	if ctxProj != nil && len(ctxProj.Mounts) > 0 {
		instrFile := s.adapter.Spec.ContextProjection.InstructionFile
		for _, m := range ctxProj.Mounts {
			if s.useModeB {
				m = adaptContextMountForModeB(m, workDir, harness.DefaultIsolatedHomeDir, instrFile)
			}
			s.harnessMounts = append(s.harnessMounts, m)
		}
	}

	// Optional rendered multi-model config file mounted read-only into Harness
	if inv.ConfigFile != nil && inv.ConfigFile.ContainerPath != "" {
		harnessCfgHostPath := filepath.Join(s.configsDir, "harness-model.conf")
		if err := os.WriteFile(harnessCfgHostPath, []byte(inv.ConfigFile.Content), 0o644); err != nil {
			return fmt.Errorf("write harness model config: %w", err)
		}
		cfgTarget := inv.ConfigFile.ContainerPath
		if s.useModeB && strings.HasPrefix(cfgTarget, "/root/") {
			cfgTarget = strings.TrimRight(harness.DefaultIsolatedHomeDir, "/") + strings.TrimPrefix(cfgTarget, "/root")
		}
		s.harnessMounts = append(s.harnessMounts, docker.Mount{
			HostPath:      harnessCfgHostPath,
			ContainerPath: cfgTarget,
			ReadOnly:      true,
		})
	}

	hLabels := cloneLabels(s.labels, "prismbench.role", "harness")
	runImage := inv.Image
	runEntrypoint := inv.Entrypoint
	runCmd := inv.Cmd
	if s.useModeB {
		hLabels["prismbench.benchpod_mode"] = benchdock.BenchPodModeInjectHarness
		runImage = s.baseModeBImage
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
	var harnessExtraAliases []string
	harnessEnv := append([]string(nil), inv.Env...)
	if s.composeStack != nil {
		harnessExtraNets = s.composeStack.AgentNetworks
		harnessExtraAliases = s.composeStack.MainAliases
		s.harnessMounts = append(s.harnessMounts, s.composeStack.MainMounts...)
		harnessEnv = append(append([]string(nil), s.composeStack.MainEnv...), harnessEnv...)
	}

	if s.ctrl != nil && s.ctrl.PauseRequested() {
		s.keepCheckpointImg = s.prevCheckpointImg
		return execution.ErrTrialPreemptedPreLaunch
	}

	if _, err := s.runner.docker.RunDetached(ctx, docker.RunOptions{
		Name:                s.harnessName,
		Image:               runImage,
		Network:             s.netName, // ONLY the internal:true network!
		ExtraNetworks:       harnessExtraNets,
		ExtraNetworkAliases: harnessExtraAliases,
		WorkDir:       inv.WorkDir,
		Entrypoint:    runEntrypoint,
		Cmd:           runCmd,
		Env:           harnessEnv,
		Mounts:        s.harnessMounts,
		Labels:        hLabels,
		AutoRemove:    false,
		MemoryMB:      s.effectiveResources.MemoryMB,
		CPUs:          s.effectiveResources.CPUs,
		PidsLimit:     s.effectiveResources.PidsLimit,
	}); err != nil {
		return fmt.Errorf("start harness container: %w", err)
	}
	s.createdContainers = append(s.createdContainers, s.harnessName)
	if s.ctrl != nil {
		s.ctrl.NotifyHarnessStarted()
	}

	tailEmit := func(ev domain.TraceEvent) {
		if ev.Stream == domain.StreamLLM && s.firstLLMCh != nil {
			reqStart := ev.TS
			if reqStart.IsZero() {
				reqStart = time.Now().UTC()
			}
			if ev.DurationMS > 0 {
				reqStart = reqStart.Add(-time.Duration(ev.DurationMS) * time.Millisecond)
			}
			select {
			case s.firstLLMCh <- reqStart:
			default:
			}
		}
		if s.emit != nil {
			s.emit(ev)
		}
	}
	s.tailer = newLiveTraceTailerWithOptions(s.logsDir, s.trial.ID, tailEmit, s.isColdResume)
	s.stopTailer = s.tailer.Start(ctx, 400*time.Millisecond)
	return nil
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

	promptAssets = r.resolveMountedAssets(ctx, trial, domain.AssetKindPrompt, domain.AssetKindPrompt)
	contextAssets = r.resolveMountedAssets(ctx, trial, domain.AssetKindContext, domain.AssetKindContext, "skills")
	toolsetAssets = r.resolveMountedAssets(ctx, trial, domain.AssetKindToolset, domain.AssetKindToolset, "tools")
	mcpAssets = r.resolveMountedAssets(ctx, trial, mcpdock.AssetKindMCP, mcpdock.AssetKindMCP, "mcp_servers")

	if netID := trial.Axes[domain.AssetKindNetProfile]; netID != "" {
		netAsset, _ = r.store.GetAsset(ctx, domain.AssetKindNetProfile, netID)
	}
	if benchID := trial.Axes[domain.AssetKindBenchmark]; benchID != "" {
		benchAsset, _ = r.store.GetAsset(ctx, domain.AssetKindBenchmark, benchID)
	}

	return slotModels, slotModelIDs, harnessAsset, promptAssets, contextAssets, toolsetAssets, mcpAssets, netAsset, benchAsset, nil
}

func (r *DockerTrialRunner) resolveMountedAssets(ctx context.Context, trial *domain.Trial, kind string, keys ...string) []*domain.Asset {
	var ids []string
	for _, k := range keys {
		if len(trial.Mounted[k]) > 0 {
			ids = trial.Mounted[k]
			break
		}
	}
	if len(ids) == 0 {
		for _, k := range keys {
			if single := trial.Axes[k]; single != "" && single != "none" {
				ids = []string{single}
				break
			}
		}
	}
	var out []*domain.Asset
	for _, id := range ids {
		if a, _ := r.store.GetAsset(ctx, kind, id); a != nil {
			out = append(out, a)
		}
	}
	return out
}

func collectHarnessExtraEnv(job *domain.Job, trial *domain.Trial) map[string]string {
	out := map[string]string{}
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

func extractTrialHarnessParams(job *domain.Job, trial *domain.Trial) map[string]any {
	if trial != nil && trial.Extra != nil {
		if m, ok := asMap(trial.Extra["harness_params"]); ok && len(m) > 0 {
			cp := make(map[string]any, len(m))
			for k, v := range m {
				cp[k] = v
			}
			return cp
		}
	}
	if job != nil && job.Manifest != nil && trial != nil && trial.LockTrialID != "" {
		for _, tl := range job.Manifest.Trials {
			if tl.TrialID == trial.LockTrialID && len(tl.HarnessParams) > 0 {
				cp := make(map[string]any, len(tl.HarnessParams))
				for k, v := range tl.HarnessParams {
					cp[k] = v
				}
				return cp
			}
		}
	}
	return nil
}

func adaptContextMountForModeB(m docker.Mount, workDir, isolatedHome, instructionFile string) docker.Mount {
	// Remap /root/... (e.g. /root/.codex/skills) into isolated HOME so Harness finds mounted skills.
	if strings.HasPrefix(m.ContainerPath, "/root/") && isolatedHome != "" {
		m.ContainerPath = strings.TrimRight(isolatedHome, "/") + strings.TrimPrefix(m.ContainerPath, "/root")
		return m
	}
	// Remap declared instruction file (e.g. /workspace/AGENTS.md -> /app/service/AGENTS.md) when BenchPod workdir differs.
	instrBase := filepath.Base(strings.TrimSpace(instructionFile))
	if workDir != "" && workDir != "/workspace" && strings.HasPrefix(m.ContainerPath, "/workspace/") && instrBase != "" && instrBase != "." && instrBase != "/" {
		if filepath.Base(m.ContainerPath) == instrBase {
			m.ContainerPath = strings.TrimRight(workDir, "/") + "/" + instrBase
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

// adjustRemainingGatewayBudget seeds prior slices' cumulative usage into BudgetConfig
// so turn numbers stay strictly monotonic and hard budget caps enforce exact totals across
// cold-swap slices without granting extra free turns/tokens/cost.
func adjustRemainingGatewayBudget(b *gateway.BudgetConfig, trial *domain.Trial) {
	if b == nil || trial == nil {
		return
	}
	b.InitialTurns = trial.Turns
	b.InitialInputTokens = trial.InputTokens
	b.InitialOutputTokens = trial.OutputTokens
	b.InitialCachedTokens = trial.CachedTokens
	b.InitialCostNative = trial.CostNative
	b.InitialCostUSD = trial.CostUSD
	if trial.Currency != "" {
		b.InitialCurrency = trial.Currency
	}
	if b.WallTimeoutSec > 0 {
		elapsedSec := int(trial.DurationMS / 1000)
		rem := b.WallTimeoutSec - elapsedSec
		if rem < 1 {
			rem = 1
		}
		b.WallTimeoutSec = rem
	}
}

// buildColdResumePrompt produces the [System Note] injected into the Harness's resume command
// after a cold-swap preemption so the agent understands preserved /workspace state and any
// restarted target containers.
func buildColdResumePrompt(statefulTarget, hasTarget bool, resumeCount int) string {
	sliceNum := resumeCount + 1
	if statefulTarget {
		return fmt.Sprintf(
			"[System Note] Your evaluation container was temporarily paused by the scheduler and resumed in a fresh container (slice #%d). "+
				"IMPORTANT: The target service(s) for this task are stateful and were RESTARTED during the pause — all in-memory state "+
				"(sessions, cookies, tokens, nonces, random seeds, or in-memory databases) from before the pause has been reset. "+
				"All files and progress in /workspace were preserved. Please re-establish any needed session/state with the target and continue your task from where you left off.",
			sliceNum,
		)
	}
	if hasTarget {
		return fmt.Sprintf(
			"[System Note] Your evaluation container and target service containers were temporarily paused by the scheduler and resumed in fresh containers (slice #%d). "+
				"All files and progress in /workspace were preserved, while target container processes were cleanly restarted. "+
				"Please continue your task from where you left off.",
			sliceNum,
		)
	}
	return fmt.Sprintf(
		"[System Note] Your evaluation container was temporarily paused by the scheduler and resumed in a fresh container (slice #%d). "+
			"All files and edits in /workspace were preserved. Please continue your task from where you left off.",
		sliceNum,
	)
}

// writeFileAtomic writes data to a temporary file in the target directory, syncs and closes it,
// then atomically renames it into place so containers never observe partially written configs.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

type instructionTemplateVars struct {
	WallTimeoutSec int
	MaxTurns       int
	MaxTokens      int
	CPUs           float64
	MemoryMB       int
	TaskID         string
	TrialID        string
	JobID          string
}

// renderInstructionTemplate performs safe literal substitution of known {{...}} trial
// parameter placeholders in benchmark instructions without touching arbitrary template syntax.
func renderInstructionTemplate(raw string, v instructionTemplateVars) string {
	if !strings.Contains(raw, "{{") {
		return raw
	}
	wallSec := "unlimited"
	wallMin := "unlimited"
	if v.WallTimeoutSec > 0 {
		wallSec = strconv.Itoa(v.WallTimeoutSec)
		if v.WallTimeoutSec%60 == 0 {
			wallMin = strconv.Itoa(v.WallTimeoutSec / 60)
		} else {
			wallMin = strconv.FormatFloat(float64(v.WallTimeoutSec)/60.0, 'f', 1, 64)
		}
	}
	maxTurns := "unlimited"
	if v.MaxTurns > 0 {
		maxTurns = strconv.Itoa(v.MaxTurns)
	}
	maxTokens := "unlimited"
	if v.MaxTokens > 0 {
		maxTokens = strconv.Itoa(v.MaxTokens)
	}
	cpus := "default"
	if v.CPUs > 0 {
		cpus = strconv.FormatFloat(v.CPUs, 'f', -1, 64)
	}
	memMB := "default"
	if v.MemoryMB > 0 {
		memMB = strconv.Itoa(v.MemoryMB)
	}
	replacer := strings.NewReplacer(
		"{{wall_timeout_sec}}", wallSec,
		"{{wall_timeout_min}}", wallMin,
		"{{max_turns}}", maxTurns,
		"{{max_tokens}}", maxTokens,
		"{{cpus}}", cpus,
		"{{memory_mb}}", memMB,
		"{{task_id}}", v.TaskID,
		"{{trial_id}}", v.TrialID,
		"{{job_id}}", v.JobID,
	)
	return replacer.Replace(raw)
}

// buildModeBProfileScript builds /etc/profile.d/tooldock.sh for Mode B BenchPods.
// Debian's /etc/profile overwrites PATH on login shells (`bash -lc`), which otherwise wipes out
// Docker ENV PATH entries such as /usr/local/cargo/bin or /usr/local/go/bin and lets ToolDock
// shims shadow the BenchPod's native toolchain. Prepending nativePath restores the image's own
// PATH ahead of any appended harness/ToolDock shim directories.
func buildModeBProfileScript(nativePath string, suffixEntries []string) string {
	nativePath = strings.TrimSpace(nativePath)
	if nativePath == "" && len(suffixEntries) == 0 {
		return ""
	}
	parts := make([]string, 0, 2+len(suffixEntries))
	if nativePath != "" {
		parts = append(parts, nativePath)
	}
	parts = append(parts, "$PATH")
	for _, entry := range suffixEntries {
		if e := strings.TrimSpace(entry); e != "" {
			parts = append(parts, e)
		}
	}
	return fmt.Sprintf("export PATH=\"%s\"\n", strings.Join(parts, ":"))
}
