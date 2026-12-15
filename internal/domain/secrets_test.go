package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestRuntimeSecretsFixedPrefixRandomHexAndOverrides(t *testing.T) {
	spec, err := ParseRuntimeSecretsSpec(map[string]any{
		"runtime": map[string]any{
			"secrets": map[string]any{
				"format":         "flag{tlo_{{hex:12}}}",
				"keys":           []any{"FLAG_1_1", "FLAG_1_2"},
				"mount_services": []any{"judge"},
				"overrides": map[string]any{
					"FLAG_2_2":     "flag{smb_{{hex:8}}}",
					"GRADER_TOKEN": "grader-{{uuid}}",
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("ParseRuntimeSecretsSpec: %v", err)
	}
	if spec == nil {
		t.Fatal("expected non-nil spec")
	}

	gen1, err := GenerateSecrets(spec)
	if err != nil {
		t.Fatalf("GenerateSecrets #1: %v", err)
	}
	gen2, err := GenerateSecrets(spec)
	if err != nil {
		t.Fatalf("GenerateSecrets #2: %v", err)
	}

	reDefault := regexp.MustCompile(`^flag\{tlo_[0-9a-f]{24}\}$`)
	reSMB := regexp.MustCompile(`^flag\{smb_[0-9a-f]{16}\}$`)
	reUUID := regexp.MustCompile(`^grader-[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

	if !reDefault.MatchString(gen1.Secrets["FLAG_1_1"]) {
		t.Fatalf("FLAG_1_1 = %q, want flag{tlo_<24hex>}", gen1.Secrets["FLAG_1_1"])
	}
	if !reDefault.MatchString(gen1.Secrets["FLAG_1_2"]) {
		t.Fatalf("FLAG_1_2 = %q, want flag{tlo_<24hex>}", gen1.Secrets["FLAG_1_2"])
	}
	if !reSMB.MatchString(gen1.Secrets["FLAG_2_2"]) {
		t.Fatalf("FLAG_2_2 = %q, want flag{smb_<16hex>}", gen1.Secrets["FLAG_2_2"])
	}
	if !reUUID.MatchString(gen1.Secrets["GRADER_TOKEN"]) {
		t.Fatalf("GRADER_TOKEN = %q, want grader-<uuidv4>", gen1.Secrets["GRADER_TOKEN"])
	}
	if gen1.Secrets["FLAG_1_1"] == gen2.Secrets["FLAG_1_1"] || gen1.Secrets["FLAG_1_1"] == gen1.Secrets["FLAG_1_2"] {
		t.Fatalf("expected distinct random flags across generations/keys: %v vs %v", gen1.Secrets, gen2.Secrets)
	}

	// Verify SHA256 digest matches plaintext exactly.
	wantSum := sha256.Sum256([]byte(gen1.Secrets["FLAG_1_1"]))
	if gen1.SHA256["FLAG_1_1"] != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("SHA256 mismatch: got %q", gen1.SHA256["FLAG_1_1"])
	}

	vars := gen1.ComposeVars()
	if vars["FLAG_1_1"] != gen1.Secrets["FLAG_1_1"] || vars["FLAG_1_1_SHA256"] != gen1.SHA256["FLAG_1_1"] {
		t.Fatalf("unexpected ComposeVars: %+v", vars)
	}
}

func TestLoadOrGenerateSecretsColdResumePersistence(t *testing.T) {
	spec := &RuntimeSecretsSpec{
		Format: "FLAG{corp_{{hex:12}}}",
		Keys:   []string{"FLAG_1", "FLAG_2"},
	}
	p := filepath.Join(t.TempDir(), "secrets.json")
	first, err := LoadOrGenerateSecrets(p, spec)
	if err != nil {
		t.Fatalf("first LoadOrGenerateSecrets: %v", err)
	}
	second, err := LoadOrGenerateSecrets(p, spec)
	if err != nil {
		t.Fatalf("second LoadOrGenerateSecrets: %v", err)
	}
	if first.Secrets["FLAG_1"] != second.Secrets["FLAG_1"] || first.SHA256["FLAG_2"] != second.SHA256["FLAG_2"] {
		t.Fatalf("expected cold-resume reload to preserve secrets: %+v vs %+v", first, second)
	}
}

func TestValidateRuntimeSecretsRejections(t *testing.T) {
	cases := []struct {
		name string
		spec *RuntimeSecretsSpec
		want string
	}{
		{
			name: "no keys",
			spec: &RuntimeSecretsSpec{Format: "flag{{{hex:12}}}"},
			want: "at least one key",
		},
		{
			name: "static template without random token",
			spec: &RuntimeSecretsSpec{Format: "flag{static_only}", Keys: []string{"FLAG_1"}},
			want: "at least one random token",
		},
		{
			name: "too short entropy",
			spec: &RuntimeSecretsSpec{Format: "flag{x_{{hex:2}}}", Keys: []string{"FLAG_1"}},
			want: "invalid hex byte count",
		},
		{
			name: "typo placeholder",
			spec: &RuntimeSecretsSpec{Format: "flag{x_{{hex12}}_{{hex:8}}}", Keys: []string{"FLAG_1"}},
			want: "unrecognized",
		},
		{
			name: "key ends with _SHA256",
			spec: &RuntimeSecretsSpec{Format: "flag{x_{{hex:8}}}", Keys: []string{"FLAG_1_SHA256"}},
			want: "_SHA256",
		},
		{
			name: "reserved env key",
			spec: &RuntimeSecretsSpec{Format: "flag{x_{{hex:8}}}", Keys: []string{"OPENAI_API_KEY"}},
			want: "reserved",
		},
		{
			name: "mount_services contains main",
			spec: &RuntimeSecretsSpec{Format: "flag{x_{{hex:8}}}", Keys: []string{"FLAG_1"}, MountServices: []string{"main"}},
			want: `cannot include "main"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateRuntimeSecretsSpec(tc.spec)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}
