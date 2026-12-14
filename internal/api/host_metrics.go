package api

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// HostMetricsSnapshot captures a lightweight, cross-platform point-in-time health snapshot
// of the machine running prismd: RAM, CPU, Disk, and Docker containers.
type HostMetricsSnapshot struct {
	CollectedAt time.Time         `json:"collected_at"`
	Hostname    string            `json:"hostname"`
	OS          string            `json:"os"`
	Arch        string            `json:"arch"`
	UptimeSec   int64             `json:"uptime_sec"`
	Status      string            `json:"status"` // "healthy" | "warning" | "critical"
	Alerts      []HostMetricAlert `json:"alerts,omitempty"`
	CPU         HostCPUMetrics    `json:"cpu"`
	Memory      HostMemoryMetrics `json:"memory"`
	Disk        HostDiskMetrics   `json:"disk"`
	Docker      HostDockerMetrics `json:"docker"`
}

type HostMetricAlert struct {
	Code     string `json:"code"`
	Severity string `json:"severity"` // "warning" | "critical"
	Message  string `json:"message"`
}

type HostCPUMetrics struct {
	Cores        int      `json:"cores"`
	UsagePercent *float64 `json:"usage_percent,omitempty"`
	Load1m       *float64 `json:"load_1m,omitempty"`
	Load5m       *float64 `json:"load_5m,omitempty"`
	Load15m      *float64 `json:"load_15m,omitempty"`
}

type HostMemoryMetrics struct {
	TotalBytes     uint64  `json:"total_bytes"`
	UsedBytes      uint64  `json:"used_bytes"`
	AvailableBytes uint64  `json:"available_bytes"`
	UsedPercent    float64 `json:"used_percent"`
}

type HostDiskMetrics struct {
	Path           string  `json:"path"`
	TotalBytes     uint64  `json:"total_bytes"`
	UsedBytes      uint64  `json:"used_bytes"`
	AvailableBytes uint64  `json:"available_bytes"`
	UsedPercent    float64 `json:"used_percent"`
}

type HostDockerMetrics struct {
	Available         bool   `json:"available"`
	RunningContainers int    `json:"running_containers"`
	PrismContainers   int    `json:"prism_containers"`
	Error             string `json:"error,omitempty"`
}

type cpuStatSample struct {
	total uint64
	idle  uint64
}

type hostMetricsCollector struct {
	mu           sync.Mutex
	cacheTTL     time.Duration
	lastSnap     *HostMetricsSnapshot
	lastAt       time.Time
	prevCPU      *cpuStatSample
	dockerAt     time.Time
	dockerCached HostDockerMetrics
	dataDir      string
	workspaceDir string
	startedAt    time.Time
}

func newHostMetricsCollector(dataDir, workspaceDir string, startedAt time.Time) *hostMetricsCollector {
	return &hostMetricsCollector{
		cacheTTL:     2 * time.Second,
		dataDir:      dataDir,
		workspaceDir: workspaceDir,
		startedAt:    startedAt,
	}
}

func (c *hostMetricsCollector) Collect(ctx context.Context) HostMetricsSnapshot {
	now := time.Now().UTC()

	c.mu.Lock()
	if c.lastSnap != nil && now.Sub(c.lastAt) < c.cacheTTL {
		snap := *c.lastSnap
		c.mu.Unlock()
		return snap
	}
	prevCPU := c.prevCPU
	dockerNeedRefresh := c.dockerAt.IsZero() || now.Sub(c.dockerAt) >= 3*time.Second
	dockerMetrics := c.dockerCached
	c.mu.Unlock()

	hostname, _ := os.Hostname()
	cpu, mem, nextCPU := collectOSMetrics(ctx, prevCPU)

	diskPath := c.resolveDiskPath()
	disk, _ := collectDiskMetrics(diskPath)

	if dockerNeedRefresh {
		dockerMetrics = collectDockerMetrics(ctx)
	}

	snap := HostMetricsSnapshot{
		CollectedAt: now,
		Hostname:    hostname,
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		UptimeSec:   int64(now.Sub(c.startedAt).Seconds()),
		CPU:         cpu,
		Memory:      mem,
		Disk:        disk,
		Docker:      dockerMetrics,
	}
	snap.Status, snap.Alerts = evaluateHostStatus(&snap)

	c.mu.Lock()
	if nextCPU != nil {
		c.prevCPU = nextCPU
	}
	if dockerNeedRefresh {
		c.dockerCached = dockerMetrics
		c.dockerAt = now
	}
	snapCopy := snap
	c.lastSnap = &snapCopy
	c.lastAt = now
	c.mu.Unlock()

	return snap
}

func (c *hostMetricsCollector) resolveDiskPath() string {
	for _, candidate := range []string{c.dataDir, c.workspaceDir, "."} {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			continue
		}
		abs, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		if _, err := os.Stat(abs); err == nil {
			return abs
		}
	}
	return "."
}

func collectDockerMetrics(ctx context.Context) HostDockerMetrics {
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "docker", "ps", "--format", `{{.Names}}\t{{.Label "prismbench.managed"}}`)
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(err.Error())
		if len(msg) > 120 {
			msg = msg[:120]
		}
		return HostDockerMetrics{
			Available: false,
			Error:     msg,
		}
	}
	running, prism := parseDockerPSOutput(string(out))
	return HostDockerMetrics{
		Available:         true,
		RunningContainers: running,
		PrismContainers:   prism,
	}
}

func parseDockerPSOutput(out string) (running int, prism int) {
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		running++
		parts := strings.SplitN(line, "\t", 2)
		name := strings.TrimSpace(parts[0])
		label := ""
		if len(parts) > 1 {
			label = strings.TrimSpace(parts[1])
		}
		if strings.EqualFold(label, "true") || strings.HasPrefix(name, "prism-") {
			prism++
		}
	}
	return running, prism
}

func evaluateHostStatus(s *HostMetricsSnapshot) (string, []HostMetricAlert) {
	var alerts []HostMetricAlert
	level := 0 // 0=healthy, 1=warning, 2=critical

	add := func(code, severity, msg string) {
		alerts = append(alerts, HostMetricAlert{
			Code:     code,
			Severity: severity,
			Message:  msg,
		})
		if severity == "critical" && level < 2 {
			level = 2
		} else if severity == "warning" && level < 1 {
			level = 1
		}
	}

	if s.Memory.TotalBytes > 0 {
		switch {
		case s.Memory.UsedPercent >= 90:
			add("memory_critical", "critical", fmt.Sprintf("RAM %.1f%%", s.Memory.UsedPercent))
		case s.Memory.UsedPercent >= 80:
			add("memory_high", "warning", fmt.Sprintf("RAM %.1f%%", s.Memory.UsedPercent))
		}
	}

	if s.Disk.TotalBytes > 0 {
		switch {
		case s.Disk.UsedPercent >= 92:
			add("disk_critical", "critical", fmt.Sprintf("Disk %.1f%%", s.Disk.UsedPercent))
		case s.Disk.UsedPercent >= 85:
			add("disk_high", "warning", fmt.Sprintf("Disk %.1f%%", s.Disk.UsedPercent))
		}
	}

	if s.CPU.UsagePercent != nil {
		switch {
		case *s.CPU.UsagePercent >= 95:
			add("cpu_critical", "critical", fmt.Sprintf("CPU %.1f%%", *s.CPU.UsagePercent))
		case *s.CPU.UsagePercent >= 85:
			add("cpu_high", "warning", fmt.Sprintf("CPU %.1f%%", *s.CPU.UsagePercent))
		}
	} else if s.CPU.Load1m != nil && s.CPU.Cores > 0 {
		ratio := *s.CPU.Load1m / float64(s.CPU.Cores)
		switch {
		case ratio >= 2.5:
			add("cpu_load_critical", "critical", fmt.Sprintf("Load %.2f (%.1fx cores)", *s.CPU.Load1m, ratio))
		case ratio >= 1.5:
			add("cpu_load_high", "warning", fmt.Sprintf("Load %.2f (%.1fx cores)", *s.CPU.Load1m, ratio))
		}
	}

	status := "healthy"
	switch level {
	case 2:
		status = "critical"
	case 1:
		status = "warning"
	}
	return status, alerts
}

func round1(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10) / 10
}

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

func pct(used, total uint64) float64 {
	if total == 0 {
		return 0
	}
	p := (float64(used) / float64(total)) * 100
	if p < 0 {
		return 0
	}
	if p > 100 {
		return 100
	}
	return round1(p)
}

func floatPtr(v float64) *float64 {
	return &v
}

// --- Pure parsers (unit-tested on all platforms) ---

func parseProcMemInfo(raw string) (memTotal, memAvail uint64) {
	var memFree, buffers, cached uint64
	hasAvail := false
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		valKB, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		valBytes := valKB * 1024
		switch key {
		case "MemTotal":
			memTotal = valBytes
		case "MemAvailable":
			memAvail = valBytes
			hasAvail = true
		case "MemFree":
			memFree = valBytes
		case "Buffers":
			buffers = valBytes
		case "Cached":
			cached = valBytes
		}
	}
	if !hasAvail {
		memAvail = memFree + buffers + cached
		if memAvail > memTotal {
			memAvail = memTotal
		}
	}
	return memTotal, memAvail
}

func parseProcLoadAvg(raw string) (l1, l5, l15 float64, ok bool) {
	fields := strings.Fields(raw)
	if len(fields) < 3 {
		return 0, 0, 0, false
	}
	v1, err1 := strconv.ParseFloat(fields[0], 64)
	v5, err5 := strconv.ParseFloat(fields[1], 64)
	v15, err15 := strconv.ParseFloat(fields[2], 64)
	if err1 != nil || err5 != nil || err15 != nil {
		return 0, 0, 0, false
	}
	return round2(v1), round2(v5), round2(v15), true
}

func parseProcStat(raw string) (cpuStatSample, bool) {
	for _, line := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return cpuStatSample{}, false
		}
		var vals []uint64
		for _, f := range fields[1:] {
			v, err := strconv.ParseUint(f, 10, 64)
			if err != nil {
				break
			}
			vals = append(vals, v)
		}
		if len(vals) < 4 {
			return cpuStatSample{}, false
		}
		var total uint64
		for _, v := range vals {
			total += v
		}
		idle := vals[3]
		if len(vals) >= 5 {
			idle += vals[4] // iowait
		}
		return cpuStatSample{total: total, idle: idle}, true
	}
	return cpuStatSample{}, false
}

func computeCPUUsagePercent(prev, curr cpuStatSample) (float64, bool) {
	if curr.total <= prev.total {
		return 0, false
	}
	deltaTotal := curr.total - prev.total
	var deltaIdle uint64
	if curr.idle > prev.idle {
		deltaIdle = curr.idle - prev.idle
	}
	if deltaIdle > deltaTotal {
		deltaIdle = deltaTotal
	}
	busy := deltaTotal - deltaIdle
	return round1((float64(busy) / float64(deltaTotal)) * 100), true
}

func parseCgroupV2Memory(maxRaw, currentRaw, statRaw string) (limitBytes, usedBytes uint64, limited bool) {
	maxStr := strings.TrimSpace(maxRaw)
	if maxStr != "" && maxStr != "max" {
		if v, err := strconv.ParseUint(maxStr, 10, 64); err == nil && v > 0 {
			limitBytes = v
			limited = true
		}
	}
	curBytes, _ := strconv.ParseUint(strings.TrimSpace(currentRaw), 10, 64)
	var inactiveFile uint64
	for _, line := range strings.Split(statRaw, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "inactive_file" {
			inactiveFile, _ = strconv.ParseUint(fields[1], 10, 64)
			break
		}
	}
	if curBytes > inactiveFile {
		usedBytes = curBytes - inactiveFile
	} else {
		usedBytes = curBytes
	}
	return limitBytes, usedBytes, limited
}

func parseDarwinLoadAvg(raw string) (l1, l5, l15 float64, ok bool) {
	cleaned := strings.NewReplacer("{", "", "}", "", ",", "").Replace(raw)
	return parseProcLoadAvg(cleaned)
}

func parseDarwinVMStat(raw string, totalBytes uint64) (usedBytes, availBytes uint64) {
	var pageSize uint64 = 4096
	var pagesActive, pagesWired, pagesCompressed, pagesSpeculative, pagesFree, pagesInactive, pagesPurgeable uint64
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "page size of") {
			fields := strings.Fields(line)
			for i, f := range fields {
				if f == "of" && i+1 < len(fields) {
					if ps, err := strconv.ParseUint(fields[i+1], 10, 64); err == nil && ps > 0 {
						pageSize = ps
					}
				}
			}
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon < 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		valStr := strings.TrimSuffix(strings.TrimSpace(line[colon+1:]), ".")
		val, err := strconv.ParseUint(valStr, 10, 64)
		if err != nil {
			continue
		}
		switch key {
		case "Pages active":
			pagesActive = val
		case "Pages wired down":
			pagesWired = val
		case "Pages occupied by compressor":
			pagesCompressed = val
		case "Pages speculative":
			pagesSpeculative = val
		case "Pages free":
			pagesFree = val
		case "Pages inactive":
			pagesInactive = val
		case "Pages purgeable":
			pagesPurgeable = val
		}
	}
	usedBytes = (pagesActive + pagesWired + pagesCompressed) * pageSize
	if totalBytes > 0 {
		if usedBytes > totalBytes {
			usedBytes = totalBytes
		}
		availBytes = totalBytes - usedBytes
	} else {
		availBytes = (pagesFree + pagesInactive + pagesSpeculative + pagesPurgeable) * pageSize
	}
	return usedBytes, availBytes
}

func (s *Server) handleSystemMetrics(w http.ResponseWriter, r *http.Request) {
	snap := s.hostMetrics.Collect(r.Context())
	writeJSON(w, http.StatusOK, snap)
}
