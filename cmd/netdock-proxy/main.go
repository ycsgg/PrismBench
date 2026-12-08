package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prismbench/prismbench/internal/netdock"
)

func main() {
	var (
		configPath = flag.String("config", os.Getenv("PRISM_NETDOCK_CONFIG"), "Path to YAML or JSON NetDock config file")
		listenAddr = flag.String("listen", os.Getenv("PRISM_NETDOCK_LISTEN"), "Listen address (overrides config, default :8081)")
		tracePath  = flag.String("trace", os.Getenv("PRISM_NETDOCK_TRACE"), "Path to net_trace.jsonl (overrides config)")
		caOut      = flag.String("ca-out", os.Getenv("PRISM_NETDOCK_CA_OUT"), "Path to write ephemeral Root CA PEM (overrides config)")
		cacheDir   = flag.String("cache-dir", os.Getenv("PRISM_NETDOCK_CACHE_DIR"), "Path to snapshot_cache directory (overrides config)")
		trialID    = flag.String("trial-id", os.Getenv("PRISM_TRIAL_ID"), "Trial ID for audit trace (overrides config)")
		mode       = flag.String("mode", os.Getenv("PRISM_NETDOCK_MODE"), "Operating mode: filtered_egress | full (overrides config)")
	)
	flag.Parse()

	var (
		cfg *netdock.Config
		err error
	)
	if *configPath != "" {
		cfg, err = netdock.LoadConfig(*configPath)
		if err != nil {
			log.Fatalf("load config: %v", err)
		}
	} else {
		cfg = &netdock.Config{}
	}

	// CLI flags / env overrides take precedence over config file values when non-empty.
	if *listenAddr != "" {
		cfg.ListenAddr = *listenAddr
	}
	if *tracePath != "" {
		cfg.TracePath = *tracePath
	}
	if *caOut != "" {
		cfg.CACertOut = *caOut
	}
	if *cacheDir != "" {
		cfg.CacheDir = *cacheDir
	}
	if *trialID != "" {
		cfg.TrialID = *trialID
	}
	if *mode != "" {
		cfg.Mode = netdock.Mode(*mode)
	}

	proxy, err := netdock.NewProxy(cfg)
	if err != nil {
		log.Fatalf("init netdock proxy: %v", err)
	}
	defer func() {
		if cerr := proxy.Close(); cerr != nil {
			log.Printf("close netdock proxy resources: %v", cerr)
		}
	}()

	resolved := proxy.Config()
	httpSrv := &http.Server{
		Addr:              resolved.ListenAddr,
		Handler:           proxy,
		ReadHeaderTimeout: 30 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("netdock-proxy listening on %s (mode=%s, trial=%s, mitm=%v)",
			resolved.ListenAddr, resolved.Mode, resolved.TrialID, resolved.NeedsMITM())
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-sigCh:
		log.Printf("received signal %s, shutting down...", sig)
		if err := netdock.ShutdownServer(httpSrv, 10*time.Second); err != nil {
			log.Printf("graceful shutdown error: %v", err)
		}
	case err := <-errCh:
		if err != nil {
			fmt.Fprintf(os.Stderr, "server error: %v\n", err)
			os.Exit(1)
		}
	}
}
