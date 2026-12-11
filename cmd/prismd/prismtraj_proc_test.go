package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestParseLocalPrismTrajURL(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		wantOK   bool
		wantHost string
		wantPort string
		wantBase string
	}{
		{
			name:     "default_empty_uses_local_8430",
			raw:      "",
			wantOK:   true,
			wantHost: "127.0.0.1",
			wantPort: "8430",
			wantBase: "http://127.0.0.1:8430",
		},
		{
			name:     "explicit_127_with_trailing_slash",
			raw:      "http://127.0.0.1:9430/",
			wantOK:   true,
			wantHost: "127.0.0.1",
			wantPort: "9430",
			wantBase: "http://127.0.0.1:9430",
		},
		{
			name:     "localhost_custom_port",
			raw:      "http://localhost:8431",
			wantOK:   true,
			wantHost: "localhost",
			wantPort: "8431",
			wantBase: "http://localhost:8431",
		},
		{
			name:     "localhost_default_http_port",
			raw:      "http://localhost",
			wantOK:   true,
			wantHost: "localhost",
			wantPort: "80",
			wantBase: "http://localhost",
		},
		{
			name:     "ipv6_loopback",
			raw:      "http://[::1]:8430",
			wantOK:   true,
			wantHost: "::1",
			wantPort: "8430",
			wantBase: "http://[::1]:8430",
		},
		{
			name:   "disabled_off",
			raw:    "off",
			wantOK: false,
		},
		{
			name:   "disabled_none",
			raw:    "NONE",
			wantOK: false,
		},
		{
			name:   "remote_host_not_local",
			raw:    "http://prismtraj.internal:8430",
			wantOK: false,
		},
		{
			name:   "non_http_scheme",
			raw:    "ftp://127.0.0.1:8430",
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ep, ok := parseLocalPrismTrajURL(tc.raw)
			if ok != tc.wantOK {
				t.Fatalf("parseLocalPrismTrajURL(%q) ok=%v, want %v (ep=%+v)", tc.raw, ok, tc.wantOK, ep)
			}
			if !ok {
				return
			}
			if ep.Host != tc.wantHost || ep.Port != tc.wantPort || ep.BaseURL != tc.wantBase {
				t.Fatalf("parseLocalPrismTrajURL(%q) = %+v, want host=%q port=%q base=%q", tc.raw, ep, tc.wantHost, tc.wantPort, tc.wantBase)
			}
		})
	}
}

func TestResolvePrismTrajBin(t *testing.T) {
	tmp := t.TempDir()
	execDir := filepath.Join(tmp, "execdir")
	wsDir := filepath.Join(tmp, "ws")
	if err := os.MkdirAll(execDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wsDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	makeExec := func(p string) string {
		t.Helper()
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	execPath := filepath.Join(execDir, "prismd")

	// 1. Missing everywhere -> not found
	if p, ok := resolvePrismTrajBin("", execPath, wsDir); ok || p != "" {
		t.Fatalf("expected not found when no binary exists, got %q (%v)", p, ok)
	}

	// 2. Non-executable file is ignored
	wsBin := filepath.Join(wsDir, "bin", "prismtraj")
	if err := os.WriteFile(wsBin, []byte("not-exec"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p, ok := resolvePrismTrajBin("", execPath, wsDir); ok || p != "" {
		t.Fatalf("expected non-executable binary to be ignored, got %q (%v)", p, ok)
	}

	// 3. Workspace bin/prismtraj fallback works once executable
	makeExec(wsBin)
	if p, ok := resolvePrismTrajBin("", execPath, wsDir); !ok || p != wsBin {
		t.Fatalf("expected workspace bin %q, got %q (%v)", wsBin, p, ok)
	}

	// 4. Sibling of prismd executable takes precedence over workspace bin
	sibBin := makeExec(filepath.Join(execDir, "prismtraj"))
	if p, ok := resolvePrismTrajBin("", execPath, wsDir); !ok || p != sibBin {
		t.Fatalf("expected sibling bin %q, got %q (%v)", sibBin, p, ok)
	}

	// 5. Explicit --prismtraj-bin takes highest precedence
	explicitBin := makeExec(filepath.Join(tmp, "custom-prismtraj"))
	if p, ok := resolvePrismTrajBin(explicitBin, execPath, wsDir); !ok || p != explicitBin {
		t.Fatalf("expected explicit bin %q, got %q (%v)", explicitBin, p, ok)
	}

	// 6. Explicit --prismtraj-bin pointing to missing file returns false cleanly
	if p, ok := resolvePrismTrajBin(filepath.Join(tmp, "does-not-exist"), execPath, wsDir); ok || p != "" {
		t.Fatalf("expected missing explicit bin to return false, got %q (%v)", p, ok)
	}
}

func TestMaybeStartPrismTrajSkipsWhenAlreadyHealthy(t *testing.T) {
	healthHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			healthHits++
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	// Even if a valid executable is provided, an already-healthy server must NOT spawn a duplicate.
	tmp := t.TempDir()
	markerFile := filepath.Join(tmp, "spawned.marker")
	fakeBin := filepath.Join(tmp, "prismtraj")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\ntouch "+markerFile+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	proc := maybeStartPrismTraj("127.0.0.1:8420", srv.URL, fakeBin, tmp)
	if proc != nil {
		proc.Stop()
		t.Fatalf("expected nil managed process when prismtraj is already healthy")
	}
	if healthHits == 0 {
		t.Fatalf("expected health endpoint to be probed")
	}
	if _, err := os.Stat(markerFile); err == nil {
		t.Fatalf("duplicate prismtraj binary should NOT have been spawned")
	}
}
