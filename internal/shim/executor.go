package shim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/docker"
)

const (
	DefaultStartupGrace   = 10 * time.Second
	DefaultStatusTimeout  = 2 * time.Second
	DefaultControlTimeout = 2 * time.Second
)

// ShimExecutorConfig configures ShimExecutor.
type ShimExecutorConfig struct {
	DataDir           string
	ShimBin           string
	Docker            *docker.Client
	DisableDockerReap bool
	StartupGrace      time.Duration
	StatusTimeout     time.Duration
	ControlTimeout    time.Duration
}

// ShimExecutor implements AttemptExecutor by spawning a detached per-attempt `prism-shim`
// supervisor process (Setsid: true) and communicating with it over a short Unix Domain Socket.
type ShimExecutor struct {
	cfg            ShimExecutorConfig
	docker         *docker.Client
	startupGrace   time.Duration
	statusTimeout  time.Duration
	controlTimeout time.Duration
}

// NewShimExecutor constructs a ShimExecutor.
func NewShimExecutor(cfg ShimExecutorConfig) *ShimExecutor {
	grace := cfg.StartupGrace
	if grace <= 0 {
		grace = DefaultStartupGrace
	}
	statusTimeout := cfg.StatusTimeout
	if statusTimeout <= 0 {
		statusTimeout = DefaultStatusTimeout
	}
	controlTimeout := cfg.ControlTimeout
	if controlTimeout <= 0 {
		controlTimeout = DefaultControlTimeout
	}
	cli := cfg.Docker
	if cli == nil && !cfg.DisableDockerReap {
		cli = docker.NewClient()
	}
	return &ShimExecutor{
		cfg:            cfg,
		docker:         cli,
		startupGrace:   grace,
		statusTimeout:  statusTimeout,
		controlTimeout: controlTimeout,
	}
}

// ResolveShimBinary locates the `prism-shim` executable using deterministic precedence:
// 1. explicit path argument
// 2. PRISM_SHIM_BIN environment variable
// 3. sibling of os.Executable()
// 4. exec.LookPath("prism-shim")
func ResolveShimBinary(explicit string) (string, error) {
	checkCandidate := func(path string) (string, bool) {
		p := strings.TrimSpace(path)
		if p == "" {
			return "", false
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", false
		}
		info, err := os.Stat(abs)
		if err != nil || info.IsDir() {
			return "", false
		}
		if info.Mode()&0o111 == 0 {
			return "", false
		}
		return abs, true
	}

	if explicit != "" {
		if p, ok := checkCandidate(explicit); ok {
			return p, nil
		}
		return "", fmt.Errorf("%w: configured path %q is not an executable file", ErrShimBinaryNotFound, explicit)
	}
	if envBin := strings.TrimSpace(os.Getenv("PRISM_SHIM_BIN")); envBin != "" {
		if p, ok := checkCandidate(envBin); ok {
			return p, nil
		}
		return "", fmt.Errorf("%w: PRISM_SHIM_BIN=%q is not an executable file", ErrShimBinaryNotFound, envBin)
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		sibling := filepath.Join(filepath.Dir(exe), "prism-shim")
		if p, ok := checkCandidate(sibling); ok {
			return p, nil
		}
	}
	if found, err := exec.LookPath("prism-shim"); err == nil {
		if p, ok := checkCandidate(found); ok {
			return p, nil
		}
	}
	return "", fmt.Errorf("%w: build it with `go build -o bin/prism-shim ./cmd/prism-shim` or set PRISM_SHIM_BIN", ErrShimBinaryNotFound)
}

// Start writes <attemptDir>/spec.json, unlinks any stale socket, and spawns a detached
// `prism-shim` process (Setsid: true) whose stdout/stderr log to <attemptDir>/shim.log.
func (e *ShimExecutor) Start(_ context.Context, spec AttemptSpec) (AttemptHandle, error) {
	if strings.TrimSpace(spec.AttemptID) == "" {
		return AttemptHandle{}, fmt.Errorf("attempt_id is required")
	}
	if strings.TrimSpace(spec.AttemptDir) == "" {
		return AttemptHandle{}, fmt.Errorf("attempt_dir is required")
	}

	shimBin, err := ResolveShimBinary(e.cfg.ShimBin)
	if err != nil {
		return AttemptHandle{}, err
	}

	spec.ResolvePaths()
	if err := os.MkdirAll(spec.AttemptDir, 0o755); err != nil {
		return AttemptHandle{}, fmt.Errorf("mkdir attempt dir %q: %w", spec.AttemptDir, err)
	}

	if strings.TrimSpace(spec.SockPath) == "" {
		spec.SockPath = SocketPath(e.cfg.DataDir, spec.AttemptID)
	}
	if err := os.MkdirAll(filepath.Dir(spec.SockPath), 0o700); err != nil {
		return AttemptHandle{}, fmt.Errorf("mkdir socket dir: %w", err)
	}
	// Always unlink any stale socket before spawn so a dead slice's socket can never answer.
	_ = os.Remove(spec.SockPath)

	specPath := filepath.Join(spec.AttemptDir, "spec.json")
	if err := WriteSpecFile(specPath, spec); err != nil {
		return AttemptHandle{}, fmt.Errorf("write spec.json: %w", err)
	}

	logPath := filepath.Join(spec.AttemptDir, "shim.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return AttemptHandle{}, fmt.Errorf("open shim.log: %w", err)
	}

	// Do NOT use exec.CommandContext: prism-shim MUST survive prismd shutdown/restart.
	cmd := exec.Command(shimBin, "--spec", specPath)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	startErr := cmd.Start()
	_ = logFile.Close()
	if startErr != nil {
		return AttemptHandle{}, fmt.Errorf("spawn prism-shim %q: %w", shimBin, startErr)
	}

	pid := cmd.Process.Pid
	// Reap child exit status asynchronously while prismd stays alive to prevent zombies.
	go func() {
		_ = cmd.Wait()
	}()

	return AttemptHandle{
		AttemptID:     spec.AttemptID,
		TrialID:       spec.TrialID,
		JobID:         spec.JobID,
		SliceNo:       spec.SliceNo,
		PID:           pid,
		SockPath:      spec.SockPath,
		AttemptDir:    spec.AttemptDir,
		StartingSince: time.Now().UTC(),
	}, nil
}

// Status queries the attempt's current state following the strict slice-fenced resolution order:
//  1. UDS GET /status (DefaultStatusTimeout) — accepted ONLY if AttemptID and SliceNo match.
//  2. <attemptDir>/state.<slice_no>.json — accepted ONLY if AttemptID and SliceNo match AND state is
//     terminal (completed|failed|cancelled) or cold-paused (paused && swap_mode=="cold_swap").
//  3. PID > 0 && kill(PID, 0) == ESRCH -> re-check state.<slice_no>.json once, else ErrShimDead immediately.
//  4. time.Since(StartingSince) < startupGrace (10s) -> state="starting".
//  5. PID > 0 && alive && socket file still exists on disk -> ErrShimUnreachable (transient; never kill a live shim).
//  6. Otherwise (PID==0 or socket missing outside startup grace) -> ErrShimDead.
func (e *ShimExecutor) Status(ctx context.Context, handle AttemptHandle) (AttemptStatus, error) {
	// 1. Live UDS probe.
	if strings.TrimSpace(handle.SockPath) != "" {
		if st, ok := e.probeUDSStatus(ctx, handle); ok {
			return st, nil
		}
	}

	// 2. Persisted state.<slice_no>.json for terminal or cold-paused slices matching SliceNo.
	if st, ok := readAcceptableStateFile(handle); ok {
		return st, nil
	}

	// 3. Explicit process liveness check when PID is known.
	if handle.PID > 0 && !isProcessAlive(handle.PID) {
		// Close tiny race where shim wrote terminal state.<slice_no>.json and exited right after step 2.
		if st, ok := readAcceptableStateFile(handle); ok {
			return st, nil
		}
		return AttemptStatus{}, ErrShimDead
	}

	// 4. Startup grace window (covers both PID>0 booting UDS and PID==0 crash between Start & SetPID).
	if !handle.StartingSince.IsZero() && time.Since(handle.StartingSince) < e.startupGrace {
		return AttemptStatus{
			AttemptID: handle.AttemptID,
			SliceNo:   handle.SliceNo,
			PID:       handle.PID,
			State:     domain.AttemptStateStarting,
			UpdatedAt: time.Now().UTC(),
		}, nil
	}

	// 5. OS kernel confirms PID is alive and its UDS socket still exists: treat a timed-out
	// UDS probe (e.g. host swap/CPU contention) as transient instead of killing a live attempt.
	if handle.PID > 0 && isProcessAlive(handle.PID) && socketFileExists(handle.SockPath) {
		return AttemptStatus{}, fmt.Errorf("%w: pid=%d alive", ErrShimUnreachable, handle.PID)
	}

	// 6. Unreachable with PID==0 or missing socket outside startup grace -> dead.
	return AttemptStatus{}, ErrShimDead
}

// Control pushes a non-blocking desired control command via UDS POST /control (202 Accepted).
func (e *ShimExecutor) Control(ctx context.Context, handle AttemptHandle, cmd ControlCmd) error {
	if strings.TrimSpace(handle.SockPath) == "" {
		return fmt.Errorf("%w: empty socket path", ErrShimDead)
	}
	reqCtx, cancel := withBoundedTimeout(ctx, e.controlTimeout)
	defer cancel()

	body, err := json.Marshal(cmd)
	if err != nil {
		return fmt.Errorf("marshal control cmd: %w", err)
	}

	client := udsHTTPClient(handle.SockPath, e.controlTimeout)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://unix/control", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		// If the shim already persisted a clean terminal or cold-paused state.<slice_no>.json
		// for this slice and closed its UDS socket before POST /control arrived, do not misclassify as ErrShimDead.
		if _, ok := readAcceptableStateFile(handle); ok {
			return nil
		}
		// Single owner of startupGrace: if the shim process is still alive (or PID==0 pre-SetPID)
		// within the boot grace window, return ErrShimStarting rather than conflating boot with ErrShimDead.
		if (handle.PID == 0 || isProcessAlive(handle.PID)) && !handle.StartingSince.IsZero() && time.Since(handle.StartingSince) < e.startupGrace {
			return fmt.Errorf("%w: POST /control: %v", ErrShimStarting, err)
		}
		if handle.PID > 0 && isProcessAlive(handle.PID) && socketFileExists(handle.SockPath) {
			return fmt.Errorf("%w: POST /control: %v", ErrShimUnreachable, err)
		}
		return fmt.Errorf("%w: POST /control: %v", ErrShimDead, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("shim POST /control HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

// Reap forcefully terminates a stuck/crashed shim PID (SIGKILL), removes its UDS socket,
// and reaps Docker containers and networks labeled for this attempt (or trial fallback).
func (e *ShimExecutor) Reap(ctx context.Context, handle AttemptHandle) error {
	if handle.PID > 0 && isProcessAlive(handle.PID) {
		_ = syscall.Kill(handle.PID, syscall.SIGKILL)
	}
	if strings.TrimSpace(handle.SockPath) != "" {
		_ = os.Remove(handle.SockPath)
	}
	if e.cfg.DisableDockerReap || e.docker == nil {
		return nil
	}

	filter := map[string]string{}
	if strings.TrimSpace(handle.AttemptID) != "" {
		filter["prismbench.attempt"] = strings.TrimSpace(handle.AttemptID)
	} else if strings.TrimSpace(handle.TrialID) != "" {
		filter["prismbench.trial"] = strings.TrimSpace(handle.TrialID)
	}
	if len(filter) == 0 {
		return nil
	}

	reapCtx, cancel := withBoundedTimeout(ctx, 20*time.Second)
	defer cancel()
	_, err := e.docker.ReapManaged(reapCtx, filter)
	if err != nil && e.cfg.Docker == nil {
		// When using default system docker CLI on hosts without Docker running, ignore daemon-unavailable errors.
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "executable file not found") ||
			strings.Contains(lower, "cannot connect to the docker daemon") ||
			strings.Contains(lower, "is the docker daemon running") {
			return nil
		}
	}
	return err
}

func (e *ShimExecutor) probeUDSStatus(ctx context.Context, handle AttemptHandle) (AttemptStatus, bool) {
	reqCtx, cancel := withBoundedTimeout(ctx, e.statusTimeout)
	defer cancel()

	client := udsHTTPClient(handle.SockPath, e.statusTimeout)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://unix/status", nil)
	if err != nil {
		return AttemptStatus{}, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return AttemptStatus{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return AttemptStatus{}, false
	}
	var st AttemptStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return AttemptStatus{}, false
	}
	// Slice fencing: strictly reject responses from a different attempt or stale slice.
	if st.AttemptID != handle.AttemptID || st.SliceNo != handle.SliceNo {
		return AttemptStatus{}, false
	}
	return st, true
}

func readAcceptableStateFile(handle AttemptHandle) (AttemptStatus, bool) {
	if strings.TrimSpace(handle.AttemptDir) == "" {
		return AttemptStatus{}, false
	}
	statePath := SliceStatePath(handle.AttemptDir, handle.SliceNo)
	st, err := ReadStateFile(statePath)
	if err != nil {
		return AttemptStatus{}, false
	}
	// Slice fencing: strictly verify AttemptID and SliceNo match the handle.
	if st.AttemptID != handle.AttemptID || st.SliceNo != handle.SliceNo {
		return AttemptStatus{}, false
	}
	if st.State.IsTerminal() || (st.State == domain.AttemptStatePaused && st.SwapMode == SwapModeColdSwap) {
		return st, true
	}
	return AttemptStatus{}, false
}

func udsHTTPClient(sockPath string, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: timeout}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", sockPath)
			},
			DisableKeepAlives: true,
		},
	}
}

func withBoundedTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < d {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}

func socketFileExists(sockPath string) bool {
	if strings.TrimSpace(sockPath) == "" {
		return false
	}
	_, err := os.Stat(sockPath)
	return err == nil
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	return !errors.Is(err, syscall.ESRCH)
}
