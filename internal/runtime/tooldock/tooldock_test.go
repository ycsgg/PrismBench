package tooldock

import (
	"context"
	"errors"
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
