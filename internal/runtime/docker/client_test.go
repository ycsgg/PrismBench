package docker

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	gotArgs := fx.calls[0].args
	if len(gotArgs) != 12 ||
		gotArgs[0] != "network" || gotArgs[1] != "create" ||
		gotArgs[2] != "--driver" || gotArgs[3] != "bridge" ||
		gotArgs[4] != "--internal" || gotArgs[5] != "--subnet" ||
		gotArgs[7] != "--label" || gotArgs[8] != "prismbench.managed=true" ||
		gotArgs[9] != "--label" || gotArgs[10] != "prismbench.trial=tr_01" ||
		gotArgs[11] != "prism-tr_01-net" {
		t.Fatalf("network create args = %v", gotArgs)
	}
	_, poolNet, _ := net.ParseCIDR(DefaultSubnetPoolCIDR)
	subIP, subNet, parseErr := net.ParseCIDR(gotArgs[6])
	if parseErr != nil || !poolNet.Contains(subIP) {
		t.Fatalf("expected /28 subnet inside %s, got %q (err=%v)", DefaultSubnetPoolCIDR, gotArgs[6], parseErr)
	}
	if ones, _ := subNet.Mask.Size(); ones != DefaultSubnetPrefix {
		t.Fatalf("expected /%d subnet, got %q", DefaultSubnetPrefix, gotArgs[6])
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

func TestReapManagedCLIArgs(t *testing.T) {
	runCase := func(t *testing.T, extra map[string]string, wantPS, wantNetLS []string) {
		t.Helper()
		fx := &fakeExecutor{
			fn: func(args []string) (string, string, int, error) {
				if args[0] == "ps" {
					return "c1\nc2\n", "", 0, nil
				}
				if args[0] == "network" && len(args) > 1 && args[1] == "ls" {
					return "net1\n", "", 0, nil
				}
				return "", "", 0, nil
			},
		}
		cli := NewClientWithExecutor(fx)
		res, err := cli.ReapManaged(context.Background(), extra)
		if err != nil {
			t.Fatalf("ReapManaged: %v", err)
		}
		if !reflect.DeepEqual(res.RemovedContainers, []string{"c1", "c2"}) || !reflect.DeepEqual(res.RemovedNetworks, []string{"net1"}) {
			t.Fatalf("unexpected reap result: %+v", res)
		}
		if len(fx.calls) != 5 {
			t.Fatalf("call count = %d, want 5; calls=%v", len(fx.calls), fx.calls)
		}
		if !reflect.DeepEqual(fx.calls[0].args, wantPS) {
			t.Fatalf("call[0] = %v, want %v", fx.calls[0].args, wantPS)
		}
		// Container removals execute in parallel BEFORE network ls.
		rmCalls := []string{strings.Join(fx.calls[1].args, " "), strings.Join(fx.calls[2].args, " ")}
		sort.Strings(rmCalls)
		if !reflect.DeepEqual(rmCalls, []string{"rm -f c1", "rm -f c2"}) {
			t.Fatalf("rm calls = %v, want [rm -f c1, rm -f c2]", rmCalls)
		}
		if !reflect.DeepEqual(fx.calls[3].args, wantNetLS) {
			t.Fatalf("call[3] = %v, want %v", fx.calls[3].args, wantNetLS)
		}
		if !reflect.DeepEqual(fx.calls[4].args, []string{"network", "rm", "net1"}) {
			t.Fatalf("call[4] = %v, want [network rm net1]", fx.calls[4].args)
		}
	}

	t.Run("default_managed_filter", func(t *testing.T) {
		runCase(t, nil,
			[]string{"ps", "-aq", "--filter", "label=prismbench.managed=true"},
			[]string{"network", "ls", "-q", "--filter", "label=prismbench.managed=true"},
		)
	})

	t.Run("custom_job_label_filter", func(t *testing.T) {
		runCase(t, map[string]string{"prismbench.job": "job_42"},
			[]string{"ps", "-aq", "--filter", "label=prismbench.job=job_42", "--filter", "label=prismbench.managed=true"},
			[]string{"network", "ls", "-q", "--filter", "label=prismbench.job=job_42", "--filter", "label=prismbench.managed=true"},
		)
	})
}

func TestReapManagedParallelBoundedConcurrency(t *testing.T) {
	const totalContainers = 40
	var ids []string
	for i := 0; i < totalContainers; i++ {
		ids = append(ids, "c-"+strconv.Itoa(i))
	}

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var rmFinished atomic.Int32
	var netLSBeforeRM atomic.Bool

	fx := &fakeExecutor{
		fn: func(args []string) (string, string, int, error) {
			switch args[0] {
			case "ps":
				return strings.Join(ids, "\n") + "\n", "", 0, nil
			case "rm":
				cur := inFlight.Add(1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(10 * time.Millisecond)
				inFlight.Add(-1)
				rmFinished.Add(1)
				return "", "", 0, nil
			case "network":
				if len(args) > 1 && args[1] == "ls" {
					if rmFinished.Load() != totalContainers {
						netLSBeforeRM.Store(true)
					}
					return "net1\nnet2\n", "", 0, nil
				}
				return "", "", 0, nil
			}
			return "", "", 0, nil
		},
	}

	cli := NewClientWithExecutor(fx)
	res, err := cli.ReapManaged(context.Background(), nil)
	if err != nil {
		t.Fatalf("ReapManaged: %v", err)
	}
	if len(res.RemovedContainers) != totalContainers {
		t.Fatalf("RemovedContainers = %d, want %d", len(res.RemovedContainers), totalContainers)
	}
	if len(res.RemovedNetworks) != 2 {
		t.Fatalf("RemovedNetworks = %d, want 2", len(res.RemovedNetworks))
	}
	if netLSBeforeRM.Load() {
		t.Fatalf("network ls executed before all containers finished removing")
	}
	if peak := maxInFlight.Load(); peak < 2 || peak > 16 {
		t.Fatalf("peak parallel container rm concurrency = %d, want in [2, 16]", peak)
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
	wantCommit := []string{"commit", "prism-tr-modeb", "prismbench/trial-state-tr:tmp"}
	if !reflect.DeepEqual(fx.calls[2].args, wantCommit) {
		t.Fatalf("commit args = %v, want %v", fx.calls[2].args, wantCommit)
	}
	if err := cli.RemoveImage(ctx, "prismbench/trial-state-tr:tmp", true); err != nil {
		t.Fatalf("RemoveImage: %v", err)
	}
	wantRmi := []string{"rmi", "-f", "prismbench/trial-state-tr:tmp"}
	if !reflect.DeepEqual(fx.calls[3].args, wantRmi) {
		t.Fatalf("rmi args = %v, want %v", fx.calls[3].args, wantRmi)
	}
}

func TestBuildRunArgsResourceLimits(t *testing.T) {
	unlimited := buildRunArgs(RunOptions{
		Name:  "test-unlimited",
		Image: "alpine:latest",
		Cmd:   []string{"echo", "ok"},
	}, true)
	for _, flag := range []string{"--memory", "--cpus", "--pids-limit"} {
		if slices.Contains(unlimited, flag) {
			t.Fatalf("expected %s omitted when 0, got %v", flag, unlimited)
		}
	}

	limited := buildRunArgs(RunOptions{
		Name:      "test-limited",
		Image:     "alpine:latest",
		MemoryMB:  2048,
		CPUs:      1.5,
		PidsLimit: 256,
		Cmd:       []string{"echo", "ok"},
	}, true)

	assertPair := func(flag, val string) {
		t.Helper()
		idx := slices.Index(limited, flag)
		if idx < 0 || idx+1 >= len(limited) || limited[idx+1] != val {
			t.Fatalf("expected %s %s in %v", flag, val, limited)
		}
	}
	assertPair("--memory", "2048m")
	assertPair("--cpus", "1.50")
	assertPair("--pids-limit", "256")
}

func TestSubnetPoolAllocationRecyclingAndConcurrency(t *testing.T) {
	pool, err := NewSubnetPool(DefaultSubnetPoolCIDR, DefaultSubnetPrefix)
	if err != nil {
		t.Fatalf("NewSubnetPool: %v", err)
	}
	if pool.Capacity() != 16384 {
		t.Fatalf("expected 16384 /28 subnets in 10.200.0.0/14, got %d", pool.Capacity())
	}

	const workers = 200
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := make(map[string]bool, workers)
	releases := make([]func(), 0, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cidr, rel, err := pool.Allocate()
			if err != nil {
				t.Errorf("Allocate: %v", err)
				return
			}
			_, ipNet, parseErr := net.ParseCIDR(cidr)
			if parseErr != nil {
				t.Errorf("invalid CIDR %q: %v", cidr, parseErr)
				return
			}
			ones, bits := ipNet.Mask.Size()
			if ones != 28 || bits != 32 {
				t.Errorf("expected /28 IPv4 CIDR, got %s", cidr)
			}
			mu.Lock()
			if seen[cidr] {
				t.Errorf("duplicate CIDR allocated concurrently: %s", cidr)
			}
			seen[cidr] = true
			releases = append(releases, rel)
			mu.Unlock()
		}()
	}
	wg.Wait()

	if pool.InUseCount() != workers {
		t.Fatalf("expected %d subnets in use, got %d", workers, pool.InUseCount())
	}
	// Release all (calling twice to verify idempotency)
	for _, rel := range releases {
		rel()
		rel()
	}
	if pool.InUseCount() != 0 {
		t.Fatalf("expected 0 subnets in use after release, got %d", pool.InUseCount())
	}

	// Exhaust a tiny /26 pool (4 /28 subnets) and verify recycling works
	tiny, err := NewSubnetPool("10.200.0.0/26", 28)
	if err != nil {
		t.Fatalf("NewSubnetPool tiny: %v", err)
	}
	var tinyCIDRs []string
	var tinyRel []func()
	for i := 0; i < 4; i++ {
		c, rel, err := tiny.Allocate()
		if err != nil {
			t.Fatalf("tiny alloc %d: %v", i, err)
		}
		tinyCIDRs = append(tinyCIDRs, c)
		tinyRel = append(tinyRel, rel)
	}
	if _, _, err := tiny.Allocate(); err == nil {
		t.Fatalf("expected exhaustion error on 5th allocation")
	}
	tinyRel[1]()
	recycled, relAgain, err := tiny.Allocate()
	if err != nil || recycled != tinyCIDRs[1] {
		t.Fatalf("expected recycled %s, got %q (err=%v)", tinyCIDRs[1], recycled, err)
	}
	relAgain()
}

func TestCreateInternalNetworkOverlapRetryAndRecycle(t *testing.T) {
	var seenSubnets []string
	attempts := 0
	fx := &fakeExecutor{
		fn: func(args []string) (string, string, int, error) {
			if len(args) >= 2 && args[0] == "network" && args[1] == "create" {
				attempts++
				for i := 0; i < len(args)-1; i++ {
					if args[i] == "--subnet" {
						seenSubnets = append(seenSubnets, args[i+1])
					}
				}
				if attempts <= 2 {
					return "", "Error response from daemon: Pool overlaps with other one on this address space", 1, errors.New("exit status 1")
				}
			}
			return "", "", 0, nil
		},
	}

	cli := NewClientWithExecutor(fx)
	ctx := context.Background()
	if err := cli.CreateInternalNetwork(ctx, "prism-retry-net", map[string]string{ManagedLabelKey: "true"}); err != nil {
		t.Fatalf("CreateInternalNetwork should succeed on 3rd attempt: %v", err)
	}
	if attempts != 3 || len(seenSubnets) != 3 {
		t.Fatalf("expected 3 attempts with 3 subnets, got attempts=%d subnets=%v", attempts, seenSubnets)
	}
	if seenSubnets[0] == seenSubnets[1] || seenSubnets[1] == seenSubnets[2] || seenSubnets[0] == seenSubnets[2] {
		t.Fatalf("expected 3 distinct /28 subnets on overlap retry, got %v", seenSubnets)
	}
	// Only the winning network's subnet remains in use
	if cli.SubnetPool().InUseCount() != 1 {
		t.Fatalf("expected 1 subnet in use after winning retry, got %d", cli.SubnetPool().InUseCount())
	}

	if err := cli.RemoveNetwork(ctx, "prism-retry-net"); err != nil {
		t.Fatalf("RemoveNetwork: %v", err)
	}
	if cli.SubnetPool().InUseCount() != 0 {
		t.Fatalf("expected 0 subnets in use after RemoveNetwork, got %d", cli.SubnetPool().InUseCount())
	}
}

func TestCreateInternalNetworkAutoCleansStaleManagedNetwork(t *testing.T) {
	createAttempts := 0
	var disconnected, removedContainers, removedNets []string
	fx := &fakeExecutor{
		fn: func(args []string) (string, string, int, error) {
			if len(args) >= 2 && args[0] == "network" && args[1] == "create" {
				createAttempts++
				if createAttempts == 1 {
					return "", "Error response from daemon: network with name prism-tr_stale-net already exists", 1, errors.New("exit status 1")
				}
				return "", "", 0, nil
			}
			if len(args) >= 3 && args[0] == "network" && args[1] == "inspect" {
				return `{"Labels":{"prismbench.managed":"true"},"Containers":{"cid_orphan":{"Name":"prism-tr-stale-td-pod-web-1"}}}`, "", 0, nil
			}
			if len(args) >= 5 && args[0] == "network" && args[1] == "disconnect" {
				disconnected = append(disconnected, args[4])
				return "", "", 0, nil
			}
			if len(args) >= 3 && args[0] == "rm" && args[1] == "-f" {
				removedContainers = append(removedContainers, args[2])
				return "", "", 0, nil
			}
			if len(args) >= 3 && args[0] == "network" && args[1] == "rm" {
				removedNets = append(removedNets, args[2])
				return "", "", 0, nil
			}
			return "", "", 0, nil
		},
	}

	cli := NewClientWithExecutor(fx)
	ctx := context.Background()
	if err := cli.CreateInternalNetwork(ctx, "prism-tr_stale-net", map[string]string{ManagedLabelKey: "true"}); err != nil {
		t.Fatalf("CreateInternalNetwork should auto-clean stale managed network and succeed: %v", err)
	}
	if createAttempts != 2 {
		t.Fatalf("expected 2 network create attempts, got %d", createAttempts)
	}
	if len(disconnected) != 1 || disconnected[0] != "cid_orphan" {
		t.Fatalf("expected orphan disconnect, got %v", disconnected)
	}
	if len(removedContainers) != 1 || removedContainers[0] != "cid_orphan" {
		t.Fatalf("expected orphan container rm -f, got %v", removedContainers)
	}
	if len(removedNets) != 1 || removedNets[0] != "prism-tr_stale-net" {
		t.Fatalf("expected stale network rm, got %v", removedNets)
	}
}

func TestCreateInternalNetworkRefusesToCleanUnmanagedNetwork(t *testing.T) {
	removedAny := false
	fx := &fakeExecutor{
		fn: func(args []string) (string, string, int, error) {
			if len(args) >= 2 && args[0] == "network" && args[1] == "create" {
				return "", "Error response from daemon: network with name ext-net already exists", 1, errors.New("exit status 1")
			}
			if len(args) >= 2 && args[0] == "network" && args[1] == "inspect" {
				return `{"Labels":{"owner":"other"},"Containers":{}}`, "", 0, nil
			}
			if len(args) >= 2 && (args[0] == "rm" || (args[0] == "network" && args[1] == "rm")) {
				removedAny = true
			}
			return "", "", 0, nil
		},
	}

	cli := NewClientWithExecutor(fx)
	err := cli.CreateInternalNetwork(context.Background(), "ext-net", map[string]string{ManagedLabelKey: "true"})
	if err == nil {
		t.Fatal("expected error for unmanaged existing network")
	}
	if removedAny {
		t.Fatal("must never remove unmanaged Docker networks or containers")
	}
}

func TestRunDetachedPassesExtraNetworkAliases(t *testing.T) {
	fx := &fakeExecutor{
		fn: func(args []string) (string, string, int, error) {
			if args[0] == "create" {
				return "cid_alias_1\n", "", 0, nil
			}
			return "", "", 0, nil
		},
	}
	cli := NewClientWithExecutor(fx)
	cid, err := cli.RunDetached(context.Background(), RunOptions{
		Name:                "prism-tr_01-harness",
		Image:               "harness:local",
		Network:             "prism-tr_01-net",
		ExtraNetworks:       []string{"prism-tr_01-bench-target_net"},
		ExtraNetworkAliases: []string{"main", "attacker"},
	})
	if err != nil || cid != "cid_alias_1" {
		t.Fatalf("RunDetached: cid=%q err=%v", cid, err)
	}
	if len(fx.calls) != 3 {
		t.Fatalf("expected 3 docker calls (create, connect, start), got %d", len(fx.calls))
	}
	wantConnect := []string{"network", "connect", "--alias", "main", "--alias", "attacker", "prism-tr_01-bench-target_net", "prism-tr_01-harness"}
	if !reflect.DeepEqual(fx.calls[1].args, wantConnect) {
		t.Fatalf("connect args = %v, want %v", fx.calls[1].args, wantConnect)
	}
}

func TestSubnetPoolSkipCIDRs(t *testing.T) {
	pool, err := NewSubnetPool("10.200.0.0/14", 28)
	if err != nil {
		t.Fatalf("NewSubnetPool: %v", err)
	}
	// Pin cursor to 0 to deterministically exercise jumping past a contiguous occupied block.
	pool.cursor = 0
	// Simulate an entire /24 (16 /28s: 10.200.0.0/28..10.200.0.240/28) plus 10.200.1.0/28
	// plus an unrelated Docker network (172.17.0.0/16) already present in Docker.
	matched := pool.SkipCIDRs([]string{"172.17.0.0/16", "10.200.0.0/24", "10.200.1.0/28"})
	if matched != 17 {
		t.Fatalf("matched = %d, want 17", matched)
	}
	got, rel, err := pool.Allocate()
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	defer rel()
	if got != "10.200.1.16/28" {
		t.Fatalf("allocated %q after SkipCIDRs, want 10.200.1.16/28", got)
	}
}

func TestSubnetPoolRandomizesInitialCursor(t *testing.T) {
	firstCIDRs := make(map[string]bool)
	for i := 0; i < 16; i++ {
		p, err := NewSubnetPool(DefaultSubnetPoolCIDR, DefaultSubnetPrefix)
		if err != nil {
			t.Fatalf("NewSubnetPool: %v", err)
		}
		c, rel, err := p.Allocate()
		if err != nil {
			t.Fatalf("Allocate: %v", err)
		}
		rel()
		firstCIDRs[c] = true
	}
	if len(firstCIDRs) < 2 {
		t.Fatalf("expected randomized SubnetPool initial cursors across instances, got only %v", firstCIDRs)
	}
}

func TestCreateInternalNetworkRetryUpTo32(t *testing.T) {
	attempts := 0
	fx := &fakeExecutor{
		fn: func(args []string) (string, string, int, error) {
			if len(args) >= 2 && args[0] == "network" && args[1] == "create" {
				attempts++
				if attempts < 20 {
					return "", "Error response from daemon: Pool overlaps with other one on this address space", 1, errors.New("exit status 1")
				}
				return "", "", 0, nil
			}
			return "", "", 0, nil
		},
	}
	cli := NewClientWithExecutor(fx)
	if err := cli.CreateInternalNetwork(context.Background(), "prism-retry-20-net", map[string]string{ManagedLabelKey: "true"}); err != nil {
		t.Fatalf("CreateInternalNetwork should succeed within 32 retries: %v", err)
	}
	if attempts != 20 {
		t.Fatalf("attempts = %d, want 20", attempts)
	}
}

func TestCreateInternalNetworkSkipsLargeOccupiedBlockFromDocker(t *testing.T) {
	// Simulate 50 contiguous /28 subnets already occupied in Docker starting at slot 0.
	occupied := map[string]bool{}
	var liveList []string
	tmpPool, _ := NewSubnetPool(DefaultSubnetPoolCIDR, DefaultSubnetPrefix)
	tmpPool.cursor = 0
	for i := 0; i < 50; i++ {
		cidr, _, _ := tmpPool.Allocate()
		occupied[cidr] = true
		liveList = append(liveList, cidr)
	}

	var createAttempts int
	var chosenSubnet string
	fx := &fakeExecutor{
		fn: func(args []string) (string, string, int, error) {
			if len(args) >= 2 && args[0] == "network" && args[1] == "create" {
				createAttempts++
				for i := 0; i < len(args)-1; i++ {
					if args[i] == "--subnet" {
						chosenSubnet = args[i+1]
					}
				}
				if occupied[chosenSubnet] {
					return "", "Error response from daemon: invalid pool request: Pool overlaps with other one on this address space", 1, errors.New("exit status 1")
				}
				return "", "", 0, nil
			}
			if len(args) >= 3 && args[0] == "network" && args[1] == "ls" && args[2] == "-q" {
				return "net1\nnet2\n", "", 0, nil
			}
			if len(args) >= 2 && args[0] == "network" && args[1] == "inspect" {
				// Simulate partial inspect (one network removed concurrently -> exit 1 but stdout still valid).
				return strings.Join(liveList, " ") + "\n", "Error: No such network: net2", 1, errors.New("exit status 1")
			}
			return "", "", 0, nil
		},
	}

	cli := NewClientWithExecutor(fx)
	// Start cursor inside the occupied block so attempt 1 collides and triggers SkipCIDRs(ListLiveSubnets).
	cli.SubnetPool().cursor = 0
	if err := cli.CreateInternalNetwork(context.Background(), "prism-tr_058-net", map[string]string{ManagedLabelKey: "true"}); err != nil {
		t.Fatalf("CreateInternalNetwork should jump past 50 occupied /28s on attempt 2: %v", err)
	}
	if createAttempts != 2 {
		t.Fatalf("createAttempts = %d, want 2", createAttempts)
	}
	if occupied[chosenSubnet] {
		t.Fatalf("chosenSubnet %q was in occupied set", chosenSubnet)
	}
	// Slot 50 = 50 * 16 = 800 = 3*256 + 32 -> 10.200.3.32/28
	if chosenSubnet != "10.200.3.32/28" {
		t.Fatalf("chosenSubnet = %q, want 10.200.3.32/28", chosenSubnet)
	}
}

func TestReapManagedSecondPassRetriesOnlyFailed(t *testing.T) {
	var mu sync.Mutex
	rmAttempts := map[string]int{}
	var netLSSeenAfterPauseRemoved bool

	fx := &fakeExecutor{
		fn: func(args []string) (string, string, int, error) {
			switch args[0] {
			case "ps":
				return "c-netpause\nc-harness\nc-pod-web\n", "", 0, nil
			case "rm":
				cid := args[len(args)-1]
				mu.Lock()
				rmAttempts[cid]++
				attempt := rmAttempts[cid]
				mu.Unlock()
				// Simulate netpause failing on pass 1 while sharing containers are still removing,
				// then succeeding on conditional pass 2.
				if cid == "c-netpause" && attempt == 1 {
					return "", "Error response from daemon: cannot remove container: network namespace in use", 1, errors.New("exit status 1")
				}
				return "", "", 0, nil
			case "network":
				if len(args) > 1 && args[1] == "ls" {
					mu.Lock()
					netLSSeenAfterPauseRemoved = rmAttempts["c-netpause"] == 2
					mu.Unlock()
					return "net-1\n", "", 0, nil
				}
				return "", "", 0, nil
			}
			return "", "", 0, nil
		},
	}

	cli := NewClientWithExecutor(fx)
	res, err := cli.ReapManaged(context.Background(), map[string]string{"prismbench.attempt": "att_1"})
	if err != nil {
		t.Fatalf("ReapManaged: %v", err)
	}
	if !reflect.DeepEqual(res.RemovedContainers, []string{"c-netpause", "c-harness", "c-pod-web"}) {
		t.Fatalf("RemovedContainers = %v, want [c-netpause c-harness c-pod-web]", res.RemovedContainers)
	}
	if !reflect.DeepEqual(res.RemovedNetworks, []string{"net-1"}) {
		t.Fatalf("RemovedNetworks = %v, want [net-1]", res.RemovedNetworks)
	}
	if rmAttempts["c-netpause"] != 2 {
		t.Fatalf("c-netpause rm attempts = %d, want 2", rmAttempts["c-netpause"])
	}
	if rmAttempts["c-harness"] != 1 || rmAttempts["c-pod-web"] != 1 {
		t.Fatalf("already-removed containers must not be retried on pass 2: %v", rmAttempts)
	}
	if !netLSSeenAfterPauseRemoved {
		t.Fatalf("network removal must run only after pass 2 finishes removing c-netpause")
	}
}
