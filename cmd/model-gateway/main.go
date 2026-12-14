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

	"github.com/prismbench/prismbench/internal/gateway"
)

func main() {
	var (
		configPath       = flag.String("config", os.Getenv("PRISM_GATEWAY_CONFIG"), "Path to YAML or JSON gateway config file")
		listenAddr       = flag.String("listen", os.Getenv("PRISM_GATEWAY_LISTEN"), "Listen address (overrides config, default 127.0.0.1:8080)")
		upstreamProtocol = flag.String("upstream-protocol", os.Getenv("PRISM_UPSTREAM_PROTOCOL"), "Upstream protocol: openai_chat | openai_responses | anthropic_messages")
		upstreamURL      = flag.String("upstream-url", os.Getenv("PRISM_UPSTREAM_URL"), "Upstream base URL (e.g. https://api.openai.com/v1)")
		upstreamKey      = flag.String("upstream-key", os.Getenv("PRISM_UPSTREAM_API_KEY"), "Upstream API key")
		upstreamModel    = flag.String("upstream-model", os.Getenv("PRISM_UPSTREAM_MODEL"), "Optional upstream model name override")
		trialID          = flag.String("trial-id", os.Getenv("PRISM_TRIAL_ID"), "Default trial_id when not provided by header/key")
		tracePath        = flag.String("trace-path", os.Getenv("PRISM_TRACE_PATH"), "Path to llm_trace.jsonl (supports {trial_id} placeholder)")
		traceDir         = flag.String("trace-dir", os.Getenv("PRISM_TRACE_DIR"), "Directory for per-trial llm_trace.jsonl files")
		stripBuiltins    = flag.Bool("strip-builtins", false, "Strip provider built-in cloud tools (web_search*, web_fetch*, code_interpreter*)")
		maxTurns         = flag.Int("max-turns", 0, "Hard budget limit: max turns per trial (0 = unlimited)")
		maxTokens        = flag.Int("max-tokens", 0, "Hard budget limit: max total tokens per trial (0 = unlimited)")
		maxCostUSD       = flag.Float64("max-cost-usd", 0, "Hard budget limit: max cost in USD per trial (0 = unlimited)")
		wallTimeoutSec   = flag.Int("wall-timeout-sec", 0, "Hard budget limit: wall-clock timeout in seconds per trial (0 = unlimited)")
		pauseMode        = flag.Bool("pause", false, "Hold container network namespace open until SIGINT/SIGTERM (trial-net-pause)")
	)
	flag.Parse()

	if *pauseMode {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		log.Printf("prism-trial-net-pause ready")
		<-sigCh
		return
	}

	var (
		cfg *gateway.Config
		err error
	)
	if *configPath != "" {
		cfg, err = gateway.LoadConfig(*configPath)
		if err != nil {
			log.Fatalf("load config: %v", err)
		}
	} else {
		cfg = &gateway.Config{}
	}

	// CLI flags / env overrides take precedence over config file values when non-empty.
	if *listenAddr != "" {
		cfg.ListenAddr = *listenAddr
	}
	if *upstreamProtocol != "" {
		cfg.Upstream.Protocol = gateway.Protocol(*upstreamProtocol)
	}
	if *upstreamURL != "" {
		cfg.Upstream.BaseURL = *upstreamURL
	}
	if *upstreamKey != "" {
		cfg.Upstream.APIKey = *upstreamKey
	}
	if *upstreamModel != "" {
		cfg.Upstream.Model = *upstreamModel
	}
	if *trialID != "" {
		cfg.DefaultTrialID = *trialID
	}
	if *tracePath != "" {
		cfg.TracePath = *tracePath
	}
	if *traceDir != "" {
		cfg.TraceDir = *traceDir
	}
	if *stripBuiltins {
		cfg.ToolStrip.Enabled = true
		cfg.ToolStrip.DefaultBuiltins = true
	}
	if *maxTurns > 0 {
		cfg.Budget.MaxTurns = *maxTurns
	}
	if *maxTokens > 0 {
		cfg.Budget.MaxTokens = *maxTokens
	}
	if *maxCostUSD > 0 {
		cfg.Budget.MaxCostUSD = *maxCostUSD
	}
	if *wallTimeoutSec > 0 {
		cfg.Budget.WallTimeoutSec = *wallTimeoutSec
	}

	gw, err := gateway.NewServer(cfg)
	if err != nil {
		log.Fatalf("init model gateway: %v", err)
	}
	defer func() {
		if cerr := gw.Close(); cerr != nil {
			log.Printf("close gateway resources: %v", cerr)
		}
	}()

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           gw,
		ReadHeaderTimeout: 30 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("prism-model-gateway listening on %s (upstream=%s %s, trial=%s)",
			cfg.ListenAddr, cfg.Upstream.Protocol, cfg.Upstream.BaseURL, cfg.DefaultTrialID)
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
		if err := gateway.ShutdownServer(httpSrv, 10*time.Second); err != nil {
			log.Printf("graceful shutdown error: %v", err)
		}
	case err := <-errCh:
		if err != nil {
			fmt.Fprintf(os.Stderr, "server error: %v\n", err)
			os.Exit(1)
		}
	}
}
