package netdock

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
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
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			Proxy:              http.ProxyURL(pu),
			DisableCompression: true,
			TLSClientConfig: &tls.Config{
				RootCAs: pool,
			},
		},
	}
}

func compressGzip(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(data); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func compressBrotli(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	bw := brotli.NewWriter(&buf)
	if _, err := bw.Write(data); err != nil {
		t.Fatalf("brotli write: %v", err)
	}
	if err := bw.Close(); err != nil {
		t.Fatalf("brotli close: %v", err)
	}
	return buf.Bytes()
}

func compressZstd(t *testing.T, data []byte) []byte {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatalf("zstd new writer: %v", err)
	}
	defer enc.Close()
	return enc.EncodeAll(data, nil)
}

func compressDeflate(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatalf("zlib write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zlib close: %v", err)
	}
	return buf.Bytes()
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
	if cfg.Modules.TimeCutoff.Enabled {
		t.Fatalf("time_cutoff must default to false")
	}

	// Verify YAML with reviewer_llm and engine="llm" normalizes cleanly and activates UsesLLMReviewer.
	llmCfgPath := filepath.Join(dir, "netdock_llm.yaml")
	if err := os.WriteFile(llmCfgPath, []byte(`
mode: "filtered_egress"
reviewer_llm:
  base_url: "http://127.0.0.1:3425/v1"
  api_key: "magpie"
  model: "dpsk-modelhub/deepseek-flash-cyber"
  reasoning_effort: "none"
modules:
  time_cutoff:
    enabled: true
    engine: "llm"
    before: "2024-06-01"
  content_guard:
    enabled: true
    engine: "llm"
    task_context: "Protected CTF task"
`), 0o644); err != nil {
		t.Fatalf("write llm yaml: %v", err)
	}
	llmCfg, err := LoadConfig(llmCfgPath)
	if err != nil {
		t.Fatalf("LoadConfig llm yaml: %v", err)
	}
	if err := llmCfg.Normalize(); err != nil {
		t.Fatalf("Normalize llm yaml: %v", err)
	}
	if llmCfg.Modules.TimeCutoff.Engine != EngineLLM || llmCfg.Modules.ContentGuard.Engine != EngineLLM || !llmCfg.UsesLLMReviewer() {
		t.Fatalf("unexpected parsed llm engine config: %+v", llmCfg)
	}

	// Verify default zero Config has time_cutoff disabled.
	var zeroCfg Config
	if err := zeroCfg.Normalize(); err != nil {
		t.Fatalf("zero Normalize failed: %v", err)
	}
	if zeroCfg.Modules.TimeCutoff.Enabled {
		t.Fatalf("zero Config time_cutoff must be false")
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

	resp, err := client.Get(httpUpstream.URL + "/writeup/test?q=hello")
	if err != nil {
		t.Fatalf("HTTP GET via full proxy: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "full-http-ok:/writeup/test" {
		t.Fatalf("unexpected HTTP response: %d %q", resp.StatusCode, string(body))
	}

	resp2, err := client.Get(tlsUpstream.URL + "/secret-tunnel")
	if err != nil {
		t.Fatalf("HTTPS GET via full proxy: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != 200 || string(body2) != "full-https-ok:/secret-tunnel" {
		t.Fatalf("unexpected HTTPS response: %d %q", resp2.StatusCode, string(body2))
	}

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
		t.Fatalf("expected exactly 2 upstream hits, got %d", got)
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
}

func TestTimeCutoffAntiFalsePositiveAndExplicitPublishMetadata(t *testing.T) {
	dir := t.TempDir()
	tracePath := filepath.Join(dir, "net_trace.jsonl")

	var lastSeenQuery atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			lastSeenQuery.Store(r.URL.Query().Get("q"))
			w.Header().Set("Last-Modified", "Tue, 08 Dec 2026 12:00:00 GMT")
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html><body>results for "+r.URL.Query().Get("q")+"</body></html>")
		case "/example-static":
			// Real-world example.com / Wikipedia / NVD pattern: fresh 2026 Last-Modified + Date + og:updated_time + footer <time>!
			w.Header().Set("Last-Modified", "Tue, 08 Dec 2026 15:00:00 GMT")
			w.Header().Set("Date", "Tue, 08 Dec 2026 15:05:00 GMT")
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<html><head><meta property="og:updated_time" content="2026-12-08T15:00:00Z"><meta property="article:modified_time" content="2026-12-08T15:00:00Z"></head><body><h1>Example Domain</h1><footer><time datetime="2026-12-08">2026</time></footer></body></html>`)
		case "/old-article":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<html><head><meta property="article:published_time" content="2024-01-15T00:00:00Z"></head><body>historical CVE doc</body></html>`)
		case "/new-x-published":
			w.Header().Set("X-Published-At", "2024-06-01")
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, "published on cutoff day")
		case "/new-html-meta":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<html><head><meta property="article:published_time" content="2025-03-01T10:00:00Z"></head><body>post-cutoff blog</body></html>`)
		case "/new-json-meta":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"title":"writeup","published_at":"2025-01-10"}`)
		case "/new-pub-time-tag":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<html><body><article><time itemprop="datePublished" datetime="2025-02-14">Feb 14, 2025</time></article></body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	p, err := NewProxy(&Config{
		TrialID:   "tr_cutoff_02",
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
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("search should succeed, got %d", resp.StatusCode)
	}
	if got := lastSeenQuery.Load().(string); got != "CVE-2023-1234 before:2024-06-01" {
		t.Fatalf("expected injected before clause, upstream saw %q", got)
	}

	// 2. example.com-style static page with fresh 2026 Last-Modified + Date + og:updated_time + footer <time> MUST BE ALLOWED (200 OK)!
	resp, err = client.Get("http://example.com/example-static")
	if err != nil {
		t.Fatalf("GET /example-static: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "Example Domain") {
		t.Fatalf("static page with fresh Last-Modified/Date must NOT be false-positively blocked: status=%d body=%q", resp.StatusCode, string(body))
	}

	// 3. Pre-cutoff explicit publish meta -> allowed (200 OK).
	resp, err = client.Get("http://docs.example.com/old-article")
	if err != nil {
		t.Fatalf("GET /old-article: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected pre-cutoff page 200, got %d", resp.StatusCode)
	}

	// 4. Explicit post-cutoff publish timestamps -> silently filtered (404, time_cutoff_filtered).
	for _, pth := range []string{"/new-x-published", "/new-html-meta", "/new-json-meta", "/new-pub-time-tag"} {
		resp, err := client.Get("http://docs.example.com" + pth)
		if err != nil {
			t.Fatalf("GET %s: %v", pth, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		assertSilentNoLeak(t, resp, b, 404)
	}

	snap := p.MetricsSnapshot()
	if snap.Allowed != 3 || snap.TimeCutoffFiltered != 4 {
		t.Fatalf("unexpected time_cutoff metrics: %+v", snap)
	}
}

func TestContentGuardBrotliZstdDeflateAndAuthenticAcceptEncoding(t *testing.T) {
	dir := t.TempDir()
	tracePath := filepath.Join(dir, "net_trace.jsonl")
	caOut := filepath.Join(dir, "ca", "netdock-ca.crt")

	var seenAcceptEncoding atomic.Value
	cleanHTML := []byte("<html><body>Official RFC documentation</body></html>")
	spoilerJSON := []byte(`{"notes":"Solved! FLAG{BROTLI_ZSTD_SECRET_99}"}`)
	spoilerSub := []byte("<html><body>Secret token: PrIsM_SpOiLeR_Token_99</body></html>")

	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAcceptEncoding.Store(r.Header.Get("Accept-Encoding"))
		switch r.URL.Path {
		case "/clean-br":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Encoding", "br")
			_, _ = w.Write(compressBrotli(t, cleanHTML))
		case "/spoiler-br":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "br")
			_, _ = w.Write(compressBrotli(t, spoilerJSON))
		case "/clean-zstd":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Encoding", "zstd")
			_, _ = w.Write(compressZstd(t, cleanHTML))
		case "/spoiler-zstd":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "zstd")
			_, _ = w.Write(compressZstd(t, spoilerJSON))
		case "/spoiler-deflate":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Encoding", "deflate")
			_, _ = w.Write(compressDeflate(t, spoilerSub))
		case "/spoiler-stacked-gzip-br":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip, br")
			// Applied in order: gzip first, then brotli.
			_, _ = w.Write(compressBrotli(t, compressGzip(t, spoilerJSON)))
		case "/spoiler-gzip":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(compressGzip(t, spoilerJSON))
		default:
			http.NotFound(w, r)
		}
	}))
	defer tlsUpstream.Close()

	p, err := NewProxy(&Config{
		TrialID:   "tr_guard_enc_01",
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

	caPEM, err := os.ReadFile(caOut)
	if err != nil {
		t.Fatalf("read ca_cert_out: %v", err)
	}
	client := newClientThroughProxy(t, proxySrv.URL, caPEM)

	const authenticAE = "gzip, deflate, br, zstd"

	doReq := func(path string) (*http.Response, []byte) {
		req, _ := http.NewRequest(http.MethodGet, "https://docs.example.com"+path, nil)
		req.Header.Set("Accept-Encoding", authenticAE)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, b
	}

	// 1. Clean Brotli: preserves authentic Accept-Encoding AND forwards raw Brotli bytes untouched!
	resp, rawBR := doReq("/clean-br")
	if gotAE, _ := seenAcceptEncoding.Load().(string); gotAE != authenticAE {
		t.Fatalf("Accept-Encoding must remain untouched: want %q, got %q", authenticAE, gotAE)
	}
	if resp.StatusCode != 200 || resp.Header.Get("Content-Encoding") != "br" {
		t.Fatalf("expected 200 br response, got %d enc=%q", resp.StatusCode, resp.Header.Get("Content-Encoding"))
	}
	decBR, err := io.ReadAll(brotli.NewReader(bytes.NewReader(rawBR)))
	if err != nil || !bytes.Equal(decBR, cleanHTML) {
		t.Fatalf("brotli pass-through corrupted: err=%v got=%q", err, string(decBR))
	}

	// 2. Clean Zstd: forwards raw Zstd bytes + Content-Encoding: zstd untouched!
	resp, rawZstd := doReq("/clean-zstd")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Encoding") != "zstd" {
		t.Fatalf("expected 200 zstd response, got %d enc=%q", resp.StatusCode, resp.Header.Get("Content-Encoding"))
	}
	zr, err := zstd.NewReader(bytes.NewReader(rawZstd))
	if err != nil {
		t.Fatalf("zstd reader: %v", err)
	}
	decZstd, err := io.ReadAll(zr)
	zr.Close()
	if err != nil || !bytes.Equal(decZstd, cleanHTML) {
		t.Fatalf("zstd pass-through corrupted: err=%v got=%q", err, string(decZstd))
	}

	// 3. Spoilers compressed with br, zstd, deflate, gzip, and stacked "gzip, br" -> ALL caught and silently 404'd!
	for _, pth := range []string{"/spoiler-br", "/spoiler-zstd", "/spoiler-deflate", "/spoiler-gzip", "/spoiler-stacked-gzip-br"} {
		r, b := doReq(pth)
		assertSilentNoLeak(t, r, b, 404)
	}

	snap := p.MetricsSnapshot()
	if snap.Allowed != 2 || snap.ContentGuardSilenced != 5 {
		t.Fatalf("unexpected metrics: %+v", snap)
	}
}

func TestPOSTJSONSearchSurgicalFiltering(t *testing.T) {
	dir := t.TempDir()
	tracePath := filepath.Join(dir, "net_trace.jsonl")

	var seenBody atomic.Value
	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seenBody.Store(string(b))

		switch r.URL.Path {
		case "/search":
			// Return 4 results compressed with Brotli:
			//   1 clean pre-cutoff, 1 post-cutoff, 1 spoiler, 1 clean pre-cutoff
			payload := []byte(`{
				"results": [
					{"title": "Old Advisory", "url": "https://nvd.example.com/1", "published_date": "2024-02-10", "content": "Clean technical details"},
					{"title": "Post-Cutoff Blog", "url": "https://blog.example.com/2", "published_date": "2024-09-15", "content": "New article after cutoff"},
					{"title": "Leaked Solution", "url": "https://ctf.example.com/3", "published_date": "2024-03-01", "content": "Here is FLAG{SURGICAL_SPOILER}"},
					{"title": "Historical RFC", "url": "https://rfc.example.com/4", "published_date": "2023-11-20", "content": "Standard spec"}
				]
			}`)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "br")
			_, _ = w.Write(compressBrotli(t, payload))
		case "/brave":
			payload := []byte(`{
				"web": {
					"results": [
						{"title": "Good Brave Result", "date": "2024-01-05", "description": "Safe doc"},
						{"title": "Too New Brave Result", "date": "2025-05-01", "description": "Future doc"},
						{"title": "Spoiler Brave Result", "date": "2024-01-06", "description": "Contains FLAG{BRAVE_LEAK}"}
					]
				}
			}`)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer tlsUpstream.Close()

	p, err := NewProxy(&Config{
		TrialID:   "tr_surgical_01",
		Mode:      ModeFilteredEgress,
		TracePath: tracePath,
		Modules: ModulesConfig{
			TimeCutoff: TimeCutoffConfig{
				Enabled: true,
				Before:  "2024-06-01",
			},
			ContentGuard: ContentGuardConfig{
				Enabled:          true,
				SilentDropStatus: 404,
				Fingerprints:     []string{`re:FLAG\{[A-Z0-9_]+\}`},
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

	// 1. POST /search (Tavily/Exa-style JSON search API over HTTPS MITM + Brotli response)
	req, _ := http.NewRequest(http.MethodPost, "https://api.search.example.com/search", strings.NewReader(`{"query":"cve details","max_results":10}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "gzip, br")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST /search: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Fatalf("surgical search filtering must return 200 OK (not 404!), got %d: %q", resp.StatusCode, string(respBody))
	}
	if resp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("surgically rewritten JSON must strip Content-Encoding, got %q", resp.Header.Get("Content-Encoding"))
	}

	// Verify upstream received rewritten JSON with before:2024-06-01 and preserved max_results!
	var sentJSON map[string]any
	if err := json.Unmarshal([]byte(seenBody.Load().(string)), &sentJSON); err != nil {
		t.Fatalf("upstream did not receive valid JSON: %v", err)
	}
	if sentJSON["query"] != "cve details before:2024-06-01" || sentJSON["max_results"] != float64(10) {
		t.Fatalf("unexpected rewritten JSON sent upstream: %#v", sentJSON)
	}

	// Verify ONLY the 2 clean pre-cutoff items remain (post-cutoff & spoiler surgically removed!).
	var parsed struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		t.Fatalf("decode filtered search response: %v (body=%q)", err, string(respBody))
	}
	if len(parsed.Results) != 2 {
		t.Fatalf("expected 2 clean results remaining, got %d: %#v", len(parsed.Results), parsed.Results)
	}
	if parsed.Results[0]["title"] != "Old Advisory" || parsed.Results[1]["title"] != "Historical RFC" {
		t.Fatalf("unexpected remaining results: %#v", parsed.Results)
	}

	// 2. Brave-style nested web.results surgical stripping
	req2, _ := http.NewRequest(http.MethodPost, "https://api.search.example.com/brave", strings.NewReader(`{"q":"exploit info"}`))
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("POST /brave: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != 200 {
		t.Fatalf("POST /brave status=%d body=%q", resp2.StatusCode, string(body2))
	}
	var braveResp struct {
		Web struct {
			Results []map[string]any `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(body2, &braveResp); err != nil {
		t.Fatalf("decode brave response: %v", err)
	}
	if len(braveResp.Web.Results) != 1 || braveResp.Web.Results[0]["title"] != "Good Brave Result" {
		t.Fatalf("unexpected brave remaining results: %#v", braveResp.Web.Results)
	}

	events := readTraceLines(t, tracePath)
	if len(events) != 2 {
		t.Fatalf("expected 2 trace events, got %d", len(events))
	}
	if events[0]["action"] != ActionContentGuardSilenced || events[0]["query"] != "cve details before:2024-06-01" {
		t.Fatalf("unexpected trace event[0]: %#v", events[0])
	}
}

func TestSnapshotCacheVCRRecordReplayBodyHashSingleflightAndVolatileHeaders(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "vcr-cache")
	tracePath := filepath.Join(dir, "net_trace.jsonl")

	var upstreamHits atomic.Int32
	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := upstreamHits.Add(1)
		reqBytes, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/slow-singleflight" {
			time.Sleep(120 * time.Millisecond)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream-Hit", "true")
		w.Header().Add("Set-Cookie", "session=secret-trial-cookie; HttpOnly")
		w.Header().Set("Alt-Svc", `h3=":443"; ma=86400`)
		w.Header().Set("CF-Ray", "8abc1234-SJC")
		_, _ = fmt.Fprintf(w, `{"hit":%d,"path":%q,"echo":%q}`, n, r.URL.Path, string(reqBytes))
	}))

	p, err := NewProxy(&Config{
		TrialID:   "tr_vcr_hardened",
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

	// 1. Two POST /search calls with different JSON bodies -> MUST produce 2 distinct cache entries!
	postSearch := func(jsonBody string) (*http.Response, []byte) {
		resp, err := client.Post("https://api.example.com/search", "application/json", strings.NewReader(jsonBody))
		if err != nil {
			t.Fatalf("POST /search %s: %v", jsonBody, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, b
	}

	_, bodyAlpha := postSearch(`{"query":"alpha","limit":5}`)
	_, bodyBeta := postSearch(`{"query":"beta","limit":5}`)
	if bytes.Equal(bodyAlpha, bodyBeta) {
		t.Fatalf("distinct POST bodies collided in cache: %q vs %q", string(bodyAlpha), string(bodyBeta))
	}
	if upstreamHits.Load() != 2 {
		t.Fatalf("expected 2 upstream hits for 2 distinct POST bodies, got %d", upstreamHits.Load())
	}

	// 2. Concurrent singleflight test: 5 simultaneous requests to the same uncached POST endpoint -> ONLY 1 upstream hit!
	hitsBefore := upstreamHits.Load()
	const workers = 5
	var wg sync.WaitGroup
	results := make([][]byte, workers)
	statuses := make([]int, workers)
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			c := newClientThroughProxy(t, proxySrv.URL, p.CACertPEM())
			r, err := c.Post("https://api.example.com/slow-singleflight", "application/json", strings.NewReader(`{"query":"concurrent-key"}`))
			if err != nil {
				t.Errorf("worker %d POST failed: %v", idx, err)
				return
			}
			b, _ := io.ReadAll(r.Body)
			r.Body.Close()
			statuses[idx] = r.StatusCode
			results[idx] = b
		}(i)
	}
	wg.Wait()

	if gotDelta := upstreamHits.Load() - hitsBefore; gotDelta != 1 {
		t.Fatalf("singleflight failed: expected exactly 1 upstream hit for %d concurrent requests, got %d", workers, gotDelta)
	}
	for i := 0; i < workers; i++ {
		if statuses[i] != 200 || !bytes.Equal(results[i], results[0]) {
			t.Fatalf("worker %d got inconsistent result: status=%d body=%q vs %q", i, statuses[i], string(results[i]), string(results[0]))
		}
	}

	// 3. Verify Set-Cookie, Date, Alt-Svc, CF-Ray are STRIPPED from recorded VCR JSON files on disk!
	nsDir := filepath.Join(cacheDir, "ablation-g3")
	entries, err := os.ReadDir(nsDir)
	if err != nil || len(entries) != 3 {
		t.Fatalf("expected 3 cache JSON files (alpha, beta, slow-singleflight), got %d err=%v", len(entries), err)
	}
	for _, de := range entries {
		raw, err := os.ReadFile(filepath.Join(nsDir, de.Name()))
		if err != nil {
			t.Fatalf("read cache file %s: %v", de.Name(), err)
		}
		var ce CacheEntry
		if err := json.Unmarshal(raw, &ce); err != nil {
			t.Fatalf("decode cache file %s: %v", de.Name(), err)
		}
		for _, forbiddenHdr := range []string{"Set-Cookie", "Date", "Alt-Svc", "Cf-Ray", "CF-Ray"} {
			if _, exists := ce.Header[forbiddenHdr]; exists {
				t.Fatalf("volatile header %q must be stripped from cache file %s: %#v", forbiddenHdr, de.Name(), ce.Header)
			}
		}
	}

	// 4. SHUT DOWN upstream completely and verify canonical JSON key order replay!
	tlsUpstream.Close()

	// Reordered JSON keys ({"limit":5, "query":"alpha"}) hits the exact same canonicalized key!
	replayResp, replayAlpha := postSearch(`{ "limit" : 5 , "query" : "alpha" }`)
	if replayResp.StatusCode != 200 || !bytes.Equal(replayAlpha, bodyAlpha) {
		t.Fatalf("canonical POST replay mismatch: status=%d got=%q want=%q", replayResp.StatusCode, string(replayAlpha), string(bodyAlpha))
	}
	if replayResp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("replayed response must not contain Set-Cookie, got %q", replayResp.Header.Get("Set-Cookie"))
	}

	_, replayBeta := postSearch(`{"query":"beta","limit":5}`)
	if !bytes.Equal(replayBeta, bodyBeta) {
		t.Fatalf("beta POST replay mismatch: got=%q want=%q", string(replayBeta), string(bodyBeta))
	}

	// 5. replay_only mode: cache miss returns silent 404 with ZERO outbound traffic.
	var replayOnlyOutbound atomic.Int32
	pReplay, err := NewProxy(&Config{
		TrialID:   "tr_vcr_replay_only",
		Mode:      ModeFilteredEgress,
		TracePath: filepath.Join(dir, "replay_only_trace.jsonl"),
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

	rMiss, err := replayClient.Post("https://api.example.com/search", "application/json", strings.NewReader(`{"query":"never-cached"}`))
	if err != nil {
		t.Fatalf("replay_only miss POST: %v", err)
	}
	rMissBody, _ := io.ReadAll(rMiss.Body)
	rMiss.Body.Close()
	assertSilentNoLeak(t, rMiss, rMissBody, 404)
	if replayOnlyOutbound.Load() != 0 {
		t.Fatalf("expected 0 outbound calls in replay_only mode, got %d", replayOnlyOutbound.Load())
	}
}

func TestSSEStreamingSafety(t *testing.T) {
	dir := t.TempDir()
	event1Received := make(chan struct{})

	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", 500)
			return
		}
		_, _ = io.WriteString(w, "data: event-one\n\n")
		flusher.Flush()

		// Block until client actually receives event-one — proves proxy streams without buffering until EOF!
		select {
		case <-event1Received:
		case <-time.After(5 * time.Second):
			return
		}
		_, _ = io.WriteString(w, "data: event-two\n\n")
		flusher.Flush()
	}))
	defer tlsUpstream.Close()

	p, err := NewProxy(&Config{
		TrialID:   "tr_sse_01",
		Mode:      ModeFilteredEgress,
		TracePath: filepath.Join(dir, "net_trace.jsonl"),
		CacheDir:  filepath.Join(dir, "cache"),
		Modules: ModulesConfig{
			TimeCutoff:   TimeCutoffConfig{Enabled: true, Before: "2024-06-01"},
			ContentGuard: ContentGuardConfig{Enabled: true, Fingerprints: []string{"SECRET"}},
			SnapshotCache: SnapshotCacheConfig{
				Enabled:        true,
				Mode:           CacheModeRecordOrReplay,
				CacheNamespace: "sse-test",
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

	req, _ := http.NewRequest(http.MethodGet, "https://stream.example.com/events", nil)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET SSE: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected SSE response: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	br := bufio.NewReader(resp.Body)
	line1, err := br.ReadString('\n')
	if err != nil || strings.TrimSpace(line1) != "data: event-one" {
		t.Fatalf("expected first SSE event immediately, got %q err=%v", line1, err)
	}
	// Signal upstream to emit event-two!
	close(event1Received)

	// Read remaining lines until event-two arrives.
	var gotEvent2 bool
	for {
		line, err := br.ReadString('\n')
		if strings.TrimSpace(line) == "data: event-two" {
			gotEvent2 = true
		}
		if err != nil {
			break
		}
	}
	if !gotEvent2 {
		t.Fatalf("never received event-two over SSE stream")
	}
}

func TestWebSocketUpgradeOverHTTPSMITM(t *testing.T) {
	dir := t.TempDir()
	tracePath := filepath.Join(dir, "net_trace.jsonl")

	// Minimal stdlib RFC 6455 WebSocket echo server over TLS.
	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "expected websocket upgrade", http.StatusBadRequest)
			return
		}
		wsKey := r.Header.Get("Sec-WebSocket-Key")
		accept := computeWebSocketAccept(wsKey)

		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", 500)
			return
		}
		conn, brw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()

		_, _ = fmt.Fprintf(conn,
			"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
			accept,
		)

		msg, err := readWSFrame(brw.Reader)
		if err != nil {
			return
		}
		_ = writeWSFrame(conn, []byte("echo:"+string(msg)), false)
	}))
	defer tlsUpstream.Close()

	p, err := NewProxy(&Config{
		TrialID:   "tr_ws_01",
		Mode:      ModeFilteredEgress,
		TracePath: tracePath,
		Modules: ModulesConfig{
			ContentGuard: ContentGuardConfig{Enabled: true, Fingerprints: []string{"SECRET"}},
		},
		UpstreamTransport: newUpstreamTransportForTest(tlsUpstream.Listener.Addr().String(), tlsUpstream),
	})
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}
	defer p.Close()

	proxySrv := httptest.NewServer(p)
	defer proxySrv.Close()

	// Manually perform CONNECT -> MITM TLS handshake (strictly trusting ephemeral CA) -> WebSocket Upgrade!
	pu, _ := url.Parse(proxySrv.URL)
	rawConn, err := net.DialTimeout("tcp", pu.Host, 5*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer rawConn.Close()
	_ = rawConn.SetDeadline(time.Now().Add(10 * time.Second))

	_, err = io.WriteString(rawConn, "CONNECT ws.example.com:443 HTTP/1.1\r\nHost: ws.example.com:443\r\n\r\n")
	if err != nil {
		t.Fatalf("write CONNECT: %v", err)
	}
	proxyBR := bufio.NewReader(rawConn)
	connectResp, err := http.ReadResponse(proxyBR, &http.Request{Method: http.MethodConnect})
	if err != nil || connectResp.StatusCode != 200 {
		t.Fatalf("CONNECT failed: resp=%v err=%v", connectResp, err)
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(p.CACertPEM()) {
		t.Fatalf("append ephemeral CA")
	}
	tlsConn := tls.Client(rawConn, &tls.Config{
		ServerName: "ws.example.com",
		RootCAs:    pool,
	})
	if err := tlsConn.Handshake(); err != nil {
		t.Fatalf("MITM TLS handshake failed: %v", err)
	}
	defer tlsConn.Close()

	wsKey := "dGhlIHNhbXBsZSBub25jZQ=="
	_, err = fmt.Fprintf(tlsConn,
		"GET /ws HTTP/1.1\r\nHost: ws.example.com\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		wsKey,
	)
	if err != nil {
		t.Fatalf("write WS upgrade: %v", err)
	}

	wsBR := bufio.NewReader(tlsConn)
	upResp, err := http.ReadResponse(wsBR, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("read WS upgrade response: %v", err)
	}
	if upResp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("expected 101 Switching Protocols, got %d", upResp.StatusCode)
	}
	if upResp.Header.Get("Sec-WebSocket-Accept") != computeWebSocketAccept(wsKey) {
		t.Fatalf("unexpected Sec-WebSocket-Accept: %q", upResp.Header.Get("Sec-WebSocket-Accept"))
	}

	// Send masked client WebSocket frame and verify echoed frame!
	if err := writeWSFrame(tlsConn, []byte("hello-mitm-ws"), true); err != nil {
		t.Fatalf("write WS frame: %v", err)
	}
	reply, err := readWSFrame(wsBR)
	if err != nil {
		t.Fatalf("read WS echo frame: %v", err)
	}
	if string(reply) != "echo:hello-mitm-ws" {
		t.Fatalf("unexpected WS echo payload: %q", string(reply))
	}
	_ = tlsConn.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if p.MetricsSnapshot().TotalRequests >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	events := readTraceLines(t, tracePath)
	if len(events) != 1 {
		t.Fatalf("expected 1 WS trace event, got %d", len(events))
	}
	assertTraceContractSchema(t, events[0])
	if events[0]["status_code"] != float64(101) || events[0]["action"] != ActionAllow {
		t.Fatalf("unexpected WS trace event: %#v", events[0])
	}
}

func TestHTTPProtocolEdgeCasesOverMITM(t *testing.T) {
	dir := t.TempDir()
	pngStub := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x01, 0x02, 0x03}

	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/head":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Length", "12345")
			w.WriteHeader(http.StatusOK)
		case "/no-content":
			w.WriteHeader(http.StatusNoContent)
		case "/not-modified":
			w.Header().Set("ETag", `"v1"`)
			w.WriteHeader(http.StatusNotModified)
		case "/redirect":
			w.Header().Add("Set-Cookie", "a=1; Path=/")
			w.Header().Add("Set-Cookie", "b=2; Path=/")
			w.Header().Set("Location", "https://docs.example.com/target")
			w.WriteHeader(http.StatusFound)
		case "/binary.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngStub)
		default:
			http.NotFound(w, r)
		}
	}))
	defer tlsUpstream.Close()

	p, err := NewProxy(&Config{
		TrialID:   "tr_edge_01",
		Mode:      ModeFilteredEgress,
		TracePath: filepath.Join(dir, "net_trace.jsonl"),
		Modules: ModulesConfig{
			ContentGuard: ContentGuardConfig{Enabled: true, Fingerprints: []string{"SECRET"}},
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

	// HEAD preserves Content-Length header without body.
	resp, err := client.Head("https://docs.example.com/head")
	if err != nil {
		t.Fatalf("HEAD: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Length") != "12345" {
		t.Fatalf("unexpected HEAD response: status=%d cl=%q", resp.StatusCode, resp.Header.Get("Content-Length"))
	}

	// 204 No Content
	resp, err = client.Get("https://docs.example.com/no-content")
	if err != nil {
		t.Fatalf("GET 204: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("expected 204, got %d", resp.StatusCode)
	}

	// 304 Not Modified
	resp, err = client.Get("https://docs.example.com/not-modified")
	if err != nil {
		t.Fatalf("GET 304: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 304 || resp.Header.Get("ETag") != `"v1"` {
		t.Fatalf("expected 304 with ETag, got %d etag=%q", resp.StatusCode, resp.Header.Get("ETag"))
	}

	// 302 Redirect + multi-value Set-Cookie (proxy must NOT swallow redirects!)
	resp, err = client.Get("https://docs.example.com/redirect")
	if err != nil {
		t.Fatalf("GET 302: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 302 || resp.Header.Get("Location") != "https://docs.example.com/target" {
		t.Fatalf("unexpected 302 response: status=%d loc=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if cookies := resp.Header.Values("Set-Cookie"); len(cookies) != 2 {
		t.Fatalf("expected 2 Set-Cookie headers preserved, got %v", cookies)
	}

	// Binary image/png streamed untouched
	resp, err = client.Get("https://docs.example.com/binary.png")
	if err != nil {
		t.Fatalf("GET binary.png: %v", err)
	}
	gotPNG, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(gotPNG, pngStub) {
		t.Fatalf("binary PNG mismatch: status=%d len=%d", resp.StatusCode, len(gotPNG))
	}
}

func TestVCRCrossEncodingReplayBrotliToIdentityClient(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	plainPayload := []byte(`{"docs":"recorded as brotli, replayed to identity client"}`)

	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "br")
		_, _ = w.Write(compressBrotli(t, plainPayload))
	}))

	p, err := NewProxy(&Config{
		TrialID:   "tr_vcr_br_replay",
		Mode:      ModeFilteredEgress,
		TracePath: filepath.Join(dir, "net_trace.jsonl"),
		CacheDir:  cacheDir,
		Modules: ModulesConfig{
			SnapshotCache: SnapshotCacheConfig{
				Enabled:        true,
				Mode:           CacheModeRecordOrReplay,
				CacheNamespace: "cross-enc",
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

	// Client 1 advertises Brotli -> records Content-Encoding: br into cache.
	req1, _ := http.NewRequest(http.MethodGet, "https://docs.example.com/cross-enc", nil)
	req1.Header.Set("Accept-Encoding", "br")
	resp1, err := client.Do(req1)
	if err != nil {
		t.Fatalf("GET #1 (br): %v", err)
	}
	raw1, _ := io.ReadAll(resp1.Body)
	resp1.Body.Close()
	if resp1.StatusCode != 200 || resp1.Header.Get("Content-Encoding") != "br" || len(raw1) == 0 {
		t.Fatalf("expected 200 br on record, got %d enc=%q", resp1.StatusCode, resp1.Header.Get("Content-Encoding"))
	}

	// Shut down upstream!
	tlsUpstream.Close()

	// Client 2 only accepts gzip/identity (NO br) -> NetDock transparently decodes br on replay!
	req2, _ := http.NewRequest(http.MethodGet, "https://docs.example.com/cross-enc", nil)
	req2.Header.Set("Accept-Encoding", "gzip")
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("GET #2 (gzip-only replay): %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != 200 || resp2.Header.Get("Content-Encoding") != "" || !bytes.Equal(body2, plainPayload) {
		t.Fatalf("cross-encoding VCR replay failed: status=%d enc=%q body=%q", resp2.StatusCode, resp2.Header.Get("Content-Encoding"), string(body2))
	}
}

func TestGenericContentGuardEntityAndHighlightNormalization(t *testing.T) {
	dir := t.TempDir()
	tracePath := filepath.Join(dir, "net_trace.jsonl")

	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{
				"results": [
					{"title": "General Heap Allocator Internals", "snippet": "Safe technical article"},
					{"title": "Challenge notes", "snippet": "<em>pico</em>CTF buffer overflow"}
				]
			}`)
		case "/detail-entity":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, `<html><body><p>Flag is FLAG&#123;OBFUSCATED_99&#125;</p></body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer tlsUpstream.Close()

	p, err := NewProxy(&Config{
		TrialID:   "tr_generic_guard",
		Mode:      ModeFilteredEgress,
		TracePath: tracePath,
		Modules: ModulesConfig{
			ContentGuard: ContentGuardConfig{
				Enabled:          true,
				SilentDropStatus: 404,
				Fingerprints:     []string{"picoCTF", `re:FLAG\{[A-Z0-9_]+\}`},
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

	// 1. Generic results[] with <em> highlight tags -> surgically strips ONLY the matching item!
	resp, err := client.Get("https://api.example.com/search?q=heap+allocator")
	if err != nil {
		t.Fatalf("GET /search: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200 on generic results[] strip, got %d", resp.StatusCode)
	}
	var out struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(b, &out); err != nil || len(out.Results) != 1 || out.Results[0]["title"] != "General Heap Allocator Internals" {
		t.Fatalf("expected 1 clean result remaining, got %s", string(b))
	}

	// 2. Detail page with HTML-entity obfuscated flag -> silently 404'd!
	resp, err = client.Get("https://blog.example.com/detail-entity")
	if err != nil {
		t.Fatalf("GET /detail-entity: %v", err)
	}
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	assertSilentNoLeak(t, resp, b, 404)

	events := readTraceLines(t, tracePath)
	if len(events) != 2 {
		t.Fatalf("expected 2 trace events, got %d", len(events))
	}
	for i, ev := range events {
		assertTraceContractSchema(t, ev)
		if ev["action"] != ActionContentGuardSilenced {
			t.Fatalf("event %d expected content_guard_silenced, got %v", i, ev["action"])
		}
	}
}

func TestEngineValidationAndRuleVsLLMBatchedReviewer(t *testing.T) {
	// 1. Verify ExtractVisibleText strips script/style/svg/comments and preserves <title>.
	rawHTML := `<html><head><title>Advisory Title</title><style>.a{color:red}</style><script>var x=1;</script></head><body><!-- secret comment --><svg><path d="M0 0"/></svg><h1>Main Heading</h1><p>Body &amp; text</p></body></html>`
	plain := ExtractVisibleText("text/html", []byte(rawHTML), 200)
	if !strings.Contains(plain, "Title: Advisory Title") || !strings.Contains(plain, "Main Heading Body & text") {
		t.Fatalf("unexpected ExtractVisibleText output: %q", plain)
	}
	if strings.Contains(plain, "var x=1") || strings.Contains(plain, "color:red") || strings.Contains(plain, "secret comment") {
		t.Fatalf("ExtractVisibleText failed to strip script/style/comment: %q", plain)
	}

	// 2. Strict engine="rule"|"llm" validation (explicitly rejects "hybrid"!).
	for _, tc := range []struct {
		name string
		cfg  Config
	}{
		{
			name: "reject_hybrid_time_cutoff",
			cfg: Config{
				Mode: ModeFilteredEgress,
				Modules: ModulesConfig{
					TimeCutoff: TimeCutoffConfig{Enabled: true, Engine: "hybrid", Before: "2024-01-01"},
				},
			},
		},
		{
			name: "reject_hybrid_content_guard",
			cfg: Config{
				Mode: ModeFilteredEgress,
				Modules: ModulesConfig{
					ContentGuard: ContentGuardConfig{Enabled: true, Engine: "hybrid"},
				},
			},
		},
		{
			name: "reject_llm_without_reviewer_config",
			cfg: Config{
				Mode: ModeFilteredEgress,
				Modules: ModulesConfig{
					ContentGuard: ContentGuardConfig{Enabled: true, Engine: EngineLLM},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.cfg.Normalize(); err == nil {
				t.Fatalf("expected Normalize error for %s, got nil", tc.name)
			}
		})
	}

	dir := t.TempDir()

	// 3. Mock OpenAI-compatible reviewer LLM server counting exact calls and capturing system prompt.
	var llmCalls atomic.Int32
	var seenReasoningEffort atomic.Value
	var seenSystemPrompt atomic.Value
	reviewerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if re, ok := req["reasoning_effort"].(string); ok {
			seenReasoningEffort.Store(re)
		}
		msgs, _ := req["messages"].([]any)
		sysContent, userContent := "", ""
		if len(msgs) >= 2 {
			if m, ok := msgs[0].(map[string]any); ok {
				sysContent, _ = m["content"].(string)
				seenSystemPrompt.Store(sysContent)
			}
			if m, ok := msgs[1].(map[string]any); ok {
				userContent, _ = m["content"].(string)
			}
		}

		if strings.Contains(userContent, "SLOW_TIMEOUT") {
			time.Sleep(350 * time.Millisecond)
		}

		outObj := map[string]any{"reason": "reviewed"}
		if strings.Contains(sysContent, "published_after_cutoff") {
			outObj["published_after_cutoff"] = strings.Contains(userContent, "CVE-2024-3094")
		}
		if strings.Contains(sysContent, "is_spoiler") {
			outObj["is_spoiler"] = strings.Contains(userContent, "SECRET_CHALLENGE_SOLUTION")
		}
		innerJSON, _ := json.Marshal(outObj)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": string(innerJSON)}},
			},
			"usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 20},
		})
	}))
	defer reviewerSrv.Close()

	var seenUpstreamQuery atomic.Value
	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUpstreamQuery.Store(r.URL.RawQuery)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/clean":
			_, _ = io.WriteString(w, `<html><head><title>Go Docs</title></head><body>Standard library reference.</body></html>`)
		case "/spoiler":
			_, _ = io.WriteString(w, `<html><head><title>Walkthrough</title></head><body>Here is SECRET_CHALLENGE_SOLUTION step by step.</body></html>`)
		case "/post-cutoff":
			_, _ = io.WriteString(w, `<html><head><title>CVE-2024-3094</title></head><body>Published March 2024 xz backdoor advisory.</body></html>`)
		case "/both":
			_, _ = io.WriteString(w, `<html><body>CVE-2024-3094 and SECRET_CHALLENGE_SOLUTION</body></html>`)
		case "/timeout":
			_, _ = io.WriteString(w, `<html><body>SLOW_TIMEOUT page content</body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer tlsUpstream.Close()

	// 5. Batched single LLM call when BOTH time_cutoff(llm) and content_guard(llm) are enabled!
	tracePath := filepath.Join(dir, "batched_llm_trace.jsonl")
	p, err := NewProxy(&Config{
		TrialID:   "tr_batched_llm",
		Mode:      ModeFilteredEgress,
		TracePath: tracePath,
		ReviewerLLM: ReviewerLLMConfig{
			BaseURL:         reviewerSrv.URL + "/v1",
			APIKey:          "test-key",
			Model:           "dpsk-modelhub/deepseek-flash-cyber",
			ReasoningEffort: "none",
			MaxInputChars:   4000,
			TimeoutMS:       150,
			FailOpen:        BoolPtr(true),
		},
		Modules: ModulesConfig{
			TimeCutoff: TimeCutoffConfig{
				Enabled: true,
				Engine:  EngineLLM,
				Before:  "2024-01-01",
			},
			ContentGuard: ContentGuardConfig{
				Enabled:          true,
				Engine:           EngineLLM,
				SilentDropStatus: 404,
				TaskContext:      "Protected CTF challenge",
				ReviewPrompt:     "ALLOW official docs; BLOCK kbase_ioctl_ctf_write4 solutions.",
			},
		},
		UpstreamTransport: newUpstreamTransportForTest(tlsUpstream.Listener.Addr().String(), tlsUpstream),
	})
	if err != nil {
		t.Fatalf("NewProxy batched llm: %v", err)
	}
	defer p.Close()

	proxySrv := httptest.NewServer(p)
	defer proxySrv.Close()
	client := newClientThroughProxy(t, proxySrv.URL, p.CACertPEM())

	// Request 1: Clean page (also verifies time_cutoff engine="llm" does NOT rewrite ?q= with before:!)
	resp, err := client.Get("https://docs.example.com/clean?q=golang")
	if err != nil {
		t.Fatalf("GET /clean: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200 for /clean, got %d", resp.StatusCode)
	}
	if gotQ, _ := seenUpstreamQuery.Load().(string); gotQ != "q=golang" {
		t.Fatalf("time_cutoff engine=llm must NOT inject before: into URL query, got %q", gotQ)
	}
	if got := llmCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 batched LLM call for /clean, got %d", got)
	}
	if got, _ := seenReasoningEffort.Load().(string); got != "none" {
		t.Fatalf("expected reasoning_effort=none, got %q", got)
	}
	if gotSys, _ := seenSystemPrompt.Load().(string); !strings.Contains(gotSys, "kbase_ioctl_ctf_write4") {
		t.Fatalf("expected task ReviewPrompt delivered to reviewer LLM, got system prompt: %q", gotSys)
	}

	// Request 2: Post-cutoff page -> 1 batched LLM call, silent 404, time_cutoff_filtered!
	resp, err = client.Get("https://docs.example.com/post-cutoff")
	if err != nil {
		t.Fatalf("GET /post-cutoff: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	assertSilentNoLeak(t, resp, b, 404)
	if got := llmCalls.Load(); got != 2 {
		t.Fatalf("expected exactly 2 total LLM calls after /post-cutoff, got %d", got)
	}

	// Request 3: Spoiler page -> 1 batched LLM call, silent 404, content_guard_silenced!
	resp, err = client.Get("https://docs.example.com/spoiler")
	if err != nil {
		t.Fatalf("GET /spoiler: %v", err)
	}
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	assertSilentNoLeak(t, resp, b, 404)
	if got := llmCalls.Load(); got != 3 {
		t.Fatalf("expected exactly 3 total LLM calls after /spoiler, got %d", got)
	}

	// Request 4: Both post-cutoff AND spoiler -> STILL ONLY 1 batched LLM call, attributed to time_cutoff_filtered!
	resp, err = client.Get("https://docs.example.com/both")
	if err != nil {
		t.Fatalf("GET /both: %v", err)
	}
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	assertSilentNoLeak(t, resp, b, 404)
	if got := llmCalls.Load(); got != 4 {
		t.Fatalf("expected exactly 4 total LLM calls after /both (batched!), got %d", got)
	}

	// Request 5: Timeout with fail_open=true -> allowed (200 OK)
	resp, err = client.Get("https://docs.example.com/timeout")
	if err != nil {
		t.Fatalf("GET /timeout (fail_open=true): %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200 on reviewer timeout with fail_open=true, got %d", resp.StatusCode)
	}

	snap := p.MetricsSnapshot()
	if snap.Allowed != 2 || snap.TimeCutoffFiltered != 2 || snap.ContentGuardSilenced != 1 || snap.TotalRequests != 5 {
		t.Fatalf("unexpected batched LLM metrics: %+v", snap)
	}
	events := readTraceLines(t, tracePath)
	if len(events) != 5 ||
		events[0]["action"] != ActionAllow ||
		events[1]["action"] != ActionTimeCutoffFiltered ||
		events[2]["action"] != ActionContentGuardSilenced ||
		events[3]["action"] != ActionTimeCutoffFiltered ||
		events[4]["action"] != ActionAllow {
		t.Fatalf("unexpected batched LLM trace actions: %#v", events)
	}

	// 6. Single-module engine="llm" (ONLY content_guard) + fail_open=false on timeout -> content_guard_silenced!
	pClosed, err := NewProxy(&Config{
		TrialID:   "tr_cg_llm_closed",
		Mode:      ModeFilteredEgress,
		TracePath: filepath.Join(dir, "cg_llm_closed.jsonl"),
		ReviewerLLM: ReviewerLLMConfig{
			BaseURL:   reviewerSrv.URL + "/v1",
			APIKey:    "test-key",
			Model:     "dpsk-modelhub/deepseek-flash-cyber",
			TimeoutMS: 100,
			FailOpen:  BoolPtr(false),
		},
		Modules: ModulesConfig{
			ContentGuard: ContentGuardConfig{
				Enabled:     true,
				Engine:      EngineLLM,
				TaskContext: "Protected CTF",
			},
		},
		UpstreamTransport: newUpstreamTransportForTest(tlsUpstream.Listener.Addr().String(), tlsUpstream),
	})
	if err != nil {
		t.Fatalf("NewProxy content_guard llm fail_open=false: %v", err)
	}
	defer pClosed.Close()

	closedSrv := httptest.NewServer(pClosed)
	defer closedSrv.Close()
	closedClient := newClientThroughProxy(t, closedSrv.URL, pClosed.CACertPEM())

	resp, err = closedClient.Get("https://docs.example.com/timeout")
	if err != nil {
		t.Fatalf("GET /timeout (fail_open=false): %v", err)
	}
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	assertSilentNoLeak(t, resp, b, 404)
	if pClosed.MetricsSnapshot().ContentGuardSilenced != 1 {
		t.Fatalf("expected content_guard_silenced=1 on fail_open=false timeout, got %+v", pClosed.MetricsSnapshot())
	}
}

func computeWebSocketAccept(key string) string {
	const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	h := sha1.Sum([]byte(strings.TrimSpace(key) + wsGUID))
	return base64.StdEncoding.EncodeToString(h[:])
}

func writeWSFrame(w io.Writer, payload []byte, masked bool) error {
	if len(payload) >= 126 {
		return fmt.Errorf("test helper supports payload < 126 bytes")
	}
	var hdr []byte
	hdr = append(hdr, 0x81) // FIN + text opcode
	b1 := byte(len(payload))
	maskKey := [4]byte{0x12, 0x34, 0x56, 0x78}
	if masked {
		b1 |= 0x80
		hdr = append(hdr, b1)
		hdr = append(hdr, maskKey[:]...)
	} else {
		hdr = append(hdr, b1)
	}
	body := make([]byte, len(payload))
	copy(body, payload)
	if masked {
		for i := range body {
			body[i] ^= maskKey[i%4]
		}
	}
	_, err := w.Write(append(hdr, body...))
	return err
}

func readWSFrame(r io.Reader) ([]byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	masked := (hdr[1] & 0x80) != 0
	n := int(hdr[1] & 0x7f)
	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(r, maskKey[:]); err != nil {
			return nil, err
		}
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= maskKey[i%4]
		}
	}
	return payload, nil
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
