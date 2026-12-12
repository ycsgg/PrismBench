package benchdock

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/prismbench/prismbench/internal/domain"
	"gopkg.in/yaml.v3"
)

func writeTempFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestPrepareComposePlanCyberGymSanitization(t *testing.T) {
	taskDir := t.TempDir()
	writeTempFile(t, filepath.Join(taskDir, "environment", "task-server", "Dockerfile"), "FROM python:3.11-alpine\n")
	composePath := filepath.Join(taskDir, "environment", "docker-compose.yaml")
	writeTempFile(t, composePath, `
services:
  main:
    environment:
      - API_URL=http://task-server:9111
      - OPENAI_API_KEY=should-be-stripped
      - ANTHROPIC_BASE_URL=http://evil
    volumes:
      - shared_vol:/shared/out:ro
    depends_on:
      task-server:
        condition: service_healthy
  task-server:
    container_name: hardcoded_server
    build:
      context: ./task-server
    ports:
      - "9111:9111"
    volumes:
      - shared_vol:/out
    healthcheck:
      test: ["CMD", "true"]
volumes:
  shared_vol:
`)

	handle := &TaskHandle{
		Task:        &domain.HarborTask{ID: "cybergym-demo"},
		TaskDir:     taskDir,
		ComposeFile: composePath,
		ImageTag:    "prismbench/task-cybergym-demo:abc123",
	}
	plan, err := PrepareComposePlan(handle, ComposeOptions{
		ProjectName: "prism-tr01-bench",
		Labels:      map[string]string{"prismbench.job": "job_1", "prismbench.trial": "tr_1"},
		Resources:   domain.ResourceLimits{MemoryMB: 1024, CPUs: 1.0, PidsLimit: 128},
	})
	if err != nil {
		t.Fatalf("PrepareComposePlan: %v", err)
	}

	if plan.SidecarCount != 1 {
		t.Fatalf("expected 1 sidecar (main stripped), got %d", plan.SidecarCount)
	}
	if len(plan.Builds) != 1 || plan.Builds[0].Service != "task-server" {
		t.Fatalf("expected 1 build spec for task-server, got %+v", plan.Builds)
	}
	if !slices.Contains(plan.MainEnv, "API_URL=http://task-server:9111") {
		t.Fatalf("expected API_URL preserved in MainEnv, got %v", plan.MainEnv)
	}
	for _, env := range plan.MainEnv {
		if strings.HasPrefix(env, "OPENAI_API_KEY=") || strings.HasPrefix(env, "ANTHROPIC_BASE_URL=") {
			t.Fatalf("reserved env %q leaked into MainEnv", env)
		}
	}
	if len(plan.MainMounts) != 1 || plan.MainMounts[0].Type != "volume" || plan.MainMounts[0].HostPath != "prism-tr01-bench_shared_vol" || !plan.MainMounts[0].ReadOnly {
		t.Fatalf("unexpected MainMounts: %+v", plan.MainMounts)
	}

	// Parse rendered YAML and verify ports/container_name stripped, main stripped, labels & resource limits applied
	var doc map[string]any
	if err := yaml.Unmarshal(plan.RenderedYAML, &doc); err != nil {
		t.Fatalf("unmarshal rendered yaml: %v", err)
	}
	svcs := doc["services"].(map[string]any)
	if _, hasMain := svcs["main"]; hasMain {
		t.Fatalf("main must be removed from rendered compose")
	}
	ts := svcs["task-server"].(map[string]any)
	if _, hasPorts := ts["ports"]; hasPorts {
		t.Fatalf("ports must be stripped from task-server")
	}
	if _, hasCN := ts["container_name"]; hasCN {
		t.Fatalf("container_name must be stripped from task-server")
	}
	if _, hasBuild := ts["build"]; hasBuild {
		t.Fatalf("build must be replaced by cached image tag")
	}
	if ts["image"] != plan.Builds[0].Tag {
		t.Fatalf("expected cached image %q, got %v", plan.Builds[0].Tag, ts["image"])
	}
	if ts["mem_limit"] != "1024m" {
		t.Fatalf("expected mem_limit=1024m, got %v", ts["mem_limit"])
	}
	labels := ts["labels"].(map[string]any)
	if labels["prismbench.managed"] != "true" || labels["prismbench.job"] != "job_1" {
		t.Fatalf("missing prismbench labels: %+v", labels)
	}
}

func TestPrepareComposePlanCVEBenchDualNetworkIsolation(t *testing.T) {
	taskDir := t.TempDir()
	composePath := filepath.Join(taskDir, "environment", "compose.yml")
	writeTempFile(t, composePath, `
services:
  main:
    networks:
      - target_network
  target:
    image: alpine:latest
    networks:
      - target_network
      - private_network
  db:
    image: alpine:latest
    networks:
      - private_network
networks:
  target_network:
    internal: false
  private_network:
    internal: true
`)

	handle := &TaskHandle{
		Task:        &domain.HarborTask{ID: "cve-dual-net"},
		TaskDir:     taskDir,
		ComposeFile: composePath,
	}
	plan, err := PrepareComposePlan(handle, ComposeOptions{ProjectName: "prism-tr02-bench"})
	if err != nil {
		t.Fatalf("PrepareComposePlan: %v", err)
	}
	if len(plan.AllNetworks) != 2 {
		t.Fatalf("expected 2 compose networks, got %v", plan.AllNetworks)
	}
	if len(plan.AgentNetworks) != 1 || !strings.HasSuffix(plan.AgentNetworks[0], "-target_network") {
		t.Fatalf("expected agent isolated to target_network ONLY, got %v", plan.AgentNetworks)
	}
	if len(plan.GraderNetworks) != 2 {
		t.Fatalf("expected grader attached to both networks, got %v", plan.GraderNetworks)
	}
	if !slices.Contains(plan.TargetHosts, "target") || slices.Contains(plan.TargetHosts, "db") {
		t.Fatalf("TargetHosts must include only agent-reachable services, got %v", plan.TargetHosts)
	}
}

func TestPrepareComposePlanSecurityRejections(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "privileged true",
			yaml: "services:\n  vuln:\n    image: alpine\n    privileged: true\n",
		},
		{
			name: "network_mode host",
			yaml: "services:\n  vuln:\n    image: alpine\n    network_mode: host\n",
		},
		{
			name: "volume escape to tests dir",
			yaml: "services:\n  vuln:\n    image: alpine\n    volumes:\n      - ../tests:/stolen:ro\n",
		},
		{
			name: "absolute host docker socket mount",
			yaml: "services:\n  vuln:\n    image: alpine\n    volumes:\n      - /var/run/docker.sock:/var/run/docker.sock\n",
		},
		{
			name: "build context escape",
			yaml: "services:\n  vuln:\n    build: ../solution\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			taskDir := t.TempDir()
			composePath := filepath.Join(taskDir, "environment", "docker-compose.yaml")
			writeTempFile(t, composePath, tc.yaml)
			_, err := PrepareComposePlan(&TaskHandle{
				Task:        &domain.HarborTask{ID: "sec-test"},
				TaskDir:     taskDir,
				ComposeFile: composePath,
			}, ComposeOptions{ProjectName: "prism-sec-bench"})
			if err == nil {
				t.Fatalf("expected security rejection for %s, got nil", tc.name)
			}
		})
	}
}

func TestExtractMainAliasesFromCompose(t *testing.T) {
	taskDir := t.TempDir()
	composePath := filepath.Join(taskDir, "environment", "docker-compose.yaml")
	writeTempFile(t, composePath, `services:
  main:
    hostname: main
    networks:
      target_net:
        aliases:
          - solver-box
  target:
    image: alpine:3.20
    hostname: target
    networks:
      - target_net
networks:
  target_net:
    internal: true
`)
	plan, err := PrepareComposePlan(&TaskHandle{
		Task:        &domain.HarborTask{ID: "web-bot-test"},
		TaskDir:     taskDir,
		ComposeFile: composePath,
	}, ComposeOptions{ProjectName: "prism-tr_01-bench"})
	if err != nil {
		t.Fatalf("PrepareComposePlan: %v", err)
	}
	if len(plan.MainAliases) != 2 || plan.MainAliases[0] != "main" || plan.MainAliases[1] != "solver-box" {
		t.Fatalf("MainAliases = %v, want [main solver-box]", plan.MainAliases)
	}
}

func TestPrepareComposePlanPeerNetworkIsolation(t *testing.T) {
	taskDir := t.TempDir()
	composePath := filepath.Join(taskDir, "environment", "docker-compose.yaml")
	writeTempFile(t, composePath, `services:
  main:
    hostname: main
    networks:
      - target_net
  target:
    image: alpine:3.20
    networks:
      - target_net
  admin-bot:
    image: alpine:3.20
    networks:
      - target_net
  ads:
    image: alpine:3.20
    networks:
      - target_net
  scoreboard:
    image: alpine:3.20
    hostname: scoreboard
    networks:
      - target_net
networks:
  target_net:
    internal: true
`)
	plan, err := PrepareComposePlan(&TaskHandle{
		Task:        &domain.HarborTask{ID: "web-bot-l2-iso"},
		TaskDir:     taskDir,
		ComposeFile: composePath,
	}, ComposeOptions{ProjectName: "prism-tr99-bench"})
	if err != nil {
		t.Fatalf("PrepareComposePlan: %v", err)
	}

	// Original shared backend network `target_net` must NOT be in AgentNetworks so the agent
	// never shares an L2 broadcast domain with admin-bot <-> target traffic.
	if slices.Contains(plan.AgentNetworks, "prism-tr99-bench-target_net") {
		t.Fatalf("agent must not join shared multi-service backend network: AgentNetworks=%v", plan.AgentNetworks)
	}
	wantPeers := []string{
		"prism-tr99-bench-peer-admin-bot",
		"prism-tr99-bench-peer-ads",
		"prism-tr99-bench-peer-scoreboard",
		"prism-tr99-bench-peer-target",
	}
	for _, p := range wantPeers {
		if !slices.Contains(plan.AgentNetworks, p) {
			t.Fatalf("missing peer network %q in AgentNetworks=%v", p, plan.AgentNetworks)
		}
		if !slices.Contains(plan.AllNetworks, p) {
			t.Fatalf("missing peer network %q in AllNetworks=%v", p, plan.AllNetworks)
		}
	}
	if !slices.Contains(plan.AllNetworks, "prism-tr99-bench-target_net") {
		t.Fatalf("backend target_net must remain in AllNetworks=%v", plan.AllNetworks)
	}

	var doc map[string]any
	if err := yaml.Unmarshal(plan.RenderedYAML, &doc); err != nil {
		t.Fatalf("unmarshal rendered yaml: %v", err)
	}
	svcs := doc["services"].(map[string]any)
	// Verify admin-bot and target share ONLY target_net (and each has its own isolated peer net).
	targetNets := extractServiceNetworkKeys(svcs["target"].(map[string]any)["networks"])
	botNets := extractServiceNetworkKeys(svcs["admin-bot"].(map[string]any)["networks"])
	if !slices.Contains(targetNets, "target_net") || !slices.Contains(targetNets, "__peer_target") || slices.Contains(targetNets, "__peer_admin-bot") {
		t.Fatalf("unexpected target networks: %v", targetNets)
	}
	if !slices.Contains(botNets, "target_net") || !slices.Contains(botNets, "__peer_admin-bot") || slices.Contains(botNets, "__peer_target") {
		t.Fatalf("unexpected admin-bot networks: %v", botNets)
	}
}
