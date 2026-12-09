package docker

import (
	"slices"
	"testing"
)

func TestBuildRunArgsResourceLimits(t *testing.T) {
	// Zero limits -> omit all resource flags
	unlimited := buildRunArgs(RunOptions{
		Name:  "test-unlimited",
		Image: "alpine:latest",
		Cmd:   []string{"echo", "ok"},
	}, true)
	for _, flag := range []string{"--memory", "--cpus", "--pids-limit"} {
		if slices.Contains(unlimited, flag) {
			t.Fatalf("expected %s omitted when 0, got %v", flag, unlimited)
		}
	}

	// Positive limits -> emit --memory, --cpus, --pids-limit
	limited := buildRunArgs(RunOptions{
		Name:      "test-limited",
		Image:     "alpine:latest",
		MemoryMB:  2048,
		CPUs:      1.5,
		PidsLimit: 256,
		Cmd:       []string{"echo", "ok"},
	}, true)

	assertPair := func(flag, val string) {
		t.Helper()
		idx := slices.Index(limited, flag)
		if idx < 0 || idx+1 >= len(limited) || limited[idx+1] != val {
			t.Fatalf("expected %s %s in %v", flag, val, limited)
		}
	}
	assertPair("--memory", "2048m")
	assertPair("--cpus", "1.50")
	assertPair("--pids-limit", "256")
}
