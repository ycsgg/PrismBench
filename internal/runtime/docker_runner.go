package runtime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/runtime/tooldock"
	"github.com/prismbench/prismbench/internal/shim"
)

const (
	DefaultGatewayImage = "prismbench/model-gateway:local"
	DefaultNetDockImage = "prismbench/netdock-proxy:local"
)

// AssetLookupFunc optionally resolves an asset when not already pre-populated in AttemptSpec.Assets.
type AssetLookupFunc func(ctx context.Context, kind, id string) (*domain.Asset, error)

// DockerRunnerConfig configures DockerTrialRunner.
type DockerRunnerConfig struct {
	// AssetLookup is optional (prism-shim resolves 100% of assets from AttemptSpec.Assets with zero SQLite).
	AssetLookup         AssetLookupFunc
	RunsDir             string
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
	OnTrialCleanup      func(attemptID string)
}

// DockerTrialRunner executes single-attempt slices inside isolated Docker sandboxes
// (or in-process Direct LLM mode) following the PrismBench sandwich topology:
//
//	[Model Gateway Sidecar (dual-NIC)]  <-- internal:true -->  [Harness Container] <-- ToolBus --> [ToolDock]
//	[NetDock Egress Sidecar (dual-NIC)] <-- internal:true -->  [Harness Container]
//	(post-trial, after Harness removed)                        [Isolated Grader]   --> reward.json
type DockerTrialRunner struct {
	assetLookup         AssetLookupFunc
	runsDir             string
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
	onTrialCleanup      func(attemptID string)
}

// NewDockerTrialRunner constructs a DockerTrialRunner.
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
		readyTimeout = 60 * time.Second
	}
	wallTimeout := cfg.DefaultWallTimeout
	if wallTimeout <= 0 {
		wallTimeout = 15 * time.Minute
	}
	dataDir := cfg.DataDir
	if dataDir == "" && cfg.RunsDir != "" {
		dataDir = filepath.Dir(cfg.RunsDir)
	}
	return &DockerTrialRunner{
		assetLookup:  cfg.AssetLookup,
		runsDir:      cfg.RunsDir,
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

// ReapAttempt removes any leftover managed Docker containers and networks labeled for attemptID.
func (r *DockerTrialRunner) ReapAttempt(ctx context.Context, attemptID string) (*docker.ReapResult, error) {
	if r == nil || r.docker == nil || strings.TrimSpace(attemptID) == "" {
		return nil, nil
	}
	return r.docker.ReapManaged(ctx, map[string]string{
		"prismbench.attempt": strings.TrimSpace(attemptID),
	})
}

// RunAttempt constructs a zero-SQLite DockerTrialRunner from spec and executes one attempt slice.
// Intended to be invoked directly by `cmd/prism-shim`.
func RunAttempt(
	ctx context.Context,
	spec shim.AttemptSpec,
	ctrl shim.ControlWatcher,
	events *shim.EventLogWriter,
	onStatus func(fn func(*shim.AttemptStatus)),
	onMetrics func(fn func(*shim.AttemptStatus)),
) (shim.AttemptStatus, error) {
	cfg := DockerRunnerConfig{
		WorkspaceDir:   spec.Workspace,
		GatewayImage:   spec.GatewayImage,
		NetDockImage:   spec.NetDockImage,
		ToolDockBin:    spec.ToolDockBin,
		ToolDockStack:  spec.ToolDockStack,
		ToolBusMCPBin:  spec.ToolBusMCPBin,
		CoordinatorURL: spec.HostGatewayBaseURL,
	}
	if spec.SidecarReadyTimeoutSec > 0 {
		cfg.SidecarReadyTimeout = time.Duration(spec.SidecarReadyTimeoutSec) * time.Second
	}
	if spec.DefaultWallTimeoutSec > 0 {
		cfg.DefaultWallTimeout = time.Duration(spec.DefaultWallTimeoutSec) * time.Second
	}
	runner := NewDockerTrialRunner(cfg)
	return runner.RunAttempt(ctx, spec, ctrl, events, onStatus, onMetrics)
}

// RunAttempt executes a single slice of an Attempt using unidirectional ControlWatcher and
// flat append-only events.jsonl via EventLogWriter. It returns the final AttemptStatus
// (terminal or cold-swapped paused) and updates onStatus on every lifecycle transition.
func (r *DockerTrialRunner) RunAttempt(
	ctx context.Context,
	spec shim.AttemptSpec,
	ctrl shim.ControlWatcher,
	events *shim.EventLogWriter,
	onStatus func(fn func(*shim.AttemptStatus)),
	onMetrics func(fn func(*shim.AttemptStatus)),
) (shim.AttemptStatus, error) {
	spec.ResolvePaths()
	if spec.Job == nil {
		spec.Job = &domain.Job{ID: spec.JobID}
	}
	if spec.Trial == nil {
		spec.Trial = &domain.Trial{ID: spec.TrialID, JobID: spec.JobID}
	}
	if spec.AttemptID == "" {
		spec.AttemptID = spec.Trial.ActiveAttemptID
	}
	if spec.AttemptID == "" {
		spec.AttemptID = spec.Trial.ID
	}
	if spec.AttemptDir == "" && spec.Trial.ArtifactDir != "" {
		spec.AttemptDir = spec.Trial.ArtifactDir
		spec.ResolvePaths()
	}

	sess := r.newTrialSession(spec, ctrl, events, onStatus, onMetrics)
	defer sess.cleanup()

	// Derive runCtx cancelled immediately ONLY when ModeCancel arrives (via broadcast ctrl.Done(),
	// never competing on ctrl.Changed() and never cancelling on ModePause), so blocking Docker
	// setup steps (EnsureImage / flock, StartCompose, WaitForHTTPHealth, tooldock.Prepare) abort
	// promptly on cancel while sess.cleanup() continues using context.Background().
	runCtx, runCancel := context.WithCancel(ctx)
	cancelWatchDone := make(chan struct{})
	go func() {
		defer close(cancelWatchDone)
		if ctrl == nil {
			return
		}
		select {
		case <-ctrl.Done():
			runCancel()
		case <-runCtx.Done():
		}
	}()
	defer func() {
		runCancel()
		<-cancelWatchDone
	}()

	if err := sess.resolveAssets(runCtx); err != nil {
		return sess.handleSetupError(err)
	}
	if sess.adapter.IsDirectLLM() {
		return sess.runDirectLLM(runCtx)
	}
	if err := sess.prepareWorkspaceAndConfigs(runCtx); err != nil {
		return sess.handleSetupError(err)
	}
	if !sess.isColdResume {
		_ = RecordWorkspaceSeedManifest(sess.absAttemptDir, sess.workspaceDir)
	}
	if err := sess.startTargetNetworkAndBenchDock(runCtx); err != nil {
		return sess.handleSetupError(err)
	}
	if err := sess.startSidecars(runCtx); err != nil {
		return sess.handleSetupError(err)
	}
	if err := sess.startTrialNetPause(runCtx); err != nil {
		return sess.handleSetupError(err)
	}
	if err := sess.prepareDocksAndLaunchHarness(runCtx); err != nil {
		return sess.handleSetupError(err)
	}

	outcome := sess.waitWithPreemption(runCtx)
	return sess.collectGradeAndFinalize(runCtx, outcome)
}

func (s *trialSession) handleSetupError(err error) (shim.AttemptStatus, error) {
	if errors.Is(err, shim.ErrPreemptedPreLaunch) {
		reason := ""
		if s.ctrl != nil {
			reason = s.ctrl.Current().PauseReason
		}
		st := s.buildStatus(domain.AttemptStatePaused, func(out *shim.AttemptStatus) {
			out.SwapMode = shim.SwapModeColdSwap
			out.PausedReason = reason
			out.CheckpointImage = s.keepCheckpointImg
		})
		s.emitStatus(st)
		return st, nil
	}
	if errors.Is(err, context.Canceled) || (s.ctrl != nil && s.ctrl.Mode() == shim.ModeCancel) {
		now := time.Now().UTC()
		st := s.buildStatus(domain.AttemptStateCancelled, func(out *shim.AttemptStatus) {
			out.TerminationReason = domain.TerminationCancelled
			out.FinishedAt = &now
		})
		s.pruneIfTerminal()
		s.emitStatus(st)
		return st, nil
	}
	return s.failSetup(err)
}

func (s *trialSession) failSetup(err error) (shim.AttemptStatus, error) {
	now := time.Now().UTC()
	st := s.buildStatus(domain.AttemptStateFailed, func(out *shim.AttemptStatus) {
		out.TerminationReason = domain.TerminationSetupError
		out.Error = fmt.Sprintf("%v", err)
		out.FinishedAt = &now
	})
	s.pruneIfTerminal()
	s.emitStatus(st)
	return st, err
}
