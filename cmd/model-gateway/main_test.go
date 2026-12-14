package main

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPauseModeBlocksUntilSIGTERM(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SIGTERM pause test targets POSIX container runtime")
	}

	binPath := filepath.Join(t.TempDir(), "model-gateway")
	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build model-gateway: %v\n%s", err, string(out))
	}

	cmd := exec.Command(binPath, "--pause")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatalf("StderrPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start --pause: %v", err)
	}

	ready := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(stderrPipe)
		for sc.Scan() {
			if strings.Contains(sc.Text(), "prism-trial-net-pause ready") {
				close(ready)
				return
			}
		}
	}()

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	// Wait until signal handler is installed and ready line is emitted.
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("--pause exited prematurely before ready: %v", err)
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("--pause did not emit ready marker")
	}

	// Verify it remains blocked after ready until signaled.
	select {
	case err := <-done:
		t.Fatalf("--pause exited prematurely after ready: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("--pause exited with error after SIGTERM: %v", err)
		}
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("--pause did not exit promptly after SIGTERM")
	}
}
