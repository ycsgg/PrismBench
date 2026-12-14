package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const ManagedLabelKey = "prismbench.managed"

// Executor abstracts shelling out to the docker CLI so all orchestration can be
// thoroughly unit-tested without requiring a live Docker daemon.
type Executor interface {
	Run(ctx context.Context, args ...string) (stdout, stderr string, exitCode int, err error)
}

// CLIExecutor invokes the local `docker` binary.
type CLIExecutor struct {
	Binary string
}

func (e *CLIExecutor) Run(ctx context.Context, args ...string) (string, string, int, error) {
	bin := e.Binary
	if bin == "" {
		bin = "docker"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return stdout.String(), stderr.String(), exitCode, err
}

// Mount represents a container mount:
//   - Type "" / "bind" / "volume": passed via `-v HostPath:ContainerPath[:ro|rw]`
//   - Type "image": Docker 28+ OCI image mount passed via `--mount type=image,source=...,destination=...[,readonly]`
type Mount struct {
	Type          string
	HostPath      string
	ContainerPath string
	ReadOnly      bool
}

// RunOptions configures `docker run`.
type RunOptions struct {
	Name                string
	Image               string
	Network             string
	NetworkAliases      []string
	ExtraNetworks       []string // Additional networks attached BEFORE container start (via docker create + connect + start)
	ExtraNetworkAliases []string // DNS aliases applied when connecting to ExtraNetworks (e.g. "main" for compose sidecars)
	Entrypoint          []string
	Cmd                 []string
	Env                 []string
	Mounts              []Mount
	PublishPorts        []string // e.g. "127.0.0.1:0:8080"
	ExtraHosts          []string // e.g. "host.docker.internal:host-gateway"
	Labels              map[string]string
	WorkDir             string
	AutoRemove          bool
	MemoryMB            int     // 0 = unlimited (--memory <N>m)
	CPUs                float64 // 0 = unlimited (--cpus <F>)
	PidsLimit           int     // 0 = unlimited (--pids-limit <P>)
	ExtraArgs           []string
}

// ReapResult reports how many orphan managed resources were removed.
type ReapResult struct {
	RemovedContainers []string `json:"removed_containers"`
	RemovedNetworks   []string `json:"removed_networks"`
}

// Client is a clean, lightweight Docker CLI wrapper tailored for PrismBench trial sandboxes.
type Client struct {
	exec       Executor
	pool       *SubnetPool
	netMu      sync.Mutex
	netRelease map[string]func()
}

// NewClient constructs a Client backed by the system `docker` CLI and the process-wide /28 SubnetPool.
func NewClient() *Client {
	return &Client{
		exec:       &CLIExecutor{Binary: "docker"},
		pool:       DefaultSubnetPool(),
		netRelease: make(map[string]func()),
	}
}

// NewClientWithExecutor constructs a Client with a custom Executor and an isolated /28 SubnetPool (useful for tests).
func NewClientWithExecutor(exec Executor) *Client {
	if exec == nil {
		exec = &CLIExecutor{Binary: "docker"}
	}
	pool, _ := NewSubnetPool(DefaultSubnetPoolCIDR, DefaultSubnetPrefix)
	return &Client{
		exec:       exec,
		pool:       pool,
		netRelease: make(map[string]func()),
	}
}

// SubnetPool returns the /28 SubnetPool used by this Docker client (shared with ToolDock compose stacks).
func (c *Client) SubnetPool() *SubnetPool {
	if c == nil || c.pool == nil {
		return DefaultSubnetPool()
	}
	return c.pool
}

// Ping verifies that the Docker daemon is reachable.
func (c *Client) Ping(ctx context.Context) error {
	_, stderr, _, err := c.exec.Run(ctx, "info", "--format", "{{.ServerVersion}}")
	if err != nil {
		return fmt.Errorf("docker daemon unavailable: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

// ImageExists reports whether a local Docker image tag exists.
func (c *Client) ImageExists(ctx context.Context, image string) bool {
	_, _, _, err := c.exec.Run(ctx, "image", "inspect", image)
	return err == nil
}

// InspectImageEnv returns the environment variables configured on an OCI image as a map.
func (c *Client) InspectImageEnv(ctx context.Context, image string) (map[string]string, error) {
	stdout, stderr, _, err := c.exec.Run(ctx, "image", "inspect", "--format", "{{json .Config.Env}}", image)
	if err != nil {
		return nil, fmt.Errorf("docker image inspect env %q: %w (%s)", image, err, strings.TrimSpace(stderr))
	}
	trimmed := strings.TrimSpace(stdout)
	out := map[string]string{}
	if trimmed == "" || trimmed == "null" {
		return out, nil
	}
	var envList []string
	if err := json.Unmarshal([]byte(trimmed), &envList); err != nil {
		return nil, fmt.Errorf("parse image env json for %q: %w", image, err)
	}
	for _, entry := range envList {
		if k, v, ok := strings.Cut(entry, "="); ok {
			out[k] = v
		}
	}
	return out, nil
}

// CommitContainer snapshots a container's writable rootfs layer into a new image tag.
func (c *Client) CommitContainer(ctx context.Context, container, repoTag string) error {
	_, stderr, _, err := c.exec.Run(ctx, "commit", container, repoTag)
	if err != nil {
		return fmt.Errorf("docker commit %q -> %q: %w (%s)", container, repoTag, err, strings.TrimSpace(stderr))
	}
	return nil
}

// RemoveImage deletes a local Docker image tag. Ignores not-found errors cleanly.
func (c *Client) RemoveImage(ctx context.Context, image string, force bool) error {
	args := []string{"rmi"}
	if force {
		args = append(args, "-f")
	}
	args = append(args, image)
	_, stderr, _, err := c.exec.Run(ctx, args...)
	if err != nil {
		lower := strings.ToLower(stderr)
		if strings.Contains(lower, "no such image") || strings.Contains(lower, "not found") {
			return nil
		}
		return fmt.Errorf("docker rmi %q: %w (%s)", image, err, strings.TrimSpace(stderr))
	}
	return nil
}

// BuildOptions configures `docker build` for task and compose service images.
type BuildOptions struct {
	Tag        string
	ContextDir string
	Dockerfile string
	Platform   string
	Target     string
	Args       map[string]string
}

// BuildImage builds a Docker image from contextDir using dockerfilePath (optional).
func (c *Client) BuildImage(ctx context.Context, tag, contextDir, dockerfilePath string) error {
	return c.BuildImageWithOptions(ctx, BuildOptions{
		Tag:        tag,
		ContextDir: contextDir,
		Dockerfile: dockerfilePath,
	})
}

// BuildImageWithOptions builds a Docker image with optional platform, target, and build-args.
func (c *Client) BuildImageWithOptions(ctx context.Context, opts BuildOptions) error {
	args := []string{"build", "-t", opts.Tag}
	if opts.Dockerfile != "" {
		args = append(args, "-f", opts.Dockerfile)
	}
	if opts.Platform != "" {
		args = append(args, "--platform", opts.Platform)
	}
	if opts.Target != "" {
		args = append(args, "--target", opts.Target)
	}
	mergedArgs := make(map[string]string, len(opts.Args)+6)
	for _, pair := range [][2]string{
		{"PRISM_BUILD_HTTP_PROXY", "http_proxy"},
		{"PRISM_BUILD_HTTP_PROXY", "HTTP_PROXY"},
		{"PRISM_BUILD_HTTPS_PROXY", "https_proxy"},
		{"PRISM_BUILD_HTTPS_PROXY", "HTTPS_PROXY"},
		{"PRISM_BUILD_NO_PROXY", "no_proxy"},
		{"PRISM_BUILD_NO_PROXY", "NO_PROXY"},
	} {
		if v := strings.TrimSpace(os.Getenv(pair[0])); v != "" {
			mergedArgs[pair[1]] = v
		}
	}
	for k, v := range opts.Args {
		mergedArgs[k] = v
	}
	if len(mergedArgs) > 0 {
		for _, k := range sortedKeys(mergedArgs) {
			args = append(args, "--build-arg", fmt.Sprintf("%s=%s", k, mergedArgs[k]))
		}
	}
	args = append(args, opts.ContextDir)
	_, stderr, _, err := c.exec.Run(ctx, args...)
	if err != nil {
		return fmt.Errorf("docker build %q: %w (%s)", opts.Tag, err, strings.TrimSpace(stderr))
	}
	return nil
}

// RunOneShot executes a short-lived synchronous `docker run --rm` command.
func (c *Client) RunOneShot(ctx context.Context, opts RunOptions) (string, string, int, error) {
	opts.AutoRemove = true
	args := buildRunArgs(opts, false)
	stdout, stderr, code, err := c.exec.Run(ctx, args...)
	if err != nil {
		return stdout, stderr, code, fmt.Errorf("docker run --rm (%s): %w (%s)", opts.Image, err, strings.TrimSpace(stderr))
	}
	return stdout, stderr, code, nil
}

// ComposeUp starts services defined in a docker-compose file in detached mode.
func (c *Client) ComposeUp(ctx context.Context, composeFile string) error {
	_, stderr, _, err := c.exec.Run(ctx, "compose", "-f", composeFile, "up", "-d")
	if err != nil {
		return fmt.Errorf("docker compose up %q: %w (%s)", composeFile, err, strings.TrimSpace(stderr))
	}
	return nil
}

// ComposeDown stops and removes services (and optionally volumes) for a docker-compose file.
func (c *Client) ComposeDown(ctx context.Context, composeFile string, removeVolumes bool) error {
	args := []string{"compose", "-f", composeFile, "down"}
	if removeVolumes {
		args = append(args, "-v")
	}
	_, stderr, _, err := c.exec.Run(ctx, args...)
	if err != nil {
		return fmt.Errorf("docker compose down %q: %w (%s)", composeFile, err, strings.TrimSpace(stderr))
	}
	return nil
}

// ComposeProjectUp launches an isolated Compose project and waits for service healthchecks / one-shot init containers.
func (c *Client) ComposeProjectUp(ctx context.Context, projectName, composeFile string, waitTimeoutSec int) error {
	args := []string{"compose", "-p", projectName, "-f", composeFile, "up", "-d", "--wait"}
	if waitTimeoutSec > 0 {
		args = append(args, "--wait-timeout", strconv.Itoa(waitTimeoutSec))
	}
	_, stderr, _, err := c.exec.Run(ctx, args...)
	if err != nil {
		return fmt.Errorf("docker compose up -p %q: %w (%s)", projectName, err, strings.TrimSpace(stderr))
	}
	return nil
}

// ComposeProjectDown tears down an isolated Compose project, removing all containers and anonymous/named volumes.
// Uses `-t 2` so containers whose PID 1 ignores SIGTERM are force-killed promptly instead of exhausting cleanup budgets.
func (c *Client) ComposeProjectDown(ctx context.Context, projectName, composeFile string) error {
	args := []string{"compose", "-p", projectName, "-f", composeFile, "down", "-t", "2", "-v", "--remove-orphans"}
	_, stderr, _, err := c.exec.Run(ctx, args...)
	if err != nil {
		return fmt.Errorf("docker compose down -p %q: %w (%s)", projectName, err, strings.TrimSpace(stderr))
	}
	return nil
}

// CreateInternalNetwork creates a Docker bridge network with `--internal` (kernel-level zero external route)
// and a dedicated /28 subnet from SubnetPool, automatically retrying up to 32 times on subnet overlap
// (syncing live Docker CIDRs via ListLiveSubnets + SkipCIDRs) and auto-cleaning a stale PrismBench-managed
// network of the same name if left behind by a crashed/retried trial.
func (c *Client) CreateInternalNetwork(ctx context.Context, name string, labels map[string]string) error {
	const maxAttempts = 32
	pool := c.SubnetPool()
	var collidedReleases []func()
	defer func() {
		for _, rel := range collidedReleases {
			rel()
		}
	}()

	cleanedStale := false
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		cidr, release, allocErr := pool.Allocate()
		if allocErr != nil {
			return fmt.Errorf("allocate subnet for network %q: %w", name, allocErr)
		}

		args := []string{"network", "create", "--driver", "bridge", "--internal", "--subnet", cidr}
		args = append(args, formatLabelArgs(labels)...)
		args = append(args, name)
		_, stderr, _, err := c.exec.Run(ctx, args...)
		if err == nil {
			c.netMu.Lock()
			if c.netRelease == nil {
				c.netRelease = make(map[string]func())
			}
			if prev, ok := c.netRelease[name]; ok && prev != nil {
				prev()
			}
			c.netRelease[name] = release
			c.netMu.Unlock()
			return nil
		}

		lastErr = fmt.Errorf("docker network create %q (subnet %s): %w (%s)", name, cidr, err, strings.TrimSpace(stderr))
		if IsSubnetOverlapError(stderr) || IsSubnetOverlapError(err.Error()) {
			// Hold collided subnet until retry loop ends so next attempt picks a distinct /28,
			// and sync live Docker subnets to jump past contiguous pre-existing /28 blocks
			// created by sibling prism-shim processes.
			collidedReleases = append(collidedReleases, release)
			if live := c.ListLiveSubnets(ctx); len(live) > 0 {
				pool.SkipCIDRs(live)
			}
			continue
		}
		if !cleanedStale && labels[ManagedLabelKey] == "true" && (isNetworkAlreadyExistsError(stderr) || isNetworkAlreadyExistsError(err.Error())) {
			cleanedStale = true
			release()
			if cleanErr := c.cleanupStaleManagedNetwork(ctx, name); cleanErr == nil {
				continue
			}
			return lastErr
		}
		release()
		return lastErr
	}
	return lastErr
}

// ListLiveSubnets returns all IPAM subnet CIDRs currently allocated across live Docker networks.
// Partial results are still returned if a network disappears concurrently between ls and inspect.
func (c *Client) ListLiveSubnets(ctx context.Context) []string {
	stdout, _, _, err := c.exec.Run(ctx, "network", "ls", "-q")
	if err != nil {
		return nil
	}
	ids := strings.Fields(stdout)
	if len(ids) == 0 {
		return nil
	}
	args := make([]string, 0, len(ids)+4)
	args = append(args, "network", "inspect", "--format", "{{range .IPAM.Config}}{{.Subnet}} {{end}}")
	args = append(args, ids...)
	inspOut, _, _, _ := c.exec.Run(ctx, args...)
	if strings.TrimSpace(inspOut) == "" {
		return nil
	}
	var cidrs []string
	for _, tok := range strings.Fields(inspOut) {
		if strings.Contains(tok, "/") {
			cidrs = append(cidrs, tok)
		}
	}
	return cidrs
}

func isNetworkAlreadyExistsError(msg string) bool {
	return strings.Contains(strings.ToLower(msg), "already exists")
}

// cleanupStaleManagedNetwork inspects an existing Docker network by name and removes it ONLY
// if it carries `prismbench.managed=true`, first detaching/removing any orphaned `prism-*`
// endpoints (e.g. leftover compose sidecars or ToolDock pods from an interrupted trial).
func (c *Client) cleanupStaleManagedNetwork(ctx context.Context, name string) error {
	stdout, stderr, _, err := c.exec.Run(ctx, "network", "inspect", name, "--format", "{{json .}}")
	if err != nil {
		lower := strings.ToLower(stderr)
		if strings.Contains(lower, "not found") || strings.Contains(lower, "no such network") {
			return nil
		}
		return fmt.Errorf("inspect stale network %q: %w (%s)", name, err, strings.TrimSpace(stderr))
	}
	var info struct {
		Labels     map[string]string `json:"Labels"`
		Containers map[string]struct {
			Name string `json:"Name"`
		} `json:"Containers"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &info); err != nil {
		return fmt.Errorf("parse stale network inspect %q: %w", name, err)
	}
	if info.Labels[ManagedLabelKey] != "true" {
		return fmt.Errorf("network %q is not managed by prismbench", name)
	}
	cids := make([]string, 0, len(info.Containers))
	for cid := range info.Containers {
		cids = append(cids, cid)
	}
	sort.Strings(cids)
	for _, cid := range cids {
		ep := info.Containers[cid]
		_, _, _, _ = c.exec.Run(ctx, "network", "disconnect", "-f", name, cid)
		if strings.HasPrefix(ep.Name, "prism-") {
			_, _, _, _ = c.exec.Run(ctx, "rm", "-f", cid)
		}
	}
	return c.RemoveNetwork(ctx, name)
}

// RemoveNetwork deletes a Docker network and recycles its allocated /28 subnet. Ignores not-found errors cleanly.
func (c *Client) RemoveNetwork(ctx context.Context, name string) error {
	defer c.releaseNetworkSubnet(name)
	_, stderr, _, err := c.exec.Run(ctx, "network", "rm", name)
	if err != nil {
		lower := strings.ToLower(stderr)
		if strings.Contains(lower, "not found") || strings.Contains(lower, "no such network") {
			return nil
		}
		return fmt.Errorf("docker network rm %q: %w (%s)", name, err, strings.TrimSpace(stderr))
	}
	return nil
}

func (c *Client) releaseNetworkSubnet(name string) {
	c.netMu.Lock()
	rel := c.netRelease[name]
	delete(c.netRelease, name)
	c.netMu.Unlock()
	if rel != nil {
		rel()
	}
}

// ConnectNetwork attaches an existing container to an additional network (dual-NIC sidecar pattern).
func (c *Client) ConnectNetwork(ctx context.Context, network, container string, aliases ...string) error {
	args := []string{"network", "connect"}
	for _, a := range aliases {
		if a != "" {
			args = append(args, "--alias", a)
		}
	}
	args = append(args, network, container)
	_, stderr, _, err := c.exec.Run(ctx, args...)
	if err != nil {
		return fmt.Errorf("docker network connect %q -> %q: %w (%s)", container, network, err, strings.TrimSpace(stderr))
	}
	return nil
}

// RunDetached starts a container in detached mode (`docker run -d`) and returns its container ID.
// When ExtraNetworks is non-empty, it uses `docker create` -> `docker network connect` -> `docker start`
// so all network interfaces and DNS aliases are attached BEFORE container PID 1 begins executing.
func (c *Client) RunDetached(ctx context.Context, opts RunOptions) (string, error) {
	var extraNets []string
	seen := map[string]bool{opts.Network: true}
	for _, n := range opts.ExtraNetworks {
		n = strings.TrimSpace(n)
		if n != "" && !seen[n] {
			seen[n] = true
			extraNets = append(extraNets, n)
		}
	}
	if len(extraNets) == 0 {
		args := buildRunArgs(opts, true)
		stdout, stderr, _, err := c.exec.Run(ctx, args...)
		if err != nil {
			return "", fmt.Errorf("docker run -d %q (%s): %w (%s)", opts.Name, opts.Image, err, strings.TrimSpace(stderr))
		}
		return strings.TrimSpace(stdout), nil
	}

	createArgs := buildCreateArgs(opts)
	stdout, stderr, _, err := c.exec.Run(ctx, createArgs...)
	if err != nil {
		return "", fmt.Errorf("docker create %q (%s): %w (%s)", opts.Name, opts.Image, err, strings.TrimSpace(stderr))
	}
	cid := strings.TrimSpace(stdout)
	targetRef := opts.Name
	if targetRef == "" {
		targetRef = cid
	}
	for _, netName := range extraNets {
		if connErr := c.ConnectNetwork(ctx, netName, targetRef, opts.ExtraNetworkAliases...); connErr != nil {
			_ = c.RemoveContainer(context.Background(), targetRef, true)
			return "", connErr
		}
	}
	if _, startStderr, _, startErr := c.exec.Run(ctx, "start", targetRef); startErr != nil {
		_ = c.RemoveContainer(context.Background(), targetRef, true)
		return "", fmt.Errorf("docker start %q (%s): %w (%s)", opts.Name, opts.Image, startErr, strings.TrimSpace(startStderr))
	}
	return cid, nil
}

// WaitContainer blocks until container exits (or ctx cancels) and returns its numeric exit code.
func (c *Client) WaitContainer(ctx context.Context, name string) (int, error) {
	stdout, stderr, _, err := c.exec.Run(ctx, "wait", name)
	if err != nil {
		return -1, fmt.Errorf("docker wait %q: %w (%s)", name, err, strings.TrimSpace(stderr))
	}
	codeStr := strings.TrimSpace(stdout)
	// Handle multi-line edge case by reading first line
	if idx := strings.IndexByte(codeStr, '\n'); idx >= 0 {
		codeStr = strings.TrimSpace(codeStr[:idx])
	}
	code, parseErr := strconv.Atoi(codeStr)
	if parseErr != nil {
		return -1, fmt.Errorf("parse docker wait exit code %q for %q: %w", codeStr, name, parseErr)
	}
	return code, nil
}

// StopContainer gracefully stops a running container with the given timeout in seconds.
func (c *Client) StopContainer(ctx context.Context, name string, timeoutSec int) error {
	if timeoutSec <= 0 {
		timeoutSec = 2
	}
	_, stderr, _, err := c.exec.Run(ctx, "stop", "-t", strconv.Itoa(timeoutSec), name)
	if err != nil {
		lower := strings.ToLower(stderr)
		if strings.Contains(lower, "no such container") || strings.Contains(lower, "is not running") {
			return nil
		}
		return fmt.Errorf("docker stop %q: %w (%s)", name, err, strings.TrimSpace(stderr))
	}
	return nil
}

// PauseContainer freezes all processes inside a running container via cgroup freezer (`docker pause`).
func (c *Client) PauseContainer(ctx context.Context, name string) error {
	_, stderr, _, err := c.exec.Run(ctx, "pause", name)
	if err != nil {
		lower := strings.ToLower(stderr)
		if strings.Contains(lower, "already paused") || strings.Contains(lower, "is not running") || strings.Contains(lower, "no such container") {
			return nil
		}
		return fmt.Errorf("docker pause %q: %w (%s)", name, err, strings.TrimSpace(stderr))
	}
	return nil
}

// UnpauseContainer resumes all processes inside a paused container (`docker unpause`).
func (c *Client) UnpauseContainer(ctx context.Context, name string) error {
	_, stderr, _, err := c.exec.Run(ctx, "unpause", name)
	if err != nil {
		lower := strings.ToLower(stderr)
		if strings.Contains(lower, "is not paused") || strings.Contains(lower, "is not running") || strings.Contains(lower, "no such container") {
			return nil
		}
		return fmt.Errorf("docker unpause %q: %w (%s)", name, err, strings.TrimSpace(stderr))
	}
	return nil
}

// ListContainersByLabel returns names of running/paused containers matching all given label filters.
func (c *Client) ListContainersByLabel(ctx context.Context, labels map[string]string) ([]string, error) {
	args := []string{"ps", "--format", "{{.Names}}"}
	for _, k := range sortedKeys(labels) {
		args = append(args, "--filter", fmt.Sprintf("label=%s=%s", k, labels[k]))
	}
	stdout, stderr, _, err := c.exec.Run(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("docker ps by label: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nonEmptyLines(stdout), nil
}

// ContainersMemoryMB measures the total current RAM usage (in MiB, rounded up) of the specified containers
// via a single `docker stats --no-stream` call. Missing or stopped containers are ignored cleanly.
func (c *Client) ContainersMemoryMB(ctx context.Context, names []string) (int, error) {
	seen := make(map[string]bool, len(names))
	clean := make([]string, 0, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		clean = append(clean, n)
	}
	if len(clean) == 0 {
		return 0, nil
	}
	args := append([]string{"stats", "--no-stream", "--format", "{{.MemUsage}}"}, clean...)
	stdout, stderr, _, err := c.exec.Run(ctx, args...)
	if err != nil {
		return 0, fmt.Errorf("docker stats: %w (%s)", err, strings.TrimSpace(stderr))
	}
	var totalMiB float64
	for _, line := range nonEmptyLines(stdout) {
		// Format: "102.4MiB / 7.775GiB"
		usagePart := strings.TrimSpace(line)
		if idx := strings.IndexByte(usagePart, '/'); idx >= 0 {
			usagePart = strings.TrimSpace(usagePart[:idx])
		}
		totalMiB += parseDockerMemUsageMiB(usagePart)
	}
	if totalMiB <= 0 {
		return 0, nil
	}
	return int(totalMiB + 0.5), nil
}

func parseDockerMemUsageMiB(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" || s == "--" {
		return 0
	}
	i := 0
	for i < len(s) && ((s[i] >= '0' && s[i] <= '9') || s[i] == '.') {
		i++
	}
	if i == 0 {
		return 0
	}
	val, err := strconv.ParseFloat(s[:i], 64)
	if err != nil {
		return 0
	}
	unit := strings.ToLower(strings.TrimSpace(s[i:]))
	switch unit {
	case "b":
		return val / (1024 * 1024)
	case "kib", "kb", "k":
		return val / 1024
	case "mib", "mb", "m":
		return val
	case "gib", "gb", "g":
		return val * 1024
	case "tib", "tb", "t":
		return val * 1024 * 1024
	default:
		return val
	}
}

// RemoveContainer removes a container (optionally forcing removal). Ignores not-found errors.
func (c *Client) RemoveContainer(ctx context.Context, name string, force bool) error {
	args := []string{"rm"}
	if force {
		args = append(args, "-f")
	}
	args = append(args, name)
	_, stderr, _, err := c.exec.Run(ctx, args...)
	if err != nil {
		lower := strings.ToLower(stderr)
		if strings.Contains(lower, "no such container") || strings.Contains(lower, "already in progress") {
			return nil
		}
		return fmt.Errorf("docker rm %q: %w (%s)", name, err, strings.TrimSpace(stderr))
	}
	return nil
}

// Logs fetches combined stdout+stderr logs for a container.
func (c *Client) Logs(ctx context.Context, name string) (string, error) {
	stdout, stderr, _, err := c.exec.Run(ctx, "logs", name)
	if err != nil {
		return stdout + stderr, fmt.Errorf("docker logs %q: %w (%s)", name, err, strings.TrimSpace(stderr))
	}
	if stderr != "" {
		if stdout != "" && !strings.HasSuffix(stdout, "\n") {
			stdout += "\n"
		}
		stdout += stderr
	}
	return stdout, nil
}

// Port resolves the host address (`host:port`, e.g. `127.0.0.1:54321`) mapped to containerPort (e.g. `8080/tcp`).
func (c *Client) Port(ctx context.Context, container, containerPort string) (string, error) {
	stdout, stderr, _, err := c.exec.Run(ctx, "port", container, containerPort)
	if err != nil {
		return "", fmt.Errorf("docker port %q %q: %w (%s)", container, containerPort, err, strings.TrimSpace(stderr))
	}
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Prefer IPv4 loopback binding if present
		if strings.HasPrefix(line, "127.0.0.1:") {
			return line, nil
		}
	}
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return line, nil
		}
	}
	return "", fmt.Errorf("no published host port found for %s %s", container, containerPort)
}

// InspectContainerState queries a container's Docker lifecycle state ("running", "paused", "exited", etc.)
// and exit code. When the container does not exist, exists is false and err is nil.
func (c *Client) InspectContainerState(ctx context.Context, name string) (status string, exitCode int, exists bool, err error) {
	stdout, stderr, _, runErr := c.exec.Run(ctx, "inspect", "--format", "{{.State.Status}} {{.State.ExitCode}}", name)
	if runErr != nil {
		lower := strings.ToLower(stderr)
		if strings.Contains(lower, "no such object") || strings.Contains(lower, "no such container") || strings.Contains(lower, "not found") {
			return "", 0, false, nil
		}
		return "", 0, false, fmt.Errorf("docker inspect %q: %w (%s)", name, runErr, strings.TrimSpace(stderr))
	}
	parts := strings.Fields(strings.TrimSpace(stdout))
	if len(parts) == 0 {
		return "", 0, false, nil
	}
	status = strings.ToLower(parts[0])
	if len(parts) >= 2 {
		if code, perr := strconv.Atoi(parts[1]); perr == nil {
			exitCode = code
		}
	}
	return status, exitCode, true, nil
}

// ListManagedContainers lists container names/IDs labeled `prismbench.managed=true` plus extraLabels.
func (c *Client) ListManagedContainers(ctx context.Context, extraLabels map[string]string) ([]string, error) {
	filters := map[string]string{ManagedLabelKey: "true"}
	for k, v := range extraLabels {
		filters[k] = v
	}
	psArgs := []string{"ps", "-aq"}
	for _, k := range sortedKeys(filters) {
		psArgs = append(psArgs, "--filter", fmt.Sprintf("label=%s=%s", k, filters[k]))
	}
	stdout, stderr, _, err := c.exec.Run(ctx, psArgs...)
	if err != nil {
		return nil, fmt.Errorf("list managed containers: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nonEmptyLines(stdout), nil
}

// ReapManaged finds and removes all Docker containers and networks labeled `prismbench.managed=true`
// (plus any additional filterLabels). Useful for orphan cleanup after crashes or `prism cleanup`.
func (c *Client) ReapManaged(ctx context.Context, extraLabels map[string]string) (*ReapResult, error) {
	filters := map[string]string{ManagedLabelKey: "true"}
	for k, v := range extraLabels {
		filters[k] = v
	}

	res := &ReapResult{}

	// 1. Reap containers in parallel (bounded concurrency) BEFORE removing networks so large jobs
	// tear down quickly instead of timing out serially.
	const maxReapConcurrency = 16
	psArgs := []string{"ps", "-aq"}
	for _, k := range sortedKeys(filters) {
		psArgs = append(psArgs, "--filter", fmt.Sprintf("label=%s=%s", k, filters[k]))
	}
	stdout, stderr, _, err := c.exec.Run(ctx, psArgs...)
	if err != nil {
		return res, fmt.Errorf("list managed containers: %w (%s)", err, strings.TrimSpace(stderr))
	}
	containerIDs := nonEmptyLines(stdout)
	if len(containerIDs) > 0 {
		removed := make([]bool, len(containerIDs))
		reapPass := func(indices []int) []int {
			sem := make(chan struct{}, maxReapConcurrency)
			var wg sync.WaitGroup
			for _, idx := range indices {
				wg.Add(1)
				go func(i int, cid string) {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					if rmErr := c.RemoveContainer(ctx, cid, true); rmErr == nil {
						removed[i] = true
					}
				}(idx, containerIDs[idx])
			}
			wg.Wait()
			var failed []int
			for _, idx := range indices {
				if !removed[idx] {
					failed = append(failed, idx)
				}
			}
			return failed
		}
		allIndices := make([]int, len(containerIDs))
		for i := range containerIDs {
			allIndices[i] = i
		}
		// Conditional 2nd pass ONLY over containers whose 1st-pass rm failed (e.g. a shared
		// trial-net-pause container removed concurrently with its joining Harness/ToolDock pods).
		if retryIndices := reapPass(allIndices); len(retryIndices) > 0 {
			_ = reapPass(retryIndices)
		}
		for i, id := range containerIDs {
			if removed[i] {
				res.RemovedContainers = append(res.RemovedContainers, id)
			}
		}
	}

	// 2. Reap networks in parallel (bounded concurrency) after all containers are removed.
	netArgs := []string{"network", "ls", "-q"}
	for _, k := range sortedKeys(filters) {
		netArgs = append(netArgs, "--filter", fmt.Sprintf("label=%s=%s", k, filters[k]))
	}
	netOut, netErr, _, err := c.exec.Run(ctx, netArgs...)
	if err != nil {
		return res, fmt.Errorf("list managed networks: %w (%s)", err, strings.TrimSpace(netErr))
	}
	netIDs := nonEmptyLines(netOut)
	if len(netIDs) > 0 {
		removed := make([]bool, len(netIDs))
		sem := make(chan struct{}, maxReapConcurrency)
		var wg sync.WaitGroup
		for i, id := range netIDs {
			wg.Add(1)
			go func(idx int, nid string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				if rmErr := c.RemoveNetwork(ctx, nid); rmErr == nil {
					removed[idx] = true
				}
			}(i, id)
		}
		wg.Wait()
		for i, id := range netIDs {
			if removed[i] {
				res.RemovedNetworks = append(res.RemovedNetworks, id)
			}
		}
	}

	return res, nil
}

// WaitForHTTPHealth polls url via HTTP GET until a 2xx response is returned or ctx expires.
func WaitForHTTPHealth(ctx context.Context, client *http.Client, url string, pollInterval time.Duration) error {
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Second}
	}
	if pollInterval <= 0 {
		pollInterval = 150 * time.Millisecond
	}

	var lastErr error
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	checkOnce := func() bool {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			lastErr = err
			return false
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			return false
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return true
		}
		lastErr = fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
		return false
	}

	if checkOnce() {
		return nil
	}
	for {
		select {
		case <-ctx.Done():
			if lastErr != nil {
				return fmt.Errorf("healthz %s not ready: %w (last error: %v)", url, ctx.Err(), lastErr)
			}
			return fmt.Errorf("healthz %s not ready: %w", url, ctx.Err())
		case <-ticker.C:
			if checkOnce() {
				return nil
			}
		}
	}
}

// WaitForFile polls until path exists and is non-empty or ctx expires.
func WaitForFile(ctx context.Context, path string, pollInterval time.Duration) error {
	if pollInterval <= 0 {
		pollInterval = 100 * time.Millisecond
	}
	check := func() bool {
		info, err := os.Stat(path)
		return err == nil && !info.IsDir() && info.Size() > 0
	}
	if check() {
		return nil
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("file %q not ready: %w", path, ctx.Err())
		case <-ticker.C:
			if check() {
				return nil
			}
		}
	}
}

func buildRunArgs(opts RunOptions, detached bool) []string {
	args := []string{"run"}
	if detached {
		args = append(args, "-d")
	}
	return appendContainerSpecArgs(args, opts)
}

func buildCreateArgs(opts RunOptions) []string {
	return appendContainerSpecArgs([]string{"create"}, opts)
}

func appendContainerSpecArgs(args []string, opts RunOptions) []string {
	if opts.AutoRemove {
		args = append(args, "--rm")
	}
	if opts.Name != "" {
		args = append(args, "--name", opts.Name)
	}
	if opts.Network != "" {
		args = append(args, "--network", opts.Network)
		for _, alias := range opts.NetworkAliases {
			if alias != "" {
				args = append(args, "--network-alias", alias)
			}
		}
	}
	for _, p := range opts.PublishPorts {
		if p != "" {
			args = append(args, "-p", p)
		}
	}
	for _, h := range opts.ExtraHosts {
		if h != "" {
			args = append(args, "--add-host", h)
		}
	}
	args = append(args, formatLabelArgs(opts.Labels)...)
	for _, m := range opts.Mounts {
		if m.Type == "image" {
			spec := fmt.Sprintf("type=image,source=%s,destination=%s", m.HostPath, m.ContainerPath)
			if m.ReadOnly {
				spec += ",readonly"
			}
			args = append(args, "--mount", spec)
			continue
		}
		mode := "rw"
		if m.ReadOnly {
			mode = "ro"
		}
		args = append(args, "-v", fmt.Sprintf("%s:%s:%s", m.HostPath, m.ContainerPath, mode))
	}
	for _, env := range opts.Env {
		if env != "" {
			args = append(args, "-e", env)
		}
	}
	if opts.WorkDir != "" {
		args = append(args, "-w", opts.WorkDir)
	}
	if opts.MemoryMB > 0 {
		args = append(args, "--memory", fmt.Sprintf("%dm", opts.MemoryMB))
	}
	if opts.CPUs > 0 {
		args = append(args, "--cpus", fmt.Sprintf("%.2f", opts.CPUs))
	}
	if opts.PidsLimit > 0 {
		args = append(args, "--pids-limit", fmt.Sprintf("%d", opts.PidsLimit))
	}
	if len(opts.Entrypoint) > 0 {
		args = append(args, "--entrypoint", opts.Entrypoint[0])
	}
	args = append(args, opts.ExtraArgs...)
	args = append(args, opts.Image)
	if len(opts.Entrypoint) > 1 {
		args = append(args, opts.Entrypoint[1:]...)
	}
	args = append(args, opts.Cmd...)
	return args
}

func formatLabelArgs(labels map[string]string) []string {
	if len(labels) == 0 {
		return nil
	}
	keys := sortedKeys(labels)
	out := make([]string, 0, len(keys)*2)
	for _, k := range keys {
		out = append(out, "--label", fmt.Sprintf("%s=%s", k, labels[k]))
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}
