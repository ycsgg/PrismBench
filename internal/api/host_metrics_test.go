package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestHostMetricsParsers(t *testing.T) {
	t.Run("proc_meminfo", func(t *testing.T) {
		raw := `MemTotal:       67108864 kB
MemFree:        10485760 kB
MemAvailable:   33554432 kB
Buffers:          524288 kB
Cached:         20971520 kB
`
		mt, ma := parseProcMemInfo(raw)
		if mt != 67108864*1024 || ma != 33554432*1024 {
			t.Fatalf("unexpected mem: total=%d avail=%d", mt, ma)
		}
	})

	t.Run("proc_stat_delta", func(t *testing.T) {
		s1, ok := parseProcStat("cpu  100 0 50 850 0 0 0 0 0 0\ncpu0 50 0 25 425\n")
		if !ok {
			t.Fatal("expected parseProcStat ok")
		}
		s2, ok := parseProcStat("cpu  160 0 90 950 0 0 0 0 0 0\n")
		if !ok {
			t.Fatal("expected parseProcStat ok")
		}
		usage, ok := computeCPUUsagePercent(s1, s2)
		if !ok || usage != 50.0 {
			t.Fatalf("expected 50.0%% CPU usage, got %.1f%% (ok=%v)", usage, ok)
		}
	})

	t.Run("cgroup_v2_memory", func(t *testing.T) {
		limit, used, limited := parseCgroupV2Memory(
			"68719476736\n",
			"53687091200\n",
			"anon 40000000000\ninactive_file 10737418240\n",
		)
		if !limited || limit != 68719476736 {
			t.Fatalf("expected limited=true limit=64GiB, got %v %d", limited, limit)
		}
		if used != 53687091200-10737418240 {
			t.Fatalf("unexpected working set used=%d", used)
		}
	})

	t.Run("darwin_parsers", func(t *testing.T) {
		l1, l5, l15, ok := parseDarwinLoadAvg("{ 2.45 1.90 1.50 }")
		if !ok || l1 != 2.45 || l5 != 1.9 || l15 != 1.5 {
			t.Fatalf("unexpected darwin loadavg: %v %v %v (ok=%v)", l1, l5, l15, ok)
		}
		vmRaw := `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                               10000.
Pages active:                            100000.
Pages inactive:                           50000.
Pages speculative:                         5000.
Pages wired down:                         50000.
Pages purgeable:                           2000.
Pages occupied by compressor:             25000.
`
		total := uint64(32) * 1024 * 1024 * 1024
		used, avail := parseDarwinVMStat(vmRaw, total)
		wantUsed := uint64(100000+50000+25000) * 16384
		if used != wantUsed || avail != total-wantUsed {
			t.Fatalf("unexpected darwin vm_stat: used=%d avail=%d wantUsed=%d", used, avail, wantUsed)
		}
	})

	t.Run("docker_ps_parser", func(t *testing.T) {
		raw := "prism-att_abc-gw\ttrue\nprism-att_abc-trial\t\npostgres-dev\t\n"
		running, prism := parseDockerPSOutput(raw)
		if running != 3 || prism != 2 {
			t.Fatalf("expected running=3 prism=2, got %d %d", running, prism)
		}
	})
}

func TestEvaluateHostStatusThresholds(t *testing.T) {
	healthy := &HostMetricsSnapshot{
		CPU:    HostCPUMetrics{Cores: 16, UsagePercent: floatPtr(32.5)},
		Memory: HostMemoryMetrics{TotalBytes: 64 << 30, UsedBytes: 16 << 30, UsedPercent: 25},
		Disk:   HostDiskMetrics{TotalBytes: 500 << 30, UsedBytes: 100 << 30, UsedPercent: 20},
	}
	if st, alerts := evaluateHostStatus(healthy); st != "healthy" || len(alerts) != 0 {
		t.Fatalf("expected healthy with 0 alerts, got %q (%v)", st, alerts)
	}

	warn := *healthy
	warn.Memory.UsedPercent = 83.5
	if st, alerts := evaluateHostStatus(&warn); st != "warning" || len(alerts) != 1 {
		t.Fatalf("expected warning with 1 alert, got %q (%v)", st, alerts)
	}

	crit := *healthy
	crit.Memory.UsedPercent = 94.2
	crit.Disk.UsedPercent = 95.0
	if st, alerts := evaluateHostStatus(&crit); st != "critical" || len(alerts) != 2 {
		t.Fatalf("expected critical with 2 alerts, got %q (%v)", st, alerts)
	}
}

func TestHandleSystemMetricsEndpointAndCacheConcurrency(t *testing.T) {
	srv := NewServer(ServerConfig{
		Version:      "2.0.0-test",
		DataDir:      t.TempDir(),
		WorkspaceDir: t.TempDir(),
	})
	defer srv.Close()

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/system/metrics", nil)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
				return
			}
			var snap HostMetricsSnapshot
			if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
				t.Errorf("decode snapshot: %v", err)
				return
			}
			if snap.CPU.Cores <= 0 {
				t.Errorf("expected positive CPU cores, got %d", snap.CPU.Cores)
			}
			if snap.Status != "healthy" && snap.Status != "warning" && snap.Status != "critical" {
				t.Errorf("unexpected status %q", snap.Status)
			}
			if snap.CollectedAt.IsZero() || time.Since(snap.CollectedAt) > time.Minute {
				t.Errorf("unexpected collected_at: %v", snap.CollectedAt)
			}
		}()
	}
	wg.Wait()
}
