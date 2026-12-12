package runtime

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/execution"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/runtime/tooldock"
	"github.com/prismbench/prismbench/internal/store"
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

// NewDockerTrialRunner constructs a DockerTrialRunner implementing execution.TrialRunner.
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

// RunTrial implements execution.TrialRunner using real Docker networks and containers.
func (r *DockerTrialRunner) RunTrial(
	ctx context.Context,
	job *domain.Job,
	trial *domain.Trial,
	ctrl *execution.TrialControl,
	emit func(domain.TraceEvent),
) (*execution.TrialRunResult, error) {
	sess := r.newTrialSession(job, trial, ctrl, emit)
	defer sess.cleanup()

	if err := sess.resolveAssets(ctx); err != nil {
		return nil, err
	}
	if sess.adapter.IsDirectLLM() {
		return sess.runDirectLLM(ctx)
	}
	if sess.isAdopt {
		return sess.runAdopted(ctx)
	}
	if err := sess.prepareWorkspaceAndConfigs(ctx); err != nil {
		return nil, err
	}
	if !sess.isColdResume {
		_ = RecordWorkspaceSeedManifest(sess.absTrialDir, sess.workspaceDir)
	}
	if err := sess.startTargetNetworkAndBenchDock(ctx); err != nil {
		return nil, err
	}
	if err := sess.startSidecars(ctx); err != nil {
		return nil, err
	}
	if err := sess.prepareDocksAndLaunchHarness(ctx); err != nil {
		return nil, err
	}

	outcome := sess.waitWithPreemption(ctx)
	return sess.collectGradeAndFinalize(ctx, outcome)
}
