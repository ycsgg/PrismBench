package runtime

import (
	"strings"
	"testing"
)

func TestRenderInstructionTemplate(t *testing.T) {
	raw := "Budget: {{wall_timeout_min}}m ({{wall_timeout_sec}}s), turns={{max_turns}}, tokens={{max_tokens}}, res={{cpus}} vCPU / {{memory_mb}} MB, task={{task_id}}, keep={{unknown_var}}."
	got := renderInstructionTemplate(raw, instructionTemplateVars{
		WallTimeoutSec: 3600,
		MaxTurns:       80,
		MaxTokens:      300000,
		CPUs:           2,
		MemoryMB:       512,
		TaskID:         "rust-img2webp-gvisor",
		TrialID:        "tr_1",
		JobID:          "job_1",
	})
	want := "Budget: 60m (3600s), turns=80, tokens=300000, res=2 vCPU / 512 MB, task=rust-img2webp-gvisor, keep={{unknown_var}}."
	if got != want {
		t.Fatalf("unexpected rendered instruction:\ngot:  %s\nwant: %s", got, want)
	}

	unlimited := renderInstructionTemplate("{{wall_timeout_min}}/{{max_turns}}/{{cpus}}", instructionTemplateVars{})
	if !strings.HasPrefix(unlimited, "unlimited/unlimited/default") {
		t.Fatalf("unexpected zero-value rendering: %s", unlimited)
	}
}

func TestBuildModeBProfileScriptPreservesNativePath(t *testing.T) {
	got := buildModeBProfileScript(
		"/usr/local/cargo/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		[]string{"/opt/prism-harness/bin", "/opt/tool-shims/bin"},
	)
	want := "export PATH=\"/usr/local/cargo/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:$PATH:/opt/prism-harness/bin:/opt/tool-shims/bin\"\n"
	if got != want {
		t.Fatalf("unexpected Mode B profile script:\ngot:  %q\nwant: %q", got, want)
	}
	if empty := buildModeBProfileScript("", nil); empty != "" {
		t.Fatalf("expected empty script when both nativePath and suffixEntries are empty, got %q", empty)
	}
}
