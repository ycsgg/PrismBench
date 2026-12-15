package benchdock

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/docker"
)

const (
	DefaultFallbackImage      = "debian:bookworm-slim"
	DefaultVerifierTimeout    = 120 * time.Second
	DefaultSolveTimeout       = 300 * time.Second
	BenchPodModeExternal      = "external"
	BenchPodModeInjectHarness = "inject_harness"
)

// NoHarnessConfig captures optional `[no_harness]` settings in prism.toml for Direct LLM execution.
type NoHarnessConfig struct {
	OutputMode      string   // "raw" (default) | "code_block" | "multi_file"
	OutputPath      string   // default from [[deliverables.items]][0].path or "output.md"
	CodeLang        string   // preferred fenced block language when OutputMode == "code_block"
	IncludeFiles    []string // optional relative text files under environment/workspace/ to inline into prompt
	SystemPrompt    string   // optional task-level system prompt prefix
	Temperature     *float64 // optional sampling temperature override
	MaxOutputTokens int      // optional max output tokens override
}

// TaskHandle holds parsed Harbor metadata, resolved paths, and image tag for a benchmark task.
type TaskHandle struct {
	Task              *domain.HarborTask
	TaskDir           string
	ImageTag          string
	HasDockerfile     bool
	HasTestsScript    bool
	HasSolveScript    bool
	SupportsNoHarness bool
	NoHarness         NoHarnessConfig
	VerifierTimeout   time.Duration
	SolveTimeout      time.Duration
	BenchPodMode      string // "external" (Mode A default) | "inject_harness" (Mode B)
	BenchPodWorkDir   string // Working directory inside BenchPod (default "/workspace")
	TargetCmd         []string
	TargetPort        int
	ComposeFile       string
	AgentNetworks     []string
	ReadyTimeoutSec   int
	AllowPrivileged   bool
	StatefulTarget    bool
	GraderAllowPtrace bool
	Resources         domain.ResourceLimits
	EvaluationSpec    *domain.EvaluationSpec
	RuntimeSecrets    *domain.RuntimeSecretsSpec
}

// GradeOptions configures post-trial Isolated Grader execution.
type GradeOptions struct {
	JobID         string
	TrialID       string
	AttemptID     string
	NetworkName   string   // internal:true trial network (or empty -> --network none)
	ExtraNetworks []string // Optional compose internal networks attached BEFORE grader start
	WorkspaceDir  string
	VerifierDir   string
	Labels        map[string]string
	Resources     domain.ResourceLimits
	EvalSpec      *domain.EvaluationSpec
	ActiveSlices  []domain.TimeInterval
	Secrets       *domain.GeneratedSecrets
	SecretsFile   string
}

// OracleResult summarizes an end-to-end Harbor Oracle (`solution/solve.sh` + Isolated Grader) check.
type OracleResult struct {
	TaskID        string         `json:"task_id"`
	TaskDir       string         `json:"task_dir"`
	ImageTag      string         `json:"image_tag"`
	Passed        bool           `json:"passed"`
	Score         float64        `json:"score"`
	SolveExitCode int            `json:"solve_exit_code"`
	SolveOutput   string         `json:"solve_output,omitempty"`
	Reward        *domain.Reward `json:"reward"`
	DurationMS    int64          `json:"duration_ms"`
}

// Manager orchestrates Harbor task image builds, workspace seeding, target services,
// multi-container Compose stacks, Isolated Grader execution, and Oracle self-checks.
type Manager struct {
	docker       *docker.Client
	workspaceDir string
	buildMu      sync.Mutex
	buildLocks   map[string]*sync.Mutex
}

// NewManager creates a BenchDock Manager.
func NewManager(cli *docker.Client, workspaceDir string) *Manager {
	if cli == nil {
		cli = docker.NewClient()
	}
	return &Manager{
		docker:       cli,
		workspaceDir: workspaceDir,
		buildLocks:   make(map[string]*sync.Mutex),
	}
}

func (m *Manager) lockForBuildTag(tag string) *sync.Mutex {
	m.buildMu.Lock()
	defer m.buildMu.Unlock()
	if m.buildLocks == nil {
		m.buildLocks = make(map[string]*sync.Mutex)
	}
	mu, ok := m.buildLocks[tag]
	if !ok {
		mu = &sync.Mutex{}
		m.buildLocks[tag] = mu
	}
	return mu
}

// ResolveTask loads a Harbor task directory (absolute or relative to workspaceDir).
func (m *Manager) ResolveTask(taskDir string) (*TaskHandle, error) {
	if strings.TrimSpace(taskDir) == "" {
		return nil, fmt.Errorf("task directory is empty")
	}
	candidate := taskDir
	if !filepath.IsAbs(candidate) && m.workspaceDir != "" {
		if _, err := os.Stat(candidate); err != nil {
			joined := filepath.Join(m.workspaceDir, candidate)
			if _, jerr := os.Stat(joined); jerr == nil {
				candidate = joined
			}
		}
	}
	absDir, err := filepath.Abs(candidate)
	if err != nil {
		return nil, fmt.Errorf("resolve task dir %q: %w", taskDir, err)
	}

	ht, err := domain.LoadHarborTask(absDir)
	if err != nil {
		return nil, err
	}

	verifierTimeout := DefaultVerifierTimeout
	if ver, ok := ht.TaskConfig["verifier"].(map[string]any); ok {
		if sec := toInt(ver["timeout_sec"]); sec > 0 {
			verifierTimeout = time.Duration(sec) * time.Second
		}
	}
	solveTimeout := DefaultSolveTimeout
	if ag, ok := ht.TaskConfig["agent"].(map[string]any); ok {
		if sec := toInt(ag["timeout_sec"]); sec > 0 {
			solveTimeout = time.Duration(sec) * time.Second
		}
	}

	benchPodMode := BenchPodModeExternal
	benchPodWorkDir := "/workspace"
	var targetCmd []string
	targetPort := 0
	var composeFileRel string
	var agentNetworks []string
	readyTimeoutSec := 0
	statefulTarget := false
	graderAllowPtrace := false
	supportsNoHarness := false
	var noHarnessCfg NoHarnessConfig
	var taskRes domain.ResourceLimits
	if ht.PrismConfig != nil {
		if rt, ok := ht.PrismConfig["runtime"].(map[string]any); ok {
			if nr, ok := rt["needs_rootfs"].(bool); ok && nr {
				benchPodMode = BenchPodModeInjectHarness
			}
			if st, ok := rt["stateful_target"].(bool); ok && st {
				statefulTarget = true
			}
			if snh, ok := rt["supports_no_harness"].(bool); ok && snh {
				supportsNoHarness = true
			}
			if modeStr, ok := rt["mode"].(string); ok && strings.EqualFold(strings.TrimSpace(modeStr), BenchPodModeInjectHarness) {
				benchPodMode = BenchPodModeInjectHarness
			}
			if wd, ok := rt["workdir"].(string); ok && strings.TrimSpace(wd) != "" {
				benchPodWorkDir = strings.TrimSpace(wd)
			}
			if mem := toInt(rt["memory_mb"]); mem > 0 {
				taskRes.MemoryMB = mem
			}
			if cpus := toFloat(rt["cpus"]); cpus > 0 {
				taskRes.CPUs = cpus
			}
			if pids := toInt(rt["pids_limit"]); pids > 0 {
				taskRes.PidsLimit = pids
			}
		}
		if bp, ok := ht.PrismConfig["benchpod"].(map[string]any); ok {
			if nr, ok := bp["needs_rootfs"].(bool); ok && nr {
				benchPodMode = BenchPodModeInjectHarness
			}
			if modeStr, ok := bp["mode"].(string); ok && strings.TrimSpace(modeStr) != "" {
				switch strings.ToLower(strings.TrimSpace(modeStr)) {
				case BenchPodModeInjectHarness:
					benchPodMode = BenchPodModeInjectHarness
				default:
					benchPodMode = BenchPodModeExternal
				}
			}
			if wd, ok := bp["workdir"].(string); ok && strings.TrimSpace(wd) != "" {
				benchPodWorkDir = strings.TrimSpace(wd)
			}
			targetCmd = toStringSlice(bp["target_cmd"])
			targetPort = toInt(bp["target_port"])
			if cf, ok := bp["compose_file"].(string); ok {
				composeFileRel = strings.TrimSpace(cf)
			}
			agentNetworks = toStringSlice(bp["agent_networks"])
			if rtSec := toInt(bp["ready_timeout_sec"]); rtSec > 0 {
				readyTimeoutSec = rtSec
			}
		}
		if gr, ok := ht.PrismConfig["grader"].(map[string]any); ok {
			if v, ok := gr["allow_ptrace"].(bool); ok {
				graderAllowPtrace = v
			}
		}
		if nh, ok := ht.PrismConfig["no_harness"].(map[string]any); ok {
			if v, ok := nh["output_mode"].(string); ok {
				noHarnessCfg.OutputMode = strings.ToLower(strings.TrimSpace(v))
			}
			if v, ok := nh["output_path"].(string); ok {
				noHarnessCfg.OutputPath = strings.TrimSpace(v)
			}
			if v, ok := nh["code_lang"].(string); ok {
				noHarnessCfg.CodeLang = strings.ToLower(strings.TrimSpace(v))
			}
			noHarnessCfg.IncludeFiles = toStringSlice(nh["include_files"])
			if v, ok := nh["system_prompt"].(string); ok {
				noHarnessCfg.SystemPrompt = strings.TrimSpace(v)
			}
			if rawTemp, exists := nh["temperature"]; exists && rawTemp != nil {
				tf := toFloat(rawTemp)
				noHarnessCfg.Temperature = &tf
			}
			if mt := toInt(nh["max_output_tokens"]); mt > 0 {
				noHarnessCfg.MaxOutputTokens = mt
			}
		}
	}

	composeFile, err := findComposeFile(absDir, composeFileRel)
	if err != nil {
		return nil, err
	}
	runtimeSecrets, err := ht.RuntimeSecretsSpec()
	if err != nil {
		return nil, err
	}

	dockerfilePath := filepath.Join(absDir, "environment", "Dockerfile")
	testsScriptPath := filepath.Join(absDir, "tests", "test.sh")
	solveScriptPath := filepath.Join(absDir, "solution", "solve.sh")

	return &TaskHandle{
		Task:              ht,
		TaskDir:           absDir,
		HasDockerfile:     fileExists(dockerfilePath),
		HasTestsScript:    fileExists(testsScriptPath),
		HasSolveScript:    fileExists(solveScriptPath),
		SupportsNoHarness: supportsNoHarness,
		NoHarness:         noHarnessCfg,
		VerifierTimeout:   verifierTimeout,
		SolveTimeout:      solveTimeout,
		BenchPodMode:      benchPodMode,
		BenchPodWorkDir:   benchPodWorkDir,
		TargetCmd:         targetCmd,
		TargetPort:        targetPort,
		ComposeFile:       composeFile,
		AgentNetworks:     agentNetworks,
		ReadyTimeoutSec:   readyTimeoutSec,
		AllowPrivileged:   ht.AllowsPrivileged(),
		StatefulTarget:    statefulTarget,
		GraderAllowPtrace: graderAllowPtrace,
		Resources:         taskRes,
		EvaluationSpec:    ht.EvaluationSpec(),
		RuntimeSecrets:    runtimeSecrets,
	}, nil
}

// EnsureImage builds (or reuses cached) Docker image `prismbench/task-<id>:<shortHash>`
// from `<taskDir>/environment/Dockerfile`. Falls back to debian:bookworm-slim if no Dockerfile.
func (m *Manager) EnsureImage(ctx context.Context, handle *TaskHandle) (string, error) {
	if handle == nil {
		return "", fmt.Errorf("task handle is nil")
	}
	if !handle.HasDockerfile {
		handle.ImageTag = DefaultFallbackImage
		return handle.ImageTag, nil
	}

	envDir := filepath.Join(handle.TaskDir, "environment")
	envHash, err := hashDir(envDir)
	if err != nil {
		return "", fmt.Errorf("hash environment dir %q: %w", envDir, err)
	}
	tag := fmt.Sprintf("prismbench/task-%s:%s", sanitizeImageName(handle.Task.ID), envHash[:12])
	handle.ImageTag = tag

	if m.docker.ImageExists(ctx, tag) {
		return tag, nil
	}
	mu := m.lockForBuildTag(tag)
	mu.Lock()
	defer mu.Unlock()
	if m.docker.ImageExists(ctx, tag) {
		return tag, nil
	}

	// Cross-process OS file lock prevents simultaneous docker builds of the same task image
	// across sibling detached prism-shim processes.
	unlockFile, flockErr := acquireBuildFileLock(ctx, tag)
	if flockErr != nil {
		return "", fmt.Errorf("acquire build file lock for %q: %w", tag, flockErr)
	}
	defer unlockFile()

	if m.docker.ImageExists(ctx, tag) {
		return tag, nil
	}
	if err := m.docker.BuildImage(ctx, tag, envDir, filepath.Join(envDir, "Dockerfile")); err != nil {
		return "", err
	}
	return tag, nil
}

// SeedWorkspace copies initial `/workspace` files from the built task image into hostWorkspaceDir
// so the Harness sees exact initial task files while `tests/` and `solution/` are never present.
func (m *Manager) SeedWorkspace(ctx context.Context, imageTag, hostWorkspaceDir string) error {
	if imageTag == "" || imageTag == DefaultFallbackImage {
		return nil
	}
	absWS, err := filepath.Abs(hostWorkspaceDir)
	if err != nil {
		return fmt.Errorf("resolve workspace dir: %w", err)
	}
	if err := os.MkdirAll(absWS, 0o755); err != nil {
		return fmt.Errorf("mkdir workspace: %w", err)
	}
	_, stderr, _, err := m.docker.RunOneShot(ctx, docker.RunOptions{
		Image:      imageTag,
		Network:    "none",
		Entrypoint: []string{"sh"},
		Cmd:        []string{"-c", "cp -a /workspace/. /out/ 2>/dev/null || true"},
		Mounts: []docker.Mount{
			{HostPath: absWS, ContainerPath: "/out", ReadOnly: false},
		},
		Labels: map[string]string{
			docker.ManagedLabelKey: "true",
			"prismbench.role":      "workspace-seeder",
		},
	})
	if err != nil {
		return fmt.Errorf("seed workspace from %s: %w (%s)", imageTag, err, strings.TrimSpace(stderr))
	}
	return nil
}

// StartTarget optionally launches a live task target service container on the trial's
// internal network with alias `target` when `prism.toml` declares `[benchpod].target_cmd`.
func (m *Manager) StartTarget(
	ctx context.Context,
	handle *TaskHandle,
	networkName string,
	containerName string,
	labels map[string]string,
	extraEnv ...string,
) (bool, error) {
	if handle == nil || len(handle.TargetCmd) == 0 || handle.ImageTag == "" {
		return false, nil
	}
	targetLabels := cloneMap(labels)
	targetLabels[docker.ManagedLabelKey] = "true"
	targetLabels["prismbench.role"] = "bench-target"

	if _, err := m.docker.RunDetached(ctx, docker.RunOptions{
		Name:           containerName,
		Image:          handle.ImageTag,
		Network:        networkName,
		NetworkAliases: []string{"target"},
		WorkDir:        "/workspace",
		Cmd:            handle.TargetCmd,
		Env:            extraEnv,
		MemoryMB:       handle.Resources.MemoryMB,
		CPUs:           handle.Resources.CPUs,
		PidsLimit:      handle.Resources.PidsLimit,
		Labels:         targetLabels,
	}); err != nil {
		return false, fmt.Errorf("start benchmark target %q: %w", containerName, err)
	}
	return true, nil
}

// Grade executes the post-trial Isolated Grader (`tests/test.sh`) inside the task image.
// MUST be invoked only after the Harness container has exited and been removed so agents
// never gain access to `tests/`.
func (m *Manager) Grade(ctx context.Context, handle *TaskHandle, opts GradeOptions) (*domain.Reward, error) {
	if handle == nil {
		return nil, fmt.Errorf("task handle is nil")
	}
	if !handle.HasTestsScript {
		return nil, fmt.Errorf("task %q has no tests/test.sh", handle.Task.ID)
	}

	absWS, err := filepath.Abs(opts.WorkspaceDir)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace dir: %w", err)
	}
	absVer, err := filepath.Abs(opts.VerifierDir)
	if err != nil {
		return nil, fmt.Errorf("resolve verifier dir: %w", err)
	}
	if err := os.MkdirAll(absVer, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir verifier dir: %w", err)
	}

	image := handle.ImageTag
	if image == "" && handle.HasDockerfile {
		if ensured, ensureErr := m.EnsureImage(ctx, handle); ensureErr == nil && ensured != "" {
			image = ensured
		}
	}
	if image == "" {
		image = DefaultFallbackImage
	}

	netName := opts.NetworkName
	extraNets := append([]string(nil), opts.ExtraNetworks...)
	if netName == "" {
		if len(extraNets) > 0 {
			netName = extraNets[0]
			extraNets = extraNets[1:]
		} else {
			netName = "none"
		}
	}

	slugSource := opts.AttemptID
	if strings.TrimSpace(slugSource) == "" {
		slugSource = opts.TrialID
	}
	slug := sanitizeImageName(slugSource)
	if slug == "" {
		slug = strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	}
	graderName := fmt.Sprintf("prism-%s-grader", slug)

	labels := cloneMap(opts.Labels)
	labels[docker.ManagedLabelKey] = "true"
	labels["prismbench.role"] = "isolated-grader"
	if opts.JobID != "" {
		labels["prismbench.job"] = opts.JobID
	}
	if opts.TrialID != "" {
		labels["prismbench.trial"] = opts.TrialID
	}
	if opts.AttemptID != "" {
		labels["prismbench.attempt"] = opts.AttemptID
	}

	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = m.docker.RemoveContainer(cleanCtx, graderName, true)
	}()

	timeout := handle.VerifierTimeout
	if timeout <= 0 {
		timeout = DefaultVerifierTimeout
	}
	gradeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var graderExtraArgs []string
	if handle.GraderAllowPtrace {
		graderExtraArgs = []string{"--cap-add=SYS_PTRACE", "--security-opt", "seccomp=unconfined"}
	}

	graderMounts := []docker.Mount{
		{HostPath: absWS, ContainerPath: "/workspace", ReadOnly: false},
		{HostPath: filepath.Join(handle.TaskDir, "tests"), ContainerPath: "/tests", ReadOnly: true},
		{HostPath: absVer, ContainerPath: "/logs/verifier", ReadOnly: false},
	}
	var graderEnv []string
	if opts.Secrets != nil {
		graderEnv = append(graderEnv, opts.Secrets.GraderEnv()...)
	}
	if strings.TrimSpace(opts.SecretsFile) != "" {
		if absSec, absErr := filepath.Abs(opts.SecretsFile); absErr == nil {
			graderMounts = append(graderMounts, docker.Mount{
				HostPath:      absSec,
				ContainerPath: "/run/prism-secrets/secrets.json",
				ReadOnly:      true,
			})
			graderEnv = append(graderEnv, "PRISM_SECRETS_FILE=/run/prism-secrets/secrets.json")
		}
	}

	if _, err := m.docker.RunDetached(gradeCtx, docker.RunOptions{
		Name:          graderName,
		Image:         image,
		Network:       netName,
		ExtraNetworks: extraNets,
		WorkDir:       "/workspace",
		Entrypoint:    []string{"sh"},
		Cmd:           []string{"/tests/test.sh"},
		Env:           graderEnv,
		MemoryMB:      opts.Resources.MemoryMB,
		CPUs:          opts.Resources.CPUs,
		PidsLimit:     opts.Resources.PidsLimit,
		ExtraArgs:     graderExtraArgs,
		Mounts:        graderMounts,
		Labels:        labels,
	}); err != nil {
		return nil, fmt.Errorf("start isolated grader: %w", err)
	}

	exitCode, waitErr := m.docker.WaitContainer(gradeCtx, graderName)
	timedOut := gradeCtx.Err() == context.DeadlineExceeded

	logCtx, logCancel := context.WithTimeout(context.Background(), 5*time.Second)
	graderLogs, _ := m.docker.Logs(logCtx, graderName)
	logCancel()

	if timedOut {
		return &domain.Reward{
			Passed:         false,
			Score:          0.0,
			Status:         "timeout",
			VerifierOutput: fmt.Sprintf("isolated grader timed out after %s\n%s", timeout, strings.TrimSpace(graderLogs)),
			GradedAt:       time.Now().UTC(),
			Extra:          map[string]any{"grader": "harbor_isolated", "timed_out": true},
		}, nil
	}
	if waitErr != nil && exitCode < 0 {
		return nil, fmt.Errorf("isolated grader wait failed: %w", waitErr)
	}

	evalSpec := opts.EvalSpec
	if evalSpec == nil && handle.Task != nil {
		evalSpec = handle.Task.EvaluationSpec()
	}
	reward := ParseRewardWithSpec(absVer, exitCode, graderLogs, evalSpec, opts.ActiveSlices)
	return reward, nil
}

// CommitAndGrade implements Mode B (`inject_harness`) isolated grading for tasks where
// edits occur anywhere inside the BenchPod rootfs (e.g. `/app/service/`, `/etc/...`).
// It stops & commits the BenchPod container into a temporary snapshot image, immediately
// removes the BenchPod container, runs the Isolated Grader (`tests/test.sh` mounted `:ro`)
// on that committed snapshot, and removes the temporary image in `defer`.
func (m *Manager) CommitAndGrade(
	ctx context.Context,
	handle *TaskHandle,
	containerName string,
	opts GradeOptions,
) (*domain.Reward, error) {
	if handle == nil {
		return nil, fmt.Errorf("task handle is nil")
	}
	slugSource := opts.AttemptID
	if strings.TrimSpace(slugSource) == "" {
		slugSource = opts.TrialID
	}
	slug := sanitizeImageName(slugSource)
	if slug == "" {
		slug = strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	}
	tmpTag := fmt.Sprintf("prismbench/trial-state-%s:tmp", slug)

	// Ensure container is stopped cleanly before committing
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = m.docker.StopContainer(stopCtx, containerName, 2)
	stopCancel()

	if err := m.docker.CommitContainer(ctx, containerName, tmpTag); err != nil {
		_ = m.docker.RemoveContainer(context.Background(), containerName, true)
		return nil, fmt.Errorf("commit benchpod container %q: %w", containerName, err)
	}
	// Remove the BenchPod container immediately after commit so only the Isolated Grader runs next.
	_ = m.docker.RemoveContainer(context.Background(), containerName, true)

	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = m.docker.RemoveImage(cleanCtx, tmpTag, true)
	}()

	snapshotHandle := *handle
	snapshotHandle.ImageTag = tmpTag
	return m.Grade(ctx, &snapshotHandle, opts)
}

// RunOracle validates task solvability end-to-end by seeding a clean workspace from the
// task image, running `solution/solve.sh` inside the task container, and grading with
// the Isolated Grader (`tests/test.sh`).
func (m *Manager) RunOracle(ctx context.Context, taskDir string) (*OracleResult, error) {
	start := time.Now()
	handle, err := m.ResolveTask(taskDir)
	if err != nil {
		return nil, err
	}
	if !handle.HasSolveScript {
		return nil, fmt.Errorf("task %q has no solution/solve.sh for oracle verification", handle.Task.ID)
	}
	if !handle.HasTestsScript {
		return nil, fmt.Errorf("task %q has no tests/test.sh for oracle grading", handle.Task.ID)
	}

	imageTag, err := m.EnsureImage(ctx, handle)
	if err != nil {
		return nil, fmt.Errorf("ensure task image: %w", err)
	}

	// Create oracle temp dirs under a disk-backed workspace directory when available
	// (avoiding RAM-backed /tmp tmpfs on Linux containers).
	oracleBaseDir := ""
	if strings.TrimSpace(m.workspaceDir) != "" {
		base := filepath.Join(m.workspaceDir, "data", ".oracle-tmp")
		if absBase, absErr := filepath.Abs(base); absErr == nil {
			base = absBase
		}
		oracleBaseDir = base
		if err := os.MkdirAll(oracleBaseDir, 0o755); err != nil {
			return nil, fmt.Errorf("mkdir oracle temp base %q: %w", oracleBaseDir, err)
		}
	}
	tmpDir, err := os.MkdirTemp(oracleBaseDir, "prism-oracle-*")
	if err != nil {
		return nil, fmt.Errorf("create oracle temp dir: %w", err)
	}
	defer m.removeOracleTempDir(tmpDir, imageTag)

	workspaceDir := filepath.Join(tmpDir, "workspace")
	verifierDir := filepath.Join(tmpDir, "verifier")
	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(verifierDir, 0o755); err != nil {
		return nil, err
	}

	if err := m.SeedWorkspace(ctx, imageTag, workspaceDir); err != nil {
		return nil, err
	}

	runShort := strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	oracleTrialID := fmt.Sprintf("oracle-%s-%s", sanitizeImageName(handle.Task.ID), runShort)
	netName := fmt.Sprintf("prism-%s-net", sanitizeImageName(oracleTrialID))
	solveName := fmt.Sprintf("prism-%s-solve", sanitizeImageName(oracleTrialID))
	targetName := fmt.Sprintf("prism-%s-target", sanitizeImageName(oracleTrialID))

	labels := map[string]string{
		docker.ManagedLabelKey: "true",
		"prismbench.role":      "oracle",
		"prismbench.task":      handle.Task.ID,
		"prismbench.trial":     oracleTrialID,
	}

	if err := m.docker.CreateInternalNetwork(ctx, netName, labels); err != nil {
		return nil, err
	}
	targetStarted := false
	var composeStack *ComposeStack
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = m.docker.RemoveContainer(cleanCtx, solveName, true)
		if targetStarted {
			_ = m.docker.RemoveContainer(cleanCtx, targetName, true)
		}
		if composeStack != nil {
			_ = m.StopCompose(cleanCtx, composeStack)
		}
		_ = m.docker.RemoveNetwork(cleanCtx, netName)
	}()

	var oracleSecrets *domain.GeneratedSecrets
	var oracleSecretsFile string
	var oracleSecretsMountSvcs []string
	if handle.RuntimeSecrets != nil {
		oracleSecretsFile = filepath.Join(tmpDir, "secrets.json")
		oracleSecrets, err = domain.LoadOrGenerateSecrets(oracleSecretsFile, handle.RuntimeSecrets)
		if err != nil {
			return nil, fmt.Errorf("generate oracle runtime secrets: %w", err)
		}
		oracleSecretsMountSvcs = handle.RuntimeSecrets.MountServices
	}

	var observerSvc, observerDir string
	if handle.ComposeFile != "" {
		if handle.EvaluationSpec != nil && handle.EvaluationSpec.LiveObserver != nil {
			observerSvc = strings.TrimSpace(handle.EvaluationSpec.LiveObserver.Service)
		}
		if observerSvc != "" {
			observerDir = filepath.Join(tmpDir, "observer")
			if err := os.MkdirAll(observerDir, 0o777); err != nil {
				return nil, fmt.Errorf("create oracle observer dir: %w", err)
			}
			_ = os.Chmod(observerDir, 0o777)
		}
		composeStack, err = m.StartCompose(ctx, handle, ComposeOptions{
			ProjectName:          fmt.Sprintf("prism-%s-bench", sanitizeImageName(oracleTrialID)),
			TrialDir:             tmpDir,
			Labels:               labels,
			Resources:            handle.Resources,
			ReadyTimeoutSec:      handle.ReadyTimeoutSec,
			ObserverService:      observerSvc,
			ObserverDir:          observerDir,
			Secrets:              oracleSecrets,
			SecretsFile:          oracleSecretsFile,
			SecretsMountServices: oracleSecretsMountSvcs,
		})
		if err != nil {
			return nil, fmt.Errorf("start compose stack: %w", err)
		}
	} else {
		var targetEnv []string
		if oracleSecrets != nil {
			targetEnv = oracleSecrets.GraderEnv()
		}
		targetStarted, err = m.StartTarget(ctx, handle, netName, targetName, labels, targetEnv...)
		if err != nil {
			return nil, err
		}
	}

	// Execute solution/solve.sh inside isolated task container (no tests/ mounted!)
	solveCtx, solveCancel := context.WithTimeout(ctx, handle.SolveTimeout)
	defer solveCancel()

	workDir := handle.BenchPodWorkDir
	if workDir == "" {
		workDir = "/workspace"
	}

	solveLabels := cloneMap(labels)
	solveLabels["prismbench.role"] = "oracle-solve"
	solveMounts := []docker.Mount{
		{HostPath: workspaceDir, ContainerPath: "/workspace", ReadOnly: false},
		{HostPath: filepath.Join(handle.TaskDir, "solution"), ContainerPath: "/solution", ReadOnly: true},
	}
	var solveExtraNets []string
	var solveEnv []string
	if composeStack != nil {
		solveExtraNets = composeStack.AgentNetworks
		solveEnv = append(solveEnv, composeStack.MainEnv...)
		solveMounts = append(solveMounts, composeStack.MainMounts...)
	}
	if _, err := m.docker.RunDetached(solveCtx, docker.RunOptions{
		Name:          solveName,
		Image:         imageTag,
		Network:       netName,
		ExtraNetworks: solveExtraNets,
		WorkDir:       workDir,
		Entrypoint:    []string{"sh"},
		Cmd:           []string{"/solution/solve.sh"},
		Env:           solveEnv,
		Mounts:        solveMounts,
		Labels:        solveLabels,
	}); err != nil {
		return nil, fmt.Errorf("start oracle solve container: %w", err)
	}

	solveExit, solveWaitErr := m.docker.WaitContainer(solveCtx, solveName)
	logCtx, logCancel := context.WithTimeout(context.Background(), 5*time.Second)
	solveLogs, _ := m.docker.Logs(logCtx, solveName)
	logCancel()

	if solveWaitErr != nil && solveExit < 0 {
		_ = m.docker.RemoveContainer(context.Background(), solveName, true)
		return nil, fmt.Errorf("oracle solve wait failed: %w", solveWaitErr)
	}

	var graderExtraNets []string
	if composeStack != nil {
		graderExtraNets = composeStack.GraderNetworks
	}
	gradeOpts := GradeOptions{
		TrialID:       oracleTrialID,
		NetworkName:   netName,
		ExtraNetworks: graderExtraNets,
		WorkspaceDir:  workspaceDir,
		VerifierDir:   verifierDir,
		Labels:        labels,
		Resources:     handle.Resources,
		Secrets:       oracleSecrets,
		SecretsFile:   oracleSecretsFile,
	}

	var reward *domain.Reward
	if handle.BenchPodMode == BenchPodModeInjectHarness {
		// Mode B: commit rootfs edits (e.g. /app/service/...) into temp image, then run Isolated Grader!
		reward, err = m.CommitAndGrade(ctx, handle, solveName, gradeOpts)
	} else {
		// Mode A: remove solve container immediately, grade from base task image + /workspace
		_ = m.docker.RemoveContainer(context.Background(), solveName, true)
		reward, err = m.Grade(ctx, handle, gradeOpts)
	}
	if err != nil {
		return nil, fmt.Errorf("oracle grading failed: %w", err)
	}
	if observerSvc != "" && observerDir != "" {
		obsFile := filepath.Join(observerDir, "milestones.json")
		rawObs, obsErr := os.ReadFile(obsFile)
		if obsErr != nil {
			return nil, fmt.Errorf("live_observer service %q did not produce %s: %w", observerSvc, obsFile, obsErr)
		}
		var wrapped struct {
			Milestones []domain.MilestoneResult `json:"milestones"`
		}
		var plain []domain.MilestoneResult
		if json.Unmarshal(rawObs, &wrapped) != nil && json.Unmarshal(rawObs, &plain) != nil {
			return nil, fmt.Errorf("live_observer service %q produced invalid JSON in milestones.json", observerSvc)
		}
	}

	return &OracleResult{
		TaskID:        handle.Task.ID,
		TaskDir:       handle.TaskDir,
		ImageTag:      imageTag,
		Passed:        reward.Passed || reward.Status == "evaluated",
		Score:         reward.Score,
		SolveExitCode: solveExit,
		SolveOutput:   strings.TrimSpace(solveLogs),
		Reward:        reward,
		DurationMS:    time.Since(start).Milliseconds(),
	}, nil
}

// removeOracleTempDir deletes an oracle scratch directory, falling back to a one-shot
// root container `rm -rf` if host os.RemoveAll fails (e.g. root-owned files written by Docker).
func (m *Manager) removeOracleTempDir(tmpDir, imageTag string) {
	if strings.TrimSpace(tmpDir) == "" {
		return
	}
	if err := os.RemoveAll(tmpDir); err == nil {
		return
	}
	absTmp, err := filepath.Abs(tmpDir)
	if err != nil || m.docker == nil {
		return
	}
	cleanImg := strings.TrimSpace(imageTag)
	if cleanImg == "" {
		cleanImg = DefaultFallbackImage
	}
	cleanCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _, _, _ = m.docker.RunOneShot(cleanCtx, docker.RunOptions{
		Image:      cleanImg,
		Network:    "none",
		Entrypoint: []string{"sh"},
		Cmd:        []string{"-c", "rm -rf /cleanup/* /cleanup/.[!.]* /cleanup/..?* 2>/dev/null || true"},
		Mounts: []docker.Mount{
			{HostPath: absTmp, ContainerPath: "/cleanup", ReadOnly: false},
		},
		Labels: map[string]string{
			docker.ManagedLabelKey: "true",
			"prismbench.role":      "oracle-cleanup",
		},
	})
	_ = os.RemoveAll(tmpDir)
}

// ParseReward reads `/logs/verifier/reward.json` (preferred) or `/logs/verifier/reward.txt`
// (Harbor numeric reward), falling back cleanly to the verifier script's exit code.
func ParseReward(verifierDir string, exitCode int, logs string) *domain.Reward {
	return ParseRewardWithSpec(verifierDir, exitCode, logs, nil, nil)
}

// ParseRewardWithSpec reads `/logs/verifier/reward.json` (v1 or v2 with metrics & milestones)
// or `/logs/verifier/reward.txt`, applies optional EvaluationSpec metadata/gates/thresholds,
// projects milestone wall-clock timestamps across ActiveSlices, and falls back to exit code.
func ParseRewardWithSpec(
	verifierDir string,
	exitCode int,
	logs string,
	evalSpec *domain.EvaluationSpec,
	activeSlices []domain.TimeInterval,
) *domain.Reward {
	now := time.Now().UTC()
	trimmedLogs := strings.TrimSpace(logs)
	if len(trimmedLogs) > 8192 {
		trimmedLogs = trimmedLogs[:8192] + "...(truncated)"
	}

	// 1. Prefer reward.json
	jsonPath := filepath.Join(verifierDir, "reward.json")
	if raw, err := os.ReadFile(jsonPath); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		var rawMap map[string]any
		var rw domain.Reward
		if json.Unmarshal(raw, &rw) == nil && json.Unmarshal(raw, &rawMap) == nil {
			_, hasPassed := rawMap["passed"]
			_, hasScore := rawMap["score"]
			_, hasReward := rawMap["reward"]
			_, hasStatus := rawMap["status"]

			if !hasScore {
				if rVal, ok := rawMap["reward"].(float64); ok && rw.Score == 0 {
					rw.Score = rVal
				}
			}

			// Project wall-clock milestone timestamps into active elapsed milliseconds.
			if len(rw.Milestones) > 0 {
				domain.ProjectMilestoneTimestamps(rw.Milestones, activeSlices)
			}

			// Apply evalSpec metadata defaults & evaluator tag to parsed metrics.
			if len(rw.Metrics) > 0 {
				enriched := make(map[string]domain.MetricValue, len(rw.Metrics))
				for k, mv := range rw.Metrics {
					if mv.EvaluatorID == "" {
						mv.EvaluatorID = "harbor_script"
					}
					if evalSpec != nil && len(evalSpec.Metrics) > 0 {
						if ms, ok := evalSpec.Metrics[k]; ok {
							mv = domain.ApplyMetricSpecDefaults(mv, &ms)
						}
					} else {
						mv = domain.ApplyMetricSpecDefaults(mv, nil)
					}
					enriched[k] = mv
				}
				rw.Metrics = enriched
			}

			// Determine primary metric.
			if strings.TrimSpace(rw.PrimaryMetric) == "" {
				if evalSpec != nil && strings.TrimSpace(evalSpec.PrimaryMetric) != "" {
					rw.PrimaryMetric = strings.TrimSpace(evalSpec.PrimaryMetric)
				} else if len(rw.Metrics) > 0 {
					keys := make([]string, 0, len(rw.Metrics))
					for k := range rw.Metrics {
						keys = append(keys, k)
					}
					sort.Strings(keys)
					for _, k := range keys {
						mv := rw.Metrics[k]
						if !mv.IsGate && mv.Number != nil {
							rw.PrimaryMetric = k
							break
						}
					}
				}
			}

			// Populate Breakdown for legacy compatibility from numeric metrics.
			if len(rw.Metrics) > 0 {
				if rw.Breakdown == nil {
					rw.Breakdown = map[string]float64{}
				}
				for k, mv := range rw.Metrics {
					if mv.Number != nil {
						if _, exists := rw.Breakdown[k]; !exists {
							rw.Breakdown[k] = *mv.Number
						}
					}
				}
				if len(rw.Breakdown) == 0 {
					rw.Breakdown = nil
				}
			}

			hasStructured := len(rw.Metrics) > 0 || len(rw.Milestones) > 0

			if hasStatus && strings.TrimSpace(rw.Status) != "" {
				rw.Status = strings.ToLower(strings.TrimSpace(rw.Status))
				if !hasPassed {
					rw.Passed = rw.Status == "pass"
				}
			} else if !hasPassed && hasStructured {
				gateKeys := map[string]bool{}
				for k, mv := range rw.Metrics {
					if mv.IsGate {
						gateKeys[k] = true
					}
				}
				if evalSpec != nil {
					for k, ms := range evalSpec.Metrics {
						if ms.IsGate {
							gateKeys[k] = true
						}
					}
				}
				hasGates := len(gateKeys) > 0
				gateValid := true
				for gk := range gateKeys {
					mv, ok := rw.Metrics[gk]
					if !ok || mv.Bool == nil || !*mv.Bool {
						gateValid = false
						break
					}
				}

				switch {
				case hasGates && !gateValid:
					rw.Status = "fail"
					rw.Passed = false
				case evalSpec != nil && rw.PrimaryMetric != "" && evalSpec.Metrics[rw.PrimaryMetric].PassThreshold != nil && rw.Metrics[rw.PrimaryMetric].Number != nil:
					ms := evalSpec.Metrics[rw.PrimaryMetric]
					mv := rw.Metrics[rw.PrimaryMetric]
					dir := mv.Direction
					if dir == "" {
						dir = ms.Direction
					}
					if strings.EqualFold(dir, "lower") {
						rw.Passed = *mv.Number <= *ms.PassThreshold
					} else {
						rw.Passed = *mv.Number >= *ms.PassThreshold
					}
					if rw.Passed {
						rw.Status = "pass"
					} else {
						rw.Status = "fail"
					}
				default:
					hasNonGate := len(rw.Milestones) > 0
					for _, mv := range rw.Metrics {
						if !mv.IsGate {
							hasNonGate = true
							break
						}
					}
					if !hasNonGate && hasGates && gateValid {
						rw.Status = "pass"
						rw.Passed = true
					} else {
						rw.Status = "evaluated"
						rw.Passed = false
					}
				}
			} else {
				if !hasPassed {
					rw.Passed = rw.Score >= 1.0
				}
				if rw.Status == "" {
					if rw.Passed {
						rw.Status = "pass"
					} else {
						rw.Status = "fail"
					}
				}
			}

			// Enforce derived compat mirror Passed == (Status == "pass") for canonical statuses.
			switch rw.Status {
			case "pass":
				rw.Passed = true
			case "fail", "evaluated", "pending_evaluation", "timeout":
				rw.Passed = false
			}

			// Derive Score when not explicitly provided in reward.json.
			if !hasScore && !hasReward {
				if rw.PrimaryMetric != "" {
					if mv, ok := rw.Metrics[rw.PrimaryMetric]; ok && mv.Number != nil {
						rw.Score = *mv.Number
					}
				}
				if rw.Score == 0 && len(rw.Milestones) > 0 {
					valSum := 0.0
					anyVal := false
					achievedCnt := 0
					for _, m := range rw.Milestones {
						if m.Value != nil {
							anyVal = true
							if m.Achieved {
								valSum += *m.Value
							}
						}
						if m.Achieved {
							achievedCnt++
						}
					}
					if anyVal {
						rw.Score = valSum
					} else {
						rw.Score = float64(achievedCnt) / float64(len(rw.Milestones))
					}
				} else if rw.Score == 0 && rw.Status == "pass" {
					rw.Score = 1.0
				}
			}

			if rw.VerifierOutput == "" {
				rw.VerifierOutput = trimmedLogs
			}
			rw.GradedAt = now
			if rw.Extra == nil {
				rw.Extra = map[string]any{}
			}
			rw.Extra["grader"] = "harbor_isolated"
			rw.Extra["source"] = "reward.json"
			rw.Extra["exit_code"] = exitCode
			return &rw
		}
	}

	// 2. Fallback to Harbor reward.txt (float e.g. "1", "1.0", "0.5", "0")
	txtPath := filepath.Join(verifierDir, "reward.txt")
	if raw, err := os.ReadFile(txtPath); err == nil {
		txt := strings.TrimSpace(string(raw))
		if score, perr := strconv.ParseFloat(txt, 64); perr == nil {
			if evalSpec != nil && isNonBinaryNumericSpec(evalSpec) {
				pm := strings.TrimSpace(evalSpec.PrimaryMetric)
				ms := evalSpec.Metrics[pm]
				mv := domain.ApplyMetricSpecDefaults(domain.NumberMetric(score), &ms)
				mv.EvaluatorID = "harbor_script"
				return &domain.Reward{
					Passed:         false,
					Score:          score,
					Status:         "evaluated",
					PrimaryMetric:  pm,
					Metrics:        map[string]domain.MetricValue{pm: mv},
					Breakdown:      map[string]float64{pm: score},
					VerifierOutput: trimmedLogs,
					GradedAt:       now,
					Extra: map[string]any{
						"grader":    "harbor_isolated",
						"source":    "reward.txt",
						"exit_code": exitCode,
					},
				}
			}
			passed := score >= 1.0
			status := "fail"
			if passed {
				status = "pass"
			}
			return &domain.Reward{
				Passed:         passed,
				Score:          score,
				Status:         status,
				VerifierOutput: trimmedLogs,
				GradedAt:       now,
				Extra: map[string]any{
					"grader":    "harbor_isolated",
					"source":    "reward.txt",
					"exit_code": exitCode,
				},
			}
		}
	}

	// 3. Final fallback: exit code (0 -> pass/1.0)
	passed := exitCode == 0
	score := 0.0
	status := "fail"
	if passed {
		score = 1.0
		status = "pass"
	}
	if trimmedLogs == "" {
		trimmedLogs = fmt.Sprintf("tests/test.sh exited with code %d", exitCode)
	}
	return &domain.Reward{
		Passed:         passed,
		Score:          score,
		Status:         status,
		VerifierOutput: trimmedLogs,
		GradedAt:       now,
		Extra: map[string]any{
			"grader":    "harbor_isolated",
			"source":    "exit_code",
			"exit_code": exitCode,
		},
	}
}

func isNonBinaryNumericSpec(evalSpec *domain.EvaluationSpec) bool {
	if evalSpec == nil || strings.TrimSpace(evalSpec.PrimaryMetric) == "" {
		return false
	}
	for _, ms := range evalSpec.Metrics {
		if ms.IsGate {
			return false
		}
	}
	ms, ok := evalSpec.Metrics[strings.TrimSpace(evalSpec.PrimaryMetric)]
	if !ok {
		return false
	}
	return ms.Kind == "number" && ms.PassThreshold == nil
}

func hashDir(root string) (string, error) {
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	var b strings.Builder
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		b.WriteString(rel)
		b.WriteByte(':')
		b.WriteString(domain.SHA256Hex(data))
		b.WriteByte('\n')
	}
	return domain.SHA256Hex([]byte(b.String())), nil
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func sanitizeImageName(s string) string {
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
		return "task"
	}
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	default:
		return 0
	}
}

func toStringSlice(v any) []string {
	switch s := v.(type) {
	case []string:
		return s
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
		return out
	default:
		return nil
	}
}

func cloneMap(m map[string]string) map[string]string {
	cp := make(map[string]string, len(m)+2)
	for k, v := range m {
		cp[k] = v
	}
	return cp
}
