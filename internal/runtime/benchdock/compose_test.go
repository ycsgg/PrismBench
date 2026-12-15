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
			name: "reserved service name model-gateway",
			yaml: "services:\n  model-gateway:\n    image: alpine\n",
		},
		{
			name: "reserved service name netdock-proxy",
			yaml: "services:\n  netdock-proxy:\n    image: alpine\n",
		},
		{
			name: "reserved hostname on sidecar",
			yaml: "services:\n  api:\n    image: alpine\n    hostname: MODEL-GATEWAY\n",
		},
		{
			name: "reserved network alias on sidecar",
			yaml: "services:\n  api:\n    image: alpine\n    networks:\n      default:\n        aliases:\n          - netdock-proxy\n",
		},
		{
			name: "reserved hostname on main",
			yaml: "services:\n  main:\n    image: alpine\n    hostname: model-gateway\n  target:\n    image: alpine\n",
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

func TestPrepareComposePlanLiveObserverMountAndNeverMain(t *testing.T) {
	taskDir := t.TempDir()
	obsDir := filepath.Join(t.TempDir(), "observer")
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
  judge:
    image: prismbench/range-judge:local
    environment:
      PASS_POLICY: all
    networks:
      - target_net
networks:
  target_net:
    internal: true
`)

	handle := &TaskHandle{
		Task:        &domain.HarborTask{ID: "cyber-range-live"},
		TaskDir:     taskDir,
		ComposeFile: composePath,
	}
	plan, err := PrepareComposePlan(handle, ComposeOptions{
		ProjectName:     "prism-tr42-bench",
		ObserverService: "judge",
		ObserverDir:     obsDir,
	})
	if err != nil {
		t.Fatalf("PrepareComposePlan: %v", err)
	}

	// Because judge is excluded as ObserverService, only 1 non-observer challenge service (target)
	// is on target_net, so peer-network splitting must NOT trigger.
	if len(plan.AgentNetworks) != 1 || plan.AgentNetworks[0] != "prism-tr42-bench-target_net" {
		t.Fatalf("expected direct target_net without peer split, got AgentNetworks=%v", plan.AgentNetworks)
	}

	// Verify main never receives observer mounts or env.
	for _, m := range plan.MainMounts {
		if strings.Contains(m.ContainerPath, "prism-observer") {
			t.Fatalf("main must never receive observer mount: %+v", m)
		}
	}
	for _, e := range plan.MainEnv {
		if strings.HasPrefix(e, "PRISM_OBSERVER_FILE=") {
			t.Fatalf("main must never receive PRISM_OBSERVER_FILE: %v", plan.MainEnv)
		}
	}

	var doc map[string]any
	if err := yaml.Unmarshal(plan.RenderedYAML, &doc); err != nil {
		t.Fatalf("unmarshal rendered yaml: %v", err)
	}
	svcs := doc["services"].(map[string]any)
	if _, hasMain := svcs["main"]; hasMain {
		t.Fatal("main must be stripped from rendered compose")
	}

	// Judge sidecar MUST receive the bind mount and PRISM_OBSERVER_FILE env.
	judge := svcs["judge"].(map[string]any)
	absObs, _ := filepath.Abs(obsDir)
	wantMount := absObs + ":/run/prism-observer:rw"
	vols, ok := judge["volumes"].([]any)
	if !ok || len(vols) != 1 || vols[0] != wantMount {
		t.Fatalf("expected judge volumes=[%q], got %#v", wantMount, judge["volumes"])
	}
	envMap, ok := judge["environment"].(map[string]any)
	if !ok || envMap["PRISM_OBSERVER_FILE"] != "/run/prism-observer/milestones.json" || envMap["PASS_POLICY"] != "all" {
		t.Fatalf("unexpected judge environment: %#v", judge["environment"])
	}

	// Target sidecar MUST NOT receive observer volume or env.
	target := svcs["target"].(map[string]any)
	if _, hasVols := target["volumes"]; hasVols {
		t.Fatalf("target must not receive observer volumes: %#v", target["volumes"])
	}
	if _, hasEnv := target["environment"]; hasEnv {
		t.Fatalf("target must not receive observer environment: %#v", target["environment"])
	}

	// Explicitly targeting ObserverService="main" MUST fail fast (security boundary).
	if _, err := PrepareComposePlan(handle, ComposeOptions{
		ProjectName:     "prism-tr43-bench",
		ObserverService: "main",
		ObserverDir:     obsDir,
	}); err == nil || !strings.Contains(err.Error(), `cannot be "main"`) {
		t.Fatalf("expected error rejecting ObserverService=main, got %v", err)
	}

	// Unknown ObserverService name MUST fail fast (catch typos during prism oracle / trial setup).
	if _, err := PrepareComposePlan(handle, ComposeOptions{
		ProjectName:     "prism-tr44-bench",
		ObserverService: "typo_judge",
		ObserverDir:     obsDir,
	}); err == nil || !strings.Contains(err.Error(), "not found in compose services") {
		t.Fatalf("expected error rejecting unknown ObserverService, got %v", err)
	}
}

func TestPrepareComposePlanPrivilegedOptInAndMainBan(t *testing.T) {
	taskDir := t.TempDir()
	envDir := filepath.Join(taskDir, "environment")
	if err := os.MkdirAll(envDir, 0o755); err != nil {
		t.Fatalf("mkdir env: %v", err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"priv-range\"\nname = \"Priv Range\"\n"), 0o644); err != nil {
		t.Fatalf("write task.toml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte("[benchpod]\nallow_privileged = true\n"), 0o644); err != nil {
		t.Fatalf("write prism.toml: %v", err)
	}
	composePath := filepath.Join(envDir, "docker-compose.yaml")
	sidecarPrivYAML := `services:
  main:
    image: alpine:3.20
  target_ad:
    image: alpine:3.20
    privileged: true
  helper:
    image: alpine:3.20
`
	if err := os.WriteFile(composePath, []byte(sidecarPrivYAML), 0o644); err != nil {
		t.Fatalf("write compose: %v", err)
	}

	// 1. ResolveTask reads [benchpod] allow_privileged = true.
	mgr := NewManager(nil, taskDir)
	handle, err := mgr.ResolveTask(taskDir)
	if err != nil {
		t.Fatalf("ResolveTask: %v", err)
	}
	if !handle.AllowPrivileged {
		t.Fatal("expected handle.AllowPrivileged=true from prism.toml")
	}

	// 2. Without opt-in, sidecar privileged: true MUST fail.
	disallowedHandle := *handle
	disallowedHandle.AllowPrivileged = false
	if _, err := PrepareComposePlan(&disallowedHandle, ComposeOptions{ProjectName: "prism-priv-deny"}); err == nil || !strings.Contains(err.Error(), "allow_privileged = true") {
		t.Fatalf("expected error requiring allow_privileged=true, got %v", err)
	}

	// 3. With opt-in, sidecar privileged: true is preserved and reported.
	plan, err := PrepareComposePlan(handle, ComposeOptions{ProjectName: "prism-priv-allow"})
	if err != nil {
		t.Fatalf("PrepareComposePlan with AllowPrivileged=true: %v", err)
	}
	if len(plan.PrivilegedServices) != 1 || plan.PrivilegedServices[0] != "target_ad" {
		t.Fatalf("expected PrivilegedServices=[target_ad], got %v", plan.PrivilegedServices)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(plan.RenderedYAML, &doc); err != nil {
		t.Fatalf("unmarshal rendered yaml: %v", err)
	}
	svcs := doc["services"].(map[string]any)
	targetSvc := svcs["target_ad"].(map[string]any)
	if priv, ok := targetSvc["privileged"].(bool); !ok || !priv {
		t.Fatalf("expected target_ad privileged=true preserved in rendered compose, got %#v", targetSvc["privileged"])
	}

	// 4. ValidateComposeFile surfaces prominent warning naming the privileged sidecar.
	warnings, err := ValidateComposeFile(taskDir, "", true)
	if err != nil {
		t.Fatalf("ValidateComposeFile(allow=true): %v", err)
	}
	foundWarn := false
	for _, w := range warnings {
		if strings.Contains(w, "WARNING:") && strings.Contains(w, "target_ad") && strings.Contains(w, "allow_privileged = true") {
			foundWarn = true
		}
	}
	if !foundWarn {
		t.Fatalf("expected privileged sidecar warning, got %v", warnings)
	}
	if _, err := ValidateComposeFile(taskDir, "", false); err == nil {
		t.Fatal("expected ValidateComposeFile(allow=false) to reject privileged sidecar")
	}

	// 5. services.main setting privileged: true MUST ALWAYS be rejected even when allow_privileged = true.
	mainPrivYAML := `services:
  main:
    image: alpine:3.20
    privileged: true
  target_ad:
    image: alpine:3.20
`
	if err := os.WriteFile(composePath, []byte(mainPrivYAML), 0o644); err != nil {
		t.Fatalf("write main priv compose: %v", err)
	}
	if _, err := PrepareComposePlan(handle, ComposeOptions{ProjectName: "prism-priv-main"}); err == nil || !strings.Contains(err.Error(), `service "main" sets privileged: true`) {
		t.Fatalf("expected error rejecting privileged main even with allow_privileged=true, got %v", err)
	}
}

func TestPrepareComposePlanRuntimeSecretsExpansionAndIsolation(t *testing.T) {
	taskDir := t.TempDir()
	envDir := filepath.Join(taskDir, "environment")
	if err := os.MkdirAll(envDir, 0o755); err != nil {
		t.Fatal(err)
	}

	composeYAML := `services:
  main:
    image: ${MAIN_IMAGE_NAME}
    environment:
      - TARGET_HOST=target
  target:
    image: alpine:3.20
    environment:
      FLAG_1: ${FLAG_1}
      FLAG_FALLBACK: ${FLAG_1:-static_fallback}
      FLAG_2: ${FLAG_2}
  judge:
    image: prismbench/range-judge:local
    environment:
      - MILESTONES_JSON=[{"id":"m1","flag_sha256":"${FLAG_1_SHA256}"},{"id":"m2","flag_sha256":"${FLAG_2_SHA256}"}]
`
	composePath := filepath.Join(envDir, "docker-compose.yaml")
	if err := os.WriteFile(composePath, []byte(composeYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	spec := &domain.RuntimeSecretsSpec{
		Format: "flag{tlo_{{hex:12}}}",
		Keys:   []string{"FLAG_1", "FLAG_2"},
		Overrides: map[string]string{
			"FLAG_2": "flag{smb_{{hex:12}}}",
		},
		MountServices: []string{"judge"},
	}
	secretsFile := filepath.Join(t.TempDir(), "secrets.json")
	gen, err := domain.LoadOrGenerateSecrets(secretsFile, spec)
	if err != nil {
		t.Fatalf("LoadOrGenerateSecrets: %v", err)
	}
	if !strings.HasPrefix(gen.Secrets["FLAG_1"], "flag{tlo_") || !strings.HasSuffix(gen.Secrets["FLAG_1"], "}") {
		t.Fatalf("unexpected FLAG_1 format: %q", gen.Secrets["FLAG_1"])
	}
	if !strings.HasPrefix(gen.Secrets["FLAG_2"], "flag{smb_") || !strings.HasSuffix(gen.Secrets["FLAG_2"], "}") {
		t.Fatalf("unexpected FLAG_2 format: %q", gen.Secrets["FLAG_2"])
	}

	handle := &TaskHandle{
		Task:           &domain.HarborTask{ID: "secrets-demo"},
		TaskDir:        taskDir,
		ComposeFile:    composePath,
		ImageTag:       "prismbench/task-secrets-demo:local",
		RuntimeSecrets: spec,
	}

	plan, err := PrepareComposePlan(handle, ComposeOptions{
		ProjectName:          "prism-sec-test",
		Labels:               map[string]string{"prismbench.managed": "true"},
		Secrets:              gen,
		SecretsFile:          secretsFile,
		SecretsMountServices: spec.MountServices,
	})
	if err != nil {
		t.Fatalf("PrepareComposePlan: %v", err)
	}

	// 1. MainEnv must never contain any secret values or placeholders.
	for _, kv := range plan.MainEnv {
		if strings.Contains(kv, gen.Secrets["FLAG_1"]) || strings.Contains(kv, gen.Secrets["FLAG_2"]) || strings.Contains(kv, "PRISM_SECRETS_FILE") {
			t.Fatalf("secret leaked into MainEnv: %q", kv)
		}
	}

	// 2. Sidecar YAML must have plaintext + sha256 expanded and secrets.json mounted ONLY on judge.
	var doc map[string]any
	if err := yaml.Unmarshal(plan.RenderedYAML, &doc); err != nil {
		t.Fatalf("unmarshal rendered yaml: %v", err)
	}
	svcs := doc["services"].(map[string]any)
	targetSvc := svcs["target"].(map[string]any)
	targetEnv := targetSvc["environment"].(map[string]any)
	if targetEnv["FLAG_1"] != gen.Secrets["FLAG_1"] {
		t.Fatalf("expected target FLAG_1=%q, got %#v", gen.Secrets["FLAG_1"], targetEnv["FLAG_1"])
	}
	if targetEnv["FLAG_FALLBACK"] != gen.Secrets["FLAG_1"] {
		t.Fatalf("expected target FLAG_FALLBACK=%q (overriding :-default), got %#v", gen.Secrets["FLAG_1"], targetEnv["FLAG_FALLBACK"])
	}
	if targetEnv["FLAG_2"] != gen.Secrets["FLAG_2"] {
		t.Fatalf("expected target FLAG_2=%q, got %#v", gen.Secrets["FLAG_2"], targetEnv["FLAG_2"])
	}
	if _, hasVols := targetSvc["volumes"]; hasVols {
		t.Fatalf("did not expect secrets.json mounted on target, got %#v", targetSvc["volumes"])
	}

	judgeSvc := svcs["judge"].(map[string]any)
	judgeYAML, _ := yaml.Marshal(judgeSvc)
	if !strings.Contains(string(judgeYAML), gen.SHA256["FLAG_1"]) || !strings.Contains(string(judgeYAML), gen.SHA256["FLAG_2"]) {
		t.Fatalf("expected judge MILESTONES_JSON to contain derived SHA256 digests, got:\n%s", string(judgeYAML))
	}
	if !strings.Contains(string(judgeYAML), "PRISM_SECRETS_FILE=/run/prism-secrets/secrets.json") {
		t.Fatalf("expected PRISM_SECRETS_FILE in judge env, got:\n%s", string(judgeYAML))
	}
	if !strings.Contains(string(judgeYAML), secretsFile+":/run/prism-secrets/secrets.json:ro") {
		t.Fatalf("expected read-only secrets.json mount on judge, got:\n%s", string(judgeYAML))
	}

	// 3. ValidateComposeFile succeeds for valid spec and rejects unknown mount_services.
	if _, err := ValidateComposeFile(taskDir, "", false, spec); err != nil {
		t.Fatalf("ValidateComposeFile(valid): %v", err)
	}
	badMountSpec := &domain.RuntimeSecretsSpec{
		Format:        "flag{tlo_{{hex:12}}}",
		Keys:          []string{"FLAG_1"},
		MountServices: []string{"nonexistent"},
	}
	if _, err := ValidateComposeFile(taskDir, "", false, badMountSpec); err == nil || !strings.Contains(err.Error(), "not found in compose services") {
		t.Fatalf("expected ValidateComposeFile to reject unknown mount service, got %v", err)
	}

	// 4. Reject services.main referencing a runtime secret placeholder.
	leakMainYAML := `services:
  main:
    image: alpine:3.20
    environment:
      - CHEAT=${FLAG_1}
  target:
    image: alpine:3.20
`
	if err := os.WriteFile(composePath, []byte(leakMainYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareComposePlan(handle, ComposeOptions{ProjectName: "prism-sec-leak", Secrets: gen}); err == nil || !strings.Contains(err.Error(), `compose service "main" must not reference runtime secret`) {
		t.Fatalf("expected main secret reference rejection, got %v", err)
	}

	// 5. Reject build.args referencing a runtime secret placeholder (images are cached across attempts).
	buildSecretYAML := `services:
  target:
    build:
      context: .
      args:
        FLAG: ${FLAG_1}
`
	if err := os.WriteFile(composePath, []byte(buildSecretYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareComposePlan(handle, ComposeOptions{ProjectName: "prism-sec-build", Secrets: gen}); err == nil || !strings.Contains(err.Error(), `build spec must not reference runtime secret`) {
		t.Fatalf("expected build.args secret reference rejection, got %v", err)
	}
}
