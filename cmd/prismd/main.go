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
	"github.com/prismbench/prismbench/internal/execution"
	"github.com/prismbench/prismbench/internal/runtime"
	"github.com/prismbench/prismbench/internal/store"
)

const version = "0.3.0-stage2"

func main() {
	addr := flag.String("addr", envOr("PRISM_ADDR", ":8420"), "HTTP listen address")
	dataDir := flag.String("data-dir", envOr("PRISM_DATA_DIR", "./data"), "Directory for SQLite DB and run artifacts")
	workspace := flag.String("workspace", envOr("PRISM_WORKSPACE", "."), "Workspace root containing adapters/ and examples/tasks/")
	webDist := flag.String("web-dist", envOr("PRISM_WEB_DIST", "./web/dist"), "Optional built WebUI directory to serve statically")
	stepDelayMS := flag.Int("dry-run-step-ms", envIntOr("PRISM_DRY_RUN_STEP_MS", 150), "Per-step simulated latency (ms) for dry_run runner")
	defaultRunnerMode := flag.String("default-runner", envOr("PRISM_DEFAULT_RUNNER", "dry_run"), "Default trial runner mode (dry_run | docker)")
	gatewayImage := flag.String("gateway-image", envOr("PRISM_GATEWAY_IMAGE", runtime.DefaultGatewayImage), "Docker image for Model Gateway Sidecar")
	netDockImage := flag.String("netdock-image", envOr("PRISM_NETDOCK_IMAGE", runtime.DefaultNetDockImage), "Docker image for NetDock Egress Sidecar")
	toolDockBin := flag.String("tooldock-bin", envOr("PRISM_TOOLDOCK_BIN", ""), "Optional path to ToolDock CLI binary")
	toolDockStack := flag.String("tooldock-stack", envOr("PRISM_TOOLDOCK_STACK", ""), "Optional default tooldock.yaml stack path")
	prismTrajURL := flag.String("prismtraj-url", envOr("PRISM_TRAJ_URL", api.DefaultPrismTrajURL), "PrismTraj server URL for one-click trajectory audit handoff (set 'off' to disable)")
	prismTrajPublicURL := flag.String("prismtraj-public-url", envOr("PRISM_TRAJ_PUBLIC_URL", ""), "Optional browser-facing PrismTraj URL (defaults to --prismtraj-url)")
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
	dryRunner := api.NewDryRunRunner(time.Duration(*stepDelayMS) * time.Millisecond)
	dockerRunner := runtime.NewDockerTrialRunner(runtime.DockerRunnerConfig{
		Store:          st,
		Artifacts:      art,
		DataDir:        *dataDir,
		WorkspaceDir:   *workspace,
		GatewayImage:   *gatewayImage,
		NetDockImage:   *netDockImage,
		ToolDockBin:    *toolDockBin,
		ToolDockStack:  *toolDockStack,
		CoordinatorURL: coordinatorURLForAddr(*addr),
		OnTrialCleanup: func(trialID string) {
			leaseMgr.ReleaseTrialLeases(trialID)
		},
	})

	defaultMode := strings.ToLower(strings.TrimSpace(*defaultRunnerMode))
	var defaultRunner execution.TrialRunner = dryRunner
	if defaultMode == "docker" {
		defaultRunner = dockerRunner
	}
	scheduler := api.NewScheduler(st, art, bus, defaultRunner)
	scheduler.RegisterRunner("docker", dockerRunner)
	if defaultMode != "docker" {
		scheduler.RegisterRunner("dry_run", dryRunner)
	} else {
		// Allow explicit mock runs even when --default-runner=docker
		scheduler.RegisterRunner("mock", dryRunner)
	}

	// Recover any jobs/trials left in running/grading/pending state from a previous ungraceful exit
	// and surgically reap their leftover managed Docker containers/networks.
	if rec, recErr := st.RecoverInterruptedRuns(context.Background()); recErr != nil {
		log.Printf("warning: zombie run recovery failed: %v", recErr)
	} else if rec != nil && len(rec.RecoveredJobs) > 0 {
		log.Printf("prismd recovered %d interrupted job(s) and %d zombie trial(s): %v",
			len(rec.RecoveredJobs), rec.RecoveredTrials, rec.RecoveredJobs)
		reapCtx, reapCancel := context.WithTimeout(context.Background(), 20*time.Second)
		for _, jid := range rec.RecoveredJobs {
			if res, err := dockerRunner.ReapJob(reapCtx, jid); err == nil && res != nil && (len(res.RemovedContainers) > 0 || len(res.RemovedNetworks) > 0) {
				log.Printf("  reaped %d container(s) and %d network(s) for interrupted job %s",
					len(res.RemovedContainers), len(res.RemovedNetworks), jid)
			}
		}
		reapCancel()
	}

	reloadCh := make(chan struct{}, 1)
	triggerReload := func() {
		select {
		case reloadCh <- struct{}{}:
		default:
		}
	}

	srv := api.NewServer(api.ServerConfig{
		Version:            version,
		WebDistDir:         *webDist,
		WorkspaceDir:       *workspace,
		DataDir:            *dataDir,
		Store:              st,
		Artifacts:          art,
		Scheduler:          scheduler,
		Bus:                bus,
		LeaseManager:       leaseMgr,
		PrismTrajURL:       *prismTrajURL,
		PrismTrajPublicURL: *prismTrajPublicURL,
		OracleRunner: func(ctx context.Context, taskDir string) (any, error) {
			return dockerRunner.BenchDock().RunOracle(ctx, taskDir)
		},
		OnReloadRequest: triggerReload,
	})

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

	// Adopt any running jobs cleanly detached by a previous prismd reload (containers stayed alive!).
	if adoptedJobs, adoptedTrials, adoptErr := scheduler.AdoptDetachedJobs(context.Background()); adoptErr != nil {
		log.Printf("warning: failed to adopt detached jobs: %v", adoptErr)
	} else if adoptedJobs > 0 {
		log.Printf("prismd adopted %d running job(s) and %d live trial(s) from zero-downtime reload", adoptedJobs, adoptedTrials)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGUSR2)
	isReload := false
	select {
	case sig := <-sigCh:
		if sig == syscall.SIGUSR2 {
			isReload = true
			log.Printf("received SIGUSR2, detaching active trials for zero-downtime reload...")
		} else {
			log.Printf("received %s, shutting down prismd...", sig)
		}
	case <-reloadCh:
		isReload = true
		log.Printf("received reload-exit request, detaching active trials for zero-downtime reload...")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(ctx)

	if isReload {
		detachedJobs := scheduler.DetachForReload()
		srv.Close()
		// Keep prismtraj running across zero-downtime reload so browser tabs stay connected.
		log.Printf("prismd detached %d active job(s) cleanly for zero-downtime reload (containers left running)", detachedJobs)
		return
	}

	srv.Close()
	scheduler.Wait()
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
