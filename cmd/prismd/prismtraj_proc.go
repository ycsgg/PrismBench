package main

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/prismbench/prismbench/internal/api"
)

type prismTrajLocalEndpoint struct {
	BaseURL string
	Host    string
	Port    string
}

// parseLocalPrismTrajURL extracts host and port when rawURL points to a local
// loopback address (127.0.0.1, localhost, ::1). Returns ok=false for disabled
// ("off"/"none"/"disabled"/"false"), invalid, or remote URLs.
func parseLocalPrismTrajURL(rawURL string) (prismTrajLocalEndpoint, bool) {
	raw := strings.TrimSpace(rawURL)
	switch strings.ToLower(raw) {
	case "off", "disabled", "none", "false":
		return prismTrajLocalEndpoint{}, false
	}
	if raw == "" {
		raw = api.DefaultPrismTrajURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return prismTrajLocalEndpoint{}, false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return prismTrajLocalEndpoint{}, false
	}
	host := u.Hostname()
	if !isLoopbackHost(host) {
		return prismTrajLocalEndpoint{}, false
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return prismTrajLocalEndpoint{
		BaseURL: strings.TrimRight(raw, "/"),
		Host:    host,
		Port:    port,
	}, true
}

func isLoopbackHost(host string) bool {
	return strings.EqualFold(host, "localhost") || host == "127.0.0.1" || host == "::1"
}

// resolvePrismTrajBin locates an executable prismtraj binary using:
//  1. explicit --prismtraj-bin (if non-empty)
//  2. sibling "prismtraj" in the same directory as the running prismd executable
//  3. "<workspace>/bin/prismtraj"
func resolvePrismTrajBin(explicitBin, execPath, workspaceDir string) (string, bool) {
	explicit := strings.TrimSpace(explicitBin)
	if explicit != "" {
		if isExecutableFile(explicit) {
			return explicit, true
		}
		if !strings.ContainsRune(explicit, os.PathSeparator) {
			if found, err := exec.LookPath(explicit); err == nil && isExecutableFile(found) {
				return found, true
			}
		}
		return "", false
	}

	var candidates []string
	if strings.TrimSpace(execPath) != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(execPath), "prismtraj"))
	}
	if strings.TrimSpace(workspaceDir) != "" {
		candidates = append(candidates, filepath.Join(workspaceDir, "bin", "prismtraj"))
	}
	for _, cand := range candidates {
		if isExecutableFile(cand) {
			return cand, true
		}
	}
	return "", false
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || !info.Mode().IsRegular() {
		return false
	}
	return info.Mode()&0o111 != 0
}

func isPrismTrajHealthy(ctx context.Context, client *http.Client, baseURL string) bool {
	if client == nil {
		client = &http.Client{Timeout: 1 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/api/v1/health", nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// managedPrismTraj holds a prismtraj child process auto-started by prismd.
type managedPrismTraj struct {
	cmd      *exec.Cmd
	binPath  string
	baseURL  string
	done     chan struct{}
	waitErr  error
	stopOnce sync.Once
}

// maybeStartPrismTraj ensures a local PrismTraj server is running when rawURL
// points to localhost/127.0.0.1. If prismd itself listens on all interfaces
// (e.g. ":8420" or "0.0.0.0:8420"), PrismTraj also binds 0.0.0.0 so remote
// browsers can jump directly to http://<remote-host>:<prismtraj-port>.
func maybeStartPrismTraj(prismdAddr, rawURL, explicitBin, workspaceDir string) *managedPrismTraj {
	ep, ok := parseLocalPrismTrajURL(rawURL)
	if !ok {
		return nil
	}

	httpClient := &http.Client{Timeout: 1 * time.Second}
	checkCtx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	alreadyUp := isPrismTrajHealthy(checkCtx, httpClient, ep.BaseURL)
	cancel()
	if alreadyUp {
		log.Printf("prismtraj already healthy at %s; using existing instance", ep.BaseURL)
		return nil
	}

	execPath, _ := os.Executable()
	binPath, found := resolvePrismTrajBin(explicitBin, execPath, workspaceDir)
	if !found {
		if strings.TrimSpace(explicitBin) != "" {
			log.Printf("info: --prismtraj-bin %q not found or not executable; continuing without auto-started prismtraj", explicitBin)
		} else {
			log.Printf("info: prismtraj binary not found (checked prismd sibling and %s); continuing without auto-started prismtraj", filepath.Join(workspaceDir, "bin", "prismtraj"))
		}
		return nil
	}

	bindHost := ep.Host
	if isWildcardListenAddr(prismdAddr) {
		bindHost = "0.0.0.0"
	}
	return startManagedPrismTraj(binPath, bindHost, ep, httpClient, 3*time.Second)
}

func isWildcardListenAddr(addr string) bool {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return false
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	return host == "" || host == "0.0.0.0" || host == "::"
}

func startManagedPrismTraj(binPath, bindHost string, ep prismTrajLocalEndpoint, httpClient *http.Client, readyTimeout time.Duration) *managedPrismTraj {
	if strings.TrimSpace(bindHost) == "" {
		bindHost = ep.Host
	}
	cmd := exec.Command(binPath, "--host", bindHost, "--port", ep.Port)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		log.Printf("warning: failed to auto-start prismtraj (%s): %v; continuing", binPath, err)
		return nil
	}

	proc := &managedPrismTraj{
		cmd:     cmd,
		binPath: binPath,
		baseURL: ep.BaseURL,
		done:    make(chan struct{}),
	}
	go func() {
		proc.waitErr = cmd.Wait()
		close(proc.done)
	}()

	deadline := time.Now().Add(readyTimeout)
	for {
		select {
		case <-proc.done:
			log.Printf("warning: auto-started prismtraj (%s) exited early: %v; continuing", binPath, proc.waitErr)
			return nil
		default:
		}

		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		healthy := isPrismTrajHealthy(ctx, httpClient, ep.BaseURL)
		cancel()
		if healthy {
			log.Printf("prismd auto-started prismtraj (%s, pid=%d) at %s", binPath, cmd.Process.Pid, ep.BaseURL)
			return proc
		}
		if time.Now().After(deadline) {
			log.Printf("prismd auto-started prismtraj (%s, pid=%d) at %s (health check still warming up)", binPath, cmd.Process.Pid, ep.BaseURL)
			return proc
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// Stop sends SIGTERM to an auto-started prismtraj process and waits gracefully.
func (m *managedPrismTraj) Stop() {
	if m == nil || m.cmd == nil || m.cmd.Process == nil {
		return
	}
	m.stopOnce.Do(func() {
		select {
		case <-m.done:
			return
		default:
		}
		pid := m.cmd.Process.Pid
		log.Printf("stopping auto-started prismtraj (pid=%d)...", pid)
		_ = m.cmd.Process.Signal(syscall.SIGTERM)

		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-m.done:
			log.Printf("auto-started prismtraj (pid=%d) stopped cleanly", pid)
		case <-timer.C:
			log.Printf("auto-started prismtraj (pid=%d) did not exit after SIGTERM; sending SIGKILL", pid)
			_ = m.cmd.Process.Kill()
			<-m.done
		}
	})
}
