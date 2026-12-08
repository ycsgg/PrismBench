package docker

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordedCall struct {
	args []string
}

type fakeExecutor struct {
	mu    sync.Mutex
	calls []recordedCall
	fn    func(args []string) (string, string, int, error)
}

func (f *fakeExecutor) Run(_ context.Context, args ...string) (string, string, int, error) {
	f.mu.Lock()
	cp := make([]string, len(args))
	copy(cp, args)
	f.calls = append(f.calls, recordedCall{args: cp})
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		return fn(cp)
	}
	return "", "", 0, nil
}

func TestDockerClientNetworkAndDualNIC(t *testing.T) {
	fx := &fakeExecutor{
		fn: func(args []string) (string, string, int, error) {
			if len(args) > 0 && args[0] == "port" {
				return "0.0.0.0:55555\n127.0.0.1:54321\n", "", 0, nil
			}
			if len(args) > 0 && args[0] == "run" {
				return "cid_12345\n", "", 0, nil
			}
			if len(args) > 0 && args[0] == "wait" {
				return "0\n", "", 0, nil
			}
			return "", "", 0, nil
		},
	}
	cli := NewClientWithExecutor(fx)
	ctx := context.Background()

	labels := map[string]string{
		ManagedLabelKey:    "true",
		"prismbench.trial": "tr_01",
	}
	if err := cli.CreateInternalNetwork(ctx, "prism-tr_01-net", labels); err != nil {
		t.Fatalf("CreateInternalNetwork: %v", err)
	}
	wantNet := []string{
		"network", "create", "--driver", "bridge", "--internal",
		"--label", "prismbench.managed=true",
		"--label", "prismbench.trial=tr_01",
		"prism-tr_01-net",
	}
	if !reflect.DeepEqual(fx.calls[0].args, wantNet) {
		t.Fatalf("network create args = %v, want %v", fx.calls[0].args, wantNet)
	}

	cid, err := cli.RunDetached(ctx, RunOptions{
		Name:         "prism-tr_01-gw",
		Image:        "prismbench/model-gateway:local",
		PublishPorts: []string{"127.0.0.1:0:8080"},
		ExtraHosts:   []string{"host.docker.internal:host-gateway"},
		Labels:       labels,
		Mounts:       []Mount{{HostPath: "/tmp/gw.yaml", ContainerPath: "/etc/gateway/config.yaml", ReadOnly: true}},
		Cmd:          []string{"--config", "/etc/gateway/config.yaml"},
	})
	if err != nil || cid != "cid_12345" {
		t.Fatalf("RunDetached: cid=%q err=%v", cid, err)
	}

	if err := cli.ConnectNetwork(ctx, "prism-tr_01-net", "prism-tr_01-gw", "model-gateway"); err != nil {
		t.Fatalf("ConnectNetwork: %v", err)
	}
	wantConn := []string{"network", "connect", "--alias", "model-gateway", "prism-tr_01-net", "prism-tr_01-gw"}
	if !reflect.DeepEqual(fx.calls[2].args, wantConn) {
		t.Fatalf("connect args = %v, want %v", fx.calls[2].args, wantConn)
	}

	addr, err := cli.Port(ctx, "prism-tr_01-gw", "8080/tcp")
	if err != nil || addr != "127.0.0.1:54321" {
		t.Fatalf("Port: got %q err=%v", addr, err)
	}

	exitCode, err := cli.WaitContainer(ctx, "prism-tr_01-gw")
	if err != nil || exitCode != 0 {
		t.Fatalf("WaitContainer: code=%d err=%v", exitCode, err)
	}
}

func TestReapManaged(t *testing.T) {
	fx := &fakeExecutor{
		fn: func(args []string) (string, string, int, error) {
			if args[0] == "ps" {
				return "c1\nc2\n", "", 0, nil
			}
			if args[0] == "network" && args[1] == "ls" {
				return "net1\n", "", 0, nil
			}
			return "", "", 0, nil
		},
	}
	cli := NewClientWithExecutor(fx)
	res, err := cli.ReapManaged(context.Background(), nil)
	if err != nil {
		t.Fatalf("ReapManaged: %v", err)
	}
	if len(res.RemovedContainers) != 2 || len(res.RemovedNetworks) != 1 {
		t.Fatalf("unexpected reap result: %+v", res)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWaitForHTTPHealthAndFile(t *testing.T) {
	attempts := 0
	hc := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			attempts++
			code := http.StatusServiceUnavailable
			if attempts >= 2 {
				code = http.StatusOK
			}
			return &http.Response{
				StatusCode: code,
				Body:       io.NopCloser(strings.NewReader("ok")),
			}, nil
		}),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := WaitForHTTPHealth(ctx, hc, "http://127.0.0.1:9999/healthz", 10*time.Millisecond); err != nil {
		t.Fatalf("WaitForHTTPHealth: %v", err)
	}
	if attempts < 2 {
		t.Fatalf("expected >=2 poll attempts, got %d", attempts)
	}

	caPath := filepath.Join(t.TempDir(), "netdock-ca.crt")
	go func() {
		time.Sleep(25 * time.Millisecond)
		_ = os.WriteFile(caPath, []byte("-----BEGIN CERTIFICATE-----\nFAKE\n"), 0o644)
	}()
	if err := WaitForFile(ctx, caPath, 10*time.Millisecond); err != nil {
		t.Fatalf("WaitForFile: %v", err)
	}
}

func TestImageMountInspectEnvCommitAndRemoveImage(t *testing.T) {
	fx := &fakeExecutor{
		fn: func(args []string) (string, string, int, error) {
			if len(args) >= 2 && args[0] == "image" && args[1] == "inspect" {
				return `["PATH=/opt/app-venv/bin:/usr/local/bin:/usr/bin:/bin","PYTHON_VERSION=3.12"]` + "\n", "", 0, nil
			}
			if len(args) > 0 && args[0] == "run" {
				return "cid_modeb\n", "", 0, nil
			}
			return "", "", 0, nil
		},
	}
	cli := NewClientWithExecutor(fx)
	ctx := context.Background()

	env, err := cli.InspectImageEnv(ctx, "prismbench/task-py:abc")
	if err != nil {
		t.Fatalf("InspectImageEnv: %v", err)
	}
	if env["PATH"] != "/opt/app-venv/bin:/usr/local/bin:/usr/bin:/bin" {
		t.Fatalf("unexpected image PATH: %q", env["PATH"])
	}

	_, err = cli.RunDetached(ctx, RunOptions{
		Name:  "prism-tr-modeb",
		Image: "prismbench/task-py:abc",
		Mounts: []Mount{
			{Type: "image", HostPath: "prismbench/harness-layer-codex:local", ContainerPath: "/opt/prism-harness", ReadOnly: true},
			{HostPath: "/tmp/ws", ContainerPath: "/workspace", ReadOnly: false},
		},
	})
	if err != nil {
		t.Fatalf("RunDetached: %v", err)
	}
	runLine := strings.Join(fx.calls[1].args, " ")
	if !strings.Contains(runLine, "--mount type=image,source=prismbench/harness-layer-codex:local,destination=/opt/prism-harness,readonly") {
		t.Fatalf("expected type=image readonly mount in docker run args: %s", runLine)
	}
	if !strings.Contains(runLine, "-v /tmp/ws:/workspace:rw") {
		t.Fatalf("expected workspace bind mount in docker run args: %s", runLine)
	}

	if err := cli.CommitContainer(ctx, "prism-tr-modeb", "prismbench/trial-state-tr:tmp"); err != nil {
		t.Fatalf("CommitContainer: %v", err)
	}
	if err := cli.RemoveImage(ctx, "prismbench/trial-state-tr:tmp", true); err != nil {
		t.Fatalf("RemoveImage: %v", err)
	}
}
