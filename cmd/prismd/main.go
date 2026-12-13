package main

import (
	"context"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/prismbench/prismbench/internal/api"
	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/reconciler"
	"github.com/prismbench/prismbench/internal/runtime"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/shim"
	"github.com/prismbench/prismbench/internal/store"
)

const version = "2.0.0"

func main() {
	addr := flag.String("addr", envOr("PRISM_ADDR", ":8420"), "HTTP listen address")
	dataDir := flag.String("data-dir", envOr("PRISM_DATA_DIR", "./data"), "Directory for SQLite DB and run artifacts")
	workspace := flag.String("workspace", envOr("PRISM_WORKSPACE", "."), "Workspace root containing adapters/ and examples/tasks/")
	webDist := flag.String("web-dist", envOr("PRISM_WEB_DIST", "./web/dist"), "Optional built WebUI directory to serve statically")
	stepDelayMS := flag.Int("dry-run-step-ms", envIntOr("PRISM_DRY_RUN_STEP_MS", 150), "Per-step simulated latency (ms) for dry_run executor")
	defaultRunnerMode := flag.String("default-runner", envOr("PRISM_DEFAULT_RUNNER", "dry_run"), "Default trial runner mode (dry_run | docker)")
	gatewayImage := flag.String("gateway-image", envOr("PRISM_GATEWAY_IMAGE", runtime.DefaultGatewayImage), "Docker image for Model Gateway Sidecar")
	netDockImage := flag.String("netdock-image", envOr("PRISM_NETDOCK_IMAGE", runtime.DefaultNetDockImage), "Docker image for NetDock Egress Sidecar")
	toolDockBin := flag.String("tooldock-bin", envOr("PRISM_TOOLDOCK_BIN", ""), "Optional path to ToolDock CLI binary")
	toolDockStack := flag.String("tooldock-stack", envOr("PRISM_TOOLDOCK_STACK", ""), "Optional default tooldock.yaml stack path")
	prismTrajURL := flag.String("prismtraj-url", envOr("PRISM_TRAJ_URL", api.DefaultPrismTrajURL), "PrismTraj server URL for one-click trajectory audit handoff (set 'off' to disable)")
	prismTrajPublicURL := flag.String("prismtraj-public-url", envOr("PRISM_PRISMTRAJ_PUBLIC_URL", ""), "Optional browser-facing PrismTraj URL (defaults to --prismtraj-url)")
	prismTrajBin := flag.String("prismtraj-bin", envOr("PRISM_PRISMTRAJ_BIN", ""), "Optional path to PrismTraj binary to auto-start when --prismtraj-url is local")
	flag.Parse()

	dbPath := filepath.Join(*dataDir, "prismbench.db")
	st, err := store.OpenSQLite(dbPath)
	if err != nil {
		log.Fatalf("failed to open sqlite store at %s: %v", dbPath, err)
	}
	defer st.Close()

	runsDir := filepath.Join(*dataDir, "runs")
	art, err := store.NewArtifactStore(runsDir)
	if err != nil {
		log.Fatalf("failed to initialize artifact store at %s: %v", runsDir, err)
	}

	syncSummary, err := store.SyncWorkspaceAssets(context.Background(), st, *workspace)
	if err != nil {
		log.Printf("warning: workspace asset sync encountered error: %v", err)
	} else {
		log.Printf("prismd synced %d declarative assets and %d harbor tasks from %s", syncSummary.AssetsLoaded, syncSummary.TasksLoaded, *workspace)
		for _, w := range syncSummary.Warnings {
			log.Printf("  sync warning: %s", w)
		}
	}

	bus := api.NewEventBus()
	leaseMgr := api.NewLeaseManager()
	dockerClient := docker.NewClient()
	benchDockMgr := benchdock.NewManager(dockerClient, *workspace)
	coordinatorURL := coordinatorURLForAddr(*addr)

	defaultMode := strings.ToLower(strings.TrimSpace(*defaultRunnerMode))
	rec := reconciler.New(reconciler.Config{
		Store:              st,
		Artifacts:          art,
		Bus:                bus,
		DataDir:            *dataDir,
		WorkspaceDir:       *workspace,
		DefaultMode:        defaultMode,
		GatewayImage:       *gatewayImage,
		NetDockImage:       *netDockImage,
		ToolDockBin:        *toolDockBin,
		ToolDockStack:      *toolDockStack,
		HostGatewayBaseURL: coordinatorURL,
		OnTrialCleanup: func(trialID string) {
			leaseMgr.ReleaseTrialLeases(trialID)
		},
		DockerReaper: func(ctx context.Context, jobID string) error {
			_, err := dockerClient.ReapManaged(ctx, map[string]string{"prismbench.job": jobID})
			return err
		},
	})

	dockerRunner := runtime.NewDockerTrialRunner(runtime.DockerRunnerConfig{
		AssetLookup:    st.GetAsset,
		RunsDir:        runsDir,
		DataDir:        *dataDir,
		WorkspaceDir:   *workspace,
		Docker:         dockerClient,
		GatewayImage:   *gatewayImage,
		NetDockImage:   *netDockImage,
		ToolDockBin:    *toolDockBin,
		ToolDockStack:  *toolDockStack,
		CoordinatorURL: coordinatorURL,
	})
	dockerExec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		RunFunc: func(
			ctx context.Context,
			spec shim.AttemptSpec,
			ctrl shim.ControlWatcher,
			events *shim.EventLogWriter,
			updateStatus func(fn func(*shim.AttemptStatus)),
		) error {
			_, err := dockerRunner.RunAttempt(ctx, spec, ctrl, events, updateStatus, updateStatus)
			return err
		},
		ReapFunc: func(ctx context.Context, handle shim.AttemptHandle) error {
			_, err := dockerRunner.ReapAttempt(ctx, handle.AttemptID)
			return err
		},
		OnEvent: func(ev domain.TraceEvent) {
			rec.HandleTraceEvent(ev)
		},
		OnNotify: func(string) {
			rec.Poke()
		},
	})

	dryExec := api.NewDryRunExecutor(time.Duration(*stepDelayMS)*time.Millisecond, func(string) {
		rec.Poke()
	})
	rec.RegisterExecutor(shim.ExecModeDocker, dockerExec)
	rec.RegisterExecutor(shim.ExecModeDryRun, dryExec)
	rec.RegisterExecutor("mock", dryExec)
	if defaultMode == shim.ExecModeDocker {
		rec.RegisterExecutor("", dockerExec)
	} else {
		rec.RegisterExecutor("", dryExec)
	}

	// Cleanly recover any attempts left active from a prior prismd crash/restart before starting the loop.
	if recovered, recErr := rec.RecoverInterrupted(context.Background()); recErr != nil {
		log.Printf("warning: startup interrupted-attempt recovery encountered error (recovered=%d): %v", recovered, recErr)
	} else if recovered > 0 {
		log.Printf("prismd recovered %d interrupted attempt(s) from prior run (ready for Resume Failed)", recovered)
	}

	srv := api.NewServer(api.ServerConfig{
		Version:            version,
		WebDistDir:         *webDist,
		WorkspaceDir:       *workspace,
		DataDir:            *dataDir,
		Store:              st,
		Artifacts:          art,
		Reconciler:         rec,
		Bus:                bus,
		LeaseManager:       leaseMgr,
		PrismTrajURL:       *prismTrajURL,
		PrismTrajPublicURL: *prismTrajPublicURL,
		OracleRunner: func(ctx context.Context, taskDir string) (any, error) {
			return benchDockMgr.RunOracle(ctx, taskDir)
		},
	})

	rec.Start(context.Background())

	managedTraj := maybeStartPrismTraj(*addr, *prismTrajURL, *prismTrajBin, *workspace)

	httpServer := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("prismd %s listening on %s (db=%s, runs=%s, default_runner=%s, gw=%s, netdock=%s)",
			version, *addr, dbPath, runsDir, defaultMode, *gatewayImage, *netDockImage)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("http server error: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigCh
	log.Printf("received %s, shutting down prismd cleanly...", sig)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(ctx)

	rec.Stop()
	if interrupted, err := rec.RecoverInterrupted(ctx); err != nil {
		log.Printf("warning: shutdown active-attempt cleanup error (interrupted=%d): %v", interrupted, err)
	} else if interrupted > 0 {
		log.Printf("prismd stopped and cleanly interrupted %d active attempt(s)", interrupted)
	}
	srv.Close()
	managedTraj.Stop()
	log.Printf("prismd stopped cleanly")
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envIntOr(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func coordinatorURLForAddr(addr string) string {
	_, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil || port == "" {
		return ""
	}
	return "http://host.docker.internal:" + port
}
