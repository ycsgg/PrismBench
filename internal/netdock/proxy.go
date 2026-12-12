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

const (
	silentNotFoundBody     = "404 page not found\n"
	maxInspectReqBodyBytes = 1 << 20 // 1 MiB
)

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
	targetHosts  map[string]bool
	transport       http.RoundTripper
	targetTransport http.RoundTripper
	dialContext     func(ctx context.Context, network, addr string) (net.Conn, error)
	targetDialCtx   func(ctx context.Context, network, addr string) (net.Conn, error)
}

// NewProxy validates config, generates and writes the ephemeral Root CA to ca_cert_out
// BEFORE listening, initializes all 3 independent modules, and opens net_trace.jsonl.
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
	trace, err := NewTraceLogger(cfgCopy.TracePath, cfgCopy.TrialID, string(cfgCopy.Mode))
	if err != nil {
		return nil, err
	}

	baseDialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	externalDial := makeSafeExternalDialContext(baseDialer.DialContext)
	if cfgCopy.AllowPrivateDestinations {
		externalDial = baseDialer.DialContext
	}

	transport := cfgCopy.UpstreamTransport
	targetTransport := cfgCopy.UpstreamTransport
	if transport == nil {
		transport = &http.Transport{
			DialContext:           externalDial,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			DisableCompression:    true,
		}
		targetTransport = &http.Transport{
			DialContext:           baseDialer.DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			DisableCompression:    true,
		}
	}

	dialFn := cfgCopy.DialContext
	targetDialFn := cfgCopy.DialContext
	if dialFn == nil {
		if cfgCopy.UpstreamTransport != nil {
			if tr, ok := transport.(*http.Transport); ok && tr.DialContext != nil {
				dialFn = tr.DialContext
				targetDialFn = tr.DialContext
			} else {
				dialFn = baseDialer.DialContext
				targetDialFn = baseDialer.DialContext
			}
		} else {
			dialFn = externalDial
			targetDialFn = baseDialer.DialContext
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
		cfg:             cfgCopy,
		ca:              ca,
		trace:           trace,
		metrics:         &Metrics{},
		filter:          NewDomainURLFilter(cfgCopy.Modules.DomainURLFilter),
		timeCutoff:      timeCutoff,
		contentGuard:    contentGuard,
		llmReviewer:     llmReviewer,
		targetHosts:     targetHostSet,
		transport:       transport,
		targetTransport: targetTransport,
		dialContext:     dialFn,
		targetDialCtx:   targetDialFn,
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
	if tr, ok := p.targetTransport.(*http.Transport); ok && p.targetTransport != p.transport {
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

// isBenchmarkTarget reports whether domain refers to an explicitly allowlisted
// benchmark challenge target configured in TargetHosts.
// Private RFC1918 IPs are intentionally NOT auto-allowed here so agents cannot pivot
// through netdock-proxy to host bridge gateways, control-plane ports, or other trials.
func (p *Proxy) isBenchmarkTarget(domain string) bool {
	d := strings.ToLower(strings.TrimSpace(domain))
	if d == "" {
		return false
	}
	return p.targetHosts[d]
}

// isBlockedInternalDestination reports whether domain refers to host-gateway, loopback,
// link-local, unspecified, or RFC1918 private addresses that must never be reached via
// external egress proxying.
func isBlockedInternalDestination(domain string) bool {
	d := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if d == "" {
		return true
	}
	if d == "localhost" || strings.HasSuffix(d, ".localhost") ||
		d == "host.docker.internal" || d == "gateway.docker.internal" {
		return true
	}
	if ip := net.ParseIP(d); ip != nil {
		return isDisallowedExternalIP(ip)
	}
	return false
}

func isDisallowedExternalIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified()
}

func makeSafeExternalDialContext(base func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("invalid dial address %q: %w", addr, err)
		}
		if isBlockedInternalDestination(host) {
			return nil, fmt.Errorf("blocked internal egress destination %q", host)
		}
		if ip := net.ParseIP(host); ip != nil {
			if isDisallowedExternalIP(ip) {
				return nil, fmt.Errorf("blocked private/internal IP %q", host)
			}
			return base(ctx, network, addr)
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		var allowed []net.IP
		for _, ipAddr := range ips {
			if isDisallowedExternalIP(ipAddr.IP) {
				return nil, fmt.Errorf("blocked resolved private/internal IP %s for %q", ipAddr.IP.String(), host)
			}
			allowed = append(allowed, ipAddr.IP)
		}
		if len(allowed) == 0 {
			return nil, fmt.Errorf("no valid external IP resolved for %q", host)
		}
		var lastErr error
		for _, ip := range allowed {
			conn, dialErr := base(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		return nil, lastErr
	}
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

	resp, err := p.targetTransport.RoundTrip(outReq)
	if err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, r.Method, targetURL, domain, "", http.StatusBadGateway, ActionTargetPass, int64(n), "")
		return
	}
	defer resp.Body.Close()

	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	var written int64
	if r.Method != http.MethodHead {
		written, _ = io.Copy(w, resp.Body)
	}
	p.record(start, r.Method, targetURL, domain, "", resp.StatusCode, ActionTargetPass, written, "")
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

	if p.isBenchmarkTarget(domain) {
		if p.cfg.NeedsMITM() {
			p.handleMITM(w, r, targetAddr)
			return
		}
		p.handleTransparentTunnelWithAction(w, r, targetAddr, domain, ActionTargetPass, true)
		return
	}

	if !p.cfg.AllowPrivateDestinations && isBlockedInternalDestination(domain) {
		start := p.cfg.Now()
		n := writeSilentNotFound(w, http.StatusNotFound)
		u := &url.URL{Scheme: "https", Host: targetAddr}
		p.record(start, http.MethodConnect, u, domain, "", http.StatusNotFound, ActionDomainBlocked, int64(n), "")
		return
	}

	if p.cfg.NeedsMITM() {
		p.handleMITM(w, r, targetAddr)
		return
	}

	// Non-MITM CONNECT path: still enforce domain_url_filter when in filtered_egress mode.
	if p.cfg.Mode == ModeFilteredEgress && p.filter.Enabled() && !p.filter.CheckDomain(domain) {
		start := p.cfg.Now()
		n := writeSilentNotFound(w, http.StatusNotFound)
		u := &url.URL{Scheme: "https", Host: targetAddr}
		p.record(start, http.MethodConnect, u, domain, "", http.StatusNotFound, ActionDomainBlocked, int64(n), "")
		return
	}

	p.handleTransparentTunnelWithAction(w, r, targetAddr, domain, ActionAllow, false)
}

func (p *Proxy) handleTransparentTunnel(w http.ResponseWriter, r *http.Request, targetAddr, domain string) {
	p.handleTransparentTunnelWithAction(w, r, targetAddr, domain, ActionAllow, false)
}

func (p *Proxy) handleTransparentTunnelWithAction(w http.ResponseWriter, r *http.Request, targetAddr, domain, action string, useTargetDial bool) {
	start := p.cfg.Now()
	targetURL := &url.URL{Scheme: "https", Host: targetAddr}

	dial := p.dialContext
	if useTargetDial && p.targetDialCtx != nil {
		dial = p.targetDialCtx
	}
	upConn, err := dial(r.Context(), "tcp", targetAddr)
	if err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, http.MethodConnect, targetURL, domain, "", http.StatusBadGateway, action, int64(n), "")
		return
	}
	defer upConn.Close()

	clientConn, err := hijackAndEstablish(w)
	if err != nil {
		return
	}
	defer clientConn.Close()

	totalBytes := bidirectionalCopy(clientConn, upConn)
	p.record(start, http.MethodConnect, targetURL, domain, "", http.StatusOK, action, totalBytes, "")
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
func (p *Proxy) handleWebSocketUpgrade(w http.ResponseWriter, r *http.Request, targetURL *url.URL, start time.Time, domain string, useTargetDial bool) {
	dialAddr := targetURL.Host
	if !hasPort(dialAddr) {
		if strings.EqualFold(targetURL.Scheme, "https") || strings.EqualFold(targetURL.Scheme, "wss") {
			dialAddr = net.JoinHostPort(dialAddr, "443")
		} else {
			dialAddr = net.JoinHostPort(dialAddr, "80")
		}
	}

	dial := p.dialContext
	if useTargetDial && p.targetDialCtx != nil {
		dial = p.targetDialCtx
	}
	rawUpConn, err := dial(r.Context(), "tcp", dialAddr)
	if err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, r.Method, targetURL, domain, "", http.StatusBadGateway, ActionAllow, int64(n), "")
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
			p.record(start, r.Method, targetURL, domain, "", http.StatusBadGateway, ActionAllow, int64(n), "")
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
		p.record(start, r.Method, targetURL, domain, "", http.StatusBadGateway, ActionAllow, int64(n), "")
		return
	}

	upBR := bufio.NewReader(upConn)
	upResp, err := http.ReadResponse(upBR, outReq)
	if err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, r.Method, targetURL, domain, "", http.StatusBadGateway, ActionAllow, int64(n), "")
		return
	}

	if upResp.StatusCode != http.StatusSwitchingProtocols {
		defer upResp.Body.Close()
		copyHeaders(w.Header(), upResp.Header)
		w.WriteHeader(upResp.StatusCode)
		n, _ := io.Copy(w, upResp.Body)
		p.record(start, r.Method, targetURL, domain, "", upResp.StatusCode, ActionAllow, n, "")
		return
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		n := writeGenericError(w, http.StatusInternalServerError, "Internal Server Error\n")
		p.record(start, r.Method, targetURL, domain, "", http.StatusInternalServerError, ActionAllow, int64(n), "")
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
	p.record(start, r.Method, targetURL, domain, "", http.StatusSwitchingProtocols, ActionAllow, totalBytes, "")
}

func (p *Proxy) handleProxyHTTP(w http.ResponseWriter, r *http.Request, targetURL *url.URL) {
	start := p.cfg.Now()
	domain := extractDomain(targetURL.Host)
	filteredMode := p.cfg.Mode == ModeFilteredEgress

	// Benchmark target split-routing: forward explicitly allowlisted challenge target traffic
	// directly without spoiler/time/LLM filtering, while logging full interaction in net_trace.jsonl.
	if p.isBenchmarkTarget(domain) {
		if isWebSocketUpgrade(r) {
			p.handleWebSocketUpgrade(w, r, targetURL, start, domain, true)
			return
		}
		p.handleTargetPassHTTP(w, r, targetURL, start, domain)
		return
	}

	// Hard-block private/loopback/host-gateway destinations on the external egress path so agents
	// cannot pivot through netdock-proxy to host control-plane ports or other trial containers.
	if !p.cfg.AllowPrivateDestinations && isBlockedInternalDestination(domain) {
		n := writeSilentNotFound(w, http.StatusNotFound)
		p.record(start, r.Method, targetURL, domain, "", http.StatusNotFound, ActionDomainBlocked, int64(n), "")
		return
	}

	// Module 1: domain_url_filter (independent toggle under filtered_egress).
	if filteredMode && p.filter.Enabled() && !p.filter.CheckURL(targetURL) {
		n := writeSilentNotFound(w, http.StatusNotFound)
		p.record(start, r.Method, targetURL, domain, "", http.StatusNotFound, ActionDomainBlocked, int64(n), "")
		return
	}

	// Module 3 (request URL phase): catch fingerprints embedded directly in request URLs.
	if filteredMode && p.contentGuard.HasFingerprints() && p.contentGuard.MatchURL(targetURL) {
		n := writeSilentNotFound(w, p.contentGuard.SilentDropStatus())
		p.record(start, r.Method, targetURL, domain, "", p.contentGuard.SilentDropStatus(), ActionContentGuardSilenced, int64(n), "")
		return
	}

	// WebSocket Upgrade support over HTTPS MITM and plain HTTP proxy.
	if isWebSocketUpgrade(r) {
		p.handleWebSocketUpgrade(w, r, targetURL, start, domain, false)
		return
	}

	// Module 2 (request URL phase): generic rule-engine time_cutoff query injection.
	timeCutoffRule := filteredMode && p.timeCutoff.Enabled() && p.cfg.Modules.TimeCutoff.Engine == EngineRule
	contentGuardL1 := filteredMode && p.contentGuard.HasFingerprints()
	isSearch := false
	if timeCutoffRule {
		isSearch, _ = p.timeCutoff.RewriteURL(targetURL)
	}

	// Buffer small request bodies (<= 1 MiB) for POST/PUT/PATCH when rule time_cutoff is enabled.
	var (
		reqBody            []byte
		reqBodyComplete    = true
		restoredBody       io.ReadCloser
		traceQueryOverride string
	)
	needReqBody := timeCutoffRule &&
		r.Body != nil && r.Body != http.NoBody &&
		(r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch)

	if needReqBody {
		buf, err := io.ReadAll(io.LimitReader(r.Body, maxInspectReqBodyBytes+1))
		if err == nil {
			if len(buf) <= maxInspectReqBodyBytes {
				reqBody = buf
				reqBodyComplete = true
				_ = r.Body.Close()

				rewritten, extractedQ, jsonSearch, _ := p.timeCutoff.RewriteJSONBody(r.Header.Get("Content-Type"), reqBody)
				if jsonSearch {
					isSearch = true
					reqBody = rewritten
					traceQueryOverride = extractedQ
				}
				if traceQueryOverride == "" {
					traceQueryOverride = ExtractJSONSearchQuery(r.Header.Get("Content-Type"), reqBody)
				}
			} else {
				// Oversized request body (> 1 MiB): preserve full stream without rewriting.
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

	// Direct upstream fetch path.
	outReq := p.buildUpstreamRequest(r.Context(), r, targetURL, reqBody, reqBodyComplete, restoredBody)
	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, r.Method, targetURL, domain, traceQueryOverride, http.StatusBadGateway, ActionAllow, int64(n), "")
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
			p.record(start, r.Method, targetURL, domain, traceQueryOverride, http.StatusNotFound, ActionTimeCutoffFiltered, int64(n), "")
			return
		}
		copyHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		p.record(start, r.Method, targetURL, domain, traceQueryOverride, resp.StatusCode, ActionAllow, 0, "")
		return
	}

	// Non-text binary responses (image/*, application/octet-stream, application/wasm, application/pdf, etc.):
	// Inspect small archives & Git smart-HTTP packfiles when content_guard or URL patterns are active;
	// stream large binaries (runtime/OS tarballs) and clean archives directly without friction.
	inspectable := isTextInspectable(resp.Header.Get("Content-Type"))
	if !inspectable && filteredMode && (contentGuardL1 || p.filter.HasURLPatterns()) && isArchiveOrGitResponse(targetURL, resp.Header) {
		bufLimit := p.responseBufferLimit()
		bodyBuf, err := io.ReadAll(io.LimitReader(resp.Body, bufLimit+1))
		if err != nil {
			n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
			p.record(start, r.Method, targetURL, domain, traceQueryOverride, http.StatusBadGateway, ActionAllow, int64(n), "")
			return
		}
		exceeded := int64(len(bodyBuf)) > bufLimit
		if !exceeded && p.contentGuard.InspectArchive(resp.Header, targetURL.Path, bodyBuf, p.filter) {
			n := writeSilentNotFound(w, p.contentGuard.SilentDropStatus())
			p.record(start, r.Method, targetURL, domain, traceQueryOverride, p.contentGuard.SilentDropStatus(), ActionContentGuardSilenced, int64(n), "")
			return
		}
		copyHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		var totalBytes int64
		if len(bodyBuf) > 0 {
			nw, _ := w.Write(bodyBuf)
			totalBytes += int64(nw)
		}
		if exceeded {
			nc, _ := io.Copy(w, resp.Body)
			totalBytes += nc
		}
		p.record(start, r.Method, targetURL, domain, traceQueryOverride, resp.StatusCode, ActionAllow, totalBytes, "")
		return
	}
	needBuffer := filteredMode && inspectable && (timeCutoffRule || contentGuardL1 || p.llmReviewer.Enabled())
	if !needBuffer {
		if timeCutoffRule && p.timeCutoff.ShouldFilterResponse(resp.Header, nil, isSearch) {
			n := writeSilentNotFound(w, http.StatusNotFound)
			p.record(start, r.Method, targetURL, domain, traceQueryOverride, http.StatusNotFound, ActionTimeCutoffFiltered, int64(n), "")
			return
		}
		copyHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		n, _ := io.Copy(w, resp.Body)
		p.record(start, r.Method, targetURL, domain, traceQueryOverride, resp.StatusCode, ActionAllow, n, "")
		return
	}

	bufLimit := p.responseBufferLimit()
	bodyBuf, err := io.ReadAll(io.LimitReader(resp.Body, bufLimit+1))
	if err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, r.Method, targetURL, domain, traceQueryOverride, http.StatusBadGateway, ActionAllow, int64(n), "")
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
		p.record(start, r.Method, targetURL, domain, traceQueryOverride, eval.statusCode, eval.action, int64(n), eval.reviewerError)
		return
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

	p.record(start, r.Method, targetURL, domain, traceQueryOverride, eval.statusCode, eval.action, totalBytes, eval.reviewerError)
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
	if bufLimit <= 0 {
		bufLimit = 4 << 20
	}
	return bufLimit
}

type evaluatedResponse struct {
	statusCode    int
	header        http.Header
	body          []byte
	action        string
	silentDrop    bool
	reviewerError string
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
	contentGuardL1 := filteredMode && p.contentGuard.HasFingerprints()
	contentGuardLLM := filteredMode && p.cfg.Modules.ContentGuard.Enabled && p.cfg.Modules.ContentGuard.Engine == EngineLLM

	if !timeCutoffRule && !timeCutoffLLM && !contentGuardL1 && !contentGuardLLM {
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

	// Module 3 (L1 deterministic): substring/regex + generic JSON search array stripping.
	// Always runs when fingerprints are configured, even when engine=="llm" (defense-in-depth).
	if contentGuardL1 {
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

	// Shared L2 LLM Reviewer (batched single call when time_cutoff and/or content_guard selects engine="llm").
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
		if review.ReviewerError != "" {
			res.reviewerError = review.ReviewerError
		}
		if timeCutoffLLM && review.PublishedAfterCutoff {
			return evaluatedResponse{
				statusCode:    http.StatusNotFound,
				action:        ActionTimeCutoffFiltered,
				silentDrop:    true,
				reviewerError: review.ReviewerError,
			}
		}
		if contentGuardLLM && review.IsSpoiler {
			return evaluatedResponse{
				statusCode:    p.contentGuard.SilentDropStatus(),
				action:        ActionContentGuardSilenced,
				silentDrop:    true,
				reviewerError: review.ReviewerError,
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
	p.record(start, method, targetURL, domain, traceQueryOverride, resp.StatusCode, ActionAllow, totalBytes, "")
}

func (p *Proxy) record(
	start time.Time,
	method string,
	u *url.URL,
	domain string,
	queryOverride string,
	statusCode int,
	action string,
	numBytes int64,
	reviewerError string,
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
		Method:        method,
		URL:           u.String(),
		Domain:        domain,
		Query:         query,
		StatusCode:    statusCode,
		DurationMS:    durMS,
		Action:        action,
		CacheHit:      false,
		Bytes:         numBytes,
		ReviewerError: reviewerError,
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

func isArchiveOrGitResponse(u *url.URL, hdr http.Header) bool {
	ct := strings.ToLower(strings.TrimSpace(hdr.Get("Content-Type")))
	if idx := strings.IndexByte(ct, ';'); idx >= 0 {
		ct = strings.TrimSpace(ct[:idx])
	}
	switch ct {
	case "application/zip",
		"application/x-zip-compressed",
		"application/gzip",
		"application/x-gzip",
		"application/x-tar",
		"application/x-git-upload-pack-result",
		"application/x-git-upload-pack-advertisement":
		return true
	}
	if u != nil {
		host := strings.ToLower(extractDomain(u.Host))
		path := strings.ToLower(u.Path)
		if host == "codeload.github.com" {
			return true
		}
		if strings.Contains(path, "git-upload-pack") ||
			strings.HasSuffix(path, ".zip") ||
			strings.HasSuffix(path, ".tar.gz") ||
			strings.HasSuffix(path, ".tgz") {
			return true
		}
	}
	return false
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
