package tooldock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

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
	if !strings.HasPrefix(subnet, "10.200.") || !strings.HasSuffix(subnet, "/28") {
		t.Fatalf("expected injected /28 subnet in 10.200.0.0/14, got %q", subnet)
	}
	// Because attempt 1 overlapped on 10.200.0.0/28, attempt 2 should have used 10.200.0.16/28!
	if subnet != "10.200.0.16/28" {
		t.Fatalf("expected retry to advance to 10.200.0.16/28, got %q", subnet)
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
