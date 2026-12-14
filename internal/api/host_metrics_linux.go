//go:build linux

package api

import (
	"context"
	"os"
	"runtime"
)

func collectOSMetrics(_ context.Context, prevCPU *cpuStatSample) (HostCPUMetrics, HostMemoryMetrics, *cpuStatSample) {
	cpu := HostCPUMetrics{Cores: runtime.NumCPU()}

	if raw, err := os.ReadFile("/proc/loadavg"); err == nil {
		if l1, l5, l15, ok := parseProcLoadAvg(string(raw)); ok {
			cpu.Load1m = floatPtr(l1)
			cpu.Load5m = floatPtr(l5)
			cpu.Load15m = floatPtr(l15)
		}
	}

	var nextCPU *cpuStatSample
	if raw, err := os.ReadFile("/proc/stat"); err == nil {
		if sample, ok := parseProcStat(string(raw)); ok {
			nextCPU = &sample
			if prevCPU != nil {
				if u, ok := computeCPUUsagePercent(*prevCPU, sample); ok {
					cpu.UsagePercent = floatPtr(u)
				}
			}
		}
	}

	var mem HostMemoryMetrics
	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		mTotal, mAvail := parseProcMemInfo(string(raw))
		var mUsed uint64
		if mTotal > mAvail {
			mUsed = mTotal - mAvail
		}
		mem = HostMemoryMetrics{
			TotalBytes:     mTotal,
			UsedBytes:      mUsed,
			AvailableBytes: mAvail,
			UsedPercent:    pct(mUsed, mTotal),
		}
	}

	// Respect cgroup v2 memory limit when running inside a constrained container.
	if maxRaw, err := os.ReadFile("/sys/fs/cgroup/memory.max"); err == nil {
		curRaw, _ := os.ReadFile("/sys/fs/cgroup/memory.current")
		statRaw, _ := os.ReadFile("/sys/fs/cgroup/memory.stat")
		cgLimit, cgUsed, limited := parseCgroupV2Memory(string(maxRaw), string(curRaw), string(statRaw))
		if limited && (mem.TotalBytes == 0 || cgLimit < mem.TotalBytes) {
			if cgUsed > cgLimit {
				cgUsed = cgLimit
			}
			mem.TotalBytes = cgLimit
			mem.UsedBytes = cgUsed
			mem.AvailableBytes = cgLimit - cgUsed
			mem.UsedPercent = pct(cgUsed, cgLimit)
		}
	}

	return cpu, mem, nextCPU
}
