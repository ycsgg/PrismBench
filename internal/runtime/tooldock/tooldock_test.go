package tooldock

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/docker"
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
}

func (f *fakeDockerExec) Run(_ context.Context, args ...string) (string, string, int, error) {
	cp := make([]string, len(args))
	copy(cp, args)
	f.calls = append(f.calls, cp)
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
