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
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/prismbench/prismbench/internal/api"
	"github.com/prismbench/prismbench/internal/compiler"
	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/store"
)

const cliVersion = "0.3.0-stage2"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	cmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch cmd {
	case "compile":
		err = runCompile(args)
	case "assets":
		err = runAssets(args)
	case "tasks":
		err = runTasks(args)
	case "run":
		err = runSubmitJob(args)
	case "oracle":
		err = runOracle(args)
	case "cleanup":
		err = runCleanup(args)
	case "serve":
		err = runServe(args)
	case "version", "-v", "--version":
		fmt.Printf("prism %s\n", cliVersion)
	case "help", "-h", "--help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", cmd)
		printUsage()
		os.Exit(1)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Print(`PrismBench CLI

Usage:
  prism compile -f <experiment.yaml> [-o manifest.lock.json] [--workspace .] [--strict]
  prism assets list [--kind <kind>] [--workspace .] [--server http://localhost:8420]
  prism tasks inspect <task-dir>
  prism oracle <task-dir-or-id> [--workspace .] [--json]
  prism run -f <experiment.yaml> [--server http://localhost:8420] [--mode docker|dry_run]
  prism cleanup [--job <job_id>] [--trial <trial_id>]
  prism serve [--addr :8420] [--data-dir ./data] [--workspace .] [--default-runner dry_run|docker] [--tooldock-bin ...] [--tooldock-stack ...]
  prism version
`)
}

func runCompile(args []string) error {
	fs := flag.NewFlagSet("compile", flag.ContinueOnError)
	filePath := fs.String("f", "", "Path to experiment.yaml")
	outPath := fs.String("o", "", "Output path for manifest.lock.json (prints JSON to stdout if omitted)")
	workspace := fs.String("workspace", ".", "Workspace directory for resolving local adapters/ and examples/tasks/")
	strict := fs.Bool("strict", false, "Fail if any referenced asset is missing from workspace")
	if err := fs.Parse(args); err != nil {
		return err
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
		fmt.Printf("Compiled %s -> %s\n", *filePath, *outPath)
		fmt.Printf("  lock_digest:      %s\n", res.Manifest.LockDigest)
		fmt.Printf("  trials:           %d (repeats=%d, concurrency=%d)\n", res.TrialCount, res.Manifest.Repeats, res.Manifest.Concurrency)
		if len(res.Formula) > 0 {
			var parts []string
			for _, f := range res.Formula {
				parts = append(parts, fmt.Sprintf("%s[×%d]", f.Label, f.Factor))
			}
			fmt.Printf("  formula:          %s\n", strings.Join(parts, " × "))
		}
		fmt.Printf("  est_max_cost_usd: $%.4f\n", res.EstimatedMaxCostUSD)
		for _, w := range append(loadWarnings, res.Warnings...) {
			fmt.Printf("  warning:          %s\n", w)
		}
		return nil
	}

	fmt.Println(string(encoded))
	return nil
}

func runAssets(args []string) error {
	if len(args) == 0 || args[0] != "list" {
		return fmt.Errorf("usage: prism assets list [--kind <kind>] [--workspace .] [--server http://localhost:8420]")
	}
	fs := flag.NewFlagSet("assets list", flag.ContinueOnError)
	kind := fs.String("kind", "", "Filter by asset kind (model, harness, prompt, context, toolset, net_profile, benchmark)")
	workspace := fs.String("workspace", ".", "Workspace directory to scan when --server is not provided")
	serverURL := fs.String("server", "", "Query a running prismd server instead of local workspace")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	var items []domain.Asset
	if *serverURL != "" {
		endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/assets"
		if *kind != "" {
			endpoint += "?kind=" + *kind
		}
		resp, err := http.Get(endpoint)
		if err != nil {
			return fmt.Errorf("request %s: %w", endpoint, err)
		}
		defer resp.Body.Close()
		var body struct {
			Items []domain.Asset `json:"items"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			return err
		}
		items = body.Items
	} else {
		assetMap, _, err := store.LoadWorkspaceResolver(*workspace)
		if err != nil {
			return err
		}
		for k, byID := range assetMap {
			if *kind != "" && k != *kind {
				continue
			}
			for _, a := range byID {
				items = append(items, *a)
			}
		}
		sort.Slice(items, func(i, j int) bool {
			if items[i].Kind != items[j].Kind {
				return items[i].Kind < items[j].Kind
			}
			return items[i].ID < items[j].ID
		})
	}

	if *jsonOut {
		b, _ := json.MarshalIndent(items, "", "  ")
		fmt.Println(string(b))
		return nil
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "KIND\tID\tNAME\tSHA256\tSOURCE")
	for _, a := range items {
		shortSHA := a.SHA256
		if len(shortSHA) > 12 {
			shortSHA = shortSHA[:12]
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", a.Kind, a.ID, a.Name, shortSHA, a.SourcePath)
	}
	return tw.Flush()
}

func runTasks(args []string) error {
	if len(args) < 2 || args[0] != "inspect" {
		return fmt.Errorf("usage: prism tasks inspect <task-dir>")
	}
	fs := flag.NewFlagSet("tasks inspect", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "Output full JSON manifest")
	if err := fs.Parse(args[2:]); err != nil {
		return err
	}
	taskDir := args[1]
	if strings.HasPrefix(taskDir, "-") && fs.NArg() > 0 {
		taskDir = fs.Arg(0)
	}

	ht, err := domain.LoadHarborTask(taskDir)
	if err != nil {
		return err
	}
	if *jsonOut {
		b, _ := json.MarshalIndent(ht, "", "  ")
		fmt.Println(string(b))
		return nil
	}

	fmt.Printf("Harbor Task: %s\n", ht.ID)
	fmt.Printf("  Name:            %s\n", ht.Name)
	fmt.Printf("  Version:         %s\n", ht.Version)
	fmt.Printf("  Description:     %s\n", ht.Description)
	fmt.Printf("  Tags:            %s\n", strings.Join(ht.Tags, ", "))
	fmt.Printf("  SHA256:          %s\n", ht.SHA256)
	fmt.Printf("  Environment:     %v\n", ht.HasEnvironment)
	fmt.Printf("  Tests:           %v\n", ht.HasTests)
	fmt.Printf("  Oracle Solution: %v\n", ht.HasOracleSolution)
	fmt.Printf("  Prism Config:    %v\n", len(ht.PrismConfig) > 0)
	fmt.Printf("  Files (%d):      %s\n", len(ht.Files), strings.Join(ht.Files, ", "))
	return nil
}

func runSubmitJob(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	filePath := fs.String("f", "", "Path to experiment.yaml")
	serverURL := fs.String("server", "http://localhost:8420", "prismd server URL")
	mode := fs.String("mode", "dry_run", "Execution mode (docker | dry_run)")
	if err := fs.Parse(args); err != nil {
		return err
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
	payload, _ := json.Marshal(map[string]any{
		"yaml": string(raw),
		"mode": modeVal,
	})
	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/jobs"
	resp, err := http.Post(endpoint, "application/json", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("submit to %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return fmt.Errorf("server returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		ID  string      `json:"id"`
		Job *domain.Job `json:"job"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		fmt.Println(string(body))
		return nil
	}
	fmt.Printf("Submitted job %s (%s) with %d trials (mode=%s)\n", out.ID, out.Job.Name, out.Job.TotalTrials, out.Job.Mode)
	fmt.Printf("Inspect:  %s/api/v1/jobs/%s\n", strings.TrimRight(*serverURL, "/"), out.ID)
	fmt.Printf("Ablation: %s/api/v1/jobs/%s/ablation\n", strings.TrimRight(*serverURL, "/"), out.ID)
	return nil
}

func runOracle(args []string) error {
	fs := flag.NewFlagSet("oracle", flag.ContinueOnError)
	workspace := fs.String("workspace", ".", "Workspace directory for resolving benchmark task IDs")
	jsonOut := fs.Bool("json", false, "Output raw JSON OracleResult")

	// Support flags both before and after positional <task-dir-or-id>
	var positional string
	var flagArgs []string
	for i := 0; i < len(args); i++ {
		if strings.HasPrefix(args[i], "-") {
			flagArgs = append(flagArgs, args[i])
			if (args[i] == "--workspace" || args[i] == "-workspace") && i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
		} else if positional == "" {
			positional = args[i]
		}
	}
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	if positional == "" && fs.NArg() > 0 {
		positional = fs.Arg(0)
	}
	if positional == "" {
		return fmt.Errorf("usage: prism oracle <task-dir-or-id> [--workspace .] [--json]")
	}

	taskDir := positional
	if _, err := os.Stat(filepath.Join(taskDir, "task.toml")); err != nil {
		// Look up by benchmark ID in workspace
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
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(b))
	} else {
		status := "FAIL"
		if res.Passed {
			status = "PASS"
		}
		fmt.Printf("Oracle [%s] %s (score=%.2f, solve_exit=%d, duration=%dms)\n",
			status, res.TaskID, res.Score, res.SolveExitCode, res.DurationMS)
		fmt.Printf("  image: %s\n", res.ImageTag)
		fmt.Printf("  dir:   %s\n", res.TaskDir)
		if res.Reward != nil && len(res.Reward.Breakdown) > 0 {
			b, _ := json.Marshal(res.Reward.Breakdown)
			fmt.Printf("  breakdown: %s\n", string(b))
		}
		if res.Reward != nil && res.Reward.VerifierOutput != "" {
			fmt.Printf("  verifier:  %s\n", res.Reward.VerifierOutput)
		}
	}
	if !res.Passed {
		return fmt.Errorf("oracle verification failed for %s (score=%.2f)", res.TaskID, res.Score)
	}
	return nil
}

func runCleanup(args []string) error {
	fs := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	jobID := fs.String("job", "", "Optional prismbench.job label filter")
	trialID := fs.String("trial", "", "Optional prismbench.trial label filter")
	if err := fs.Parse(args); err != nil {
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
	fmt.Printf("Reaped %d managed container(s) and %d managed network(s)\n",
		len(res.RemovedContainers), len(res.RemovedNetworks))
	return nil
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", ":8420", "HTTP listen address")
	dataDir := fs.String("data-dir", "./data", "Data directory for SQLite and run artifacts")
	workspace := fs.String("workspace", ".", "Workspace directory for adapters/ and examples/tasks/")
	webDist := fs.String("web-dist", "./web/dist", "Built WebUI static directory")
	stepDelayMS := fs.Int("dry-run-step-ms", 150, "Per-step simulated latency (ms) for dry_run runner")
	defaultRunnerMode := fs.String("default-runner", "dry_run", "Default trial runner mode (dry_run | docker)")
	gatewayImage := fs.String("gateway-image", runtime.DefaultGatewayImage, "Docker image for Model Gateway Sidecar")
	netDockImage := fs.String("netdock-image", runtime.DefaultNetDockImage, "Docker image for NetDock Egress Sidecar")
	toolDockBin := fs.String("tooldock-bin", "", "Optional path to ToolDock CLI binary")
	toolDockStack := fs.String("tooldock-stack", "", "Optional default tooldock.yaml stack path")
	if err := fs.Parse(args); err != nil {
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
	dryRunner := api.NewDryRunRunner(time.Duration(*stepDelayMS) * time.Millisecond)
	dockerRunner := runtime.NewDockerTrialRunner(runtime.DockerRunnerConfig{
		Store:         st,
		Artifacts:     art,
		DataDir:       *dataDir,
		WorkspaceDir:  *workspace,
		GatewayImage:  *gatewayImage,
		NetDockImage:  *netDockImage,
		ToolDockBin:   *toolDockBin,
		ToolDockStack: *toolDockStack,
	})

	defaultMode := strings.ToLower(strings.TrimSpace(*defaultRunnerMode))
	var defaultRunner api.TrialRunner = dryRunner
	if defaultMode == "docker" {
		defaultRunner = dockerRunner
	}
	sched := api.NewScheduler(st, art, bus, defaultRunner)
	sched.RegisterRunner("docker", dockerRunner)
	if defaultMode != "docker" {
		sched.RegisterRunner("dry_run", dryRunner)
	} else {
		sched.RegisterRunner("mock", dryRunner)
	}

	srv := api.NewServer(api.ServerConfig{
		Version:    cliVersion,
		WebDistDir: *webDist,
		Store:      st,
		Artifacts:  art,
		Scheduler:  sched,
		Bus:        bus,
		OracleRunner: func(ctx context.Context, taskDir string) (any, error) {
			return dockerRunner.BenchDock().RunOracle(ctx, taskDir)
		},
	})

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
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(ctx)
	sched.Wait()
	return nil
}
