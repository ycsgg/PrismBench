package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/prismbench/prismbench/internal/api"
	"github.com/prismbench/prismbench/internal/compiler"
	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/reconciler"
	"github.com/prismbench/prismbench/internal/runtime"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/shim"
	"github.com/prismbench/prismbench/internal/store"
)

const cliVersion = "0.4.0"

var (
	stdout     io.Writer    = os.Stdout
	httpClient *http.Client = &http.Client{Timeout: 120 * time.Second}
)

func defaultServerURL() string {
	if v := strings.TrimSpace(os.Getenv("PRISM_SERVER")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return "http://127.0.0.1:8420"
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}
	if err := dispatch(os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func dispatch(cmd string, args []string) error {
	switch cmd {
	case "compile":
		return runCompile(args)
	case "assets":
		return runAssets(args)
	case "models":
		return runModels(args)
	case "groups":
		return runGroups(args)
	case "jobs":
		return runJobs(args)
	case "trials":
		return runTrials(args)
	case "tasks":
		return runTasks(args)
	case "run":
		return runSubmitJob(args)
	case "oracle":
		return runOracle(args)
	case "cleanup":
		return runCleanup(args)
	case "serve":
		return runServe(args)
	case "version", "-v", "--version":
		fmt.Fprintf(stdout, "prism %s\n", cliVersion)
		return nil
	case "help", "-h", "--help":
		printUsage()
		return nil
	default:
		printUsage()
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func printUsage() {
	fmt.Fprint(stdout, `PrismBench CLI

Usage:
  prism compile -f <experiment.yaml> [-o manifest.lock.json] [--workspace .] [--strict]
  prism run -f <experiment.yaml> [--server http://127.0.0.1:8420] [--mode docker|dry_run] [--watch] [--interval 3s] [--json]

  prism assets list [--workspace .] [--kind <kind>] [--q <query>] [--tag <tag>] [--server ...] [--json]
  prism assets sync [--server http://127.0.0.1:8420] [--json]
  prism assets init <kind> <id> [flags] [--workspace .] [--force] [--json]
  prism assets validate <path> [--json]
  prism assets upload <archive.zip|tar.gz|yaml> [--kind auto] [--id ...] [--name ...] [--overwrite] [--server ...] [--json]
  prism assets delete <kind> <id> [--server ...] [--json]

  prism models discover --base-url <url> [--api-key ...] [--api-key-env ...] [--server ...] [--json]
  prism models probe --base-url <url> --model <upstream_model> [--api-key ...] [--protocol auto] [--server ...] [--json]

  prism groups list [--server ...] [--json]
  prism groups create <name> --tasks id1,id2 [--desc ...] [--server ...] [--json]
  prism groups delete <id> [--server ...] [--json]

  prism jobs list [--server ...] [--json]
  prism jobs status <job_id> [--watch] [--interval 3s] [--server ...] [--json]
  prism jobs pause <job_id> [--server ...] [--json]
  prism jobs resume <job_id> [--server ...] [--json]
  prism jobs cancel <job_id> [--server ...] [--json]
  prism jobs retry-failed <job_id> [--include-timeout] [--trials id1,id2] [--server ...] [--json]
  prism jobs delete <job_id> [--force] [--server ...] [--json]
  prism jobs ablation <job_id> [--group-by axis1,axis2] [--server ...] [--json]
  prism jobs export <job_id> [--format zip|csv|json] [-o path] [--server ...]
  prism jobs judge <job_id> --mode rubric|pairwise --model <judge_model_id> [--task ...] [--rubric ...] [--max-pairs 10] [--position-swap=true] [--sync] [--server ...] [--json]

  prism trials pause <trial_id> [--server ...] [--json]
  prism trials resume <trial_id> [--server ...] [--json]
  prism trials cancel <trial_id> [--server ...] [--json]
  prism trials traces <trial_id> [--stream llm|tool|net] [--include-raw] [--server ...] [--json]

  prism tasks inspect <task-dir> [--json]
  prism oracle <task-dir-or-id> [--workspace .] [--json]
  prism cleanup [--job <job_id>] [--trial <trial_id>]
  prism serve [--addr :8420] [--data-dir ./data] [--workspace .] [--default-runner dry_run|docker] [--tooldock-bin ...] [--tooldock-stack ...]
  prism version
`)
}

// --- Shared CLI Helpers ---

type boolFlagChecker interface {
	IsBoolFlag() bool
}

// parseFlagsFlexible allows flags to appear both before and after positional arguments
// (Go's standard flag.FlagSet stops parsing at the first non-flag token).
func parseFlagsFlexible(fs *flag.FlagSet, args []string) ([]string, error) {
	boolFlags := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		if bf, ok := f.Value.(boolFlagChecker); ok && bf.IsBoolFlag() {
			boolFlags[f.Name] = true
		}
	})

	var flagArgs, posArgs []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			flagArgs = append(flagArgs, arg)
			trimmed := strings.TrimLeft(arg, "-")
			if strings.Contains(trimmed, "=") {
				continue
			}
			if !boolFlags[trimmed] && i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
		} else {
			posArgs = append(posArgs, arg)
		}
	}
	if err := fs.Parse(flagArgs); err != nil {
		return nil, err
	}
	posArgs = append(posArgs, fs.Args()...)
	return posArgs, nil
}

func printJSON(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, string(b))
	return err
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, p := range parts {
		s := strings.TrimSpace(p)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func doAPIRaw(method, urlStr string, body any) ([]byte, http.Header, int, error) {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, nil, 0, err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, urlStr, bodyReader)
	if err != nil {
		return nil, nil, 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("%s %s: %w", method, urlStr, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.Header, resp.StatusCode, err
	}
	if resp.StatusCode >= 300 {
		return raw, resp.Header, resp.StatusCode, fmt.Errorf("server returned %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, resp.Header, resp.StatusCode, nil
}

func doAPIJSON(method, urlStr string, body any, out any) ([]byte, error) {
	raw, _, _, err := doAPIRaw(method, urlStr, body)
	if err != nil {
		return raw, err
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return raw, fmt.Errorf("decode response from %s: %w", urlStr, err)
		}
	}
	return raw, nil
}

// --- Core Commands ---

func runCompile(args []string) error {
	fs := flag.NewFlagSet("compile", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	filePath := fs.String("f", "", "Path to experiment.yaml")
	outPath := fs.String("o", "", "Output path for manifest.lock.json (prints JSON to stdout if omitted)")
	workspace := fs.String("workspace", ".", "Workspace directory for resolving local adapters/ and examples/tasks/")
	strict := fs.Bool("strict", false, "Fail if any referenced asset is missing from workspace")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if *filePath == "" && len(pos) > 0 {
		*filePath = pos[0]
	}
	if *filePath == "" {
		return fmt.Errorf("-f <experiment.yaml> is required")
	}

	raw, err := os.ReadFile(*filePath)
	if err != nil {
		return fmt.Errorf("read %s: %w", *filePath, err)
	}
	spec, err := compiler.ParseExperimentYAML(raw)
	if err != nil {
		return err
	}

	assetMap, loadWarnings, err := store.LoadWorkspaceResolver(*workspace)
	if err != nil {
		return fmt.Errorf("load workspace assets: %w", err)
	}
	res, err := compiler.Compile(context.Background(), spec, &compiler.MapResolver{Assets: assetMap}, compiler.CompileOptions{
		Strict: *strict,
	})
	if err != nil {
		return err
	}

	encoded, err := json.MarshalIndent(res.Manifest, "", "  ")
	if err != nil {
		return err
	}

	if *outPath != "" {
		if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(*outPath, append(encoded, '\n'), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Compiled %s -> %s\n", *filePath, *outPath)
		fmt.Fprintf(stdout, "  lock_digest:      %s\n", res.Manifest.LockDigest)
		fmt.Fprintf(stdout, "  trials:           %d (repeats=%d, concurrency=%d)\n", res.TrialCount, res.Manifest.Repeats, res.Manifest.Concurrency)
		if len(res.Formula) > 0 {
			var parts []string
			for _, f := range res.Formula {
				parts = append(parts, fmt.Sprintf("%s[×%d]", f.Label, f.Factor))
			}
			fmt.Fprintf(stdout, "  formula:          %s\n", strings.Join(parts, " × "))
		}
		fmt.Fprintf(stdout, "  est_max_cost_usd: $%.4f\n", res.EstimatedMaxCostUSD)
		for _, w := range append(loadWarnings, res.Warnings...) {
			fmt.Fprintf(stdout, "  warning:          %s\n", w)
		}
		return nil
	}

	fmt.Fprintln(stdout, string(encoded))
	return nil
}

func runTasks(args []string) error {
	if len(args) < 1 || args[0] != "inspect" {
		return fmt.Errorf("usage: prism tasks inspect <task-dir> [--json]")
	}
	fs := flag.NewFlagSet("tasks inspect", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	jsonOut := fs.Bool("json", false, "Output full JSON manifest")
	pos, err := parseFlagsFlexible(fs, args[1:])
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: prism tasks inspect <task-dir> [--json]")
	}
	taskDir := pos[0]

	ht, err := domain.LoadHarborTask(taskDir)
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(ht)
	}

	fmt.Fprintf(stdout, "Harbor Task: %s\n", ht.ID)
	fmt.Fprintf(stdout, "  Name:            %s\n", ht.Name)
	fmt.Fprintf(stdout, "  Version:         %s\n", ht.Version)
	fmt.Fprintf(stdout, "  Description:     %s\n", ht.Description)
	fmt.Fprintf(stdout, "  Tags:            %s\n", strings.Join(ht.Tags, ", "))
	fmt.Fprintf(stdout, "  SHA256:          %s\n", ht.SHA256)
	fmt.Fprintf(stdout, "  Environment:     %v\n", ht.HasEnvironment)
	fmt.Fprintf(stdout, "  Tests:           %v\n", ht.HasTests)
	fmt.Fprintf(stdout, "  Oracle Solution: %v\n", ht.HasOracleSolution)
	fmt.Fprintf(stdout, "  Prism Config:    %v\n", len(ht.PrismConfig) > 0)
	fmt.Fprintf(stdout, "  Files (%d):      %s\n", len(ht.Files), strings.Join(ht.Files, ", "))
	return nil
}

func runSubmitJob(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	filePath := fs.String("f", "", "Path to experiment.yaml")
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	mode := fs.String("mode", "dry_run", "Execution mode (docker | dry_run)")
	watch := fs.Bool("watch", false, "Block and display live progress until the job reaches a terminal state")
	interval := fs.Duration("interval", 3*time.Second, "Polling interval when --watch is set")
	jsonOut := fs.Bool("json", false, "Output JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if *filePath == "" && len(pos) > 0 {
		*filePath = pos[0]
	}
	if *filePath == "" {
		return fmt.Errorf("-f <experiment.yaml> is required")
	}
	modeVal := strings.ToLower(strings.TrimSpace(*mode))
	if modeVal != "docker" && modeVal != "dry_run" && modeVal != "mock" {
		return fmt.Errorf("invalid --mode %q (expected docker or dry_run)", *mode)
	}

	raw, err := os.ReadFile(*filePath)
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/jobs"
	var out struct {
		ID       string      `json:"id"`
		Job      *domain.Job `json:"job"`
		Warnings []string    `json:"warnings"`
	}
	rawResp, err := doAPIJSON(http.MethodPost, endpoint, map[string]any{
		"yaml": string(raw),
		"mode": modeVal,
	}, &out)
	if err != nil {
		return err
	}

	if *watch {
		if !*jsonOut && out.Job != nil {
			fmt.Fprintf(stdout, "Submitted job %s (%s) with %d trials (mode=%s) — watching progress...\n", out.ID, out.Job.Name, out.Job.TotalTrials, out.Job.Mode)
			for _, w := range out.Warnings {
				fmt.Fprintf(stdout, "  warning: %s\n", w)
			}
		}
		return watchJobStatus(*serverURL, out.ID, *interval, *jsonOut)
	}

	if *jsonOut {
		fmt.Fprintln(stdout, string(bytes.TrimSpace(rawResp)))
		return nil
	}
	if out.Job != nil {
		fmt.Fprintf(stdout, "Submitted job %s (%s) with %d trials (mode=%s)\n", out.ID, out.Job.Name, out.Job.TotalTrials, out.Job.Mode)
	} else {
		fmt.Fprintf(stdout, "Submitted job %s\n", out.ID)
	}
	for _, w := range out.Warnings {
		fmt.Fprintf(stdout, "  warning: %s\n", w)
	}
	fmt.Fprintf(stdout, "Inspect:  %s/api/v1/jobs/%s\n", strings.TrimRight(*serverURL, "/"), out.ID)
	fmt.Fprintf(stdout, "Ablation: %s/api/v1/jobs/%s/ablation\n", strings.TrimRight(*serverURL, "/"), out.ID)
	return nil
}

func runOracle(args []string) error {
	fs := flag.NewFlagSet("oracle", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	workspace := fs.String("workspace", ".", "Workspace directory for resolving benchmark task IDs")
	jsonOut := fs.Bool("json", false, "Output raw JSON OracleResult")

	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: prism oracle <task-dir-or-id> [--workspace .] [--json]")
	}
	positional := pos[0]

	taskDir := positional
	if _, err := os.Stat(filepath.Join(taskDir, "task.toml")); err != nil {
		candidates := []string{
			filepath.Join(*workspace, "examples", "tasks", positional),
			filepath.Join(*workspace, "benchmarks", positional),
		}
		found := ""
		for _, c := range candidates {
			if _, serr := os.Stat(filepath.Join(c, "task.toml")); serr == nil {
				found = c
				break
			}
		}
		if found == "" {
			if assets, _, lerr := store.LoadWorkspaceResolver(*workspace); lerr == nil {
				if bench, ok := assets[domain.AssetKindBenchmark][positional]; ok && bench.SourcePath != "" {
					found = bench.SourcePath
				}
			}
		}
		if found != "" {
			taskDir = found
		}
	}

	mgr := benchdock.NewManager(docker.NewClient(), *workspace)
	res, err := mgr.RunOracle(context.Background(), taskDir)
	if err != nil {
		return err
	}

	if *jsonOut {
		_ = printJSON(res)
	} else {
		status := "FAIL"
		if res.Passed {
			status = "PASS"
		}
		fmt.Fprintf(stdout, "Oracle [%s] %s (score=%.2f, solve_exit=%d, duration=%dms)\n",
			status, res.TaskID, res.Score, res.SolveExitCode, res.DurationMS)
		fmt.Fprintf(stdout, "  image: %s\n", res.ImageTag)
		fmt.Fprintf(stdout, "  dir:   %s\n", res.TaskDir)
		if res.Reward != nil && len(res.Reward.Breakdown) > 0 {
			b, _ := json.Marshal(res.Reward.Breakdown)
			fmt.Fprintf(stdout, "  breakdown: %s\n", string(b))
		}
		if res.Reward != nil && res.Reward.VerifierOutput != "" {
			fmt.Fprintf(stdout, "  verifier:  %s\n", res.Reward.VerifierOutput)
		}
	}
	if !res.Passed {
		return fmt.Errorf("oracle verification failed for %s (score=%.2f)", res.TaskID, res.Score)
	}
	return nil
}

func runCleanup(args []string) error {
	fs := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	jobID := fs.String("job", "", "Optional prismbench.job label filter")
	trialID := fs.String("trial", "", "Optional prismbench.trial label filter")
	if _, err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	extra := map[string]string{}
	if *jobID != "" {
		extra["prismbench.job"] = *jobID
	}
	if *trialID != "" {
		extra["prismbench.trial"] = *trialID
	}

	cli := docker.NewClient()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	res, err := cli.ReapManaged(ctx, extra)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Reaped %d managed container(s) and %d managed network(s)\n",
		len(res.RemovedContainers), len(res.RemovedNetworks))
	return nil
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	addr := fs.String("addr", ":8420", "HTTP listen address")
	dataDir := fs.String("data-dir", "./data", "Data directory for SQLite and run artifacts")
	workspace := fs.String("workspace", ".", "Workspace directory for adapters/ and examples/tasks/")
	webDist := fs.String("web-dist", "./web/dist", "Built WebUI static directory")
	stepDelayMS := fs.Int("dry-run-step-ms", 150, "Per-step simulated latency (ms) for dry_run executor")
	defaultRunnerMode := fs.String("default-runner", "dry_run", "Default trial runner mode (dry_run | docker)")
	gatewayImage := fs.String("gateway-image", runtime.DefaultGatewayImage, "Docker image for Model Gateway Sidecar")
	netDockImage := fs.String("netdock-image", runtime.DefaultNetDockImage, "Docker image for NetDock Egress Sidecar")
	toolDockBin := fs.String("tooldock-bin", "", "Optional path to ToolDock CLI binary")
	toolDockStack := fs.String("tooldock-stack", "", "Optional default tooldock.yaml stack path")
	if _, err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	st, err := store.OpenSQLite(filepath.Join(*dataDir, "prismbench.db"))
	if err != nil {
		return err
	}
	defer st.Close()

	art, err := store.NewArtifactStore(filepath.Join(*dataDir, "runs"))
	if err != nil {
		return err
	}

	sum, _ := store.SyncWorkspaceAssets(context.Background(), st, *workspace)
	if sum != nil {
		log.Printf("synced %d assets and %d harbor tasks from %s", sum.AssetsLoaded, sum.TasksLoaded, *workspace)
	}

	bus := api.NewEventBus()
	leaseMgr := api.NewLeaseManager()
	dockerClient := docker.NewClient()
	benchDockMgr := benchdock.NewManager(dockerClient, *workspace)

	defaultMode := strings.ToLower(strings.TrimSpace(*defaultRunnerMode))
	rec := reconciler.New(reconciler.Config{
		Store:         st,
		Artifacts:     art,
		Bus:           bus,
		DataDir:       *dataDir,
		WorkspaceDir:  *workspace,
		DefaultMode:   defaultMode,
		GatewayImage:  *gatewayImage,
		NetDockImage:  *netDockImage,
		ToolDockBin:   *toolDockBin,
		ToolDockStack: *toolDockStack,
		OnTrialCleanup: func(trialID string) {
			leaseMgr.ReleaseTrialLeases(trialID)
		},
		DockerReaper: func(ctx context.Context, jobID string) error {
			_, err := dockerClient.ReapManaged(ctx, map[string]string{"prismbench.job": jobID})
			return err
		},
	})
	dockerRunner := runtime.NewDockerTrialRunner(runtime.DockerRunnerConfig{
		AssetLookup:   st.GetAsset,
		RunsDir:       filepath.Join(*dataDir, "runs"),
		DataDir:       *dataDir,
		WorkspaceDir:  *workspace,
		Docker:        dockerClient,
		GatewayImage:  *gatewayImage,
		NetDockImage:  *netDockImage,
		ToolDockBin:   *toolDockBin,
		ToolDockStack: *toolDockStack,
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
	if recovered, recErr := rec.RecoverInterrupted(context.Background()); recErr != nil {
		log.Printf("warning: startup interrupted-attempt recovery error (recovered=%d): %v", recovered, recErr)
	} else if recovered > 0 {
		log.Printf("recovered %d interrupted attempt(s) from prior run", recovered)
	}

	srv := api.NewServer(api.ServerConfig{
		Version:      cliVersion,
		WebDistDir:   *webDist,
		WorkspaceDir: *workspace,
		DataDir:      *dataDir,
		Store:        st,
		Artifacts:    art,
		Reconciler:   rec,
		Bus:          bus,
		LeaseManager: leaseMgr,
		OracleRunner: func(ctx context.Context, taskDir string) (any, error) {
			return benchDockMgr.RunOracle(ctx, taskDir)
		},
	})
	rec.Start(context.Background())

	httpServer := &http.Server{Addr: *addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		log.Printf("prism serve listening on %s (default_runner=%s)", *addr, defaultMode)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(ctx)
	rec.Stop()
	_, _ = rec.RecoverInterrupted(ctx)
	srv.Close()
	return nil
}
