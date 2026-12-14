//go:build !linux && !darwin && !windows

package api

import (
	"context"
	"runtime"
)

func collectDiskMetrics(path string) (HostDiskMetrics, error) {
	return HostDiskMetrics{Path: path}, nil
}

func collectOSMetrics(_ context.Context, _ *cpuStatSample) (HostCPUMetrics, HostMemoryMetrics, *cpuStatSample) {
	return HostCPUMetrics{Cores: runtime.NumCPU()}, HostMemoryMetrics{}, nil
}
