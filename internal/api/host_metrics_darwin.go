//go:build darwin

package api

import (
	"context"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func collectOSMetrics(ctx context.Context, _ *cpuStatSample) (HostCPUMetrics, HostMemoryMetrics, *cpuStatSample) {
	runCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()

	cpu := HostCPUMetrics{Cores: runtime.NumCPU()}
	if out, err := exec.CommandContext(runCtx, "sysctl", "-n", "vm.loadavg").Output(); err == nil {
		if l1, l5, l15, ok := parseDarwinLoadAvg(string(out)); ok {
			cpu.Load1m = floatPtr(l1)
			cpu.Load5m = floatPtr(l5)
			cpu.Load15m = floatPtr(l15)
		}
	}

	var mem HostMemoryMetrics
	if out, err := exec.CommandContext(runCtx, "sysctl", "-n", "hw.memsize").Output(); err == nil {
		if total, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64); err == nil {
			mem.TotalBytes = total
		}
	}
	if out, err := exec.CommandContext(runCtx, "vm_stat").Output(); err == nil {
		used, avail := parseDarwinVMStat(string(out), mem.TotalBytes)
		mem.UsedBytes = used
		mem.AvailableBytes = avail
		mem.UsedPercent = pct(used, mem.TotalBytes)
	}

	return cpu, mem, nil
}
