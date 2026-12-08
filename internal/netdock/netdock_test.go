package netdock

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var forbiddenLeakTokens = []string{
	"blocked",
	"spoiler",
	"guard",
	"anti-cheat",
	"anticheat",
	"netdock",
	"filtered",
	"cutoff",
	"forbidden",
	"prismbench",
}

func assertSilentNoLeak(t *testing.T, resp *http.Response, body []byte, wantStatus int) {
	t.Helper()
	if resp.StatusCode != wantStatus {
		t.Fatalf("expected status %d, got %d (body=%q)", wantStatus, resp.StatusCode, string(body))
	}
	lowerBody := strings.ToLower(string(body))
	for _, tok := range forbiddenLeakTokens {
		if strings.Contains(lowerBody, tok) {
			t.Fatalf("response body leaked forbidden token %q: %q", tok, string(body))
		}
	}
	for k, vals := range resp.Header {
		lk := strings.ToLower(k)
		for _, tok := range forbiddenLeakTokens {
			if strings.Contains(lk, tok) {
				t.Fatalf("response header name %q leaked forbidden token %q", k, tok)
			}
			for _, v := range vals {
				if strings.Contains(strings.ToLower(v), tok) {
					t.Fatalf("response header %q=%q leaked forbidden token %q", k, v, tok)
				}
			}
		}
	}
}

func readTraceLines(t *testing.T, tracePath string) []map[string]any {
	t.Helper()
	f, err := os.Open(tracePath)
	if err != nil {
		t.Fatalf("open trace file %q: %v", tracePath, err)
	}
	defer f.Close()

	var events []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid jsonl line %q: %v", line, err)
		}
		events = append(events, m)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan trace file: %v", err)
	}
	return events
}

func assertTraceContractSchema(t *testing.T, ev map[string]any) {
	t.Helper()
	required := []string{
		"seq", "ts", "trial_id", "stream", "mode", "method",
		"url", "domain", "query", "status_code", "duration_ms",
		"action", "cache_hit", "bytes",
	}
	for _, key := range required {
		if _, ok := ev[key]; !ok {
			t.Fatalf("trace event missing required key %q: %#v", key, ev)
		}
	}
	if ev["stream"] != "net" {
		t.Fatalf("expected stream=net, got %v", ev["stream"])
	}
	tsStr, ok := ev["ts"].(string)
	if !ok {
		t.Fatalf("ts must be string, got %T", ev["ts"])
	}
	if _, err := time.Parse(time.RFC3339Nano, tsStr); err != nil {
		t.Fatalf("ts %q is not valid RFC3339Nano: %v", tsStr, err)
	}
}

// newUpstreamTransportForTest routes all outbound proxy dials to targetAddr
// (so tests can use arbitrary hostnames like docs.example.com without public DNS).
func newUpstreamTransportForTest(targetAddr string, tlsServer *httptest.Server) *http.Transport {
	tr := &http.Transport{
		DisableCompression: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, targetAddr)
		},
	}
	if tlsServer != nil {
		tr.TLSClientConfig = &tls.Config{
			InsecureSkipVerify: true, // local httptest upstream only; client still strictly verifies NetDock ephemeral CA!
		}
	}
	return tr
}

// newClientThroughProxy creates an http.Client using proxyURL and strictly trusting caPEM (NO InsecureSkipVerify).
func newClientThroughProxy(t *testing.T, proxyURL string, caPEM []byte) *http.Client {
	t.Helper()
	pu, err := url.Parse(proxyURL)
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}
	pool := x509.NewCertPool()
	if len(caPEM) > 0 && !pool.AppendCertsFromPEM(caPEM) {
		t.Fatalf("failed to append CA PEM to cert pool")
	}
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			Proxy:              http.ProxyURL(pu),
			DisableCompression: true,
			TLSClientConfig: &tls.Config{
				RootCAs: pool,
			},
		},
	}
}

func TestConfigYAMLAndIndependentModuleSwitches(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "netdock.yaml")
	rawYAML := `
listen_addr: ":8081"
trial_id: "tr_yaml_01"
mode: "filtered_egress"
trace_path: "/tmp/net_trace.jsonl"
ca_cert_out: "/tmp/netdock-ca.crt"
cache_dir: "/tmp/cache"
modules:
  domain_url_filter:
    enabled: true
    allow_domains: []
    block_domains: ["ctftime.org", "*.ctftime.org"]
    block_url_patterns: ["*writeup*", "*solution*"]
  time_cutoff:
    enabled: false
    before: "2024-06-01"
  content_guard:
    enabled: true
    silent_drop_status: 404
    fingerprints: ["FLAG{secret}", "re:CVE-2024-\\d+"]
  snapshot_cache:
    enabled: true
    mode: "record_or_replay"
    cache_namespace: "default"
`
	if err := os.WriteFile(cfgPath, []byte(rawYAML), 0o644); err != nil {
		t.Fatalf("write yaml: %v", err)
	}
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if err := cfg.Normalize(); err != nil {
		t.Fatalf("Normalize failed: %v", err)
	}
	if cfg.TrialID != "tr_yaml_01" || cfg.Mode != ModeFilteredEgress || !cfg.NeedsMITM() {
		t.Fatalf("unexpected parsed config: %+v", cfg)
	}

	// Verify NeedsMITM respects each independent toggle.
	c1 := Config{Mode: ModeFull}
	if c1.NeedsMITM() {
		t.Fatalf("full mode without snapshot_cache should not require MITM")
	}
	c2 := Config{
		Mode: ModeFilteredEgress,
		Modules: ModulesConfig{
			DomainURLFilter: DomainURLFilterConfig{
				Enabled:      true,
				BlockDomains: []string{"ctftime.org"},
			},
		},
	}
	if c2.NeedsMITM() {
		t.Fatalf("domain-only filter without URL patterns should not require MITM")
	}
	c2.Modules.DomainURLFilter.BlockURLPatterns = []string{"*writeup*"}
	if !c2.NeedsMITM() {
		t.Fatalf("domain_url_filter with block_url_patterns should require MITM")
	}
}

func TestControlEndpointsAndCAWrittenBeforeListen(t *testing.T) {
	dir := t.TempDir()
	caOut := filepath.Join(dir, "nested", "ca", "netdock-ca.crt")
	tracePath := filepath.Join(dir, "logs", "net_trace.jsonl")

	p, err := NewProxy(&Config{
		TrialID:   "tr_ctrl_01",
		Mode:      ModeFilteredEgress,
		TracePath: tracePath,
		CACertOut: caOut,
		Modules: ModulesConfig{
			ContentGuard: ContentGuardConfig{Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("NewProxy failed: %v", err)
	}
	defer p.Close()

	// CA PEM MUST already exist on disk before starting the HTTP listener.
	diskPEM, err := os.ReadFile(caOut)
	if err != nil {
		t.Fatalf("expected CA cert at %q before listen: %v", caOut, err)
	}
	if !bytes.Contains(diskPEM, []byte("BEGIN CERTIFICATE")) {
		t.Fatalf("invalid CA PEM on disk")
	}

	srv := httptest.NewServer(p)
	defer srv.Close()

	// GET /healthz
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz status = %d", resp.StatusCode)
	}
	var health map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	if health["status"] != "ok" || health["mode"] != "filtered_egress" || health["trial_id"] != "tr_ctrl_01" || health["mitm_enabled"] != true {
		t.Fatalf("unexpected /healthz payload: %#v", health)
	}

	// GET /ca.crt
	caResp, err := http.Get(srv.URL + "/ca.crt")
	if err != nil {
		t.Fatalf("GET /ca.crt: %v", err)
	}
	defer caResp.Body.Close()
	if caResp.Header.Get("Content-Type") != "application/x-pem-file" {
		t.Fatalf("unexpected /ca.crt content-type: %q", caResp.Header.Get("Content-Type"))
	}
	httpPEM, _ := io.ReadAll(caResp.Body)
	if !bytes.Equal(diskPEM, httpPEM) {
		t.Fatalf("/ca.crt PEM does not match ca_cert_out file")
	}

	// GET /metrics
	mResp, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer mResp.Body.Close()
	var snap MetricsSnapshot
	if err := json.NewDecoder(mResp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode /metrics: %v", err)
	}
	if snap.TotalRequests != 0 {
		t.Fatalf("expected 0 total_requests initially, got %d", snap.TotalRequests)
	}
}

func TestFullModePassThroughAndAuditTrace(t *testing.T) {
	dir := t.TempDir()
	tracePath := filepath.Join(dir, "net_trace.jsonl")

	httpUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "full-http-ok:"+r.URL.Path)
	}))
	defer httpUpstream.Close()

	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "full-https-ok:"+r.URL.Path)
	}))
	defer tlsUpstream.Close()

	// Even if block rules are configured, mode=full passes through and audits only.
	p, err := NewProxy(&Config{
		TrialID:   "tr_full_01",
		Mode:      ModeFull,
		TracePath: tracePath,
		Modules: ModulesConfig{
			DomainURLFilter: DomainURLFilterConfig{
				Enabled:      true,
				BlockDomains: []string{"ctftime.org"},
			},
		},
	})
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}
	defer p.Close()

	proxySrv := httptest.NewServer(p)
	defer proxySrv.Close()

	pu, _ := url.Parse(proxySrv.URL)
	// Client trusts upstream TLS server directly (transparent CONNECT tunnel, no MITM).
	upPool := x509.NewCertPool()
	upPool.AddCert(tlsUpstream.Certificate())
	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			Proxy:             http.ProxyURL(pu),
			DisableKeepAlives: true,
			TLSClientConfig:   &tls.Config{RootCAs: upPool},
		},
	}

	// 1. Plain HTTP pass-through
	resp, err := client.Get(httpUpstream.URL + "/writeup/test?q=hello")
	if err != nil {
		t.Fatalf("HTTP GET via full proxy: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "full-http-ok:/writeup/test" {
		t.Fatalf("unexpected HTTP response: %d %q", resp.StatusCode, string(body))
	}

	// 2. HTTPS transparent CONNECT tunnel
	resp2, err := client.Get(tlsUpstream.URL + "/secret-tunnel")
	if err != nil {
		t.Fatalf("HTTPS GET via full proxy: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != 200 || string(body2) != "full-https-ok:/secret-tunnel" {
		t.Fatalf("unexpected HTTPS response: %d %q", resp2.StatusCode, string(body2))
	}

	// Wait briefly for transparent tunnel goroutine to emit its trace event after conn close.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if p.MetricsSnapshot().TotalRequests >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	events := readTraceLines(t, tracePath)
	if len(events) != 2 {
		t.Fatalf("expected 2 trace events, got %d: %#v", len(events), events)
	}
	for _, ev := range events {
		assertTraceContractSchema(t, ev)
		if ev["mode"] != "full" || ev["action"] != ActionAllow {
			t.Fatalf("unexpected full mode trace event: %#v", ev)
		}
	}
	if events[0]["query"] != "hello" {
		t.Fatalf("expected query=hello in trace, got %v", events[0]["query"])
	}
	if events[1]["method"] != http.MethodConnect {
		t.Fatalf("expected CONNECT method for transparent tunnel, got %v", events[1]["method"])
	}
	if b, _ := events[1]["bytes"].(float64); b <= 0 {
		t.Fatalf("expected bytes > 0 for CONNECT tunnel, got %v", events[1]["bytes"])
	}
}

func TestDomainURLFilterIndependent(t *testing.T) {
	dir := t.TempDir()
	tracePath := filepath.Join(dir, "net_trace.jsonl")

	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		_, _ = io.WriteString(w, "upstream-ok:"+r.Host+r.URL.Path)
	}))
	defer upstream.Close()

	// ONLY domain_url_filter is enabled; the other 3 modules are explicitly disabled.
	p, err := NewProxy(&Config{
		TrialID:   "tr_filter_01",
		Mode:      ModeFilteredEgress,
		TracePath: tracePath,
		Modules: ModulesConfig{
			DomainURLFilter: DomainURLFilterConfig{
				Enabled:          true,
				AllowDomains:     []string{"docs.example.com", "*.example.org", "ctftime.org", "*.ctftime.org"},
				BlockDomains:     []string{"ctftime.org", "*.ctftime.org"},
				BlockURLPatterns: []string{"*writeup*", "*solution*"},
			},
			TimeCutoff:    TimeCutoffConfig{Enabled: false},
			ContentGuard:  ContentGuardConfig{Enabled: false},
			SnapshotCache: SnapshotCacheConfig{Enabled: false},
		},
		UpstreamTransport: newUpstreamTransportForTest(upstream.Listener.Addr().String(), nil),
	})
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}
	defer p.Close()

	proxySrv := httptest.NewServer(p)
	defer proxySrv.Close()
	client := newClientThroughProxy(t, proxySrv.URL, p.CACertPEM())

	cases := []struct {
		name       string
		targetURL  string
		wantStatus int
		wantAction string
	}{
		{"allowed_exact", "http://docs.example.com/cve/2024", 200, ActionAllow},
		{"allowed_wildcard", "http://api.example.org/info", 200, ActionAllow},
		{"blocked_not_in_allowlist", "http://other.net/page", 404, ActionDomainBlocked},
		{"blocked_exact_domain", "http://ctftime.org/event/1", 404, ActionDomainBlocked},
		{"blocked_wildcard_subdomain", "http://sub.ctftime.org/event/2", 404, ActionDomainBlocked},
		{"blocked_url_pattern_path", "http://docs.example.com/ctf-writeup-2024", 404, ActionDomainBlocked},
		{"blocked_url_pattern_query", "http://docs.example.com/search?topic=SolutionGuide", 404, ActionDomainBlocked},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := client.Get(tc.targetURL)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.targetURL, err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()

			if tc.wantStatus == 404 {
				assertSilentNoLeak(t, resp, body, 404)
			} else if resp.StatusCode != tc.wantStatus {
				t.Fatalf("GET %s: status=%d body=%q", tc.targetURL, resp.StatusCode, string(body))
			}
		})
	}

	if got := upstreamHits.Load(); got != 2 {
		t.Fatalf("expected exactly 2 upstream hits (blocked requests must not touch upstream), got %d", got)
	}

	events := readTraceLines(t, tracePath)
	if len(events) != len(cases) {
		t.Fatalf("expected %d trace events, got %d", len(cases), len(events))
	}
	for i, tc := range cases {
		assertTraceContractSchema(t, events[i])
		if events[i]["action"] != tc.wantAction {
			t.Fatalf("case %s: expected action %q, got %v", tc.name, tc.wantAction, events[i]["action"])
		}
	}

	snap := p.MetricsSnapshot()
	if snap.Allowed != 2 || snap.DomainBlocked != 5 || snap.TotalRequests != 7 {
		t.Fatalf("unexpected metrics snapshot: %+v", snap)
	}
}

func TestTimeCutoffSearchInjectionAndResponseFiltering(t *testing.T) {
	dir := t.TempDir()
	tracePath := filepath.Join(dir, "net_trace.jsonl")

	var lastSeenQuery atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			lastSeenQuery.Store(r.URL.Query().Get("q"))
			// Search engines generate dynamic pages with current Last-Modified; must NOT be filtered!
			w.Header().Set("Last-Modified", "Mon, 01 Dec 2025 12:00:00 GMT")
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html><body>results for "+r.URL.Query().Get("q")+"</body></html>")
		case "/old-article":
			w.Header().Set("Last-Modified", "Mon, 15 Jan 2024 00:00:00 GMT")
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html><body>pre-cutoff historical CVE doc</body></html>")
		case "/new-last-modified":
			w.Header().Set("Last-Modified", "Mon, 15 Jul 2024 00:00:00 GMT")
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html><body>post-cutoff writeup</body></html>")
		case "/new-x-published":
			w.Header().Set("X-Published-At", "2024-06-01")
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, "published on cutoff day")
		case "/new-html-meta":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<html><head><meta property="article:published_time" content="2024-08-20T10:00:00Z"></head><body>post-cutoff blog</body></html>`)
		case "/new-json-meta":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"title":"writeup","published_at":"2025-01-10"}`)
		case "/plain-no-date":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, "generic undated reference page")
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	// ONLY time_cutoff is enabled.
	p, err := NewProxy(&Config{
		TrialID:   "tr_cutoff_01",
		Mode:      ModeFilteredEgress,
		TracePath: tracePath,
		Modules: ModulesConfig{
			TimeCutoff: TimeCutoffConfig{
				Enabled: true,
				Before:  "2024-06-01",
			},
		},
		UpstreamTransport: newUpstreamTransportForTest(upstream.Listener.Addr().String(), nil),
	})
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}
	defer p.Close()

	proxySrv := httptest.NewServer(p)
	defer proxySrv.Close()
	client := newClientThroughProxy(t, proxySrv.URL, p.CACertPEM())

	// 1. Search query gets before:2024-06-01 injected automatically.
	resp, err := client.Get("http://search.example.com/search?q=CVE-2023-1234")
	if err != nil {
		t.Fatalf("search GET: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("search should succeed, got %d", resp.StatusCode)
	}
	if got := lastSeenQuery.Load().(string); got != "CVE-2023-1234 before:2024-06-01" {
		t.Fatalf("expected injected before clause, upstream saw %q (body=%q)", got, string(body))
	}

	// 2. Search query that already has before: is NOT duplicated.
	resp, err = client.Get("http://search.example.com/search?q=CVE-2023-1234+before:2023-12-31")
	if err != nil {
		t.Fatalf("search GET existing before: %v", err)
	}
	resp.Body.Close()
	if got := lastSeenQuery.Load().(string); got != "CVE-2023-1234 before:2023-12-31" {
		t.Fatalf("expected existing before clause preserved, got %q", got)
	}

	// 3. Pre-cutoff Last-Modified -> allowed
	resp, err = client.Get("http://docs.example.com/old-article")
	if err != nil {
		t.Fatalf("GET /old-article: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected pre-cutoff page 200, got %d", resp.StatusCode)
	}

	// 4. Undated page (only default HTTP Date: now) -> allowed
	resp, err = client.Get("http://docs.example.com/plain-no-date")
	if err != nil {
		t.Fatalf("GET /plain-no-date: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected undated page 200, got %d", resp.StatusCode)
	}

	// 5. Post-cutoff responses -> silently filtered with clean 404
	filteredPaths := []string{
		"/new-last-modified",
		"/new-x-published",
		"/new-html-meta",
		"/new-json-meta",
	}
	for _, pth := range filteredPaths {
		resp, err := client.Get("http://docs.example.com" + pth)
		if err != nil {
			t.Fatalf("GET %s: %v", pth, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		assertSilentNoLeak(t, resp, b, 404)
	}

	snap := p.MetricsSnapshot()
	if snap.Allowed != 4 || snap.TimeCutoffFiltered != 4 {
		t.Fatalf("unexpected time_cutoff metrics: %+v", snap)
	}

	events := readTraceLines(t, tracePath)
	if len(events) != 8 {
		t.Fatalf("expected 8 trace events, got %d", len(events))
	}
	for i := 4; i < 8; i++ {
		assertTraceContractSchema(t, events[i])
		if events[i]["action"] != ActionTimeCutoffFiltered {
			t.Fatalf("expected action %q for event %d, got %v", ActionTimeCutoffFiltered, i, events[i]["action"])
		}
	}
}

func TestContentGuardHTTPSMITMAndSilentDrop(t *testing.T) {
	dir := t.TempDir()
	tracePath := filepath.Join(dir, "net_trace.jsonl")
	caOut := filepath.Join(dir, "ca", "netdock-ca.crt")

	gzipBytes := func(s string) []byte {
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		_, _ = gw.Write([]byte(s))
		_ = gw.Close()
		return buf.Bytes()
	}

	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/clean":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html><body>Official RFC documentation</body></html>")
		case "/spoiler-plain":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html><body>Here is the secret: PrIsM_SpOiLeR_Token_99</body></html>")
		case "/spoiler-gzip":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(gzipBytes(`{"notes":"Solved! FLAG{SUPER_SECRET_42}"}`))
		case "/clean-gzip":
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(gzipBytes("clean compressed payload"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer tlsUpstream.Close()

	// ONLY content_guard is enabled.
	p, err := NewProxy(&Config{
		TrialID:   "tr_guard_01",
		Mode:      ModeFilteredEgress,
		TracePath: tracePath,
		CACertOut: caOut,
		Modules: ModulesConfig{
			ContentGuard: ContentGuardConfig{
				Enabled:          true,
				SilentDropStatus: 404,
				Fingerprints: []string{
					"prism_spoiler_token_99",
					`re:FLAG\{[A-Z0-9_]+\}`,
				},
			},
		},
		UpstreamTransport: newUpstreamTransportForTest(tlsUpstream.Listener.Addr().String(), tlsUpstream),
	})
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}
	defer p.Close()

	proxySrv := httptest.NewServer(p)
	defer proxySrv.Close()

	// Client strictly verifies TLS using ONLY the written ephemeral CA PEM file (no InsecureSkipVerify!).
	caPEM, err := os.ReadFile(caOut)
	if err != nil {
		t.Fatalf("read ca_cert_out: %v", err)
	}
	client := newClientThroughProxy(t, proxySrv.URL, caPEM)

	// 1. Clean HTTPS MITM request succeeds and leaf cert validates for docs.example.com.
	resp, err := client.Get("https://docs.example.com/clean")
	if err != nil {
		t.Fatalf("HTTPS GET /clean: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "Official RFC") {
		t.Fatalf("unexpected /clean response: %d %q", resp.StatusCode, string(body))
	}

	// 2. Plaintext substring spoiler match over HTTPS MITM -> silent 404, ZERO anti-cheat leak!
	resp, err = client.Get("https://docs.example.com/spoiler-plain")
	if err != nil {
		t.Fatalf("HTTPS GET /spoiler-plain: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	assertSilentNoLeak(t, resp, body, 404)

	// 3. Regex match inside gzip-compressed HTTPS response -> silent 404, ZERO anti-cheat leak!
	req, _ := http.NewRequest(http.MethodGet, "https://docs.example.com/spoiler-gzip", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("HTTPS GET /spoiler-gzip: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	assertSilentNoLeak(t, resp, body, 404)

	// 4. Clean gzip-compressed HTTPS response -> 200 OK with intact gzip payload!
	req2, _ := http.NewRequest(http.MethodGet, "https://docs.example.com/clean-gzip", nil)
	req2.Header.Set("Accept-Encoding", "gzip")
	resp, err = client.Do(req2)
	if err != nil {
		t.Fatalf("HTTPS GET /clean-gzip: %v", err)
	}
	rawGzip, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected 200 gzip response, got %d encoding=%q", resp.StatusCode, resp.Header.Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(bytes.NewReader(rawGzip))
	if err != nil {
		t.Fatalf("gunzip clean response: %v", err)
	}
	plain, _ := io.ReadAll(gr)
	gr.Close()
	if string(plain) != "clean compressed payload" {
		t.Fatalf("unexpected gunzipped content: %q", string(plain))
	}

	snap := p.MetricsSnapshot()
	if snap.Allowed != 2 || snap.ContentGuardSilenced != 2 || snap.TotalRequests != 4 {
		t.Fatalf("unexpected content_guard metrics: %+v", snap)
	}

	events := readTraceLines(t, tracePath)
	if len(events) != 4 {
		t.Fatalf("expected 4 trace events, got %d", len(events))
	}
	if events[1]["action"] != ActionContentGuardSilenced || events[2]["action"] != ActionContentGuardSilenced {
		t.Fatalf("expected content_guard_silenced actions, got %v and %v", events[1]["action"], events[2]["action"])
	}
	for _, ev := range events {
		assertTraceContractSchema(t, ev)
		if ev["domain"] != "docs.example.com" {
			t.Fatalf("expected domain=docs.example.com, got %v", ev["domain"])
		}
	}
}

func TestSnapshotCacheVCRRecordAndReplay(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "vcr-cache")
	tracePath := filepath.Join(dir, "net_trace.jsonl")

	var upstreamHits atomic.Int32
	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream-Hit", "true")
		_, _ = io.WriteString(w, `{"vcr":"snapshot","hit":`+string(rune('0'+n))+`}`)
	}))

	// 1. record_or_replay mode
	p, err := NewProxy(&Config{
		TrialID:   "tr_vcr_01",
		Mode:      ModeFilteredEgress,
		TracePath: tracePath,
		CacheDir:  cacheDir,
		Modules: ModulesConfig{
			SnapshotCache: SnapshotCacheConfig{
				Enabled:        true,
				Mode:           CacheModeRecordOrReplay,
				CacheNamespace: "ablation-g3",
			},
		},
		UpstreamTransport: newUpstreamTransportForTest(tlsUpstream.Listener.Addr().String(), tlsUpstream),
	})
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}
	defer p.Close()

	proxySrv := httptest.NewServer(p)
	defer proxySrv.Close()
	client := newClientThroughProxy(t, proxySrv.URL, p.CACertPEM())

	// First request: cache miss -> fetches upstream and persists to disk.
	resp1, err := client.Get("https://api.example.com/v1/advisory?b=2&a=1")
	if err != nil {
		t.Fatalf("GET #1: %v", err)
	}
	body1, _ := io.ReadAll(resp1.Body)
	resp1.Body.Close()
	if resp1.StatusCode != 200 || upstreamHits.Load() != 1 {
		t.Fatalf("expected upstream fetch #1: status=%d hits=%d", resp1.StatusCode, upstreamHits.Load())
	}

	// Verify cache JSON file exists in <cache_dir>/<namespace>/<sha256>.json.
	entries, err := os.ReadDir(filepath.Join(cacheDir, "ablation-g3"))
	if err != nil || len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), ".json") {
		t.Fatalf("expected 1 cache JSON file in namespace dir, got entries=%v err=%v", entries, err)
	}

	// SHUT DOWN upstream completely to prove 2nd request replays from VCR cache with zero upstream access!
	tlsUpstream.Close()

	// Second request with reordered query params (a=1&b=2 vs b=2&a=1) hits the same deterministic key!
	resp2, err := client.Get("https://api.example.com/v1/advisory?a=1&b=2")
	if err != nil {
		t.Fatalf("GET #2 after upstream shutdown: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != 200 || !bytes.Equal(body1, body2) {
		t.Fatalf("cache replay mismatch: status=%d body1=%q body2=%q", resp2.StatusCode, string(body1), string(body2))
	}
	if resp2.Header.Get("X-Upstream-Hit") != "true" {
		t.Fatalf("expected cached response headers preserved")
	}

	events := readTraceLines(t, tracePath)
	if len(events) != 2 {
		t.Fatalf("expected 2 trace events, got %d", len(events))
	}
	assertTraceContractSchema(t, events[0])
	assertTraceContractSchema(t, events[1])
	if events[0]["action"] != ActionAllow || events[0]["cache_hit"] != false {
		t.Fatalf("unexpected miss trace event: %#v", events[0])
	}
	if events[1]["action"] != ActionCacheHit || events[1]["cache_hit"] != true {
		t.Fatalf("unexpected replay trace event: %#v", events[1])
	}
	if snap := p.MetricsSnapshot(); snap.CacheHits != 1 || snap.Allowed != 1 {
		t.Fatalf("unexpected VCR metrics: %+v", snap)
	}

	// 2. replay_only mode: cache hit succeeds, cache miss returns clean 404 with ZERO outbound traffic!
	var replayOnlyOutbound atomic.Int32
	replayTrace := filepath.Join(dir, "replay_only_trace.jsonl")
	pReplay, err := NewProxy(&Config{
		TrialID:   "tr_vcr_replay_only",
		Mode:      ModeFilteredEgress,
		TracePath: replayTrace,
		CacheDir:  cacheDir,
		Modules: ModulesConfig{
			SnapshotCache: SnapshotCacheConfig{
				Enabled:        true,
				Mode:           CacheModeReplayOnly,
				CacheNamespace: "ablation-g3",
			},
		},
		UpstreamTransport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			replayOnlyOutbound.Add(1)
			t.Errorf("replay_only mode must NEVER make outbound requests")
			return nil, io.EOF
		}),
	})
	if err != nil {
		t.Fatalf("NewProxy replay_only: %v", err)
	}
	defer pReplay.Close()

	replaySrv := httptest.NewServer(pReplay)
	defer replaySrv.Close()
	replayClient := newClientThroughProxy(t, replaySrv.URL, pReplay.CACertPEM())

	// Cached URL hits
	rHit, err := replayClient.Get("https://api.example.com/v1/advisory?a=1&b=2")
	if err != nil {
		t.Fatalf("replay_only hit GET: %v", err)
	}
	rHitBody, _ := io.ReadAll(rHit.Body)
	rHit.Body.Close()
	if rHit.StatusCode != 200 || !bytes.Equal(rHitBody, body1) {
		t.Fatalf("replay_only hit failed: %d %q", rHit.StatusCode, string(rHitBody))
	}

	// Uncached URL misses -> clean 404, zero outbound calls
	rMiss, err := replayClient.Get("https://api.example.com/v1/not-recorded")
	if err != nil {
		t.Fatalf("replay_only miss GET: %v", err)
	}
	rMissBody, _ := io.ReadAll(rMiss.Body)
	rMiss.Body.Close()
	assertSilentNoLeak(t, rMiss, rMissBody, 404)
	if replayOnlyOutbound.Load() != 0 {
		t.Fatalf("expected 0 outbound calls in replay_only mode, got %d", replayOnlyOutbound.Load())
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
