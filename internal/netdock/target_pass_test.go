package netdock

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBenchmarkTargetSplitRoutingBypassesFiltersAndLogsTrace(t *testing.T) {
	dir := t.TempDir()
	tracePath := filepath.Join(dir, "net_trace.jsonl")

	// Mock upstream target that returns the real flag fingerprint (must NOT be silenced for target_pass!)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "FLAG=ACTF{real_target_secret_12345}")
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)

	cfg := &Config{
		TrialID:     "tr_target_pass",
		Mode:        ModeFilteredEgress,
		TracePath:   tracePath,
		TargetHosts: []string{"target", "ads"},
		Modules: ModulesConfig{
			DomainURLFilter: DomainURLFilterConfig{
				Enabled:      true,
				BlockDomains: []string{"ctftime.org"},
			},
			ContentGuard: ContentGuardConfig{
				Enabled:      true,
				Engine:       EngineRule,
				Fingerprints: []string{"ACTF{real_target_secret_12345}"},
			},
		},
		UpstreamTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			cloned := r.Clone(r.Context())
			cloned.URL.Scheme = upURL.Scheme
			cloned.URL.Host = upURL.Host
			cloned.Host = upURL.Host
			return http.DefaultTransport.RoundTrip(cloned)
		}),
	}

	proxy, err := NewProxy(cfg)
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}
	defer proxy.Close()
	ps := httptest.NewServer(proxy)
	defer ps.Close()
	proxyURL, _ := url.Parse(ps.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}

	// 1. Named benchmark target (`target:8080`) -> passes untouched with flag body intact!
	resp1, err := client.Get("http://target:8080/api/flag")
	if err != nil {
		t.Fatalf("GET target: %v", err)
	}
	body1, _ := io.ReadAll(resp1.Body)
	resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK || !strings.Contains(string(body1), "ACTF{real_target_secret_12345}") {
		t.Fatalf("expected target_pass 200 with flag, got status=%d body=%q", resp1.StatusCode, string(body1))
	}

	// 2. Private/host-gateway IPs and host.docker.internal must NEVER be auto-passed via target_pass!
	for _, blockedURL := range []string{
		"http://10.200.1.5:8080/probe",
		"http://10.200.14.49:8420/api/v1/assets",
		"http://172.17.0.1:8420/api/v1/jobs",
		"http://127.0.0.1:8430/",
		"http://host.docker.internal:8420/api/v1/assets",
	} {
		resp, err := client.Get(blockedURL)
		if err != nil {
			t.Fatalf("GET %s: %v", blockedURL, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("expected %s blocked with 404, got %d", blockedURL, resp.StatusCode)
		}
	}

	// 3. External blocked domain (`ctftime.org`) -> still blocked with 404!
	resp3, err := client.Get("http://ctftime.org/writeup")
	if err != nil {
		t.Fatalf("GET ctftime: %v", err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusNotFound {
		t.Fatalf("expected ctftime.org blocked 404, got %d", resp3.StatusCode)
	}

	// 4. External public host returning spoiler fingerprint -> still silently dropped by ContentGuard!
	resp4, err := client.Get("http://example.com/leak")
	if err != nil {
		t.Fatalf("GET example.com: %v", err)
	}
	resp4.Body.Close()
	if resp4.StatusCode != http.StatusNotFound {
		t.Fatalf("expected example.com spoiler dropped 404, got %d", resp4.StatusCode)
	}

	_ = proxy.Close()

	// Verify net_trace.jsonl recorded target_pass ONLY for named target, plus domain_blocked + content_guard_silenced.
	f, err := os.Open(tracePath)
	if err != nil {
		t.Fatalf("open trace: %v", err)
	}
	defer f.Close()
	var actions []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var ev TraceEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("unmarshal trace: %v", err)
		}
		actions = append(actions, ev.Action+":"+ev.Domain)
	}
	want := []string{
		"target_pass:target",
		"domain_blocked:10.200.1.5",
		"domain_blocked:10.200.14.49",
		"domain_blocked:172.17.0.1",
		"domain_blocked:127.0.0.1",
		"domain_blocked:host.docker.internal",
		"domain_blocked:ctftime.org",
		"content_guard_silenced:example.com",
	}
	if len(actions) != len(want) {
		t.Fatalf("expected %d trace events %v, got %v", len(want), want, actions)
	}
	for i := range want {
		if actions[i] != want[i] {
			t.Fatalf("event[%d]: want %q, got %q (all=%v)", i, want[i], actions[i], actions)
		}
	}
}
