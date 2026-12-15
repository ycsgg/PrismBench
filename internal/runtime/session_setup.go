package runtime

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
	"github.com/prismbench/prismbench/internal/netdock"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
	"github.com/prismbench/prismbench/internal/runtime/contextdock"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/runtime/harness"
	"github.com/prismbench/prismbench/internal/runtime/mcpdock"
	"github.com/prismbench/prismbench/internal/runtime/tooldock"
	"github.com/prismbench/prismbench/internal/shim"
	"github.com/prismbench/prismbench/internal/telemetry"
	"gopkg.in/yaml.v3"
)

// trialSession holds per-attempt slice state across setup, preemption/wait, grading, and teardown.
type trialSession struct {
	runner    *DockerTrialRunner
	spec      shim.AttemptSpec
	job       *domain.Job
	trial     *domain.Trial
	attemptID string
	sliceNo   int
	ctrl      shim.ControlWatcher
	events    *shim.EventLogWriter
	onStatus  func(fn func(*shim.AttemptStatus))
	onMetrics func(fn func(*shim.AttemptStatus))

	startTime    time.Time
	isColdResume bool
	resumeCount  int

	// Explicit slice accounting (guarded by sliceMu for status snapshots)
	sliceMu           sync.Mutex
	slices            []domain.AttemptSlice
	sliceCounter      int
	currentSliceOpen  bool
	currentSliceStart time.Time
	startedAt         *time.Time
	liveMilestones    []domain.MilestoneResult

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
	absAttemptDir   string
	configsDir      string
	logsDir         string
	rawLogsDir      string
	workspaceDir    string
	harnessStateDir string
	caDir           string
	verifierDir     string
	observerService string
	observerDir     string
	observerFile    string
	attemptSecrets  *domain.GeneratedSecrets
	secretsFile     string

	// Sidecar configs & env
	gwCfg       *gateway.Config
	gwConfigDir string
	gwSecretEnv []string
	ndCfg       *netdock.Config
	ndSecretEnv []string
	netEnabled  bool
	wallTimeout time.Duration

	// Deterministic Docker resource names & labels (attempt-scoped)
	slug         string
	netName      string
	netPauseName string
	gwName       string
	ndName       string
	targetName   string
	harnessName  string
	labels       map[string]string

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
	netPauseCreated   bool
	harnessCreated    bool
	networkCreated    bool
	tdCleanup         func(context.Context) error
	ingester          *sliceTraceIngester
	stopIngester      func()
	firstLLMCh        chan time.Time
}

func (r *DockerTrialRunner) newTrialSession(
	spec shim.AttemptSpec,
	ctrl shim.ControlWatcher,
	events *shim.EventLogWriter,
	onStatus func(fn func(*shim.AttemptStatus)),
	onMetrics func(fn func(*shim.AttemptStatus)),
) *trialSession {
	job := spec.Job
	trial := spec.Trial
	attemptID := spec.AttemptID
	if attemptID == "" && trial != nil {
		attemptID = trial.ID
	}
	sliceNo := spec.SliceNo
	if sliceNo <= 0 {
		sliceNo = 1
	}
	isColdResume := spec.Resume || spec.ResumeCount > 0
	resumeCount := spec.ResumeCount
	if isColdResume && resumeCount == 0 && len(spec.PriorSlices) > 0 {
		resumeCount = len(spec.PriorSlices)
	}

	slug := sanitizeDockerName(attemptID)
	prevCheckpointImg := strings.TrimSpace(spec.CheckpointImage)
	if prevCheckpointImg == "" && isColdResume && trial != nil && trial.Runtime != nil {
		prevCheckpointImg = trial.Runtime.ModeBCheckpointImage
	}

	priorSlices := cloneAttemptSlices(spec.PriorSlices)
	var startedAt *time.Time
	if len(priorSlices) > 0 {
		t := priorSlices[0].StartedAt
		startedAt = &t
	}

	var initialLiveMilestones []domain.MilestoneResult
	if trial != nil && len(trial.LiveMilestones) > 0 {
		initialLiveMilestones = domain.CloneMilestones(trial.LiveMilestones)
	}

	return &trialSession{
		runner:         r,
		spec:           spec,
		job:            job,
		trial:          trial,
		attemptID:      attemptID,
		sliceNo:        sliceNo,
		ctrl:           ctrl,
		events:         events,
		onStatus:       onStatus,
		onMetrics:      onMetrics,
		startTime:      time.Now(),
		isColdResume:   isColdResume,
		resumeCount:    resumeCount,
		slices:         priorSlices,
		sliceCounter:   len(priorSlices),
		startedAt:      startedAt,
		liveMilestones: initialLiveMilestones,
		slug:           slug,
		netName:        fmt.Sprintf("prism-%s-net", slug),
		netPauseName:   fmt.Sprintf("prism-%s-netpause", slug),
		gwName:         fmt.Sprintf("prism-%s-gw", slug),
		ndName:         fmt.Sprintf("prism-%s-netdock", slug),
		targetName:     fmt.Sprintf("prism-%s-target", slug),
		harnessName:    fmt.Sprintf("prism-%s-harness", slug),
		labels: map[string]string{
			docker.ManagedLabelKey: "true",
			"prismbench.job":       job.ID,
			"prismbench.trial":     trial.ID,
			"prismbench.attempt":   attemptID,
		},
		prevCheckpointImg: prevCheckpointImg,
		firstLLMCh:        make(chan time.Time, 1),
	}
}

func (s *trialSession) openSlice(startUTC time.Time) {
	if startUTC.IsZero() {
		startUTC = time.Now().UTC()
	}
	s.sliceMu.Lock()
	s.sliceCounter++
	sl := domain.AttemptSlice{
		SliceID:   fmt.Sprintf("slc_%s_%d", s.attemptID, s.sliceCounter),
		AttemptID: s.attemptID,
		SliceNo:   s.sliceCounter,
		StartedAt: startUTC,
	}
	s.slices = append(s.slices, sl)
	s.currentSliceOpen = true
	s.currentSliceStart = startUTC
	if s.startedAt == nil {
		t := startUTC
		s.startedAt = &t
	}
	s.sliceMu.Unlock()

	s.emitStatus(s.buildStatus(domain.AttemptStateRunning, nil))
}

func (s *trialSession) closeSlice(endUTC time.Time, pauseReason, swapMode string) {
	s.sliceMu.Lock()
	defer s.sliceMu.Unlock()
	if !s.currentSliceOpen {
		return
	}
	if endUTC.IsZero() {
		endUTC = time.Now().UTC()
	}
	if endUTC.Before(s.currentSliceStart) {
		endUTC = s.currentSliceStart
	}
	if n := len(s.slices); n > 0 && s.slices[n-1].EndedAt == nil {
		et := endUTC
		s.slices[n-1].EndedAt = &et
		s.slices[n-1].PauseReason = pauseReason
		s.slices[n-1].SwapMode = swapMode
	}
	s.currentSliceOpen = false
	s.currentSliceStart = time.Time{}
}

func (s *trialSession) buildStatus(state domain.AttemptState, mutate func(*shim.AttemptStatus)) shim.AttemptStatus {
	s.sliceMu.Lock()
	slicesCopy := cloneAttemptSlices(s.slices)
	liveMilestonesCopy := domain.CloneMilestones(s.liveMilestones)
	var startedAt *time.Time
	if s.startedAt != nil {
		t := *s.startedAt
		startedAt = &t
	}
	s.sliceMu.Unlock()

	desiredMode := shim.ModeRun
	if s.ctrl != nil {
		desiredMode = s.ctrl.Mode()
	}
	st := shim.AttemptStatus{
		AttemptID:      s.attemptID,
		SliceNo:        s.sliceNo,
		PID:            os.Getpid(),
		State:          state,
		DesiredMode:    desiredMode,
		Slices:         slicesCopy,
		LiveMilestones: liveMilestonesCopy,
		StartedAt:      startedAt,
		UpdatedAt:      time.Now().UTC(),
	}
	if n := len(slicesCopy); n > 0 {
		last := slicesCopy[n-1]
		t := last.StartedAt
		st.SliceStartedAt = &t
		if last.EndedAt != nil {
			et := *last.EndedAt
			st.SliceEndedAt = &et
		}
	}
	if s.events != nil {
		st.LastEventSeq = s.events.LastSeq()
		st.ApplyTelemetry(s.events.Summary())
	}
	if mutate != nil {
		mutate(&st)
	}
	return st
}

func (s *trialSession) emitStatus(st shim.AttemptStatus) {
	if s.onStatus == nil {
		return
	}
	s.onStatus(func(dst *shim.AttemptStatus) {
		*dst = st.Clone()
	})
}

func (s *trialSession) emitLiveMetrics() {
	if s.onMetrics == nil || s.events == nil {
		return
	}
	seq := s.events.LastSeq()
	sum := s.events.Summary()
	s.onMetrics(func(dst *shim.AttemptStatus) {
		dst.LastEventSeq = seq
		dst.ApplyTelemetry(sum)
	})
}

func (s *trialSession) toTimeIntervals() []domain.TimeInterval {
	s.sliceMu.Lock()
	defer s.sliceMu.Unlock()
	if len(s.slices) == 0 {
		return nil
	}
	out := make([]domain.TimeInterval, 0, len(s.slices))
	for _, sl := range s.slices {
		var end *time.Time
		if sl.EndedAt != nil {
			t := *sl.EndedAt
			end = &t
		}
		out = append(out, domain.TimeInterval{Start: sl.StartedAt, End: end})
	}
	return out
}

func (s *trialSession) pruneIfTerminal() {
	if s.absAttemptDir == "" {
		return
	}
	policy := strings.TrimSpace(s.spec.WorkspaceRetention)
	if policy == "" {
		policy = ResolveWorkspaceRetentionPolicy(s.job)
	}
	_, _ = PruneTrialArtifacts(s.absAttemptDir, policy)
}

func (s *trialSession) cleanupRawLogsDir() {
	if s.rawLogsDir != "" {
		_ = os.RemoveAll(s.rawLogsDir)
		_ = os.Remove(filepath.Dir(s.rawLogsDir))
	}
}

func (s *trialSession) cleanup() {
	if s.stopIngester != nil {
		s.stopIngester()
		s.stopIngester = nil
	}
	cleanCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	// Remove in strict reverse dependency order:
	// harness -> tooldock pods/broker -> trial-net-pause -> sidecars & single target -> benchmark compose -> internal network.
	if s.harnessCreated {
		_ = s.runner.docker.RemoveContainer(cleanCtx, s.harnessName, true)
	}
	if s.tdCleanup != nil {
		_ = s.tdCleanup(cleanCtx)
	}
	if s.netPauseCreated {
		_ = s.runner.docker.RemoveContainer(cleanCtx, s.netPauseName, true)
	}
	for i := len(s.createdContainers) - 1; i >= 0; i-- {
		_ = s.runner.docker.RemoveContainer(cleanCtx, s.createdContainers[i], true)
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
	s.cleanupRawLogsDir()
	if s.runner.onTrialCleanup != nil {
		s.runner.onTrialCleanup(s.attemptID)
	}
}

func (s *trialSession) lookupAsset(ctx context.Context, kind, id string) (*domain.Asset, error) {
	if a := s.spec.LookupAsset(kind, id); a != nil {
		return a, nil
	}
	if s.runner.assetLookup != nil {
		return s.runner.assetLookup(ctx, kind, id)
	}
	return nil, nil
}

func (s *trialSession) resolveAssets(ctx context.Context) error {
	slotModels := map[string]*domain.Asset{}
	slotModelIDs := map[string]string{}

	if len(s.trial.ModelSlots) > 0 {
		for slot, mid := range s.trial.ModelSlots {
			slotModelIDs[slot] = mid
			asset, _ := s.lookupAsset(ctx, domain.AssetKindModel, mid)
			slotModels[slot] = asset
		}
	} else if id := s.trial.Axes[domain.AssetKindModel]; id != "" {
		asset, _ := s.lookupAsset(ctx, domain.AssetKindModel, id)
		if stratSlots := asset.ModelSlotsSpec(); len(stratSlots) > 0 {
			for slot, mid := range stratSlots {
				slotModelIDs[slot] = mid
				slotAsset, _ := s.lookupAsset(ctx, domain.AssetKindModel, mid)
				slotModels[slot] = slotAsset
			}
		} else {
			slotModelIDs["primary"] = id
			slotModels["primary"] = asset
		}
	}

	harnessID := s.trial.Axes[domain.AssetKindHarness]
	if harnessID == "" {
		return fmt.Errorf("trial %s missing harness axis", s.trial.ID)
	}
	harnessAsset, err := s.lookupAsset(ctx, domain.AssetKindHarness, harnessID)
	if err != nil {
		return fmt.Errorf("lookup harness %q: %w", harnessID, err)
	}
	if harnessAsset == nil {
		return fmt.Errorf("harness asset %q not found in spec or registry", harnessID)
	}
	adapter, err := harness.FromAsset(harnessAsset)
	if err != nil {
		return fmt.Errorf("load harness adapter: %w", err)
	}

	s.slotModels = slotModels
	s.slotModelIDs = slotModelIDs
	s.harnessAsset = harnessAsset
	s.adapter = adapter
	s.promptAssets = s.resolveMountedAssets(ctx, domain.AssetKindPrompt, domain.AssetKindPrompt)
	s.contextAssets = s.resolveMountedAssets(ctx, domain.AssetKindContext, domain.AssetKindContext, "skills")
	s.toolsetAssets = s.resolveMountedAssets(ctx, domain.AssetKindToolset, domain.AssetKindToolset, "tools")
	s.mcpAssets = s.resolveMountedAssets(ctx, mcpdock.AssetKindMCP, mcpdock.AssetKindMCP, "mcp_servers")

	if netID := s.trial.Axes[domain.AssetKindNetProfile]; netID != "" {
		s.netAsset, _ = s.lookupAsset(ctx, domain.AssetKindNetProfile, netID)
	}
	if benchID := s.trial.Axes[domain.AssetKindBenchmark]; benchID != "" {
		s.benchAsset, _ = s.lookupAsset(ctx, domain.AssetKindBenchmark, benchID)
	}
	return nil
}

func (s *trialSession) resolveMountedAssets(ctx context.Context, kind string, keys ...string) []*domain.Asset {
	var ids []string
	for _, k := range keys {
		if len(s.trial.Mounted[k]) > 0 {
			ids = s.trial.Mounted[k]
			break
		}
	}
	if len(ids) == 0 {
		for _, k := range keys {
			if single := s.trial.Axes[k]; single != "" && single != "none" {
				ids = []string{single}
				break
			}
		}
	}
	var out []*domain.Asset
	for _, id := range ids {
		if a, _ := s.lookupAsset(ctx, kind, id); a != nil {
			out = append(out, a)
		}
	}
	return out
}

func (s *trialSession) checkPreLaunchControl(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if s.ctrl == nil {
		return nil
	}
	switch s.ctrl.Mode() {
	case shim.ModeCancel:
		return context.Canceled
	case shim.ModePause:
		s.keepCheckpointImg = s.prevCheckpointImg
		return shim.ErrPreemptedPreLaunch
	default:
		return nil
	}
}

func (s *trialSession) prepareWorkspaceAndConfigs(ctx context.Context) error {
	if err := s.checkPreLaunchControl(ctx); err != nil {
		return err
	}

	attemptDir := s.spec.AttemptDir
	if attemptDir == "" && s.trial != nil {
		attemptDir = s.trial.ArtifactDir
	}
	if attemptDir == "" && s.runner.runsDir != "" {
		attemptDir = filepath.Join(s.runner.runsDir, s.job.ID, "attempts", s.attemptID)
	}
	absAttemptDir, err := filepath.Abs(attemptDir)
	if err != nil {
		return fmt.Errorf("resolve attempt dir: %w", err)
	}
	s.absAttemptDir = absAttemptDir
	s.configsDir = filepath.Join(absAttemptDir, "configs")
	s.logsDir = filepath.Join(absAttemptDir, "logs")
	s.rawLogsDir = filepath.Join(absAttemptDir, "raw", fmt.Sprintf("slice_%d", s.sliceNo))
	s.workspaceDir = filepath.Join(absAttemptDir, "workspace")
	if s.spec.WorkspaceDir != "" {
		s.workspaceDir = s.spec.WorkspaceDir
	}
	s.harnessStateDir = filepath.Join(absAttemptDir, "harness-state")
	s.caDir = filepath.Join(absAttemptDir, "ca")
	s.verifierDir = filepath.Join(absAttemptDir, "verifier")

	// Start each slice with a clean raw sidecar log dir so sidecars always start from byte 0.
	_ = os.RemoveAll(s.rawLogsDir)
	for _, d := range []string{s.configsDir, s.logsDir, s.rawLogsDir, s.workspaceDir, s.harnessStateDir, s.caDir, s.verifierDir} {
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
		modelAssetID := ResolveReviewerModelAssetID(s.netAsset, manifestExtra)
		s.ndSecretEnv = ResolveReviewerLLMAsset(ctx, ndCfg, modelAssetID, s.lookupAsset)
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
	if s.isColdResume {
		s.adjustRemainingGatewayBudget(&gwCfg.Budget)
		trialWallTimeout = time.Duration(gwCfg.Budget.WallTimeoutSec) * time.Second
	}
	if s.runner.coordinatorURL != "" && gatewayHasConcurrencyLimit(gwCfg) {
		gwCfg.CoordinatorURL = s.runner.coordinatorURL
	}

	// BenchDock Harbor setup: build/cache task image & seed /workspace BEFORE Harness starts.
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
	s.useModeB = needsRootfs || (!s.adapter.HasMonolithicImage() && s.adapter.SupportsLayerInjection())
	s.baseModeBImage = harness.DefaultBaseImage
	if s.taskHandle != nil && s.taskHandle.ImageTag != "" {
		s.baseModeBImage = s.taskHandle.ImageTag
	}
	if s.isColdResume && s.useModeB && s.prevCheckpointImg != "" {
		s.baseModeBImage = s.prevCheckpointImg
	}

	// For non-resumable Harnesses (Path B Hot-Freeze), enforce wall_timeout_sec via our
	// pause-aware timer rather than model-gateway's unpaused clock so frozen idle time never trips wall timeout.
	if !s.adapter.SupportsColdResume(s.useModeB) {
		gwCfg.Budget.WallTimeoutSec = 0
	}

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

	return s.checkPreLaunchControl(ctx)
}

func (s *trialSession) resolveLiveObserverService() string {
	if s.taskHandle != nil && s.taskHandle.EvaluationSpec != nil && s.taskHandle.EvaluationSpec.LiveObserver != nil {
		if svc := strings.TrimSpace(s.taskHandle.EvaluationSpec.LiveObserver.Service); svc != "" {
			return svc
		}
	}
	if s.taskHandle != nil && s.taskHandle.Task != nil {
		if es := s.taskHandle.Task.EvaluationSpec(); es != nil && es.LiveObserver != nil {
			if svc := strings.TrimSpace(es.LiveObserver.Service); svc != "" {
				return svc
			}
		}
	}
	if s.benchAsset != nil {
		if es := domain.BenchmarkEvaluationSpec(s.benchAsset); es != nil && es.LiveObserver != nil {
			if svc := strings.TrimSpace(es.LiveObserver.Service); svc != "" {
				return svc
			}
		}
	}
	return ""
}

func (s *trialSession) startTargetNetworkAndBenchDock(ctx context.Context) error {
	if err := s.checkPreLaunchControl(ctx); err != nil {
		return err
	}

	// Defensively reap any stale containers/networks left from an interrupted prior slice of this attempt.
	if s.attemptID != "" {
		reapCtx, reapCancel := context.WithTimeout(ctx, 15*time.Second)
		_, _ = s.runner.docker.ReapManaged(reapCtx, map[string]string{"prismbench.attempt": s.attemptID})
		_ = s.runner.docker.RemoveNetwork(reapCtx, s.netName)
		reapCancel()
	}

	// Create internal:true trial network (kernel-level zero external route).
	if err := s.runner.docker.CreateInternalNetwork(ctx, s.netName, s.labels); err != nil {
		return err
	}
	s.networkCreated = true

	s.effectiveResources = resolveEffectiveResources(s.job, s.trial, s.taskHandle)

	if s.taskHandle == nil {
		return nil
	}
	if !s.effectiveResources.IsZero() {
		s.taskHandle.Resources = s.effectiveResources
	}
	if s.taskHandle.RuntimeSecrets != nil {
		secPath := filepath.Join(s.absAttemptDir, "secrets.json")
		genSec, err := domain.LoadOrGenerateSecrets(secPath, s.taskHandle.RuntimeSecrets)
		if err != nil {
			return fmt.Errorf("prepare attempt runtime secrets: %w", err)
		}
		s.attemptSecrets = genSec
		s.secretsFile = secPath
	}
	if s.taskHandle.ComposeFile != "" {
		if obsSvc := s.resolveLiveObserverService(); obsSvc != "" {
			observerDir := filepath.Join(s.absAttemptDir, "observer")
			if err := os.MkdirAll(observerDir, 0o777); err != nil {
				return fmt.Errorf("mkdir observer dir %s: %w", observerDir, err)
			}
			_ = os.Chmod(observerDir, 0o777)
			s.observerService = obsSvc
			s.observerDir = observerDir
			s.observerFile = filepath.Join(observerDir, "milestones.json")
		}
		var secMountSvcs []string
		if s.taskHandle.RuntimeSecrets != nil {
			secMountSvcs = s.taskHandle.RuntimeSecrets.MountServices
		}
		cs, err := s.runner.benchdock.StartCompose(ctx, s.taskHandle, benchdock.ComposeOptions{
			ProjectName:          fmt.Sprintf("prism-%s-bench", s.slug),
			TrialDir:             s.absAttemptDir,
			Labels:               s.labels,
			Resources:            s.effectiveResources,
			ReadyTimeoutSec:      s.taskHandle.ReadyTimeoutSec,
			ObserverService:      s.observerService,
			ObserverDir:          s.observerDir,
			Secrets:              s.attemptSecrets,
			SecretsFile:          s.secretsFile,
			SecretsMountServices: secMountSvcs,
		})
		if err != nil {
			return fmt.Errorf("start benchmark compose stack: %w", err)
		}
		s.composeStack = cs
		return nil
	}
	var targetEnv []string
	if s.attemptSecrets != nil {
		targetEnv = s.attemptSecrets.GraderEnv()
	}
	started, err := s.runner.benchdock.StartTarget(ctx, s.taskHandle, s.netName, s.targetName, s.labels, targetEnv...)
	if err != nil {
		return err
	}
	if started {
		s.createdContainers = append(s.createdContainers, s.targetName)
	}
	return nil
}

func (s *trialSession) startSidecars(ctx context.Context) error {
	if err := s.checkPreLaunchControl(ctx); err != nil {
		return err
	}

	// Launch Model Gateway Sidecar (dual-NIC: external bridge + internal net alias "model-gateway").
	// Mounts ephemeral per-slice rawLogsDir as /logs so raw trace files start cleanly at byte 0.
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
			{HostPath: s.rawLogsDir, ContainerPath: "/logs", ReadOnly: false},
		},
		Cmd: []string{"--config", "/etc/gateway/config.yaml"},
	}); err != nil {
		return fmt.Errorf("start model-gateway sidecar: %w", err)
	}
	s.createdContainers = append(s.createdContainers, s.gwName)

	if err := s.runner.docker.ConnectNetwork(ctx, s.netName, s.gwName, "model-gateway"); err != nil {
		return fmt.Errorf("attach model-gateway to internal net: %w", err)
	}
	if _, err := s.waitForSidecarReady(ctx, s.gwName, "8080/tcp", "gateway.log", "model-gateway"); err != nil {
		return err
	}

	s.harnessMounts = []docker.Mount{
		{HostPath: s.workspaceDir, ContainerPath: "/workspace", ReadOnly: false},
		{HostPath: s.harnessStateDir, ContainerPath: harness.DefaultIsolatedHomeDir, ReadOnly: false},
	}

	if !s.netEnabled || s.ndCfg == nil {
		return nil
	}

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
			{HostPath: s.rawLogsDir, ContainerPath: "/logs", ReadOnly: false},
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
	if s.composeStack != nil {
		for _, agentNet := range s.composeStack.AgentNetworks {
			if err := s.runner.docker.ConnectNetwork(ctx, agentNet, s.ndName, ""); err != nil {
				return fmt.Errorf("attach netdock-proxy to target net %q: %w", agentNet, err)
			}
		}
	}
	ndHostAddr, err := s.waitForSidecarReady(ctx, s.ndName, "8081/tcp", "netdock.log", "netdock-proxy")
	if err != nil {
		return err
	}
	s.proxyURL = "http://netdock-proxy:8081"

	caHostPath := filepath.Join(s.caDir, "netdock-ca.crt")
	if err := s.ensureNetDockCA(ctx, ndHostAddr, caHostPath); err != nil {
		return err
	}
	s.caHostPath = caHostPath
	s.caContainerPath = "/etc/prismbench/netdock-ca.crt"
	s.harnessMounts = append(s.harnessMounts, docker.Mount{
		HostPath:      s.caHostPath,
		ContainerPath: s.caContainerPath,
		ReadOnly:      true,
	})
	return nil
}

// startTrialNetPause launches the lightweight per-attempt network namespace holder (`trial-net-pause`)
// that owns the trial internal network plus any benchmark AgentNetworks (with MainAliases).
// Harness and ephemeral ToolDock pods join `container:<netPauseName>` so they share `127.0.0.1` and `tun0`/VPN routes.
func (s *trialSession) startTrialNetPause(ctx context.Context) error {
	if err := s.checkPreLaunchControl(ctx); err != nil {
		return err
	}
	var extraNets []string
	var extraAliases []string
	if s.composeStack != nil {
		extraNets = s.composeStack.AgentNetworks
		extraAliases = s.composeStack.MainAliases
	}
	pauseLabels := cloneLabels(s.labels, "prismbench.role", "trial-net-pause")
	if _, err := s.runner.docker.RunDetached(ctx, docker.RunOptions{
		Name:                s.netPauseName,
		Image:               s.runner.gatewayImage,
		Network:             s.netName,
		ExtraNetworks:       extraNets,
		ExtraNetworkAliases: extraAliases,
		Labels:              pauseLabels,
		Cmd:                 []string{"--pause"},
	}); err != nil {
		return fmt.Errorf("start trial-net-pause container: %w", err)
	}
	s.netPauseCreated = true
	return nil
}

// waitForSidecarReady retries docker.Port lookup and HTTP /healthz polling within sidecarReadyTimeout,
// failing fast if InspectContainerState shows the sidecar container has exited or died.
func (s *trialSession) waitForSidecarReady(
	ctx context.Context,
	containerName string,
	containerPort string,
	logFilename string,
	label string,
) (string, error) {
	readyCtx, readyCancel := context.WithTimeout(ctx, s.runner.sidecarReadyTimeout)
	defer readyCancel()

	httpClient := s.runner.healthClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 2 * time.Second}
	}

	saveLogsAndSnippet := func() string {
		lCtx, lCancel := context.WithTimeout(context.Background(), 5*time.Second)
		logs, _ := s.runner.docker.Logs(lCtx, containerName)
		lCancel()
		if logFilename != "" && s.logsDir != "" {
			_ = os.WriteFile(filepath.Join(s.logsDir, logFilename), []byte(logs), 0o644)
		}
		snippet := strings.TrimSpace(logs)
		if len(snippet) > 512 {
			snippet = snippet[len(snippet)-512:]
		}
		return snippet
	}

	checkExited := func() error {
		iCtx, iCancel := context.WithTimeout(readyCtx, 3*time.Second)
		status, exitCode, exists, err := s.runner.docker.InspectContainerState(iCtx, containerName)
		iCancel()
		if err == nil && exists && (status == "exited" || status == "dead") {
			if snippet := saveLogsAndSnippet(); snippet != "" {
				return fmt.Errorf("%s exited prematurely (status=%s exit_code=%d; logs: %s)", label, status, exitCode, snippet)
			}
			return fmt.Errorf("%s exited prematurely (status=%s exit_code=%d)", label, status, exitCode)
		}
		return nil
	}

	var hostAddr string
	var lastErr error
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	probeOnce := func() (bool, error) {
		if hostAddr == "" {
			pCtx, pCancel := context.WithTimeout(readyCtx, 5*time.Second)
			addr, err := s.runner.docker.Port(pCtx, containerName, containerPort)
			pCancel()
			if err != nil || strings.TrimSpace(addr) == "" {
				if err != nil {
					lastErr = fmt.Errorf("lookup %s port: %w", label, err)
				} else {
					lastErr = fmt.Errorf("lookup %s port: empty host address", label)
				}
				if exitErr := checkExited(); exitErr != nil {
					return false, exitErr
				}
				return false, nil
			}
			hostAddr = strings.TrimSpace(addr)
		}

		healthURL := "http://" + hostAddr + "/healthz"
		reqCtx, reqCancel := context.WithTimeout(readyCtx, 3*time.Second)
		req, reqErr := http.NewRequestWithContext(reqCtx, http.MethodGet, healthURL, nil)
		if reqErr != nil {
			reqCancel()
			lastErr = reqErr
			return false, nil
		}
		resp, doErr := httpClient.Do(req)
		reqCancel()
		if doErr == nil {
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return true, nil
			}
			lastErr = fmt.Errorf("HTTP %d from %s", resp.StatusCode, healthURL)
		} else {
			lastErr = doErr
		}
		if exitErr := checkExited(); exitErr != nil {
			return false, exitErr
		}
		return false, nil
	}

	if ok, fatalErr := probeOnce(); ok {
		return hostAddr, nil
	} else if fatalErr != nil {
		return "", fatalErr
	}
	for {
		select {
		case <-readyCtx.Done():
			snippet := saveLogsAndSnippet()
			if lastErr != nil {
				if snippet != "" {
					return "", fmt.Errorf("%s failed healthz: %w (last error: %v; logs: %s)", label, readyCtx.Err(), lastErr, snippet)
				}
				return "", fmt.Errorf("%s failed healthz: %w (last error: %v)", label, readyCtx.Err(), lastErr)
			}
			if snippet != "" {
				return "", fmt.Errorf("%s failed healthz: %w (logs: %s)", label, readyCtx.Err(), snippet)
			}
			return "", fmt.Errorf("%s failed healthz: %w", label, readyCtx.Err())
		case <-ticker.C:
			if ok, fatalErr := probeOnce(); ok {
				return hostAddr, nil
			} else if fatalErr != nil {
				return "", fatalErr
			}
		}
	}
}

// ensureNetDockCA waits up to 15s for netdock-ca.crt to appear on the host bind mount,
// falling back to fetching http://<ndHostAddr>/ca.crt if bind-mount visibility lags,
// and returns an error if the CA remains unavailable rather than silently running without CA.
func (s *trialSession) ensureNetDockCA(ctx context.Context, ndHostAddr, caHostPath string) error {
	fileReady := func() bool {
		info, err := os.Stat(caHostPath)
		return err == nil && !info.IsDir() && info.Size() > 0
	}
	if fileReady() {
		return nil
	}

	caTimeout := 15 * time.Second
	if s.runner.sidecarReadyTimeout > 0 && s.runner.sidecarReadyTimeout < caTimeout {
		caTimeout = s.runner.sidecarReadyTimeout
	}
	caCtx, caCancel := context.WithTimeout(ctx, caTimeout)
	defer caCancel()

	httpClient := s.runner.healthClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 3 * time.Second}
	}

	fetchFromHTTP := func() error {
		if strings.TrimSpace(ndHostAddr) == "" {
			return fmt.Errorf("empty netdock host address")
		}
		reqCtx, cancel := context.WithTimeout(caCtx, 3*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://"+ndHostAddr+"/ca.crt", nil)
		if err != nil {
			return err
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("GET /ca.crt HTTP %d", resp.StatusCode)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(body)) == 0 {
			return fmt.Errorf("GET /ca.crt returned empty body")
		}
		return writeFileAtomic(caHostPath, body, 0o644)
	}

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	var lastHTTPErr error
	attempt := 0
	for {
		select {
		case <-caCtx.Done():
			if lastHTTPErr != nil {
				return fmt.Errorf("netdock CA cert %q unavailable after %s: %w (HTTP /ca.crt fallback: %v)", caHostPath, caTimeout, caCtx.Err(), lastHTTPErr)
			}
			return fmt.Errorf("netdock CA cert %q unavailable after %s: %w", caHostPath, caTimeout, caCtx.Err())
		case <-ticker.C:
			if fileReady() {
				return nil
			}
			attempt++
			// After 500ms of waiting on the host bind mount (and every 1s thereafter), fall back to HTTP /ca.crt.
			if attempt == 5 || (attempt > 5 && attempt%10 == 0) {
				if err := fetchFromHTTP(); err == nil {
					return nil
				} else {
					lastHTTPErr = err
				}
			}
		}
	}
}

func (s *trialSession) prepareDocksAndLaunchHarness(ctx context.Context) error {
	if err := s.checkPreLaunchControl(ctx); err != nil {
		return err
	}

	var tdAttach *tooldock.Attachment
	if s.runner.tooldock != nil && len(s.toolsetAssets) > 0 {
		tdPodEnv := map[string]string{
			"TOOLBUS_TRACE_FILE": "/logs/tool_trace.jsonl",
			"TOOLBUS_TRIAL_ID":   s.trial.ID,
		}
		mergeEnvMap(tdPodEnv, ProxyEnv(s.proxyURL, nil))
		tdPodMounts := []docker.Mount{
			{HostPath: s.rawLogsDir, ContainerPath: "/logs", ReadOnly: false},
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
			NetworkContainer:   s.netPauseName,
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

		att, err := s.runner.tooldock.PrepareWithOptions(ctx, s.attemptID, s.absAttemptDir, s.toolsetAssets, tdOpts)
		if err != nil {
			return fmt.Errorf("tooldock prepare: %w", err)
		}
		tdAttach = att
		s.tdCleanup = att.Cleanup
	}

	catalogPath := ""
	if tdAttach != nil {
		catalogPath = tdAttach.CatalogPath
	}
	ctxProj, err := contextdock.Prepare(s.absAttemptDir, s.contextAssets, s.adapter, catalogPath)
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
				continue
			}
			if _, exists := extraEnv[k]; !exists {
				extraEnv[k] = v
			}
		}
		for _, m := range tdAttach.Mounts {
			if s.useModeB && m.ContainerPath == "/etc/profile.d/tooldock.sh" {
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

	if len(s.mcpAssets) > 0 {
		mcpProj, err := mcpdock.Prepare(mcpdock.PrepareOptions{
			TrialDir:        s.absAttemptDir,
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

	harnessEnv := append([]string(nil), inv.Env...)
	if s.composeStack != nil {
		s.harnessMounts = append(s.harnessMounts, s.composeStack.MainMounts...)
		harnessEnv = append(append([]string(nil), s.composeStack.MainEnv...), harnessEnv...)
	}

	if err := s.checkPreLaunchControl(ctx); err != nil {
		return err
	}

	if _, err := s.runner.docker.RunDetached(ctx, docker.RunOptions{
		Name:       s.harnessName,
		Image:      runImage,
		Network:    "container:" + s.netPauseName,
		WorkDir:    inv.WorkDir,
		Entrypoint: runEntrypoint,
		Cmd:        runCmd,
		Env:        harnessEnv,
		Mounts:     s.harnessMounts,
		Labels:     hLabels,
		AutoRemove: false,
		MemoryMB:   s.effectiveResources.MemoryMB,
		CPUs:       s.effectiveResources.CPUs,
		PidsLimit:  s.effectiveResources.PidsLimit,
	}); err != nil {
		return fmt.Errorf("start harness container: %w", err)
	}
	s.harnessCreated = true

	// Open the execution slice and transition status to running.
	s.openSlice(time.Now().UTC())

	// Reset per-slice raw LLM seq map and start ingesting raw sidecar JSONL into events.jsonl.
	if s.events != nil {
		s.events.ResetSliceSeqMap()
	}
	onIngested := func(ev domain.TraceEvent) {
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
		s.emitLiveMetrics()
	}
	s.ingester = newSliceTraceIngester(s.rawLogsDir, s.trial.ID, s.events, onIngested)
	if s.observerFile != "" {
		s.ingester.SetMilestoneObserver(s.observerFile, s.toTimeIntervals, func(ms []domain.MilestoneResult) {
			cp := domain.CloneMilestones(ms)
			s.sliceMu.Lock()
			s.liveMilestones = cp
			s.sliceMu.Unlock()
			if s.onMetrics != nil {
				s.onMetrics(func(dst *shim.AttemptStatus) {
					dst.LiveMilestones = domain.CloneMilestones(cp)
				})
			}
		})
	}
	s.stopIngester = s.ingester.Start(ctx, 250*time.Millisecond)
	return nil
}

func (s *trialSession) adjustRemainingGatewayBudget(b *gateway.BudgetConfig) {
	var priorSum *telemetry.Summary
	if s.events != nil {
		sum := s.events.Summary()
		priorSum = &sum
	}
	adjustRemainingGatewayBudget(b, s.trial, priorSum, s.spec.PriorDurationMS)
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
	if strings.HasPrefix(m.ContainerPath, "/root/") && isolatedHome != "" {
		m.ContainerPath = strings.TrimRight(isolatedHome, "/") + strings.TrimPrefix(m.ContainerPath, "/root")
		return m
	}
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

func cloneAttemptSlices(in []domain.AttemptSlice) []domain.AttemptSlice {
	if len(in) == 0 {
		return nil
	}
	out := make([]domain.AttemptSlice, len(in))
	for i, sl := range in {
		if sl.EndedAt != nil {
			t := *sl.EndedAt
			sl.EndedAt = &t
		}
		out[i] = sl
	}
	return out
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
		return "attempt"
	}
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}

// adjustRemainingGatewayBudget seeds prior slices' cumulative usage into BudgetConfig
// (merging priorSummary from events.jsonl with trial counters and priorDurationMS) so turn
// numbers stay strictly monotonic and hard budget caps enforce exact totals across cold-swap slices.
func adjustRemainingGatewayBudget(b *gateway.BudgetConfig, trial *domain.Trial, priorSummary *telemetry.Summary, priorDurationMS int64) {
	if b == nil {
		return
	}
	var priorTurns, priorIn, priorOut, priorCached int
	var priorCostNative, priorCostUSD float64
	var priorCurrency string
	if priorSummary != nil {
		priorTurns = priorSummary.Turns
		priorIn = priorSummary.InputTokens
		priorOut = priorSummary.OutputTokens
		priorCached = priorSummary.CachedTokens
		priorCostNative = priorSummary.CostNative
		priorCurrency = priorSummary.Currency
		priorCostUSD = priorSummary.CostUSD
	}
	if trial != nil {
		if trial.Turns > priorTurns {
			priorTurns = trial.Turns
		}
		if trial.InputTokens > priorIn {
			priorIn = trial.InputTokens
		}
		if trial.OutputTokens > priorOut {
			priorOut = trial.OutputTokens
		}
		if trial.CachedTokens > priorCached {
			priorCached = trial.CachedTokens
		}
		if trial.CostNative > priorCostNative {
			priorCostNative = trial.CostNative
		}
		if trial.CostUSD > priorCostUSD {
			priorCostUSD = trial.CostUSD
		}
		if priorCurrency == "" && trial.Currency != "" {
			priorCurrency = trial.Currency
		}
		if priorDurationMS <= 0 {
			priorDurationMS = trial.DurationMS
		}
	}
	b.InitialTurns = priorTurns
	b.InitialInputTokens = priorIn
	b.InitialOutputTokens = priorOut
	b.InitialCachedTokens = priorCached
	b.InitialCostNative = priorCostNative
	b.InitialCostUSD = priorCostUSD
	if priorCurrency != "" {
		b.InitialCurrency = priorCurrency
	}
	if b.WallTimeoutSec > 0 && priorDurationMS > 0 {
		elapsedSec := int(priorDurationMS / 1000)
		rem := b.WallTimeoutSec - elapsedSec
		if rem < 1 {
			rem = 1
		}
		b.WallTimeoutSec = rem
	}
}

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
