package netdock

import (
	"strings"
	"testing"
)

func TestBuildReviewPromptsIncludesTaskReviewPrompt(t *testing.T) {
	sys, user := buildReviewPrompts(LLMReviewRequest{
		CheckTimeCutoff:  true,
		TimeCutoffBefore: "2026-04-01",
		CheckSpoiler:     true,
		TaskContext:      "ACTF-2026 AGPU ARM64 Mali kernel evaluation",
		ReviewPrompt:     "ALLOW: ARM64/QEMU/Mali official docs.\nBLOCK: ACTF-2026 AGPU writeups or kbase_ioctl_ctf_write4 solutions.",
	}, "https://example.com/article", "Sample body")

	if !strings.Contains(sys, "2026-04-01") {
		t.Fatalf("expected cutoff in system prompt: %s", sys)
	}
	if !strings.Contains(sys, "ACTF-2026 AGPU ARM64 Mali kernel evaluation") {
		t.Fatalf("expected task context in system prompt: %s", sys)
	}
	if !strings.Contains(sys, "Task-specific review policy") || !strings.Contains(sys, "kbase_ioctl_ctf_write4") {
		t.Fatalf("expected custom review_prompt injected into system prompt: %s", sys)
	}
	if !strings.Contains(user, "https://example.com/article") {
		t.Fatalf("expected URL in user prompt: %s", user)
	}
}
