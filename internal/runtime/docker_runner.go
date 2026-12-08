package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/api"
	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/runtime/harness"
	"github.com/prismbench/prismbench/internal/runtime/tooldock"
	"github.com/prismbench/prismbench/internal/store"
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
	SidecarReadyTimeout time.Duration
	DefaultWallTimeout  time.Duration
	HealthCheckClient   *http.Client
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
	gatewayImage        string
	netDockImage        string
	sidecarReadyTimeout time.Duration
	defaultWallTimeout  time.Duration
	healthClient        *http.Client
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
		gatewayImage:        gwImg,
		netDockImage:        ndImg,
		sidecarReadyTimeout: readyTimeout,
		defaultWallTimeout:  wallTimeout,
		healthClient:        cfg.HealthCheckClient,
	}
}

// BenchDock exposes the underlying Harbor BenchDock manager (e.g. for Oracle runs).
func (r *DockerTrialRunner) BenchDock() *benchdock.Manager {
	return r.benchdock
}

// RunTrial implements api.TrialRunner using real Docker networks and containers.
func (r *DockerTrialRunner) RunTrial(
	ctx context.Context,
	job *domain.Job,
	trial *domain.Trial,
	emit func(domain.TraceEvent),
) (*api.TrialRunResult, error) {
	startTime := time.Now()

	// 1. Resolve declarative assets (including multi-model slots & stacked toolsets) from Store.
	slotModels, slotModelIDs, harnessAsset, promptAssets, toolsetAssets, netAsset, benchAsset, err := r.resolveAssets(ctx, trial)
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
	caDir := filepath.Join(absTrialDir, "ca")
	verifierDir := filepath.Join(absTrialDir, "verifier")
	for _, d := range []string{configsDir, logsDir, workspaceDir, caDir, verifierDir} {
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
	if netEnabled && ndCfg != nil && job != nil && job.Manifest != nil {
		ApplyNetModuleOverrides(ndCfg, job.Manifest.Extra)
	}
	netMode := "offline"
	if netEnabled && ndCfg != nil {
		netMode = ndCfg.Mode
	}

	gwCfg, gwSecretEnv, err := BuildMultiSlotGatewayConfig(job, trial, slotModels, slotModelIDs, promptAssets, netMode)
	if err != nil {
		return nil, fmt.Errorf("build gateway config: %w", err)
	}

	gwConfigPath := filepath.Join(configsDir, "gateway.yaml")
	gwYAML, err := yaml.Marshal(gwCfg)
	if err != nil {
		return nil, fmt.Errorf("marshal gateway.yaml: %w", err)
	}
	if err := os.WriteFile(gwConfigPath, gwYAML, 0o644); err != nil {
		return nil, fmt.Errorf("write gateway.yaml: %w", err)
	}

	var ndConfigPath string
	if netEnabled && ndCfg != nil {
		ndConfigPath = filepath.Join(configsDir, "netdock.yaml")
		ndYAML, err := yaml.Marshal(ndCfg)
		if err != nil {
			return nil, fmt.Errorf("marshal netdock.yaml: %w", err)
		}
		if err := os.WriteFile(ndConfigPath, ndYAML, 0o644); err != nil {
			return nil, fmt.Errorf("write netdock.yaml: %w", err)
		}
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

	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		// Remove in reverse order (harness -> target -> sidecars -> tooldock -> internal network)
		for i := len(createdContainers) - 1; i >= 0; i-- {
			_ = r.docker.RemoveContainer(cleanCtx, createdContainers[i], true)
		}
		if tdCleanup != nil {
			_ = tdCleanup(cleanCtx)
		}
		if networkCreated {
			_ = r.docker.RemoveNetwork(cleanCtx, netName)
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

	// 4c. ToolDock setup: shared pool attach or per-trial ephemeral stack (skips cleanly for metadata-only toolsets).
	var tdAttach *tooldock.Attachment
	if r.tooldock != nil && len(toolsetAssets) > 0 {
		att, err := r.tooldock.Prepare(ctx, trial.ID, absTrialDir, toolsetAssets)
		if err != nil {
			return nil, fmt.Errorf("tooldock prepare: %w", err)
		}
		tdAttach = att
		tdCleanup = att.Cleanup
	}

	// 5. Create internal:true trial network (kernel-level zero external route).
	if err := r.docker.CreateInternalNetwork(ctx, netName, labels); err != nil {
		return nil, err
	}
	networkCreated = true

	// 5b. Start optional Harbor target service on internal network (kept alive until AFTER grading).
	if taskHandle != nil {
		started, err := r.benchdock.StartTarget(ctx, taskHandle, netName, targetName, labels)
		if err != nil {
			return nil, err
		}
		if started {
			createdContainers = append(createdContainers, targetName)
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
	caContainerPath := ""
	var harnessMounts []docker.Mount
	harnessMounts = append(harnessMounts, docker.Mount{
		HostPath:      workspaceDir,
		ContainerPath: "/workspace",
		ReadOnly:      false,
	})

	if netEnabled && ndConfigPath != "" {
		ndLabels := cloneLabels(labels, "prismbench.role", "netdock-proxy")
		if _, err := r.docker.RunDetached(ctx, docker.RunOptions{
			Name:         ndName,
			Image:        r.netDockImage,
			PublishPorts: []string{"127.0.0.1:0:8081"},
			ExtraHosts:   []string{"host.docker.internal:host-gateway"},
			Labels:       ndLabels,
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
		caHostPath := filepath.Join(caDir, "netdock-ca.crt")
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
		}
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
	if tdAttach != nil {
		for k, v := range tdAttach.Env {
			if _, exists := extraEnv[k]; !exists {
				extraEnv[k] = v
			}
		}
		harnessMounts = append(harnessMounts, tdAttach.Mounts...)
	}

	inv, err := adapter.Render(harness.RenderContext{
		JobID:               job.ID,
		TrialID:             trial.ID,
		ModelID:             primaryAlias,
		SlotAliases:         slotAliases,
		Instruction:         instruction,
		WorkspaceDir:        "/workspace",
		GatewayURL:          "http://model-gateway:8080",
		ProxyURL:            proxyURL,
		CACertContainerPath: caContainerPath,
		ExtraEnv:            extraEnv,
	})
	if err != nil {
		return nil, fmt.Errorf("render harness invocation: %w", err)
	}

	// Optional rendered multi-model config file mounted read-only into Harness
	if inv.ConfigFile != nil && inv.ConfigFile.ContainerPath != "" {
		harnessCfgHostPath := filepath.Join(configsDir, "harness-model.conf")
		if err := os.WriteFile(harnessCfgHostPath, []byte(inv.ConfigFile.Content), 0o644); err != nil {
			return nil, fmt.Errorf("write harness model config: %w", err)
		}
		harnessMounts = append(harnessMounts, docker.Mount{
			HostPath:      harnessCfgHostPath,
			ContainerPath: inv.ConfigFile.ContainerPath,
			ReadOnly:      true,
		})
	}

	wallTimeout := r.defaultWallTimeout
	if gwCfg.Budget.WallTimeoutSec > 0 {
		wallTimeout = time.Duration(gwCfg.Budget.WallTimeoutSec) * time.Second
	}
	runCtx, runCancel := context.WithTimeout(ctx, wallTimeout)
	defer runCancel()

	hLabels := cloneLabels(labels, "prismbench.role", "harness")
	if _, err := r.docker.RunDetached(runCtx, docker.RunOptions{
		Name:       harnessName,
		Image:      inv.Image,
		Network:    netName, // ONLY the internal:true network!
		WorkDir:    inv.WorkDir,
		Entrypoint: inv.Entrypoint,
		Cmd:        inv.Cmd,
		Env:        inv.Env,
		Mounts:     harnessMounts,
		Labels:     hLabels,
	}); err != nil {
		return nil, fmt.Errorf("start harness container: %w", err)
	}
	createdContainers = append(createdContainers, harnessName)

	exitCode, waitErr := r.docker.WaitContainer(runCtx, harnessName)
	timedOut := runCtx.Err() == context.DeadlineExceeded

	// Capture Harness logs and REMOVE Harness container strictly BEFORE Isolated Grader runs!
	logCtx, logCancel := context.WithTimeout(context.Background(), 5*time.Second)
	harnessLogs, _ := r.docker.Logs(logCtx, harnessName)
	_ = os.WriteFile(filepath.Join(logsDir, "harness.log"), []byte(harnessLogs), 0o644)
	_ = r.docker.RemoveContainer(logCtx, harnessName, true)

	// Gracefully stop sidecars so they flush JSONL trace buffers cleanly
	_ = r.docker.StopContainer(logCtx, gwName, 2)
	if netEnabled {
		_ = r.docker.StopContainer(logCtx, ndName, 2)
	}
	logCancel()

	// 9. Ingest real JSONL traces emitted by Model Gateway and NetDock, emit to ArtifactStore + SSE.
	res := ingestSidecarTraces(logsDir, trial.ID, emit)
	res.DurationMS = time.Since(startTime).Milliseconds()

	if ctx.Err() != nil {
		return res, ctx.Err()
	}

	// 10. Post-trial Isolated Grader (Harbor tests/test.sh) when benchmark defines tests/test.sh;
	// otherwise fall back to Stage 1 harness exit code check (e.g. smoke-agent without Harbor task).
	if taskHandle != nil && taskHandle.HasTestsScript {
		reward, gradeErr := r.benchdock.Grade(ctx, taskHandle, benchdock.GradeOptions{
			JobID:        job.ID,
			TrialID:      trial.ID,
			NetworkName:  netName,
			WorkspaceDir: workspaceDir,
			VerifierDir:  verifierDir,
			Labels:       labels,
		})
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
			reward.Extra["harness_exit_code"] = exitCode
			reward.Extra["timed_out"] = timedOut
			res.Reward = reward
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
	toolsetAssets []*domain.Asset,
	netAsset *domain.Asset,
	benchAsset *domain.Asset,
	err error,
) {
	if r.store == nil {
		return nil, nil, nil, nil, nil, nil, nil, fmt.Errorf("docker runner requires non-nil store")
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
		return nil, nil, nil, nil, nil, nil, nil, fmt.Errorf("trial %s missing harness axis", trial.ID)
	}
	harnessAsset, err = r.store.GetAsset(ctx, domain.AssetKindHarness, harnessID)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, nil, fmt.Errorf("lookup harness %q: %w", harnessID, err)
	}
	if harnessAsset == nil {
		return nil, nil, nil, nil, nil, nil, nil, fmt.Errorf("harness asset %q not found in registry", harnessID)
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

	if netID := trial.Axes[domain.AssetKindNetProfile]; netID != "" {
		netAsset, _ = r.store.GetAsset(ctx, domain.AssetKindNetProfile, netID)
	}
	if benchID := trial.Axes[domain.AssetKindBenchmark]; benchID != "" {
		benchAsset, _ = r.store.GetAsset(ctx, domain.AssetKindBenchmark, benchID)
	}

	return slotModels, slotModelIDs, harnessAsset, promptAssets, toolsetAssets, netAsset, benchAsset, nil
}

func ingestSidecarTraces(logsDir, trialID string, emit func(domain.TraceEvent)) *api.TrialRunResult {
	res := &api.TrialRunResult{}
	files := []struct {
		name   string
		stream string
	}{
		{name: "llm_trace.jsonl", stream: domain.StreamLLM},
		{name: "net_trace.jsonl", stream: domain.StreamNet},
		{name: "tool_trace.jsonl", stream: domain.StreamTool},
	}

	for _, f := range files {
		path := filepath.Join(logsDir, f.name)
		events := readTraceJSONL(path, trialID, f.stream)
		for _, ev := range events {
			if emit != nil {
				emit(ev)
			}
			switch ev.Stream {
			case domain.StreamLLM:
				if !ev.IsAuxiliary {
					res.Turns++
				}
				res.InputTokens += ev.InputTokens
				res.OutputTokens += ev.OutputTokens
				res.CachedTokens += ev.CachedTokens
				res.CostUSD += ev.CostUSD
			case domain.StreamNet:
				res.NetRequests++
			case domain.StreamTool:
				res.ToolCalls++
			}
		}
	}

	res.CostUSD = math.Round(res.CostUSD*1000000) / 1000000
	return res
}

func readTraceJSONL(path, trialID, defaultStream string) []domain.TraceEvent {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var out []domain.TraceEvent
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	seq := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev domain.TraceEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		seq++
		if ev.Seq == 0 {
			ev.Seq = seq
		}
		if ev.TrialID == "" {
			ev.TrialID = trialID
		}
		if ev.Stream == "" {
			ev.Stream = defaultStream
		}
		if ev.TS.IsZero() {
			ev.TS = time.Now().UTC()
		}
		out = append(out, ev)
	}
	return out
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
