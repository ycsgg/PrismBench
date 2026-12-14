package tooldock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"gopkg.in/yaml.v3"
)

type fakeCmdRunner struct {
	calls [][]string
	onRun func(name string, args []string)
}

func (f *fakeCmdRunner) Run(_ context.Context, name string, args ...string) (string, string, error) {
	call := append([]string{name}, args...)
	f.calls = append(f.calls, call)
	if f.onRun != nil {
		f.onRun(name, args)
	}
	return "", "", nil
}

type fakeDockerExec struct {
	calls [][]string
	fn    func(args []string) (string, string, int, error)
}

func (f *fakeDockerExec) Run(_ context.Context, args ...string) (string, string, int, error) {
	cp := make([]string, len(args))
	copy(cp, args)
	f.calls = append(f.calls, cp)
	if f.fn != nil {
		return f.fn(cp)
	}
	return "", "", 0, nil
}

func TestSharedPoolAttachMountsAndEnv(t *testing.T) {
	outDir := t.TempDir()
	profilePath := filepath.Join(outDir, "tooldock-profile.sh")
	if err := os.WriteFile(profilePath, []byte("export PATH=/opt/tool-shims/bin:$PATH\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(Config{})
	assets := []*domain.Asset{
		{
			ID:   "cyber-shared",
			Kind: domain.AssetKindToolset,
			Spec: map[string]any{
				"project": "cyber-pool",
				"out_dir": outDir,
			},
		},
	}

	att, err := mgr.Prepare(context.Background(), "tr_shared_01", t.TempDir(), assets)
	if err != nil {
		t.Fatalf("Prepare shared pool: %v", err)
	}
	if att.Mode != ModeSharedPool || att.Project != "cyber-pool" {
		t.Fatalf("unexpected attachment mode/project: %+v", att)
	}
	if len(att.Mounts) != 3 {
		t.Fatalf("expected 3 mounts (bus, shims, profile.sh), got %+v", att.Mounts)
	}
	if att.Mounts[0].HostPath != "cyber-pool-toolbus-bus" || !att.Mounts[0].ReadOnly ||
		att.Mounts[1].HostPath != "cyber-pool-toolbus-shims" || !att.Mounts[1].ReadOnly ||
		att.Mounts[2].ContainerPath != "/etc/profile.d/tooldock.sh" {
		t.Fatalf("unexpected shared mounts: %+v", att.Mounts)
	}
	if att.Env["TOOLBUS_SOCKET_DIR"] != "/run/toolbus" || att.Env["TOOLBUS_CLIENT_ID"] != "tr_shared_01" {
		t.Fatalf("unexpected ToolBus env: %+v", att.Env)
	}
	// Shared pool cleanup must be a no-op
	if err := att.Cleanup(context.Background()); err != nil {
		t.Fatalf("shared cleanup failed: %v", err)
	}
}

func TestEphemeralStackMergesStackedPodsAndCleansUp(t *testing.T) {
	ws := t.TempDir()
	stackPath := filepath.Join(ws, "tooldock.yaml")
	if err := os.WriteFile(stackPath, []byte("version: 1\nproject: base-stack\npods:\n  web: {}\n  re: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	trialDir := filepath.Join(t.TempDir(), "tr_ephem_01")

	dockerFx := &fakeDockerExec{}
	cmdFx := &fakeCmdRunner{
		onRun: func(_ string, args []string) {
			// Simulate `tooldock render` emitting tooldock-profile.sh
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "-o" {
					_ = os.WriteFile(filepath.Join(args[i+1], "tooldock-profile.sh"), []byte("# hook\n"), 0o644)
				}
			}
		},
	}

	mgr := NewManager(Config{
		ToolDockBin:  "/usr/local/bin/tooldock",
		WorkspaceDir: ws,
		Docker:       docker.NewClientWithExecutor(dockerFx),
		Runner:       cmdFx,
	})

	stackedAssets := []*domain.Asset{
		{
			ID:   "web-tools",
			Kind: domain.AssetKindToolset,
			Spec: map[string]any{
				"tooldock_yaml": "tooldock.yaml",
				"pods":          []any{"web", "common"},
			},
		},
		{
			ID:   "reverse-tools",
			Kind: domain.AssetKindToolset,
			Spec: map[string]any{
				"pods": []any{"common", "re"},
			},
		},
	}

	att, err := mgr.Prepare(context.Background(), "tr_ephem_01", trialDir, stackedAssets)
	if err != nil {
		t.Fatalf("Prepare ephemeral: %v", err)
	}
	if att.Mode != ModeEphemeralStack {
		t.Fatalf("expected ephemeral_stack mode, got %q", att.Mode)
	}
	wantPods := []string{"web", "common", "re"}
	if !reflect.DeepEqual(att.Pods, wantPods) {
		t.Fatalf("merged pods = %v, want %v", att.Pods, wantPods)
	}
	if len(cmdFx.calls) != 1 {
		t.Fatalf("expected 1 tooldock render call, got %d", len(cmdFx.calls))
	}
	renderLine := strings.Join(cmdFx.calls[0], " ")
	if !strings.Contains(renderLine, "render") || !strings.Contains(renderLine, "--pods web,common,re") || !strings.Contains(renderLine, "--no-harness") {
		t.Fatalf("unexpected tooldock render args: %s", renderLine)
	}
	if len(dockerFx.calls) != 1 || !strings.Contains(strings.Join(dockerFx.calls[0], " "), "compose -f") || !strings.Contains(strings.Join(dockerFx.calls[0], " "), "up -d") {
		t.Fatalf("expected docker compose up -d, got %v", dockerFx.calls)
	}
	if len(att.Mounts) != 3 {
		t.Fatalf("expected 3 mounts including tooldock-profile.sh, got %+v", att.Mounts)
	}

	// Verify cleanup triggers docker compose down -v
	if err := att.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if len(dockerFx.calls) != 2 || !strings.Contains(strings.Join(dockerFx.calls[1], " "), "down -v") {
		t.Fatalf("expected docker compose down -v on cleanup, got %v", dockerFx.calls)
	}
}

func TestMetadataOnlyToolsetSkipsCleanly(t *testing.T) {
	mgr := NewManager(Config{})
	att, err := mgr.Prepare(context.Background(), "tr_meta", t.TempDir(), []*domain.Asset{
		{
			ID:   "cyber-basic",
			Kind: domain.AssetKindToolset,
			Spec: map[string]any{"exposure_mode": "cli"},
		},
	})
	if err != nil {
		t.Fatalf("metadata-only toolset should not error: %v", err)
	}
	if att.Mode != ModeNone || len(att.Mounts) != 0 || len(att.Notes) == 0 {
		t.Fatalf("expected clean ModeNone skip with note, got %+v", att)
	}
}

func TestEphemeralStackInjectsCompactSubnetAndRecyclesOnCleanup(t *testing.T) {
	ws := t.TempDir()
	stackPath := filepath.Join(ws, "tooldock.yaml")
	if err := os.WriteFile(stackPath, []byte("version: 1\nproject: base-stack\npods:\n  web: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	trialDir := filepath.Join(t.TempDir(), "tr_subnet_01")

	upAttempts := 0
	dockerFx := &fakeDockerExec{
		fn: func(args []string) (string, string, int, error) {
			if len(args) >= 4 && args[0] == "compose" && args[3] == "up" {
				upAttempts++
				if upAttempts == 1 {
					return "", "Error response from daemon: Pool overlaps with other one on this address space", 1, errors.New("exit status 1")
				}
			}
			return "", "", 0, nil
		},
	}
	cmdFx := &fakeCmdRunner{
		onRun: func(_ string, args []string) {
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "-o" {
					outDir := args[i+1]
					// Emit a realistic docker-compose.generated.yml with existing services & custom network
					composeYAML := `services:
  toolbus:
    image: tooldock/toolbus:local
networks:
  custom_net:
    driver: bridge
volumes:
  toolbus-bus: {}
`
					_ = os.WriteFile(filepath.Join(outDir, "docker-compose.generated.yml"), []byte(composeYAML), 0o644)
					_ = os.WriteFile(filepath.Join(outDir, "tooldock-profile.sh"), []byte("# hook\n"), 0o644)
				}
			}
		},
	}

	dockerCli := docker.NewClientWithExecutor(dockerFx)
	mgr := NewManager(Config{
		ToolDockBin:  "/usr/local/bin/tooldock",
		WorkspaceDir: ws,
		Docker:       dockerCli,
		Runner:       cmdFx,
	})

	att, err := mgr.Prepare(context.Background(), "tr_subnet_01", trialDir, []*domain.Asset{
		{
			ID:   "web-tools",
			Kind: domain.AssetKindToolset,
			Spec: map[string]any{"tooldock_yaml": "tooldock.yaml", "pods": []any{"web"}},
		},
	})
	if err != nil {
		t.Fatalf("Prepare ephemeral with subnet injection: %v", err)
	}
	if upAttempts != 2 {
		t.Fatalf("expected compose up overlap retry (2 attempts), got %d", upAttempts)
	}
	if dockerCli.SubnetPool().InUseCount() != 1 {
		t.Fatalf("expected 1 /28 subnet held by ephemeral compose stack, got %d", dockerCli.SubnetPool().InUseCount())
	}

	// Inspect rewritten docker-compose.generated.yml
	composeRaw, err := os.ReadFile(filepath.Join(trialDir, "tooldock", "docker-compose.generated.yml"))
	if err != nil {
		t.Fatalf("read rewritten compose: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(composeRaw, &doc); err != nil {
		t.Fatalf("parse rewritten compose: %v", err)
	}
	if _, ok := doc["services"].(map[string]any)["toolbus"]; !ok {
		t.Fatalf("existing service lost during subnet injection: %s", string(composeRaw))
	}
	nets := doc["networks"].(map[string]any)
	if _, ok := nets["custom_net"]; !ok {
		t.Fatalf("existing custom_net lost during subnet injection: %s", string(composeRaw))
	}
	defNet := nets["default"].(map[string]any)
	ipam := defNet["ipam"].(map[string]any)
	cfgList := ipam["config"].([]any)
	subnet, _ := cfgList[0].(map[string]any)["subnet"].(string)
	_, poolNet, _ := net.ParseCIDR(docker.DefaultSubnetPoolCIDR)
	subIP, subNet, parseErr := net.ParseCIDR(subnet)
	if parseErr != nil || !poolNet.Contains(subIP) {
		t.Fatalf("expected injected /28 subnet in %s, got %q (err=%v)", docker.DefaultSubnetPoolCIDR, subnet, parseErr)
	}
	if ones, _ := subNet.Mask.Size(); ones != docker.DefaultSubnetPrefix {
		t.Fatalf("expected /%d subnet, got %q", docker.DefaultSubnetPrefix, subnet)
	}

	// Cleanup must call compose down -v AND recycle the /28 subnet!
	if err := att.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if dockerCli.SubnetPool().InUseCount() != 0 {
		t.Fatalf("expected 0 subnets in use after Cleanup, got %d", dockerCli.SubnetPool().InUseCount())
	}
}

func TestEphemeralStackPassesNativeLayersFlags(t *testing.T) {
	ws := t.TempDir()
	stackPath := filepath.Join(ws, "tooldock.yaml")
	if err := os.WriteFile(stackPath, []byte("version: 1\nproject: base-stack\npods:\n  py-tools:\n    image: debian:bookworm-slim\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	runCase := func(t *testing.T, assets []*domain.Asset, wantArgsSubstr []string) {
		t.Helper()
		dockerFx := &fakeDockerExec{}
		cmdFx := &fakeCmdRunner{
			onRun: func(_ string, args []string) {
				for i := 0; i < len(args)-1; i++ {
					if args[i] == "-o" {
						_ = os.WriteFile(filepath.Join(args[i+1], "tooldock-profile.sh"), []byte("# hook\n"), 0o644)
					}
				}
			},
		}
		mgr := NewManager(Config{
			ToolDockBin:  "/usr/local/bin/tooldock",
			WorkspaceDir: ws,
			Docker:       docker.NewClientWithExecutor(dockerFx),
			Runner:       cmdFx,
		})
		if _, err := mgr.Prepare(context.Background(), "tr_layers", t.TempDir(), assets); err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		if len(cmdFx.calls) != 1 {
			t.Fatalf("expected 1 tooldock call, got %d", len(cmdFx.calls))
		}
		line := strings.Join(cmdFx.calls[0], " ")
		for _, want := range wantArgsSubstr {
			if !strings.Contains(line, want) {
				t.Fatalf("expected render args %q to contain %q", line, want)
			}
		}
	}

	// Case 1: layer-only toolset -> --pods none --layers pkg-crypto-py
	runCase(t, []*domain.Asset{{
		ID:   "crypto-libs",
		Kind: domain.AssetKindToolset,
		Spec: map[string]any{"tooldock_yaml": "tooldock.yaml", "layers": []any{"pkg-crypto-py"}},
	}}, []string{"--pods none", "--layers pkg-crypto-py", "--no-harness"})

	// Case 2: stacked pods + layers -> forwarded verbatim to ToolDock
	runCase(t, []*domain.Asset{
		{
			ID:   "pwntools",
			Kind: domain.AssetKindToolset,
			Spec: map[string]any{"tooldock_yaml": "tooldock.yaml", "pods": []any{"pwn"}, "layers": []any{"pkg-pwn-py"}},
		},
		{
			ID:   "crypto-libs",
			Kind: domain.AssetKindToolset,
			Spec: map[string]any{"tooldock_yaml": "tooldock.yaml", "layers": []any{"pkg-crypto-py"}},
		},
		{
			ID:   "web-pentest",
			Kind: domain.AssetKindToolset,
			Spec: map[string]any{"tooldock_yaml": "tooldock.yaml", "pods": []any{"web", "net"}, "layers": []any{"pkg-web-py"}},
		},
	}, []string{"--pods pwn,web,net", "--layers pkg-pwn-py,pkg-crypto-py,pkg-web-py", "--no-harness"})
}

func TestPatchGeneratedComposeSandboxIsolation(t *testing.T) {
	dir := t.TempDir()
	composePath := filepath.Join(dir, "docker-compose.generated.yml")
	orig := `services:
  pod-web:
    image: prismbench/tool-pod-web:local
    environment:
      - EXISTING=1
    volumes:
      - /tmp/ws:/workspace
  pod-pwn:
    image: prismbench/tool-pod-pwn:local
    environment:
      FOO: bar
    volumes:
      - /tmp/ws:/workspace
  tool-broker:
    image: tooldock/toolbus:local
`
	if err := os.WriteFile(composePath, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	err := patchGeneratedCompose(composePath, "10.200.9.0/28", PrepareOptions{
		DefaultNetInternal: true,
		ExternalNetworks:   []string{"prism-tr1-net", "prism-tr1-bench-target_net"},
		PodEnv: map[string]string{
			"HTTP_PROXY":         "http://netdock-proxy:8081",
			"NO_PROXY":           "model-gateway,localhost,127.0.0.1,target",
			"TOOLBUS_TRACE_FILE": "/logs/tool_trace.jsonl",
		},
		PodMounts: []docker.Mount{
			{HostPath: "/tmp/logs", ContainerPath: "/logs", ReadOnly: false},
			{HostPath: "/tmp/ca/netdock-ca.crt", ContainerPath: "/etc/prismbench/netdock-ca.crt", ReadOnly: true},
		},
	})
	if err != nil {
		t.Fatalf("patchGeneratedCompose: %v", err)
	}
	raw, err := os.ReadFile(composePath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal patched compose: %v", err)
	}
	nets := doc["networks"].(map[string]any)
	defNet := nets["default"].(map[string]any)
	if defNet["internal"] != true {
		t.Fatalf("expected networks.default.internal=true, got %v", defNet)
	}
	for _, wantNet := range []string{"prism-tr1-net", "prism-tr1-bench-target_net"} {
		ext, ok := nets[wantNet].(map[string]any)
		if !ok || ext["external"] != true {
			t.Fatalf("expected external network %q, got %v", wantNet, nets[wantNet])
		}
	}
	svcs := doc["services"].(map[string]any)
	for _, podName := range []string{"pod-web", "pod-pwn"} {
		svc := svcs[podName].(map[string]any)
		svcNets := fmt.Sprint(svc["networks"])
		if !strings.Contains(svcNets, "prism-tr1-net") || !strings.Contains(svcNets, "prism-tr1-bench-target_net") {
			t.Fatalf("%s missing attached external networks: %v", podName, svc["networks"])
		}
		env := svc["environment"].(map[string]any)
		if env["HTTP_PROXY"] != "http://netdock-proxy:8081" || env["TOOLBUS_TRACE_FILE"] != "/logs/tool_trace.jsonl" {
			t.Fatalf("%s missing injected env: %v", podName, env)
		}
		vols := fmt.Sprint(svc["volumes"])
		if !strings.Contains(vols, "/tmp/logs:/logs") || !strings.Contains(vols, "/tmp/ca/netdock-ca.crt:/etc/prismbench/netdock-ca.crt:ro") {
			t.Fatalf("%s missing injected mounts: %v", podName, svc["volumes"])
		}
	}
	// tool-broker should remain untouched
	broker := svcs["tool-broker"].(map[string]any)
	if _, hasEnv := broker["environment"]; hasEnv {
		t.Fatalf("tool-broker should not receive pod env injection: %v", broker)
	}
}

func TestThreeTierLazyConfigOverrides(t *testing.T) {
	baseYAML := []byte(`version: 1
project: base
toolbus:
  broker:
    enabled: true
    lazy: true
    idle_timeout_sec: 180
pods:
  pwn:
    image: pwn:local
    lazy: false
  browser:
    image: browser:local
    lazy: true
    idle_timeout_sec: 180
  sage:
    image: sage:local
    lazy: true
    idle_timeout_sec: 240
`)

	parseDoc := func(t *testing.T, raw []byte) map[string]any {
		t.Helper()
		var doc map[string]any
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal yaml: %v", err)
		}
		return doc
	}

	// Tier 1 default (auto, no overrides)
	t.Run("Tier1Defaults", func(t *testing.T) {
		out, err := rewriteTrialStackYAML(baseYAML, "p1", "/tmp/ws", lazyOverrides{mode: LazyModeAuto})
		if err != nil {
			t.Fatal(err)
		}
		doc := parseDoc(t, out)
		pods := doc["pods"].(map[string]any)
		if pods["pwn"].(map[string]any)["lazy"] != false {
			t.Fatalf("expected pwn lazy=false, got %v", pods["pwn"])
		}
		if pods["browser"].(map[string]any)["lazy"] != true || pods["sage"].(map[string]any)["lazy"] != true {
			t.Fatalf("expected browser & sage lazy=true, got %v", pods)
		}
	})

	// Tier 2 toolset overrides: lazy_pods flips pwn->true, eager_pods flips browser->false, idle_timeout_sec overrides per-pod too.
	t.Run("Tier2ToolsetOverrides", func(t *testing.T) {
		out, err := rewriteTrialStackYAML(baseYAML, "p2", "/tmp/ws", lazyOverrides{
			mode:           LazyModeAuto,
			lazyPods:       []string{"pwn", "browser"},
			eagerPods:      []string{"browser"}, // eager wins over lazy on tie
			idleTimeoutSec: 45,
		})
		if err != nil {
			t.Fatal(err)
		}
		doc := parseDoc(t, out)
		pods := doc["pods"].(map[string]any)
		if pods["pwn"].(map[string]any)["lazy"] != true {
			t.Fatalf("expected pwn lazy=true via Tier 2 lazy_pods")
		}
		if pods["browser"].(map[string]any)["lazy"] != false {
			t.Fatalf("expected browser lazy=false via Tier 2 eager_pods")
		}
		if pods["sage"].(map[string]any)["idle_timeout_sec"] != 45 {
			t.Fatalf("expected sage idle_timeout_sec=45, got %v", pods["sage"])
		}
		broker := doc["toolbus"].(map[string]any)["broker"].(map[string]any)
		if broker["idle_timeout_sec"] != 45 {
			t.Fatalf("expected broker idle_timeout_sec=45, got %v", broker)
		}
	})

	// Tier 3 LazyMode="always" forces every pod lazy + overrides idle timeout.
	t.Run("Tier3Always", func(t *testing.T) {
		out, err := rewriteTrialStackYAML(baseYAML, "p3", "/tmp/ws", lazyOverrides{
			mode:           LazyModeAlways,
			eagerPods:      []string{"pwn"},
			idleTimeoutSec: 15,
		})
		if err != nil {
			t.Fatal(err)
		}
		doc := parseDoc(t, out)
		pods := doc["pods"].(map[string]any)
		for _, name := range []string{"pwn", "browser", "sage"} {
			pm := pods[name].(map[string]any)
			if pm["lazy"] != true || pm["idle_timeout_sec"] != 15 {
				t.Fatalf("expected %s lazy=true idle=15 under LazyMode=always, got %v", name, pm)
			}
		}
	})

	// Tier 3 LazyMode="off" disables broker & forces every pod eager.
	t.Run("Tier3Off", func(t *testing.T) {
		out, err := rewriteTrialStackYAML(baseYAML, "p4", "/tmp/ws", lazyOverrides{
			mode:     LazyModeOff,
			lazyPods: []string{"sage"},
		})
		if err != nil {
			t.Fatal(err)
		}
		doc := parseDoc(t, out)
		broker := doc["toolbus"].(map[string]any)["broker"].(map[string]any)
		if broker["enabled"] != false || broker["lazy"] != false {
			t.Fatalf("expected broker disabled under LazyMode=off, got %v", broker)
		}
		pods := doc["pods"].(map[string]any)
		for _, name := range []string{"pwn", "browser", "sage"} {
			if pods[name].(map[string]any)["lazy"] != false {
				t.Fatalf("expected %s lazy=false under LazyMode=off, got %v", name, pods[name])
			}
		}
	})
}

func TestPatchBrokerConfigAndComposeBrokerIsolation(t *testing.T) {
	dir := t.TempDir()
	composePath := filepath.Join(dir, "docker-compose.generated.yml")
	brokerPath := filepath.Join(dir, "broker.json")

	origCompose := `services:
  pod-pwn:
    image: prismbench/tool-pod-pwn:local
  tooldock-broker:
    image: tooldock/toolbus:local
`
	origBroker := `{
  "project": "prism-tr1-td",
  "pods": {
    "sage": {
      "pod": "sage",
      "lazy": true,
      "image": "prismbench/tool-pod-sage:local",
      "compose_network": "prism-tr1-td_default",
      "mounts": [
        {"type": "bind", "source": "/tmp/ws", "target": "/workspace"}
      ]
    }
  }
}`
	if err := os.WriteFile(composePath, []byte(origCompose), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(brokerPath, []byte(origBroker), 0o644); err != nil {
		t.Fatal(err)
	}

	opts := PrepareOptions{
		DefaultNetInternal: true,
		ExternalNetworks:   []string{"prism-tr1-net", "prism-tr1-bench-target_net"},
		PodEnv: map[string]string{
			"HTTP_PROXY":         "http://netdock-proxy:8081",
			"NO_PROXY":           "model-gateway,localhost,127.0.0.1",
			"SSL_CERT_FILE":      "/etc/prismbench/netdock-ca.crt",
			"TOOLBUS_TRACE_FILE": "/logs/tool_trace.jsonl",
		},
		PodMounts: []docker.Mount{
			{HostPath: "/tmp/logs", ContainerPath: "/logs", ReadOnly: false},
			{HostPath: "/tmp/ca/netdock-ca.crt", ContainerPath: "/etc/prismbench/netdock-ca.crt", ReadOnly: true},
		},
		Labels: map[string]string{
			"prismbench.managed": "true",
			"prismbench.trial":   "tr1",
		},
	}

	if err := patchGeneratedCompose(composePath, "10.200.5.0/28", opts); err != nil {
		t.Fatalf("patchGeneratedCompose: %v", err)
	}
	active, err := patchBrokerConfig(brokerPath, opts)
	if err != nil || !active {
		t.Fatalf("patchBrokerConfig: active=%v err=%v", active, err)
	}

	// Verify tooldock-broker gets labels ONLY (no ExternalNetworks, no PodEnv, no PodMounts).
	rawComp, _ := os.ReadFile(composePath)
	var compDoc map[string]any
	_ = yaml.Unmarshal(rawComp, &compDoc)
	brokerSvc := compDoc["services"].(map[string]any)["tooldock-broker"].(map[string]any)
	if _, hasEnv := brokerSvc["environment"]; hasEnv {
		t.Fatalf("tooldock-broker must not receive pod env: %v", brokerSvc)
	}
	if _, hasNets := brokerSvc["networks"]; hasNets {
		t.Fatalf("tooldock-broker must not receive external networks: %v", brokerSvc)
	}
	if _, hasVols := brokerSvc["volumes"]; hasVols {
		t.Fatalf("tooldock-broker must not receive pod mounts: %v", brokerSvc)
	}
	bLabels := brokerSvc["labels"].(map[string]any)
	if bLabels["prismbench.managed"] != "true" || bLabels["prismbench.trial"] != "tr1" {
		t.Fatalf("tooldock-broker missing prismbench tracking labels: %v", bLabels)
	}

	// Verify broker.json lazy pod spec received full NetDock isolation & cleanup_on_exit=true.
	rawBr, _ := os.ReadFile(brokerPath)
	var brDoc map[string]any
	if err := json.Unmarshal(rawBr, &brDoc); err != nil {
		t.Fatalf("unmarshal patched broker.json: %v", err)
	}
	if brDoc["cleanup_on_exit"] != true {
		t.Fatalf("expected cleanup_on_exit=true, got %v", brDoc["cleanup_on_exit"])
	}
	sagePod := brDoc["pods"].(map[string]any)["sage"].(map[string]any)
	if !strings.Contains(fmt.Sprint(sagePod["extra_networks"]), "prism-tr1-net") ||
		!strings.Contains(fmt.Sprint(sagePod["extra_networks"]), "prism-tr1-bench-target_net") {
		t.Fatalf("sage missing extra_networks: %v", sagePod["extra_networks"])
	}
	sageEnv := sagePod["env"].(map[string]any)
	if sageEnv["HTTP_PROXY"] != "http://netdock-proxy:8081" || sageEnv["SSL_CERT_FILE"] != "/etc/prismbench/netdock-ca.crt" {
		t.Fatalf("sage missing proxy/CA env: %v", sageEnv)
	}
	sageLabels := sagePod["labels"].(map[string]any)
	if sageLabels["prismbench.managed"] != "true" || sageLabels["prismbench.trial"] != "tr1" {
		t.Fatalf("sage missing prismbench labels: %v", sageLabels)
	}
	mountsStr := fmt.Sprint(sagePod["mounts"])
	if !strings.Contains(mountsStr, "/etc/prismbench/netdock-ca.crt") || !strings.Contains(mountsStr, "/logs") || !strings.Contains(mountsStr, "/workspace") {
		t.Fatalf("sage missing expected mounts: %v", sagePod["mounts"])
	}
}

func TestCleanupSweepsOrphanBrokerContainers(t *testing.T) {
	var calls [][]string
	listedOnce := false
	dockerFx := &fakeDockerExec{
		fn: func(args []string) (string, string, int, error) {
			calls = append(calls, args)
			if len(args) > 0 && args[0] == "ps" {
				if !listedOnce {
					listedOnce = true
					return "prism-tr1-td-dyn-sage\n", "", 0, nil
				}
			}
			return "", "", 0, nil
		},
	}
	mgr := NewManager(Config{
		Docker: docker.NewClientWithExecutor(dockerFx),
	})
	released := false
	err := mgr.cleanupEphemeralStack(context.Background(), "/tmp/compose.yml", "prism-tr1-td", true, func() {
		released = true
	})
	if err != nil {
		t.Fatalf("cleanupEphemeralStack: %v", err)
	}
	if !released {
		t.Fatalf("expected subnet release hook called")
	}
	joined := make([]string, len(calls))
	for i, c := range calls {
		joined[i] = strings.Join(c, " ")
	}
	all := strings.Join(joined, "\n")
	if !strings.Contains(all, "rm -f prism-tr1-td-dyn-sage") {
		t.Fatalf("expected survivor dynamic container force-removed, calls:\n%s", all)
	}
	downCount := 0
	for _, line := range joined {
		if strings.Contains(line, "compose -f /tmp/compose.yml down -v") {
			downCount++
		}
	}
	if downCount != 2 {
		t.Fatalf("expected second compose down -v retry after sweeping orphan container, got %d:\n%s", downCount, all)
	}
}

func TestLiveDiamondComposition(t *testing.T) {
	if os.Getenv("PRISM_LIVE_TOOLDOCK_TEST") != "1" {
		t.Skip("set PRISM_LIVE_TOOLDOCK_TEST=1 to run live Docker ToolDock diamond verification")
	}
	ws, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	tdBin := filepath.Join(ws, "..", "ToolDock", "bin", "tooldock")
	if _, err := os.Stat(tdBin); err != nil {
		t.Skipf("tooldock binary not found at %s", tdBin)
	}

	ctx := context.Background()
	dockerCli := docker.NewClient()
	mgr := NewManager(Config{
		ToolDockBin:  tdBin,
		WorkspaceDir: ws,
		Docker:       dockerCli,
	})

	loadToolset := func(name string) *domain.Asset {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(ws, "examples", "adapters", "toolsets", name+".yaml"))
		if err != nil {
			t.Fatalf("read toolset %s: %v", name, err)
		}
		var a domain.Asset
		if err := yaml.Unmarshal(raw, &a); err != nil {
			t.Fatalf("parse toolset %s: %v", name, err)
		}
		return &a
	}

	runInClient := func(att *Attachment, script string) (string, error) {
		args := []string{"run", "--rm"}
		for _, m := range att.Mounts {
			ro := ""
			if m.ReadOnly {
				ro = ":ro"
			}
			args = append(args, "-v", m.HostPath+":"+m.ContainerPath+ro)
		}
		for k, v := range att.Env {
			args = append(args, "-e", k+"="+v)
		}
		args = append(args, "debian:bookworm-slim", "sh", "-c", script)
		out, stderr, err := execCommandRunner{}.Run(ctx, "docker", args...)
		if err != nil {
			return out + "\n" + stderr, err
		}
		return strings.TrimSpace(out), nil
	}

	// Subtest 1: 4-way Python Diamond merged into `pwn` + JDK 21 Diamond in `re`
	t.Run("FourWayPythonDiamondAndJDKDiamond", func(t *testing.T) {
		trialDir := t.TempDir()
		_ = os.MkdirAll(filepath.Join(trialDir, "workspace"), 0o755)
		assets := []*domain.Asset{
			loadToolset("pwntools"),
			loadToolset("crypto-libs"),
			loadToolset("web-pentest"),
			loadToolset("chromium-misc"),
			loadToolset("reverse"),
		}
		att, err := mgr.Prepare(ctx, "tr_live_diamond4", trialDir, assets)
		if err != nil {
			t.Fatalf("Prepare 4-way diamond: %v", err)
		}
		defer func() {
			if cErr := att.Cleanup(ctx); cErr != nil {
				t.Errorf("Cleanup: %v", cErr)
			}
		}()

		// Verify single `python3` imports ALL 4 Python layers simultaneously + has SYS_PTRACE gdb/gcc + layer CLIs + JDK 21 diamond!
		out, err := runInClient(att, `
set -e
python3 -c "import pwn, Crypto, gmssl, tenseal, gmpy2, z3, sympy, requests, httpx, jwt, PIL; ctx = tenseal.context(tenseal.SCHEME_TYPE.BFV, poly_modulus_degree=4096, plain_modulus=1032193); print('DIAMOND4_OK', pwn.version, tenseal.__version__, requests.__version__, PIL.__version__)"
pwn --version | head -n 1
checksec --help >/dev/null && echo "CHECKSEC_OK"
gdb --version | head -n 1
gcc --version | head -n 1
sqlmap --version | head -n 1
http --version | head -n 1
r2 -v | head -n 1
jadx --version
javac -version 2>&1
ghidra 2>&1 | grep -m1 "analyzeHeadless"
`)
		if err != nil {
			t.Fatalf("4-way diamond live check failed: %v\noutput:\n%s", err, out)
		}
		t.Logf("4-way diamond live output:\n%s", out)
		if !strings.Contains(out, "DIAMOND4_OK") || !strings.Contains(out, "CHECKSEC_OK") {
			t.Fatalf("missing expected markers in output:\n%s", out)
		}
	})

	// Subtest 2: Strict ablation isolation (crypto-libs ONLY -> NO pwn, NO sqlmap, NO PIL!)
	t.Run("StrictAblationCryptoOnly", func(t *testing.T) {
		trialDir := t.TempDir()
		_ = os.MkdirAll(filepath.Join(trialDir, "workspace"), 0o755)
		att, err := mgr.Prepare(ctx, "tr_live_crypto_only", trialDir, []*domain.Asset{
			loadToolset("crypto-libs"),
		})
		if err != nil {
			t.Fatalf("Prepare crypto-only: %v", err)
		}
		defer func() {
			if cErr := att.Cleanup(ctx); cErr != nil {
				t.Errorf("Cleanup: %v", cErr)
			}
		}()

		out, err := runInClient(att, `
set -e
python3 -c "import Crypto, gmssl, tenseal, z3; print('CRYPTO_OK')"
if command -v sqlmap >/dev/null 2>&1; then echo "LEAK_SQLMAP"; exit 1; fi
if command -v pwn >/dev/null 2>&1; then echo "LEAK_PWN"; exit 1; fi
if python3 -c "import pwn" 2>/dev/null; then echo "LEAK_PWN_MOD"; exit 1; fi
if python3 -c "import PIL" 2>/dev/null; then echo "LEAK_PIL_MOD"; exit 1; fi
echo "ISOLATION_OK"
`)
		if err != nil {
			t.Fatalf("crypto-only isolation check failed: %v\noutput:\n%s", err, out)
		}
		t.Logf("crypto-only live output:\n%s", out)
		if !strings.Contains(out, "CRYPTO_OK") || !strings.Contains(out, "ISOLATION_OK") {
			t.Fatalf("missing isolation markers:\n%s", out)
		}
	})
}

func TestLiveLazyColdStartAndIdleReap(t *testing.T) {
	if os.Getenv("PRISM_LIVE_TOOLDOCK_TEST") != "1" {
		t.Skip("set PRISM_LIVE_TOOLDOCK_TEST=1 to run live Docker ToolDock lazy cold-start & idle-reap E2E suite")
	}
	ws, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	tdBin := filepath.Join(ws, "..", "ToolDock", "bin", "tooldock")
	if _, err := os.Stat(tdBin); err != nil {
		t.Skipf("tooldock binary not found at %s", tdBin)
	}

	ctx := context.Background()
	dockerCli := docker.NewClient()
	mgr := NewManager(Config{
		ToolDockBin:  tdBin,
		WorkspaceDir: ws,
		Docker:       dockerCli,
	})

	loadToolset := func(name string) *domain.Asset {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(ws, "examples", "adapters", "toolsets", name+".yaml"))
		if err != nil {
			t.Fatalf("read toolset %s: %v", name, err)
		}
		var a domain.Asset
		if err := yaml.Unmarshal(raw, &a); err != nil {
			t.Fatalf("parse toolset %s: %v", name, err)
		}
		return &a
	}

	runDocker := func(args ...string) (string, error) {
		out, stderr, err := execCommandRunner{}.Run(ctx, "docker", args...)
		if err != nil {
			return strings.TrimSpace(out + "\n" + stderr), err
		}
		return strings.TrimSpace(out), nil
	}

	trialID := fmt.Sprintf("tr_lazy_e2e_%d", time.Now().Unix()%100000)
	trialDir := t.TempDir()
	wsDir := filepath.Join(trialDir, "workspace")
	logsDir := filepath.Join(trialDir, "logs")
	caDir := filepath.Join(trialDir, "ca")
	for _, d := range []string{wsDir, logsDir, caDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	caHostPath := filepath.Join(caDir, "netdock-ca.crt")
	if err := os.WriteFile(caHostPath, []byte("-----BEGIN CERTIFICATE-----\nDUMMY_PRISMBENCH_NETDOCK_CA\n-----END CERTIFICATE-----\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create a dedicated internal:true trial network simulating PrismBench's trial internal net
	// using a high /28 subnet so we never collide with concurrent live jobs.
	trialNet := fmt.Sprintf("prism-%s-net", sanitizeName(trialID))
	trialLabels := map[string]string{
		"prismbench.managed": "true",
		"prismbench.trial":   trialID,
	}
	if out, err := runDocker("network", "create", "--driver", "bridge", "--internal",
		"--subnet", "10.203.250.0/28",
		"--label", "prismbench.managed=true",
		"--label", "prismbench.trial="+trialID,
		trialNet,
	); err != nil {
		t.Fatalf("create internal trial net: %v (%s)", err, out)
	}
	defer func() {
		_, _ = runDocker("network", "rm", trialNet)
	}()

	opts := PrepareOptions{
		DefaultNetInternal: true,
		ExternalNetworks:   []string{trialNet},
		PodEnv: map[string]string{
			"HTTP_PROXY":         "http://netdock-proxy:8081",
			"HTTPS_PROXY":        "http://netdock-proxy:8081",
			"http_proxy":         "http://netdock-proxy:8081",
			"https_proxy":        "http://netdock-proxy:8081",
			"NO_PROXY":           "model-gateway,localhost,127.0.0.1",
			"no_proxy":           "model-gateway,localhost,127.0.0.1",
			"SSL_CERT_FILE":      "/etc/prismbench/netdock-ca.crt",
			"REQUESTS_CA_BUNDLE": "/etc/prismbench/netdock-ca.crt",
			"TOOLBUS_TRACE_FILE": "/logs/tool_trace.jsonl",
			"TOOLBUS_TRIAL_ID":   trialID,
		},
		PodMounts: []docker.Mount{
			{HostPath: logsDir, ContainerPath: "/logs", ReadOnly: false},
			{HostPath: caHostPath, ContainerPath: "/etc/prismbench/netdock-ca.crt", ReadOnly: true},
		},
		Labels:         trialLabels,
		IdleTimeoutSec: 15,
	}

	assets := []*domain.Asset{
		loadToolset("pwntools"),      // pwn (eager) + pkg-pwn-py
		loadToolset("chromium-misc"), // browser (lazy, exclusive) + misc (eager) + pkg-misc-py
		loadToolset("sage"),          // sage (lazy)
		loadToolset("qemu"),          // qemu (lazy)
	}

	att, err := mgr.PrepareWithOptions(ctx, trialID, trialDir, assets, opts)
	if err != nil {
		t.Fatalf("PrepareWithOptions: %v", err)
	}
	cleanedUp := false
	defer func() {
		if !cleanedUp {
			_ = att.Cleanup(context.Background())
		}
	}()

	// Helper: run command in an isolated Harness container (ONLY bus/shims/workspace, NO docker.sock!).
	runInHarness := func(script string) (string, error) {
		args := []string{
			"run", "--rm",
			"--network", trialNet,
			"-v", wsDir + ":/workspace",
			"-w", "/workspace",
		}
		for _, m := range att.Mounts {
			ro := ""
			if m.ReadOnly {
				ro = ":ro"
			}
			args = append(args, "-v", m.HostPath+":"+m.ContainerPath+ro)
		}
		for k, v := range att.Env {
			args = append(args, "-e", k+"="+v)
		}
		args = append(args, "debian:bookworm-slim", "sh", "-c", script)
		return runDocker(args...)
	}

	listProjectContainers := func(includeStopped bool) []string {
		args := []string{"ps", "--format", "{{.Names}}"}
		if includeStopped {
			args = append(args, "-a")
		}
		out, err := runDocker(args...)
		if err != nil {
			t.Fatalf("docker ps: %v (%s)", err, out)
		}
		var matched []string
		for _, line := range strings.Split(out, "\n") {
			name := strings.TrimSpace(line)
			if name != "" && strings.HasPrefix(name, att.Project) {
				matched = append(matched, name)
			}
		}
		return matched
	}

	// =========================================================================
	// Test 1: Initial Cold State
	// =========================================================================
	t.Logf("=== TEST 1: Initial Cold State (project=%s) ===", att.Project)
	initialContainers := listProjectContainers(true)
	t.Logf("Initial containers: %v", initialContainers)
	hasPwn, hasMisc, hasBroker := false, false, false
	for _, c := range initialContainers {
		switch {
		case strings.Contains(c, "pod-pwn"):
			hasPwn = true
		case strings.Contains(c, "pod-misc"):
			hasMisc = true
		case strings.Contains(c, "tooldock-broker"):
			hasBroker = true
		case strings.Contains(c, "sage") || strings.Contains(c, "browser") || strings.Contains(c, "qemu"):
			t.Fatalf("TEST 1 FAIL: lazy pod container %q should NOT be running initially!", c)
		}
	}
	if !hasPwn || !hasMisc || !hasBroker {
		t.Fatalf("TEST 1 FAIL: expected pwn+misc+tooldock-broker running, got %v", initialContainers)
	}

	// Confirm docker.sock is mounted ONLY on tooldock-broker, NEVER on pod-pwn or pod-misc.
	for _, c := range initialContainers {
		mountsOut, err := runDocker("inspect", "--format", "{{json .Mounts}}", c)
		if err != nil {
			t.Fatalf("inspect mounts %s: %v", c, err)
		}
		hasSock := strings.Contains(mountsOut, "docker.sock")
		if strings.Contains(c, "tooldock-broker") && !hasSock {
			t.Fatalf("TEST 1 FAIL: tooldock-broker missing docker.sock mount")
		}
		if !strings.Contains(c, "tooldock-broker") && hasSock {
			t.Fatalf("TEST 1 FAIL: non-broker container %s must NOT mount docker.sock!", c)
		}
	}

	// Verify shims for lazy pods exist in /opt/tool-shims/bin AND unselected pods do NOT leak.
	shimCheck, err := runInHarness(`
set -e
ls -1 /opt/tool-shims/bin
for cmd in sage sage-python browser-dump browser-cdp qemu-x86_64 gdb tshark; do
  if [ ! -e "/opt/tool-shims/bin/$cmd" ]; then echo "MISSING_SHIM:$cmd"; exit 1; fi
done
for forbidden in nmap r2 jadx curl; do
  if [ -e "/opt/tool-shims/bin/$forbidden" ]; then echo "LEAKED_SHIM:$forbidden"; exit 1; fi
done
if [ -e /var/run/docker.sock ]; then echo "HARNESS_HAS_DOCKER_SOCK"; exit 1; fi
echo "TEST1_SHIMS_OK"
`)
	if err != nil || !strings.Contains(shimCheck, "TEST1_SHIMS_OK") {
		t.Fatalf("TEST 1 FAIL: shim/ablation check failed: %v\n%s", err, shimCheck)
	}
	// Verify catalog.json lists lazy pods too.
	catRaw, err := os.ReadFile(att.CatalogPath)
	if err != nil {
		t.Fatalf("read catalog.json: %v", err)
	}
	if !strings.Contains(string(catRaw), `"sage"`) || !strings.Contains(string(catRaw), `"browser-dump"`) {
		t.Fatalf("TEST 1 FAIL: catalog.json missing lazy tools:\n%s", string(catRaw))
	}
	t.Logf("TEST 1 PASS: pwn+misc eager, 0 lazy containers running, all lazy shims & catalog present, strict ablation verified")

	// =========================================================================
	// Test 2: Transparent Cold-Start (sage + browser)
	// =========================================================================
	t.Logf("=== TEST 2: Transparent Cold-Start ===")
	t0 := time.Now()
	sageOut, err := runInHarness(`sage -c "print(factor(2026))"`)
	sageColdDur := time.Since(t0)
	if err != nil || !strings.Contains(sageOut, "2 * 1013") {
		t.Fatalf("TEST 2 FAIL: sage cold-start failed (%s): %v\noutput: %s", sageColdDur, err, sageOut)
	}
	t.Logf("sage cold-start succeeded in %s: %q", sageColdDur.Round(time.Millisecond), sageOut)

	t1 := time.Now()
	browserOut, err := runInHarness(`browser-dump "data:text/html,<h1>PRISM_LAZY_OK</h1><script>document.body.setAttribute('data-js','ok')</script>"`)
	browserColdDur := time.Since(t1)
	if err != nil || !strings.Contains(browserOut, "PRISM_LAZY_OK") || !strings.Contains(browserOut, `data-js="ok"`) {
		t.Fatalf("TEST 2 FAIL: browser-dump cold-start failed (%s): %v\noutput: %s", browserColdDur, err, browserOut)
	}
	t.Logf("browser-dump cold-start succeeded in %s", browserColdDur.Round(time.Millisecond))

	cdpOut, err := runInHarness(`browser-cdp`)
	if err != nil || !strings.Contains(cdpOut, "Browser") {
		t.Fatalf("TEST 2 FAIL: browser-cdp failed: %v\noutput: %s", err, cdpOut)
	}
	t.Logf("browser-cdp warm call succeeded: %s", strings.ReplaceAll(cdpOut, "\n", " "))

	afterColdContainers := listProjectContainers(false)
	t.Logf("Containers after Test 2 cold-start: %v", afterColdContainers)
	var sageContainer, browserContainer string
	for _, c := range afterColdContainers {
		if strings.Contains(c, "-dyn-sage") {
			sageContainer = c
		}
		if strings.Contains(c, "-dyn-browser-") {
			browserContainer = c
		}
	}
	if sageContainer == "" || browserContainer == "" {
		t.Fatalf("TEST 2 FAIL: expected dyn-sage and dyn-browser containers running, got %v", afterColdContainers)
	}

	// Verify tool_trace.jsonl captured lazy pod executions!
	traceRaw, err := os.ReadFile(filepath.Join(logsDir, "tool_trace.jsonl"))
	if err != nil || !strings.Contains(string(traceRaw), `"sage"`) || !strings.Contains(string(traceRaw), `"browser-dump"`) {
		t.Fatalf("TEST 2 FAIL: tool_trace.jsonl missing lazy pod trace records: err=%v content=%s", err, string(traceRaw))
	}
	t.Logf("TEST 2 PASS: sage (%s) + browser (%s) cold-started transparently and traced", sageColdDur.Round(time.Millisecond), browserColdDur.Round(time.Millisecond))

	// =========================================================================
	// Test 3: Network & NetDock Isolation of Lazy Pods
	// =========================================================================
	t.Logf("=== TEST 3: Network & NetDock Isolation of Lazy Pods ===")
	for _, podInfo := range []struct {
		name      string
		container string
		checkShm  bool
	}{
		{"sage", sageContainer, false},
		{"browser", browserContainer, true},
	} {
		inspRaw, err := runDocker("inspect", podInfo.container)
		if err != nil {
			t.Fatalf("TEST 3 FAIL: docker inspect %s: %v", podInfo.container, err)
		}
		var arr []struct {
			Config struct {
				Env    []string          `json:"Env"`
				Labels map[string]string `json:"Labels"`
			} `json:"Config"`
			HostConfig struct {
				ShmSize int64 `json:"ShmSize"`
			} `json:"HostConfig"`
			Mounts []struct {
				Type        string `json:"Type"`
				Source      string `json:"Source"`
				Destination string `json:"Destination"`
				RW          bool   `json:"RW"`
			} `json:"Mounts"`
			NetworkSettings struct {
				Networks map[string]any `json:"Networks"`
			} `json:"NetworkSettings"`
		}
		if err := json.Unmarshal([]byte(inspRaw), &arr); err != nil || len(arr) != 1 {
			t.Fatalf("TEST 3 FAIL: parse inspect %s: %v", podInfo.container, err)
		}
		info := arr[0]

		envMap := map[string]string{}
		for _, kv := range info.Config.Env {
			if k, v, ok := strings.Cut(kv, "="); ok {
				envMap[k] = v
			}
		}
		for k, want := range map[string]string{
			"HTTP_PROXY":         "http://netdock-proxy:8081",
			"HTTPS_PROXY":        "http://netdock-proxy:8081",
			"NO_PROXY":           "model-gateway,localhost,127.0.0.1",
			"SSL_CERT_FILE":      "/etc/prismbench/netdock-ca.crt",
			"TOOLBUS_TRACE_FILE": "/logs/tool_trace.jsonl",
		} {
			if envMap[k] != want {
				t.Fatalf("TEST 3 FAIL: %s env %s=%q, want %q", podInfo.name, k, envMap[k], want)
			}
		}

		if info.Config.Labels["prismbench.managed"] != "true" || info.Config.Labels["prismbench.trial"] != trialID || info.Config.Labels["tooldock.managed"] != "true" {
			t.Fatalf("TEST 3 FAIL: %s missing expected labels: %+v", podInfo.name, info.Config.Labels)
		}
		if podInfo.checkShm && info.HostConfig.ShmSize != 1024*1024*1024 {
			t.Fatalf("TEST 3 FAIL: browser ShmSize=%d, want 1073741824 (1 GiB)", info.HostConfig.ShmSize)
		}

		hasCA, hasLogs, hasWS := false, false, false
		for _, m := range info.Mounts {
			if strings.Contains(m.Source, "docker.sock") || strings.Contains(m.Destination, "docker.sock") {
				t.Fatalf("TEST 3 FAIL: lazy pod %s MUST NOT mount docker.sock!", podInfo.name)
			}
			if m.Destination == "/etc/prismbench/netdock-ca.crt" && !m.RW {
				hasCA = true
			}
			if m.Destination == "/logs" {
				hasLogs = true
			}
			if m.Destination == "/workspace" {
				hasWS = true
			}
		}
		if !hasCA || !hasLogs || !hasWS {
			t.Fatalf("TEST 3 FAIL: %s missing mounts (CA=%v logs=%v ws=%v): %+v", podInfo.name, hasCA, hasLogs, hasWS, info.Mounts)
		}

		// Verify networks: MUST have <project>_default and trialNet, MUST NOT have default bridge, AND all attached nets MUST be Internal=true!
		if _, hasBridge := info.NetworkSettings.Networks["bridge"]; hasBridge {
			t.Fatalf("TEST 3 FAIL: lazy pod %s attached to default bridge network (direct internet leak!)", podInfo.name)
		}
		wantDefNet := att.Project + "_default"
		if _, ok := info.NetworkSettings.Networks[wantDefNet]; !ok {
			t.Fatalf("TEST 3 FAIL: lazy pod %s missing compose default net %q: %+v", podInfo.name, wantDefNet, info.NetworkSettings.Networks)
		}
		if _, ok := info.NetworkSettings.Networks[trialNet]; !ok {
			t.Fatalf("TEST 3 FAIL: lazy pod %s missing trial internal net %q: %+v", podInfo.name, trialNet, info.NetworkSettings.Networks)
		}
		for netName := range info.NetworkSettings.Networks {
			internalOut, err := runDocker("network", "inspect", "--format", "{{.Internal}}", netName)
			if err != nil || internalOut != "true" {
				t.Fatalf("TEST 3 FAIL: lazy pod %s attached to non-internal network %q (Internal=%q, err=%v)", podInfo.name, netName, internalOut, err)
			}
		}
		t.Logf("TEST 3 verified %s: proxy/CA/trace env OK, CA:ro+/logs+/workspace mounts OK, networks=%v (all Internal=true), shm=%d",
			podInfo.container, reflect.ValueOf(info.NetworkSettings.Networks).MapKeys(), info.HostConfig.ShmSize)
	}

	// Also prove from inside lazy sage pod that CA cert is readable and direct external TCP to 1.1.1.1:80 is blocked (network unreachable)!
	isoCheck, err := runInHarness(`toolrun sage sh -c 'grep -q DUMMY_PRISMBENCH_NETDOCK_CA "$SSL_CERT_FILE" && echo CA_READ_OK && (python3 -c "import socket; s=socket.create_connection((\"1.1.1.1\",80),timeout=2)" 2>/dev/null && echo INTERNET_LEAK || echo NO_DIRECT_INTERNET)'`)
	if err != nil || !strings.Contains(isoCheck, "CA_READ_OK") || !strings.Contains(isoCheck, "NO_DIRECT_INTERNET") || strings.Contains(isoCheck, "INTERNET_LEAK") {
		t.Fatalf("TEST 3 FAIL: live isolation probe inside lazy sage pod failed: err=%v out=%s", err, isoCheck)
	}
	t.Logf("TEST 3 PASS: live isolation probe inside lazy sage confirmed CA_READ_OK + NO_DIRECT_INTERNET")

	// =========================================================================
	// Test 4: Concurrent Cold-Start Race (4 simultaneous calls to cold `qemu`)
	// =========================================================================
	t.Logf("=== TEST 4: Concurrent Cold-Start Race (4 parallel calls to cold qemu) ===")
	t4Start := time.Now()
	raceOut, err := runInHarness(`
set -e
rm -f /workspace/race_*.out /workspace/race_*.rc
for i in 1 2 3 4; do
  ( qemu-x86_64 --version > /workspace/race_${i}.out 2>&1; echo $? > /workspace/race_${i}.rc ) &
done
wait
for i in 1 2 3 4; do
  rc=$(cat /workspace/race_${i}.rc)
  echo "worker_${i}_rc=${rc}: $(head -n 1 /workspace/race_${i}.out)"
  if [ "$rc" != "0" ]; then exit 1; fi
done
echo "TEST4_RACE_OK"
`)
	t4Dur := time.Since(t4Start)
	if err != nil || !strings.Contains(raceOut, "TEST4_RACE_OK") {
		t.Fatalf("TEST 4 FAIL: concurrent cold-start race failed (%s): %v\n%s", t4Dur, err, raceOut)
	}
	qemuContainers := 0
	for _, c := range listProjectContainers(true) {
		if strings.Contains(c, "qemu") {
			qemuContainers++
		}
	}
	if qemuContainers != 1 {
		t.Fatalf("TEST 4 FAIL: expected exactly 1 qemu container after 4 parallel cold-starts, got %d (%v)", qemuContainers, listProjectContainers(true))
	}
	t.Logf("TEST 4 PASS (%s): all 4 concurrent cold-starts succeeded with 1 container:\n%s", t4Dur.Round(time.Millisecond), raceOut)

	// =========================================================================
	// Test 5: Automatic Idle Stop (wait > 15s idle_timeout_sec)
	// =========================================================================
	t.Logf("=== TEST 5: Automatic Idle Stop (idle_timeout_sec=15, waiting up to 35s) ===")
	reapDeadline := time.Now().Add(35 * time.Second)
	var remainingLazy []string
	reapStart := time.Now()
	for {
		remainingLazy = nil
		for _, c := range listProjectContainers(true) {
			if strings.Contains(c, "-dyn-") {
				remainingLazy = append(remainingLazy, c)
			}
		}
		if len(remainingLazy) == 0 {
			break
		}
		if time.Now().After(reapDeadline) {
			brokerLogs, _ := dockerCli.Logs(ctx, att.Project+"-tooldock-broker-1")
			t.Fatalf("TEST 5 FAIL: lazy containers still present after 35s: %v\nbroker logs:\n%s", remainingLazy, brokerLogs)
		}
		time.Sleep(1 * time.Second)
	}
	t.Logf("TEST 5 PASS: all 3 lazy containers (sage, browser, qemu) auto-stopped & removed in %s; remaining containers: %v",
		time.Since(reapStart).Round(time.Millisecond), listProjectContainers(true))

	// Confirm eager pwn & misc & broker are STILL running and lazy shims are STILL present!
	postReapShims, err := runInHarness(`
set -e
for cmd in sage browser-dump qemu-x86_64 gdb tshark; do
  if [ ! -e "/opt/tool-shims/bin/$cmd" ]; then echo "MISSING_SHIM_AFTER_REAP:$cmd"; exit 1; fi
done
echo "SHIMS_PRESERVED_OK"
`)
	if err != nil || !strings.Contains(postReapShims, "SHIMS_PRESERVED_OK") {
		t.Fatalf("TEST 5 FAIL: shims missing after idle reap: %v\n%s", err, postReapShims)
	}

	// =========================================================================
	// Test 6: Transparent Re-Wake After Idle Stop (including concurrent sage re-wake + browser re-wake)
	// =========================================================================
	t.Logf("=== TEST 6: Transparent Re-Wake After Idle Stop ===")
	t6a := time.Now()
	rewakeSage, err := runInHarness(`
set -e
for i in 1 2 3; do
  ( sage -c "print('REWAKE', $i, factor(2026))" > /workspace/rewake_${i}.out 2>&1; echo $? > /workspace/rewake_${i}.rc ) &
done
wait
for i in 1 2 3; do
  rc=$(cat /workspace/rewake_${i}.rc)
  cat /workspace/rewake_${i}.out
  if [ "$rc" != "0" ]; then exit 1; fi
done
`)
	t6aDur := time.Since(t6a)
	if err != nil || !strings.Contains(rewakeSage, "REWAKE 1 2 * 1013") || !strings.Contains(rewakeSage, "REWAKE 3 2 * 1013") {
		t.Fatalf("TEST 6 FAIL: sage re-wake failed (%s): %v\n%s", t6aDur, err, rewakeSage)
	}

	t6b := time.Now()
	rewakeBrowser, err := runInHarness(`browser-dump "data:text/html,<p>REWAKE_BROWSER_OK</p>"`)
	t6bDur := time.Since(t6b)
	if err != nil || !strings.Contains(rewakeBrowser, "REWAKE_BROWSER_OK") {
		t.Fatalf("TEST 6 FAIL: browser re-wake failed (%s): %v\n%s", t6bDur, err, rewakeBrowser)
	}
	t.Logf("TEST 6 PASS: sage 3x concurrent re-wake (%s) + browser re-wake (%s) succeeded! Active containers: %v",
		t6aDur.Round(time.Millisecond), t6bDur.Round(time.Millisecond), listProjectContainers(false))

	// =========================================================================
	// Test 7: Clean Teardown While Lazy Pods Are STILL Running — Zero Leaks!
	// =========================================================================
	t.Logf("=== TEST 7: Clean Teardown While Lazy Pods Are Running ===")
	preCleanup := listProjectContainers(false)
	dynRunning := 0
	for _, c := range preCleanup {
		if strings.Contains(c, "-dyn-") {
			dynRunning++
		}
	}
	if dynRunning < 2 {
		t.Fatalf("TEST 7 PRECONDITION FAIL: expected >=2 dynamic lazy pods running before cleanup, got %v", preCleanup)
	}

	t7 := time.Now()
	if err := att.Cleanup(ctx); err != nil {
		t.Fatalf("TEST 7 FAIL: att.Cleanup returned error: %v", err)
	}
	cleanedUp = true
	t7Dur := time.Since(t7)

	leakedContainers := listProjectContainers(true)
	if len(leakedContainers) != 0 {
		t.Fatalf("TEST 7 FAIL: leaked containers after Cleanup: %v", leakedContainers)
	}
	netOut, _ := runDocker("network", "ls", "--format", "{{.Name}}")
	for _, n := range strings.Split(netOut, "\n") {
		if strings.HasPrefix(strings.TrimSpace(n), att.Project) {
			t.Fatalf("TEST 7 FAIL: leaked network %q after Cleanup!", n)
		}
	}
	volOut, _ := runDocker("volume", "ls", "--format", "{{.Name}}")
	for _, v := range strings.Split(volOut, "\n") {
		if strings.HasPrefix(strings.TrimSpace(v), att.Project) {
			t.Fatalf("TEST 7 FAIL: leaked volume %q after Cleanup!", v)
		}
	}
	t.Logf("TEST 7 PASS (%s): 0 leaked containers, 0 leaked networks, 0 leaked volumes!", t7Dur.Round(time.Millisecond))
}

func TestWaitForBrokerReadyRetriesListAndNeverSilentlyPasses(t *testing.T) {
	t.Run("retries_transient_list_error_and_empty_then_succeeds", func(t *testing.T) {
		origTimeout := brokerReadyTimeout
		brokerReadyTimeout = 2 * time.Second
		defer func() { brokerReadyTimeout = origTimeout }()

		psCalls := 0
		logCalls := 0
		fx := &fakeDockerExec{
			fn: func(args []string) (string, string, int, error) {
				if len(args) > 0 && args[0] == "ps" {
					psCalls++
					switch psCalls {
					case 1:
						return "", "daemon busy", 1, fmt.Errorf("transient ps error")
					case 2:
						return "", "", 0, nil // empty result while compose is starting
					default:
						return "prism-tr1-td-tooldock-broker-1\n", "", 0, nil
					}
				}
				if len(args) > 0 && args[0] == "logs" {
					logCalls++
					if logCalls == 1 {
						return "booting...\n", "", 0, nil
					}
					return "tool-broker: ready on /run/toolbus\n", "", 0, nil
				}
				return "", "", 0, nil
			},
		}
		mgr := NewManager(Config{Docker: docker.NewClientWithExecutor(fx)})
		if err := mgr.waitForBrokerReady(context.Background(), "prism-tr1-td"); err != nil {
			t.Fatalf("waitForBrokerReady should retry and succeed, got: %v", err)
		}
		if psCalls < 3 || logCalls < 2 {
			t.Fatalf("expected retries on ps (%d) and logs (%d)", psCalls, logCalls)
		}
	})

	t.Run("returns_error_when_broker_never_appears", func(t *testing.T) {
		origTimeout := brokerReadyTimeout
		brokerReadyTimeout = 300 * time.Millisecond
		defer func() { brokerReadyTimeout = origTimeout }()

		fx := &fakeDockerExec{
			fn: func(args []string) (string, string, int, error) {
				return "", "", 0, nil
			},
		}
		mgr := NewManager(Config{Docker: docker.NewClientWithExecutor(fx)})
		if err := mgr.waitForBrokerReady(context.Background(), "prism-missing-td"); err == nil {
			t.Fatalf("expected error when tooldock-broker container never appears (must NOT silently return nil)")
		}
	})
}

func TestPatchComposeAndBrokerWithNetworkContainer(t *testing.T) {
	dir := t.TempDir()
	composePath := filepath.Join(dir, "docker-compose.generated.yml")
	brokerPath := filepath.Join(dir, "broker.json")

	origCompose := `services:
  pod-web:
    image: prismbench/tool-pod-web:local
    hostname: web-host
    domainname: local.test
    networks:
      - default
    extra_hosts:
      - host.docker.internal:host-gateway
    ports:
      - "127.0.0.1:8080:8080"
    mac_address: "02:42:ac:11:00:02"
    dns:
      - 8.8.8.8
    dns_search:
      - corp.local
    dns_opt:
      - ndots:2
    links:
      - pod-net
  pod-net:
    image: prismbench/tool-pod-net:local
    cap_add:
      - NET_RAW
      - NET_ADMIN
    shm_size: "1g"
    networks:
      - default
  tooldock-broker:
    image: tooldock/toolbus:local
`
	origBroker := `{
  "project": "prism-att1-td",
  "pods": {
    "browser": {
      "pod": "browser",
      "lazy": true,
      "image": "prismbench/tool-pod-browser:local",
      "compose_network": "prism-att1-td_default",
      "extra_networks": ["old-net"],
      "extra_hosts": ["host.docker.internal:host-gateway"],
      "mounts": [
        {"type": "bind", "source": "/tmp/ws", "target": "/workspace"}
      ]
    },
    "sage": {
      "pod": "sage",
      "lazy": true,
      "image": "prismbench/tool-pod-sage:local",
      "compose_network": "prism-att1-td_default"
    }
  }
}`
	if err := os.WriteFile(composePath, []byte(origCompose), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(brokerPath, []byte(origBroker), 0o644); err != nil {
		t.Fatal(err)
	}

	opts := PrepareOptions{
		DefaultNetInternal: true,
		NetworkContainer:   "prism-att1-netpause",
		ExternalNetworks:   []string{"prism-att1-net", "prism-att1-bench-target_net"},
		PodEnv: map[string]string{
			"HTTP_PROXY":         "http://netdock-proxy:8081",
			"NO_PROXY":           "model-gateway,localhost,127.0.0.1",
			"SSL_CERT_FILE":      "/etc/prismbench/netdock-ca.crt",
			"TOOLBUS_TRACE_FILE": "/logs/tool_trace.jsonl",
		},
		PodMounts: []docker.Mount{
			{HostPath: "/tmp/logs", ContainerPath: "/logs", ReadOnly: false},
			{HostPath: "/tmp/ca/netdock-ca.crt", ContainerPath: "/etc/prismbench/netdock-ca.crt", ReadOnly: true},
		},
		Labels: map[string]string{
			"prismbench.managed": "true",
			"prismbench.attempt": "att1",
		},
	}

	if err := patchGeneratedCompose(composePath, "10.200.9.0/28", opts); err != nil {
		t.Fatalf("patchGeneratedCompose: %v", err)
	}
	active, err := patchBrokerConfig(brokerPath, opts)
	if err != nil || !active {
		t.Fatalf("patchBrokerConfig: active=%v err=%v", active, err)
	}

	rawComp, _ := os.ReadFile(composePath)
	var compDoc map[string]any
	if err := yaml.Unmarshal(rawComp, &compDoc); err != nil {
		t.Fatalf("unmarshal compose: %v", err)
	}

	// Top-level networks must keep internal default /28 for tooldock-broker and NOT declare ExternalNetworks.
	nets := compDoc["networks"].(map[string]any)
	defNet := nets["default"].(map[string]any)
	if defNet["internal"] != true {
		t.Fatalf("expected default network internal: true, got %v", defNet)
	}
	if _, leaked := nets["prism-att1-net"]; leaked {
		t.Fatalf("compose top-level networks must not declare ExternalNetworks when NetworkContainer is set: %v", nets)
	}

	svcs := compDoc["services"].(map[string]any)
	// Eager pods join container:prism-att1-netpause with ALL Docker-conflicting keys stripped.
	conflictKeys := []string{"networks", "hostname", "domainname", "extra_hosts", "ports", "mac_address", "dns", "dns_search", "dns_opt", "links"}
	for _, name := range []string{"pod-web", "pod-net"} {
		svc := svcs[name].(map[string]any)
		if svc["network_mode"] != "container:prism-att1-netpause" {
			t.Fatalf("%s network_mode = %v, want container:prism-att1-netpause", name, svc["network_mode"])
		}
		for _, k := range conflictKeys {
			if _, exists := svc[k]; exists {
				t.Fatalf("%s still has conflicting key %q under container network_mode: %v", name, k, svc)
			}
		}
		env := svc["environment"].(map[string]any)
		if env["HTTP_PROXY"] != "http://netdock-proxy:8081" {
			t.Fatalf("%s missing HTTP_PROXY: %v", name, env)
		}
	}
	// Verify pod-net capabilities and shm_size are preserved untouched.
	podNet := svcs["pod-net"].(map[string]any)
	if podNet["shm_size"] != "1g" || !strings.Contains(fmt.Sprint(podNet["cap_add"]), "NET_ADMIN") {
		t.Fatalf("pod-net lost cap_add/shm_size: %v", podNet)
	}

	// Verify tooldock-broker stays isolated (NO network_mode, NO pod env/mounts, ONLY labels).
	brokerSvc := svcs["tooldock-broker"].(map[string]any)
	for _, forbidden := range []string{"network_mode", "networks", "environment", "volumes"} {
		if _, exists := brokerSvc[forbidden]; exists {
			t.Fatalf("tooldock-broker must not receive %q: %v", forbidden, brokerSvc)
		}
	}
	if brokerSvc["labels"].(map[string]any)["prismbench.attempt"] != "att1" {
		t.Fatalf("tooldock-broker missing tracking labels: %v", brokerSvc["labels"])
	}

	// Verify broker.json lazy pods use network_mode and drop compose_network/extra_networks/extra_hosts.
	rawBr, _ := os.ReadFile(brokerPath)
	var brDoc map[string]any
	if err := json.Unmarshal(rawBr, &brDoc); err != nil {
		t.Fatalf("unmarshal broker.json: %v", err)
	}
	if brDoc["cleanup_on_exit"] != true {
		t.Fatalf("expected cleanup_on_exit=true")
	}
	pods := brDoc["pods"].(map[string]any)
	for _, name := range []string{"browser", "sage"} {
		p := pods[name].(map[string]any)
		if p["network_mode"] != "container:prism-att1-netpause" {
			t.Fatalf("lazy pod %s network_mode = %v, want container:prism-att1-netpause", name, p["network_mode"])
		}
		for _, stripped := range []string{"compose_network", "extra_networks", "extra_hosts"} {
			if _, exists := p[stripped]; exists {
				t.Fatalf("lazy pod %s still has conflicting field %q: %v", name, stripped, p)
			}
		}
		if p["env"].(map[string]any)["HTTP_PROXY"] != "http://netdock-proxy:8081" {
			t.Fatalf("lazy pod %s missing proxy env: %v", name, p["env"])
		}
		if p["labels"].(map[string]any)["prismbench.attempt"] != "att1" {
			t.Fatalf("lazy pod %s missing labels: %v", name, p["labels"])
		}
	}

	// Verify shared_pool mode ignores NetworkContainer and never tears down the shared pool.
	mgr := NewManager(Config{Docker: docker.NewClientWithExecutor(&fakeDockerExec{})})
	sharedAtt, err := mgr.PrepareWithOptions(context.Background(), "att1", dir, []*domain.Asset{{
		ID:   "shared-tools",
		Kind: domain.AssetKindToolset,
		Spec: map[string]any{"project": "prismbench-shared"},
	}}, opts)
	if err != nil {
		t.Fatalf("PrepareWithOptions shared_pool: %v", err)
	}
	if sharedAtt.Mode != ModeSharedPool || sharedAtt.Project != "prismbench-shared" {
		t.Fatalf("expected shared_pool attachment untouched, got %+v", sharedAtt)
	}
	if err := sharedAtt.Cleanup(context.Background()); err != nil {
		t.Fatalf("shared_pool Cleanup must be no-op: %v", err)
	}
}
