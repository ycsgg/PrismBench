package netdock

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const silentNotFoundBody = "404 page not found\n"

// Proxy is the PrismBench NetDock Egress Sidecar HTTP/HTTPS proxy server.
type Proxy struct {
	cfg          Config
	ca           *EphemeralCA
	trace        *TraceLogger
	metrics      *Metrics
	filter       *DomainURLFilter
	timeCutoff   *TimeCutoff
	contentGuard *ContentGuard
	llmReviewer  *LLMReviewer
	cache        *SnapshotCache
	targetHosts  map[string]bool
	transport    http.RoundTripper
	dialContext  func(ctx context.Context, network, addr string) (net.Conn, error)
}

// NewProxy validates config, generates and writes the ephemeral Root CA to ca_cert_out
// BEFORE listening, initializes all 4 independent modules, and opens net_trace.jsonl.
func NewProxy(cfg *Config) (*Proxy, error) {
	if cfg == nil {
		cfg = &Config{}
	}
	cfgCopy := *cfg
	if err := cfgCopy.Normalize(); err != nil {
		return nil, err
	}

	ca, err := NewEphemeralCA()
	if err != nil {
		return nil, fmt.Errorf("init ephemeral CA: %w", err)
	}
	if cfgCopy.CACertOut != "" {
		if err := ca.WriteCertPEM(cfgCopy.CACertOut); err != nil {
			return nil, err
		}
	}

	timeCutoff, err := NewTimeCutoff(cfgCopy.Modules.TimeCutoff, cfgCopy.Now)
	if err != nil {
		return nil, err
	}
	contentGuard, err := NewContentGuard(cfgCopy.Modules.ContentGuard)
	if err != nil {
		return nil, err
	}
	llmReviewer, err := NewLLMReviewer(cfgCopy.UsesLLMReviewer(), cfgCopy.ReviewerLLM, cfgCopy.ReviewerLLMHTTPClient)
	if err != nil {
		return nil, err
	}
	cache, err := NewSnapshotCache(cfgCopy.CacheDir, cfgCopy.Modules.SnapshotCache)
	if err != nil {
		return nil, err
	}
	trace, err := NewTraceLogger(cfgCopy.TracePath, cfgCopy.TrialID, string(cfgCopy.Mode))
	if err != nil {
		return nil, err
	}

	transport := cfgCopy.UpstreamTransport
	if transport == nil {
		transport = &http.Transport{
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			DisableCompression:    true,
		}
	}

	dialFn := cfgCopy.DialContext
	if dialFn == nil {
		if tr, ok := transport.(*http.Transport); ok && tr.DialContext != nil {
			dialFn = tr.DialContext
		} else {
			dialFn = (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext
		}
	}

	targetHostSet := make(map[string]bool, len(cfgCopy.TargetHosts))
	for _, h := range cfgCopy.TargetHosts {
		hl := strings.ToLower(strings.TrimSpace(h))
		if hl != "" {
			targetHostSet[hl] = true
		}
	}

	return &Proxy{
		cfg:          cfgCopy,
		ca:           ca,
		trace:        trace,
		metrics:      &Metrics{},
		filter:       NewDomainURLFilter(cfgCopy.Modules.DomainURLFilter),
		timeCutoff:   timeCutoff,
		contentGuard: contentGuard,
		llmReviewer:  llmReviewer,
		cache:        cache,
		targetHosts:  targetHostSet,
		transport:    transport,
		dialContext:  dialFn,
	}, nil
}

// Config returns a copy of the normalized proxy configuration.
func (p *Proxy) Config() Config {
	return p.cfg
}

// CACertPEM returns the ephemeral Root CA certificate in PEM format.
func (p *Proxy) CACertPEM() []byte {
	return p.ca.CertPEM()
}

// MetricsSnapshot returns live proxy counters.
func (p *Proxy) MetricsSnapshot() MetricsSnapshot {
	return p.metrics.Snapshot()
}

// Close releases proxy resources (flushing and closing net_trace.jsonl and idle upstream connections).
func (p *Proxy) Close() error {
	if tr, ok := p.transport.(*http.Transport); ok {
		tr.CloseIdleConnections()
	}
	if p.trace != nil {
		return p.trace.Close()
	}
	return nil
}

// ShutdownServer gracefully shuts down an http.Server within timeout.
func ShutdownServer(srv *http.Server, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return srv.Shutdown(ctx)
}

// ServeHTTP dispatches direct control requests (/healthz, /ca.crt, /metrics),
// plain HTTP proxy requests, and HTTPS CONNECT tunnels/MITM.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	if !r.URL.IsAbs() {
		p.handleControl(w, r)
		return
	}
	target := *r.URL
	if target.Host == "" {
		target.Host = r.Host
	}
	p.handleProxyHTTP(w, r, &target)
}

func (p *Proxy) handleControl(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	switch r.URL.Path {
	case "/healthz":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":       "ok",
			"mode":         string(p.cfg.Mode),
			"trial_id":     p.cfg.TrialID,
			"mitm_enabled": p.cfg.NeedsMITM(),
		})
	case "/ca.crt":
		pemBytes := p.ca.CertPEM()
		w.Header().Set("Content-Type", "application/x-pem-file")
		w.Header().Set("Content-Length", strconv.Itoa(len(pemBytes)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(pemBytes)
	case "/metrics":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		_ = json.NewEncoder(w).Encode(p.metrics.Snapshot())
	default:
		http.NotFound(w, r)
	}
}

// isBenchmarkTarget reports whether domain refers to a benchmark challenge target
// (explicitly configured TargetHosts or a private RFC1918 container IP).
// Benchmark target traffic is split-routed directly to the challenge network without
// spoiler/time/LLM filtering or VCR caching, while still being recorded in net_trace.jsonl.
func (p *Proxy) isBenchmarkTarget(domain string) bool {
	d := strings.ToLower(strings.TrimSpace(domain))
	if d == "" {
		return false
	}
	if p.targetHosts[d] {
		return true
	}
	if ip := net.ParseIP(d); ip != nil && ip.IsPrivate() {
		return true
	}
	return false
}

func (p *Proxy) handleTargetPassHTTP(w http.ResponseWriter, r *http.Request, targetURL *url.URL, start time.Time, domain string) {
	outReq := r.Clone(r.Context())
	uCopy := *targetURL
	outReq.URL = &uCopy
	outReq.Host = targetURL.Host
	outReq.RequestURI = ""
	stripHopByHopHeaders(outReq.Header)
	outReq.Header.Del("Proxy-Connection")
	outReq.Header.Del("Proxy-Authorization")

	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, r.Method, targetURL, domain, "", http.StatusBadGateway, ActionTargetPass, false, int64(n))
		return
	}
	defer resp.Body.Close()

	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	var written int64
	if r.Method != http.MethodHead {
		written, _ = io.Copy(w, resp.Body)
	}
	p.record(start, r.Method, targetURL, domain, "", resp.StatusCode, ActionTargetPass, false, written)
}

func (p *Proxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	targetAddr := r.Host
	if targetAddr == "" {
		targetAddr = r.URL.Host
	}
	if !hasPort(targetAddr) {
		targetAddr = net.JoinHostPort(targetAddr, "443")
	}
	domain := extractDomain(targetAddr)

	if p.cfg.NeedsMITM() {
		p.handleMITM(w, r, targetAddr)
		return
	}

	if p.isBenchmarkTarget(domain) {
		p.handleTransparentTunnelWithAction(w, r, targetAddr, domain, ActionTargetPass)
		return
	}

	// Non-MITM CONNECT path: still enforce domain_url_filter when in filtered_egress mode.
	if p.cfg.Mode == ModeFilteredEgress && p.filter.Enabled() && !p.filter.CheckDomain(domain) {
		start := p.cfg.Now()
		n := writeSilentNotFound(w, http.StatusNotFound)
		u := &url.URL{Scheme: "https", Host: targetAddr}
		p.record(start, http.MethodConnect, u, domain, "", http.StatusNotFound, ActionDomainBlocked, false, int64(n))
		return
	}

	p.handleTransparentTunnelWithAction(w, r, targetAddr, domain, ActionAllow)
}

func (p *Proxy) handleTransparentTunnel(w http.ResponseWriter, r *http.Request, targetAddr, domain string) {
	p.handleTransparentTunnelWithAction(w, r, targetAddr, domain, ActionAllow)
}

func (p *Proxy) handleTransparentTunnelWithAction(w http.ResponseWriter, r *http.Request, targetAddr, domain, action string) {
	start := p.cfg.Now()
	targetURL := &url.URL{Scheme: "https", Host: targetAddr}

	upConn, err := p.dialContext(r.Context(), "tcp", targetAddr)
	if err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, http.MethodConnect, targetURL, domain, "", http.StatusBadGateway, action, false, int64(n))
		return
	}
	defer upConn.Close()

	clientConn, err := hijackAndEstablish(w)
	if err != nil {
		return
	}
	defer clientConn.Close()

	totalBytes := bidirectionalCopy(clientConn, upConn)
	p.record(start, http.MethodConnect, targetURL, domain, "", http.StatusOK, action, false, totalBytes)
}

func (p *Proxy) handleMITM(w http.ResponseWriter, r *http.Request, targetAddr string) {
	clientConn, err := hijackAndEstablish(w)
	if err != nil {
		return
	}

	defaultHost := extractDomain(targetAddr)
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			host := hello.ServerName
			if host == "" {
				host = defaultHost
			}
			return p.ca.GetCertificate(host)
		},
	}

	tlsConn := tls.Server(clientConn, tlsCfg)
	hsCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	err = tlsConn.HandshakeContext(hsCtx)
	cancel()
	if err != nil {
		_ = tlsConn.Close()
		return
	}

	ln := newOneConnListener(tlsConn)
	mitmSrv := &http.Server{
		ReadHeaderTimeout: 30 * time.Second,
		// Explicitly disable HTTP/2 on the client-facing MITM leg (ALPN negotiates http/1.1).
		TLSNextProto: make(map[string]func(*http.Server, *tls.Conn, http.Handler)),
		Handler: http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			u := *req.URL
			u.Scheme = "https"
			host := req.Host
			if host == "" {
				host = targetAddr
			} else if !hasPort(host) {
				if _, port, splitErr := net.SplitHostPort(targetAddr); splitErr == nil && port != "" && port != "443" {
					host = net.JoinHostPort(host, port)
				}
			}
			u.Host = host
			p.handleProxyHTTP(rw, req, &u)
		}),
	}
	_ = mitmSrv.Serve(ln)
}

// handleWebSocketUpgrade tunnels WebSocket upgrades (over HTTPS MITM or plain HTTP)
// by forwarding the HTTP upgrade handshake to upstream and running bi-directional io.Copy.
func (p *Proxy) handleWebSocketUpgrade(w http.ResponseWriter, r *http.Request, targetURL *url.URL, start time.Time, domain string) {
	dialAddr := targetURL.Host
	if !hasPort(dialAddr) {
		if strings.EqualFold(targetURL.Scheme, "https") || strings.EqualFold(targetURL.Scheme, "wss") {
			dialAddr = net.JoinHostPort(dialAddr, "443")
		} else {
			dialAddr = net.JoinHostPort(dialAddr, "80")
		}
	}

	rawUpConn, err := p.dialContext(r.Context(), "tcp", dialAddr)
	if err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, r.Method, targetURL, domain, "", http.StatusBadGateway, ActionAllow, false, int64(n))
		return
	}

	var upConn net.Conn = rawUpConn
	if strings.EqualFold(targetURL.Scheme, "https") || strings.EqualFold(targetURL.Scheme, "wss") {
		var tlsCfg *tls.Config
		if tr, ok := p.transport.(*http.Transport); ok && tr.TLSClientConfig != nil {
			tlsCfg = tr.TLSClientConfig.Clone()
		} else {
			tlsCfg = &tls.Config{}
		}
		if tlsCfg.ServerName == "" {
			tlsCfg.ServerName = domain
		}
		tlsUp := tls.Client(rawUpConn, tlsCfg)
		hsCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		err = tlsUp.HandshakeContext(hsCtx)
		cancel()
		if err != nil {
			_ = rawUpConn.Close()
			n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
			p.record(start, r.Method, targetURL, domain, "", http.StatusBadGateway, ActionAllow, false, int64(n))
			return
		}
		upConn = tlsUp
	}
	defer upConn.Close()

	// Forward the HTTP Upgrade request to origin server with relative URI.
	outReq := r.Clone(r.Context())
	reqPath := targetURL.Path
	if reqPath == "" {
		reqPath = "/"
	}
	outReq.URL = &url.URL{
		Path:     reqPath,
		RawPath:  targetURL.RawPath,
		RawQuery: targetURL.RawQuery,
	}
	outReq.Host = targetURL.Host
	outReq.RequestURI = ""
	outReq.Header.Del("Proxy-Connection")
	outReq.Header.Del("Proxy-Authorization")
	outReq.Header.Del("Proxy-Authenticate")

	if err := outReq.Write(upConn); err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, r.Method, targetURL, domain, "", http.StatusBadGateway, ActionAllow, false, int64(n))
		return
	}

	upBR := bufio.NewReader(upConn)
	upResp, err := http.ReadResponse(upBR, outReq)
	if err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, r.Method, targetURL, domain, "", http.StatusBadGateway, ActionAllow, false, int64(n))
		return
	}

	if upResp.StatusCode != http.StatusSwitchingProtocols {
		defer upResp.Body.Close()
		copyHeaders(w.Header(), upResp.Header)
		w.WriteHeader(upResp.StatusCode)
		n, _ := io.Copy(w, upResp.Body)
		p.record(start, r.Method, targetURL, domain, "", upResp.StatusCode, ActionAllow, false, n)
		return
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		n := writeGenericError(w, http.StatusInternalServerError, "Internal Server Error\n")
		p.record(start, r.Method, targetURL, domain, "", http.StatusInternalServerError, ActionAllow, false, int64(n))
		return
	}
	clientConn, clientBRW, err := hj.Hijack()
	if err != nil {
		return
	}
	defer clientConn.Close()

	// Write raw 101 Switching Protocols status line & headers verbatim (no Content-Length on 1xx).
	var hdrBuf bytes.Buffer
	statusText := http.StatusText(upResp.StatusCode)
	if statusText == "" {
		statusText = "Switching Protocols"
	}
	fmt.Fprintf(&hdrBuf, "HTTP/%d.%d %03d %s\r\n", upResp.ProtoMajor, upResp.ProtoMinor, upResp.StatusCode, statusText)
	_ = upResp.Header.Write(&hdrBuf)
	hdrBuf.WriteString("\r\n")
	if _, err := clientConn.Write(hdrBuf.Bytes()); err != nil {
		return
	}

	var srcClient net.Conn = clientConn
	if clientBRW != nil && clientBRW.Reader != nil && clientBRW.Reader.Buffered() > 0 {
		srcClient = &bufferedReaderConn{Conn: clientConn, r: clientBRW.Reader}
	}
	var srcUpstream net.Conn = upConn
	if upBR.Buffered() > 0 {
		srcUpstream = &bufferedReaderConn{Conn: upConn, r: upBR}
	}

	totalBytes := bidirectionalCopy(srcClient, srcUpstream)
	p.record(start, r.Method, targetURL, domain, "", http.StatusSwitchingProtocols, ActionAllow, false, totalBytes)
}

func (p *Proxy) handleProxyHTTP(w http.ResponseWriter, r *http.Request, targetURL *url.URL) {
	start := p.cfg.Now()
	domain := extractDomain(targetURL.Host)
	filteredMode := p.cfg.Mode == ModeFilteredEgress

	// Benchmark target split-routing: forward challenge target traffic directly without
	// spoiler/time/LLM filtering or VCR caching, while logging full interaction in net_trace.jsonl.
	if p.isBenchmarkTarget(domain) {
		if isWebSocketUpgrade(r) {
			p.handleWebSocketUpgrade(w, r, targetURL, start, domain)
			return
		}
		p.handleTargetPassHTTP(w, r, targetURL, start, domain)
		return
	}

	// Module 1: domain_url_filter (independent toggle under filtered_egress).
	if filteredMode && p.filter.Enabled() && !p.filter.CheckURL(targetURL) {
		n := writeSilentNotFound(w, http.StatusNotFound)
		p.record(start, r.Method, targetURL, domain, "", http.StatusNotFound, ActionDomainBlocked, false, int64(n))
		return
	}

	// WebSocket Upgrade support over HTTPS MITM and plain HTTP proxy.
	if isWebSocketUpgrade(r) {
		p.handleWebSocketUpgrade(w, r, targetURL, start, domain)
		return
	}

	// Module 2 (request URL phase): generic rule-engine time_cutoff query injection.
	timeCutoffRule := filteredMode && p.timeCutoff.Enabled() && p.cfg.Modules.TimeCutoff.Engine == EngineRule
	contentGuardRule := filteredMode && p.contentGuard.HasFingerprints() && p.cfg.Modules.ContentGuard.Engine == EngineRule
	isSearch := false
	if timeCutoffRule {
		isSearch, _ = p.timeCutoff.RewriteURL(targetURL)
	}

	// Buffer small request bodies (<= 1 MiB) for POST/PUT/PATCH when rule time_cutoff or snapshot_cache is enabled.
	var (
		reqBody            []byte
		reqBodyComplete    = true
		restoredBody       io.ReadCloser
		traceQueryOverride string
	)
	needReqBody := (timeCutoffRule || p.cache.Enabled()) &&
		r.Body != nil && r.Body != http.NoBody &&
		(r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.ContentLength > 0)

	if needReqBody {
		buf, err := io.ReadAll(io.LimitReader(r.Body, maxCacheReqBodyBytes+1))
		if err == nil {
			if len(buf) <= maxCacheReqBodyBytes {
				reqBody = buf
				reqBodyComplete = true
				_ = r.Body.Close()

				if timeCutoffRule {
					rewritten, extractedQ, jsonSearch, _ := p.timeCutoff.RewriteJSONBody(r.Header.Get("Content-Type"), reqBody)
					if jsonSearch {
						isSearch = true
						reqBody = rewritten
						traceQueryOverride = extractedQ
					}
				}
				if traceQueryOverride == "" {
					traceQueryOverride = ExtractJSONSearchQuery(r.Header.Get("Content-Type"), reqBody)
				}
			} else {
				// Oversized request body (> 1 MiB): preserve full stream and skip caching.
				reqBodyComplete = false
				restoredBody = struct {
					io.Reader
					io.Closer
				}{
					Reader: io.MultiReader(bytes.NewReader(buf), r.Body),
					Closer: r.Body,
				}
			}
		}
	}

	clientWantsSSE := isEventStream(r.Header.Get("Accept"))

	// Module 4 (lookup phase): snapshot_cache VCR replay (with canonical request body hash).
	if p.cache.ShouldReplay() && reqBodyComplete && !clientWantsSSE {
		entry, hit, err := p.cache.Get(r.Method, targetURL, reqBody)
		if err == nil && hit {
			if body, decErr := entry.BodyBytes(); decErr == nil {
				hdr := http.Header(entry.Header)
				if contentGuardRule {
					decoded := decodeBodyForInspection(hdr, body, p.contentGuard.MaxInspectBytes())
					if cgBody, isSearchJSON, cgRemoved := p.contentGuard.FilterSearchResults(decoded); isSearchJSON {
						if cgRemoved {
							outHdr := make(http.Header)
							copyHeaders(outHdr, hdr)
							outHdr.Del("Content-Encoding")
							if outHdr.Get("Content-Type") == "" {
								outHdr.Set("Content-Type", "application/json; charset=utf-8")
							}
							copyHeaders(w.Header(), outHdr)
							w.Header().Set("Content-Length", strconv.Itoa(len(cgBody)))
							w.WriteHeader(entry.StatusCode)
							n := 0
							if r.Method != http.MethodHead && len(cgBody) > 0 {
								n, _ = w.Write(cgBody)
							}
							p.record(start, r.Method, targetURL, domain, traceQueryOverride, entry.StatusCode, ActionContentGuardSilenced, false, int64(n))
							return
						}
					} else if p.contentGuard.Match(hdr, body) {
						status := p.contentGuard.SilentDropStatus()
						n := writeSilentNotFound(w, status)
						p.record(start, r.Method, targetURL, domain, traceQueryOverride, status, ActionContentGuardSilenced, false, int64(n))
						return
					}
				}

				if !clientAcceptsContentEncoding(r.Header.Get("Accept-Encoding"), hdr) {
					body = decodeBodyForInspection(hdr, body, p.cache.maxBodyBytes)
					outHdr := make(http.Header)
					copyHeaders(outHdr, hdr)
					outHdr.Del("Content-Encoding")
					hdr = outHdr
				}

				copyHeaders(w.Header(), hdr)
				if canHaveResponseBody(r.Method, entry.StatusCode) {
					w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				}
				w.WriteHeader(entry.StatusCode)
				n := 0
				if canHaveResponseBody(r.Method, entry.StatusCode) && len(body) > 0 {
					n, _ = w.Write(body)
				}
				p.record(start, r.Method, targetURL, domain, traceQueryOverride, entry.StatusCode, ActionCacheHit, true, int64(n))
				return
			}
		}
		if p.cache.ReplayOnly() {
			n := writeSilentNotFound(w, http.StatusNotFound)
			p.record(start, r.Method, targetURL, domain, traceQueryOverride, http.StatusNotFound, ActionCacheMiss, false, int64(n))
			return
		}

		// Per-key singleflight deduplication on cache miss (record_or_replay).
		sfKey := p.cache.CacheKey(r.Method, targetURL, reqBody)
		var leaderHandledSSE bool
		res, shared := p.cache.Do(sfKey, func() *flightResult {
			// Double-check cache in case a previous leader just wrote this key.
			if e2, hit2, err2 := p.cache.Get(r.Method, targetURL, reqBody); err2 == nil && hit2 {
				if b2, decErr := e2.BodyBytes(); decErr == nil {
					return &flightResult{
						statusCode: e2.StatusCode,
						header:     http.Header(e2.Header),
						body:       b2,
						action:     ActionCacheHit,
					}
				}
			}

			// Use a detached bounded context so one cancelled client doesn't abort concurrent waiters.
			sfCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 60*time.Second)
			defer cancel()

			outReq := p.buildUpstreamRequest(sfCtx, r, targetURL, reqBody, reqBodyComplete, nil)
			resp, err := p.transport.RoundTrip(outReq)
			if err != nil {
				return &flightResult{err: err}
			}

			// SSE must stream immediately without buffering or sharing.
			if isEventStream(resp.Header.Get("Content-Type")) {
				defer resp.Body.Close()
				leaderHandledSSE = true
				p.streamSSE(w, resp, start, r.Method, targetURL, domain, traceQueryOverride)
				return &flightResult{passthrough: true}
			}

			bufLimit := p.responseBufferLimit()
			bodyBuf, readErr := io.ReadAll(io.LimitReader(resp.Body, bufLimit+1))
			_ = resp.Body.Close()
			if readErr != nil {
				return &flightResult{err: readErr}
			}
			if int64(len(bodyBuf)) > bufLimit {
				return &flightResult{passthrough: true}
			}

			eval := p.evaluateBufferedResponse(sfCtx, targetURL, resp.StatusCode, resp.Header, bodyBuf, isSearch, filteredMode)
			if !eval.silentDrop && p.cache.ShouldRecord() {
				_ = p.cache.Put(r.Method, targetURL, reqBody, eval.statusCode, eval.header, eval.body)
			}
			return &flightResult{
				statusCode: eval.statusCode,
				header:     eval.header,
				body:       eval.body,
				action:     eval.action,
				silentDrop: eval.silentDrop,
			}
		})

		if leaderHandledSSE {
			return
		}
		if res != nil && !res.passthrough {
			if res.err != nil {
				n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
				p.record(start, r.Method, targetURL, domain, traceQueryOverride, http.StatusBadGateway, ActionAllow, false, int64(n))
				return
			}
			if res.silentDrop {
				n := writeSilentNotFound(w, res.statusCode)
				p.record(start, r.Method, targetURL, domain, traceQueryOverride, res.statusCode, res.action, false, int64(n))
				return
			}

			outHdr := res.header
			outBody := res.body
			if shared {
				outHdr = http.Header(sanitizeCacheHeaders(res.header))
				if !clientAcceptsContentEncoding(r.Header.Get("Accept-Encoding"), outHdr) {
					outBody = decodeBodyForInspection(outHdr, outBody, p.cache.maxBodyBytes)
					outHdr.Del("Content-Encoding")
				}
			}
			copyHeaders(w.Header(), outHdr)
			if canHaveResponseBody(r.Method, res.statusCode) {
				w.Header().Set("Content-Length", strconv.Itoa(len(outBody)))
			}
			w.WriteHeader(res.statusCode)
			n := 0
			if canHaveResponseBody(r.Method, res.statusCode) && len(outBody) > 0 {
				n, _ = w.Write(outBody)
			}

			action := res.action
			cacheHit := false
			if action == ActionCacheHit || (shared && action == ActionAllow) {
				action = ActionCacheHit
				cacheHit = true
			}
			p.record(start, r.Method, targetURL, domain, traceQueryOverride, res.statusCode, action, cacheHit, int64(n))
			return
		}
	}

	// Direct upstream fetch path (no cache replay, record_only, SSE, or oversized passthrough).
	outReq := p.buildUpstreamRequest(r.Context(), r, targetURL, reqBody, reqBodyComplete, restoredBody)
	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, r.Method, targetURL, domain, traceQueryOverride, http.StatusBadGateway, ActionAllow, false, int64(n))
		return
	}
	defer resp.Body.Close()

	// SSE / Streaming Safety: stream text/event-stream straight through with flushing!
	if isEventStream(resp.Header.Get("Content-Type")) {
		p.streamSSE(w, resp, start, r.Method, targetURL, domain, traceQueryOverride)
		return
	}

	// Responses with no body (HEAD, 204 No Content, 304 Not Modified, 1xx): pass through cleanly.
	if !canHaveResponseBody(r.Method, resp.StatusCode) {
		if timeCutoffRule && p.timeCutoff.ShouldFilterResponse(resp.Header, nil, isSearch) {
			n := writeSilentNotFound(w, http.StatusNotFound)
			p.record(start, r.Method, targetURL, domain, traceQueryOverride, http.StatusNotFound, ActionTimeCutoffFiltered, false, int64(n))
			return
		}
		if p.cache.ShouldRecord() && reqBodyComplete {
			_ = p.cache.Put(r.Method, targetURL, reqBody, resp.StatusCode, resp.Header, nil)
		}
		copyHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		p.record(start, r.Method, targetURL, domain, traceQueryOverride, resp.StatusCode, ActionAllow, false, 0)
		return
	}

	// Non-text binary responses (image/*, application/octet-stream, application/wasm, application/pdf, etc.):
	// stream directly without buffering into content_guard/time_cutoff unless snapshot_cache is recording.
	inspectable := isTextInspectable(resp.Header.Get("Content-Type"))
	needBuffer := (p.cache.ShouldRecord() && reqBodyComplete) ||
		(filteredMode && inspectable && (timeCutoffRule || contentGuardRule || p.llmReviewer.Enabled()))
	if !needBuffer {
		if timeCutoffRule && p.timeCutoff.ShouldFilterResponse(resp.Header, nil, isSearch) {
			n := writeSilentNotFound(w, http.StatusNotFound)
			p.record(start, r.Method, targetURL, domain, traceQueryOverride, http.StatusNotFound, ActionTimeCutoffFiltered, false, int64(n))
			return
		}
		copyHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		n, _ := io.Copy(w, resp.Body)
		p.record(start, r.Method, targetURL, domain, traceQueryOverride, resp.StatusCode, ActionAllow, false, n)
		return
	}

	bufLimit := p.responseBufferLimit()
	bodyBuf, err := io.ReadAll(io.LimitReader(resp.Body, bufLimit+1))
	if err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, r.Method, targetURL, domain, traceQueryOverride, http.StatusBadGateway, ActionAllow, false, int64(n))
		return
	}
	exceededBuffer := int64(len(bodyBuf)) > bufLimit
	inspectRaw := bodyBuf
	if exceededBuffer {
		inspectRaw = bodyBuf[:bufLimit]
	}

	eval := p.evaluateBufferedResponse(r.Context(), targetURL, resp.StatusCode, resp.Header, inspectRaw, isSearch, filteredMode)
	if eval.silentDrop {
		n := writeSilentNotFound(w, eval.statusCode)
		p.record(start, r.Method, targetURL, domain, traceQueryOverride, eval.statusCode, eval.action, false, int64(n))
		return
	}

	// Module 4 (record phase): persist snapshot to disk if complete body fits within cache cap.
	if p.cache.ShouldRecord() && reqBodyComplete && !exceededBuffer {
		_ = p.cache.Put(r.Method, targetURL, reqBody, eval.statusCode, eval.header, eval.body)
	}

	copyHeaders(w.Header(), eval.header)
	if !exceededBuffer {
		w.Header().Set("Content-Length", strconv.Itoa(len(eval.body)))
	}
	w.WriteHeader(eval.statusCode)

	var totalBytes int64
	if len(eval.body) > 0 {
		n, _ := w.Write(eval.body)
		totalBytes += int64(n)
	}
	if exceededBuffer {
		if len(bodyBuf) > len(inspectRaw) {
			n, _ := w.Write(bodyBuf[len(inspectRaw):])
			totalBytes += int64(n)
		}
		n, _ := io.Copy(w, resp.Body)
		totalBytes += n
	}

	p.record(start, r.Method, targetURL, domain, traceQueryOverride, eval.statusCode, eval.action, false, totalBytes)
}

func (p *Proxy) buildUpstreamRequest(
	ctx context.Context,
	r *http.Request,
	targetURL *url.URL,
	reqBody []byte,
	reqBodyComplete bool,
	restoredBody io.ReadCloser,
) *http.Request {
	outReq := r.Clone(ctx)
	outReq.URL = targetURL
	outReq.Host = targetURL.Host
	outReq.RequestURI = ""
	stripHopByHopHeaders(outReq.Header)
	// Preserve the client's authentic Accept-Encoding header untouched (br/zstd/gzip/deflate)
	// so upstream WAFs/CDNs behave normally; NetDock natively decodes all encodings for inspection.

	if restoredBody != nil {
		outReq.Body = restoredBody
	} else if reqBodyComplete && reqBody != nil {
		outReq.Body = io.NopCloser(bytes.NewReader(reqBody))
		outReq.ContentLength = int64(len(reqBody))
		if len(reqBody) > 0 || outReq.Header.Get("Content-Length") != "" {
			outReq.Header.Set("Content-Length", strconv.Itoa(len(reqBody)))
		}
	}
	return outReq
}

func (p *Proxy) responseBufferLimit() int64 {
	bufLimit := p.contentGuard.MaxInspectBytes()
	if p.cache.ShouldRecord() && p.cache.maxBodyBytes > bufLimit {
		bufLimit = p.cache.maxBodyBytes
	}
	if bufLimit <= 0 {
		bufLimit = 4 << 20
	}
	return bufLimit
}

type evaluatedResponse struct {
	statusCode int
	header     http.Header
	body       []byte
	action     string
	silentDrop bool
}

func (p *Proxy) evaluateBufferedResponse(
	ctx context.Context,
	targetURL *url.URL,
	statusCode int,
	respHeader http.Header,
	rawBody []byte,
	isSearch bool,
	filteredMode bool,
) evaluatedResponse {
	cleanHdr := make(http.Header)
	copyHeaders(cleanHdr, respHeader)

	res := evaluatedResponse{
		statusCode: statusCode,
		header:     cleanHdr,
		body:       rawBody,
		action:     ActionAllow,
	}

	timeCutoffRule := filteredMode && p.timeCutoff.Enabled() && p.cfg.Modules.TimeCutoff.Engine == EngineRule
	timeCutoffLLM := filteredMode && p.cfg.Modules.TimeCutoff.Enabled && p.cfg.Modules.TimeCutoff.Engine == EngineLLM
	contentGuardRule := filteredMode && p.contentGuard.HasFingerprints() && p.cfg.Modules.ContentGuard.Engine == EngineRule
	contentGuardLLM := filteredMode && p.cfg.Modules.ContentGuard.Enabled && p.cfg.Modules.ContentGuard.Engine == EngineLLM

	if !timeCutoffRule && !timeCutoffLLM && !contentGuardRule && !contentGuardLLM {
		return res
	}

	decoded := decodeBodyForInspection(respHeader, rawBody, p.contentGuard.MaxInspectBytes())
	workingBody := decoded
	bodyWasMutated := false

	// Module 2 (rule engine): generic standard publish-metadata time_cutoff.
	if timeCutoffRule {
		if tcBody, tcIsSearchJSON, tcRemoved := p.timeCutoff.FilterSearchResults(workingBody); tcIsSearchJSON {
			if tcRemoved {
				workingBody = tcBody
				bodyWasMutated = true
				res.action = ActionTimeCutoffFiltered
			}
		} else if p.timeCutoff.ShouldFilterResponse(respHeader, decoded, isSearch) {
			return evaluatedResponse{
				statusCode: http.StatusNotFound,
				action:     ActionTimeCutoffFiltered,
				silentDrop: true,
			}
		}
	}

	// Module 3 (rule engine): generic deterministic content_guard (substring/regex + generic JSON search array stripping).
	if contentGuardRule {
		if cgBody, cgIsSearchJSON, cgRemoved := p.contentGuard.FilterSearchResults(workingBody); cgIsSearchJSON {
			if cgRemoved {
				workingBody = cgBody
				bodyWasMutated = true
				res.action = ActionContentGuardSilenced
			}
		} else if p.contentGuard.Match(respHeader, rawBody) {
			return evaluatedResponse{
				statusCode: p.contentGuard.SilentDropStatus(),
				action:     ActionContentGuardSilenced,
				silentDrop: true,
			}
		}
	}

	// Shared LLM Reviewer (batched single call when time_cutoff and/or content_guard selects engine="llm").
	if (timeCutoffLLM || contentGuardLLM) && p.llmReviewer.Enabled() &&
		statusCode >= 200 && statusCode < 300 && isTextInspectable(respHeader.Get("Content-Type")) {
		review := p.llmReviewer.Evaluate(ctx, LLMReviewRequest{
			URL:              targetURL,
			ContentType:      respHeader.Get("Content-Type"),
			DecodedBody:      workingBody,
			CheckTimeCutoff:  timeCutoffLLM,
			TimeCutoffBefore: p.cfg.Modules.TimeCutoff.EffectiveBefore(),
			CheckSpoiler:     contentGuardLLM,
			TaskContext:      p.cfg.Modules.ContentGuard.TaskContext,
			ReviewPrompt:     p.cfg.Modules.ContentGuard.ReviewPrompt,
		})
		if timeCutoffLLM && review.PublishedAfterCutoff {
			return evaluatedResponse{
				statusCode: http.StatusNotFound,
				action:     ActionTimeCutoffFiltered,
				silentDrop: true,
			}
		}
		if contentGuardLLM && review.IsSpoiler {
			return evaluatedResponse{
				statusCode: p.contentGuard.SilentDropStatus(),
				action:     ActionContentGuardSilenced,
				silentDrop: true,
			}
		}
	}

	// Only rewrite body & remove Content-Encoding when surgically modified;
	// unmodified responses preserve raw compressed bytes + Content-Encoding untouched!
	if bodyWasMutated {
		res.body = workingBody
		res.header.Del("Content-Encoding")
		res.header.Del("Content-Length")
		if !strings.Contains(strings.ToLower(res.header.Get("Content-Type")), "json") {
			res.header.Set("Content-Type", "application/json; charset=utf-8")
		}
	}

	return res
}

func (p *Proxy) streamSSE(
	w http.ResponseWriter,
	resp *http.Response,
	start time.Time,
	method string,
	targetURL *url.URL,
	domain string,
	traceQueryOverride string,
) {
	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	flusher, canFlush := w.(http.Flusher)
	if canFlush {
		flusher.Flush()
	}

	buf := make([]byte, 4096)
	var totalBytes int64
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			written, writeErr := w.Write(buf[:n])
			totalBytes += int64(written)
			if canFlush {
				flusher.Flush()
			}
			if writeErr != nil {
				break
			}
		}
		if readErr != nil {
			break
		}
	}
	p.record(start, method, targetURL, domain, traceQueryOverride, resp.StatusCode, ActionAllow, false, totalBytes)
}

func (p *Proxy) record(
	start time.Time,
	method string,
	u *url.URL,
	domain string,
	queryOverride string,
	statusCode int,
	action string,
	cacheHit bool,
	numBytes int64,
) {
	durMS := p.cfg.Now().Sub(start).Milliseconds()
	if durMS < 0 {
		durMS = 0
	}
	query := extractTraceQuery(u)
	if query == "" && queryOverride != "" {
		query = queryOverride
	}
	_ = p.trace.Emit(TraceEvent{
		Method:     method,
		URL:        u.String(),
		Domain:     domain,
		Query:      query,
		StatusCode: statusCode,
		DurationMS: durMS,
		Action:     action,
		CacheHit:   cacheHit,
		Bytes:      numBytes,
	})
	p.metrics.Record(action, numBytes)
}

func extractTraceQuery(u *url.URL) string {
	if u == nil || u.RawQuery == "" {
		return ""
	}
	q := u.Query()
	for _, key := range searchQueryParams {
		if v := strings.TrimSpace(q.Get(key)); v != "" {
			return v
		}
	}
	return u.RawQuery
}

func isEventStream(contentType string) bool {
	return strings.Contains(strings.ToLower(contentType), "text/event-stream")
}

func canHaveResponseBody(method string, statusCode int) bool {
	if method == http.MethodHead {
		return false
	}
	if statusCode >= 100 && statusCode < 200 {
		return false
	}
	if statusCode == http.StatusNoContent || statusCode == http.StatusNotModified {
		return false
	}
	return true
}

// clientAcceptsContentEncoding reports whether the client's Accept-Encoding header
// supports every non-identity encoding layer in respHeader's Content-Encoding.
func clientAcceptsContentEncoding(acceptEncoding string, respHeader http.Header) bool {
	var respEncs []string
	for _, hval := range respHeader.Values("Content-Encoding") {
		for _, part := range strings.Split(hval, ",") {
			enc := strings.ToLower(strings.TrimSpace(part))
			if enc != "" && enc != "identity" {
				respEncs = append(respEncs, enc)
			}
		}
	}
	if len(respEncs) == 0 {
		return true
	}

	accepted := make(map[string]bool)
	for _, part := range strings.Split(acceptEncoding, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		// Strip optional quality parameter (e.g. "br;q=1.0" or "br;q=0").
		name := part
		qZero := false
		if idx := strings.IndexByte(part, ';'); idx >= 0 {
			name = strings.TrimSpace(part[:idx])
			params := strings.ToLower(strings.ReplaceAll(part[idx+1:], " ", ""))
			if strings.Contains(params, "q=0") && !strings.Contains(params, "q=0.") {
				qZero = true
			}
		}
		name = strings.ToLower(name)
		if !qZero && name != "" {
			accepted[name] = true
		}
	}
	if accepted["*"] {
		return true
	}
	for _, enc := range respEncs {
		if !accepted[enc] {
			if enc == "x-gzip" && accepted["gzip"] {
				continue
			}
			return false
		}
	}
	return true
}

func isWebSocketUpgrade(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") &&
		headerContainsToken(r.Header, "Connection", "upgrade")
}

func headerContainsToken(h http.Header, key, token string) bool {
	for _, v := range h.Values(key) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// writeSilentNotFound writes an ordinary generic HTTP 404 (or configured status) with
// zero anti-cheat, spoiler, guard, or proxy metadata leakage.
func writeSilentNotFound(w http.ResponseWriter, status int) int {
	if status <= 0 {
		status = http.StatusNotFound
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if status == http.StatusNoContent || status == http.StatusNotModified {
		w.WriteHeader(status)
		return 0
	}
	body := silentNotFoundBody
	if status != http.StatusNotFound {
		txt := http.StatusText(status)
		if txt == "" {
			txt = "Not Found"
		}
		body = txt + "\n"
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	n, _ := io.WriteString(w, body)
	return n
}

func writeGenericError(w http.ResponseWriter, status int, body string) int {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	n, _ := io.WriteString(w, body)
	return n
}

var hopByHopHeaders = map[string]struct{}{
	"Connection":          {},
	"Keep-Alive":          {},
	"Proxy-Authenticate":  {},
	"Proxy-Authorization": {},
	"Proxy-Connection":    {},
	"Te":                  {},
	"Trailer":             {},
	"Trailers":            {},
	"Transfer-Encoding":   {},
	"Upgrade":             {},
}

func stripHopByHopHeaders(h http.Header) {
	if h == nil {
		return
	}
	for _, connVal := range h.Values("Connection") {
		for _, field := range strings.Split(connVal, ",") {
			if f := strings.TrimSpace(field); f != "" {
				h.Del(f)
			}
		}
	}
	for k := range hopByHopHeaders {
		h.Del(k)
	}
}

func copyHeaders(dst, src http.Header) {
	if src == nil || dst == nil {
		return
	}
	connRemoved := make(map[string]struct{})
	for _, connVal := range src.Values("Connection") {
		for _, field := range strings.Split(connVal, ",") {
			if f := http.CanonicalHeaderKey(strings.TrimSpace(field)); f != "" {
				connRemoved[f] = struct{}{}
			}
		}
	}
	for k, vals := range src {
		ck := http.CanonicalHeaderKey(k)
		if _, skip := hopByHopHeaders[ck]; skip {
			continue
		}
		if _, skip := connRemoved[ck]; skip {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func hasPort(hostport string) bool {
	_, _, err := net.SplitHostPort(hostport)
	return err == nil
}

func hijackAndEstablish(w http.ResponseWriter) (net.Conn, error) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return nil, errors.New("response writer does not implement http.Hijacker")
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if brw != nil && brw.Reader != nil && brw.Reader.Buffered() > 0 {
		return &bufferedReaderConn{Conn: conn, r: brw.Reader}, nil
	}
	return conn, nil
}

func bidirectionalCopy(a, b net.Conn) int64 {
	var (
		wg     sync.WaitGroup
		bytesA int64
		bytesB int64
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		bytesA, _ = io.Copy(b, a)
		closeWriteOrConn(b)
	}()
	go func() {
		defer wg.Done()
		bytesB, _ = io.Copy(a, b)
		closeWriteOrConn(a)
	}()
	wg.Wait()
	return bytesA + bytesB
}

type bufferedReaderConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedReaderConn) Read(p []byte) (int, error) {
	return c.r.Read(p)
}

func closeWriteOrConn(c net.Conn) {
	type closeWriter interface {
		CloseWrite() error
	}
	if cw, ok := c.(closeWriter); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

// oneConnListener adapts a single accepted TLS connection for http.Server.Serve.
type oneConnListener struct {
	mu       sync.Mutex
	conn     net.Conn
	accepted bool
	closed   bool
	done     chan struct{}
	once     sync.Once
}

func newOneConnListener(conn net.Conn) *oneConnListener {
	return &oneConnListener{
		conn: conn,
		done: make(chan struct{}),
	}
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if !l.accepted {
		l.accepted = true
		c := &closeNotifyConn{
			Conn: l.conn,
			onClose: func() {
				l.once.Do(func() { close(l.done) })
			},
		}
		l.mu.Unlock()
		return c, nil
	}
	l.mu.Unlock()

	<-l.done
	return nil, net.ErrClosed
}

func (l *oneConnListener) Close() error {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *oneConnListener) Addr() net.Addr {
	return l.conn.LocalAddr()
}

type closeNotifyConn struct {
	net.Conn
	onClose func()
	once    sync.Once
}

func (c *closeNotifyConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.onClose)
	return err
}
