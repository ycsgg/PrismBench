//go:build windows

package api

import (
	"context"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procGlobalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetSystemTimes       = kernel32.NewProc("GetSystemTimes")
	procGetDiskFreeSpaceExW  = kernel32.NewProc("GetDiskFreeSpaceExW")
)

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

func filetimeToUint64(ft syscall.Filetime) uint64 {
	return (uint64(ft.HighDateTime) << 32) | uint64(ft.LowDateTime)
}

func collectOSMetrics(_ context.Context, prevCPU *cpuStatSample) (HostCPUMetrics, HostMemoryMetrics, *cpuStatSample) {
	cpu := HostCPUMetrics{Cores: runtime.NumCPU()}

	var nextCPU *cpuStatSample
	var idleFT, kernelFT, userFT syscall.Filetime
	if r1, _, _ := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idleFT)),
		uintptr(unsafe.Pointer(&kernelFT)),
		uintptr(unsafe.Pointer(&userFT)),
	); r1 != 0 {
		idle := filetimeToUint64(idleFT)
		// On Windows, kernel time includes idle time.
		total := filetimeToUint64(kernelFT) + filetimeToUint64(userFT)
		sample := cpuStatSample{total: total, idle: idle}
		nextCPU = &sample
		if prevCPU != nil {
			if u, ok := computeCPUUsagePercent(*prevCPU, sample); ok {
				cpu.UsagePercent = floatPtr(u)
			}
		}
	}

	var mem HostMemoryMetrics
	var ms memoryStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	if r1, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms))); r1 != 0 {
		var used uint64
		if ms.TotalPhys > ms.AvailPhys {
			used = ms.TotalPhys - ms.AvailPhys
		}
		mem = HostMemoryMetrics{
			TotalBytes:     ms.TotalPhys,
			UsedBytes:      used,
			AvailableBytes: ms.AvailPhys,
			UsedPercent:    pct(used, ms.TotalPhys),
		}
	}

	return cpu, mem, nextCPU
}

func collectDiskMetrics(path string) (HostDiskMetrics, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return HostDiskMetrics{Path: path}, err
	}
	var freeAvail, totalBytes, totalFree uint64
	r1, _, callErr := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&freeAvail)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r1 == 0 {
		return HostDiskMetrics{Path: path}, callErr
	}
	var used uint64
	if totalBytes > totalFree {
		used = totalBytes - totalFree
	}
	return HostDiskMetrics{
		Path:           path,
		TotalBytes:     totalBytes,
		UsedBytes:      used,
		AvailableBytes: freeAvail,
		UsedPercent:    pct(used, totalBytes),
	}, nil
}
