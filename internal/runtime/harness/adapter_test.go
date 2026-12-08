package harness

import (
	"path/filepath"
	"testing"
)

func TestLoadAndRenderDeclarativeHarnesses(t *testing.T) {
	claudePath := filepath.Join("..", "..", "..", "adapters", "harnesses", "claude-code.yaml")
	claude, err := LoadFile(claudePath)
	if err != nil {
		t.Fatalf("LoadFile claude-code: %v", err)
	}

	inv, err := claude.Render(RenderContext{
		JobID:       "job_1",
		TrialID:     "tr_01",
		ModelID:     "claude-sonnet-4-5",
		Instruction: "Solve task 1",
		GatewayURL:  "http://model-gateway:8080",
	})
	if err != nil {
		t.Fatalf("Render claude-code: %v", err)
	}
	if inv.EnvMap["ANTHROPIC_BASE_URL"] != "http://model-gateway:8080" {
		t.Fatalf("unexpected ANTHROPIC_BASE_URL: %q", inv.EnvMap["ANTHROPIC_BASE_URL"])
	}
	if inv.EnvMap["ANTHROPIC_API_KEY"] != "prism-trial-tr_01" {
		t.Fatalf("unexpected ANTHROPIC_API_KEY: %q", inv.EnvMap["ANTHROPIC_API_KEY"])
	}
	if _, hasProxy := inv.EnvMap["HTTP_PROXY"]; hasProxy {
		t.Fatalf("offline trial should not set HTTP_PROXY")
	}
	if inv.Cmd[len(inv.Cmd)-1] != "Solve task 1" {
		t.Fatalf("expected instruction substituted in invoke_cmd, got %v", inv.Cmd)
	}

	codexPath := filepath.Join("..", "..", "..", "adapters", "harnesses", "codex-cli.yaml")
	codex, err := LoadFile(codexPath)
	if err != nil {
		t.Fatalf("LoadFile codex-cli: %v", err)
	}
	inv2, err := codex.Render(RenderContext{
		JobID:               "job_1",
		TrialID:             "tr_02",
		ModelID:             "gpt-5-codex",
		Instruction:         "Solve task 2",
		ProxyURL:            "http://netdock-proxy:8081",
		CACertContainerPath: "/etc/prismbench/netdock-ca.crt",
	})
	if err != nil {
		t.Fatalf("Render codex-cli: %v", err)
	}
	if inv2.EnvMap["OPENAI_BASE_URL"] != "http://model-gateway:8080/v1" {
		t.Fatalf("unexpected OPENAI_BASE_URL: %q", inv2.EnvMap["OPENAI_BASE_URL"])
	}
	if inv2.EnvMap["HTTPS_PROXY"] != "http://netdock-proxy:8081" {
		t.Fatalf("expected HTTPS_PROXY set, got %q", inv2.EnvMap["HTTPS_PROXY"])
	}
	if inv2.EnvMap["SSL_CERT_FILE"] != "/etc/prismbench/netdock-ca.crt" {
		t.Fatalf("expected SSL_CERT_FILE set, got %q", inv2.EnvMap["SSL_CERT_FILE"])
	}
	if inv2.EnvMap["NO_PROXY"] != "model-gateway,localhost,127.0.0.1" {
		t.Fatalf("expected NO_PROXY set, got %q", inv2.EnvMap["NO_PROXY"])
	}

	smokePath := filepath.Join("..", "..", "..", "adapters", "harnesses", "smoke-agent.yaml")
	smoke, err := LoadFile(smokePath)
	if err != nil {
		t.Fatalf("LoadFile smoke-agent: %v", err)
	}
	inv3, err := smoke.Render(RenderContext{
		JobID:       "job_smoke",
		TrialID:     "tr_smoke",
		ModelID:     "gpt-5-codex",
		Instruction: "Run smoke check",
	})
	if err != nil {
		t.Fatalf("Render smoke-agent: %v", err)
	}
	if inv3.Image != "prismbench/harness-smoke:local" {
		t.Fatalf("unexpected smoke image: %q", inv3.Image)
	}
	if inv3.EnvMap["OPENAI_BASE_URL"] != "http://model-gateway:8080/v1" {
		t.Fatalf("unexpected smoke OPENAI_BASE_URL: %q", inv3.EnvMap["OPENAI_BASE_URL"])
	}
}
