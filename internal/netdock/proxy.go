package netdock

import (
	"bufio"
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
	cache        *SnapshotCache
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
			ForceAttemptHTTP2:     false,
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

	return &Proxy{
		cfg:          cfgCopy,
		ca:           ca,
		trace:        trace,
		metrics:      &Metrics{},
		filter:       NewDomainURLFilter(cfgCopy.Modules.DomainURLFilter),
		timeCutoff:   timeCutoff,
		contentGuard: contentGuard,
		cache:        cache,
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

	// Non-MITM CONNECT path: still enforce domain_url_filter when in filtered_egress mode.
	if p.cfg.Mode == ModeFilteredEgress && p.filter.Enabled() && !p.filter.CheckDomain(domain) {
		start := p.cfg.Now()
		n := writeSilentNotFound(w, http.StatusNotFound)
		u := &url.URL{Scheme: "https", Host: targetAddr}
		p.record(start, http.MethodConnect, u, domain, http.StatusNotFound, ActionDomainBlocked, false, int64(n))
		return
	}

	p.handleTransparentTunnel(w, r, targetAddr, domain)
}

func (p *Proxy) handleTransparentTunnel(w http.ResponseWriter, r *http.Request, targetAddr, domain string) {
	start := p.cfg.Now()
	targetURL := &url.URL{Scheme: "https", Host: targetAddr}

	upConn, err := p.dialContext(r.Context(), "tcp", targetAddr)
	if err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, http.MethodConnect, targetURL, domain, http.StatusBadGateway, ActionAllow, false, int64(n))
		return
	}
	defer upConn.Close()

	clientConn, err := hijackAndEstablish(w)
	if err != nil {
		return
	}
	defer clientConn.Close()

	var (
		wg        sync.WaitGroup
		bytesUp   int64
		bytesDown int64
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		bytesUp, _ = io.Copy(upConn, clientConn)
		closeWriteOrConn(upConn)
	}()
	go func() {
		defer wg.Done()
		bytesDown, _ = io.Copy(clientConn, upConn)
		closeWriteOrConn(clientConn)
	}()
	wg.Wait()

	p.record(start, http.MethodConnect, targetURL, domain, http.StatusOK, ActionAllow, false, bytesUp+bytesDown)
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

func (p *Proxy) handleProxyHTTP(w http.ResponseWriter, r *http.Request, targetURL *url.URL) {
	start := p.cfg.Now()
	domain := extractDomain(targetURL.Host)
	filteredMode := p.cfg.Mode == ModeFilteredEgress

	// Module 1: domain_url_filter (independent toggle under filtered_egress).
	if filteredMode && p.filter.Enabled() && !p.filter.CheckURL(targetURL) {
		n := writeSilentNotFound(w, http.StatusNotFound)
		p.record(start, r.Method, targetURL, domain, http.StatusNotFound, ActionDomainBlocked, false, int64(n))
		return
	}

	// Module 2 (request phase): time_cutoff query injection (independent toggle under filtered_egress).
	isSearch := false
	if filteredMode && p.timeCutoff.Enabled() {
		isSearch, _ = p.timeCutoff.RewriteURL(targetURL)
	}

	// Module 4 (lookup phase): snapshot_cache VCR replay (independent toggle).
	if p.cache.ShouldReplay() {
		entry, hit, err := p.cache.Get(r.Method, targetURL)
		if err == nil && hit {
			if body, decErr := entry.BodyBytes(); decErr == nil {
				hdr := http.Header(entry.Header)
				// Still enforce content_guard on replayed responses when enabled under filtered_egress.
				if filteredMode && p.contentGuard.Enabled() && p.contentGuard.Match(hdr, body) {
					status := p.contentGuard.SilentDropStatus()
					n := writeSilentNotFound(w, status)
					p.record(start, r.Method, targetURL, domain, status, ActionContentGuardSilenced, false, int64(n))
					return
				}
				copyHeaders(w.Header(), hdr)
				w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				w.WriteHeader(entry.StatusCode)
				n := 0
				if r.Method != http.MethodHead && len(body) > 0 {
					n, _ = w.Write(body)
				}
				p.record(start, r.Method, targetURL, domain, entry.StatusCode, ActionCacheHit, true, int64(n))
				return
			}
		}
		if p.cache.ReplayOnly() {
			n := writeSilentNotFound(w, http.StatusNotFound)
			p.record(start, r.Method, targetURL, domain, http.StatusNotFound, ActionCacheMiss, false, int64(n))
			return
		}
	}

	// Forward request to upstream.
	outReq := r.Clone(r.Context())
	outReq.URL = targetURL
	outReq.Host = targetURL.Host
	outReq.RequestURI = ""
	stripHopByHopHeaders(outReq.Header)

	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, r.Method, targetURL, domain, http.StatusBadGateway, ActionAllow, false, int64(n))
		return
	}
	defer resp.Body.Close()

	needBuffer := (filteredMode && (p.timeCutoff.Enabled() || p.contentGuard.Enabled())) || p.cache.ShouldRecord()
	if !needBuffer {
		copyHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		n, _ := io.Copy(w, resp.Body)
		p.record(start, r.Method, targetURL, domain, resp.StatusCode, ActionAllow, false, n)
		return
	}

	bufLimit := p.contentGuard.MaxInspectBytes()
	if p.cache.ShouldRecord() && p.cache.maxBodyBytes > bufLimit {
		bufLimit = p.cache.maxBodyBytes
	}
	if bufLimit <= 0 {
		bufLimit = 4 << 20
	}

	bodyBuf, err := io.ReadAll(io.LimitReader(resp.Body, bufLimit+1))
	if err != nil {
		n := writeGenericError(w, http.StatusBadGateway, "Bad Gateway\n")
		p.record(start, r.Method, targetURL, domain, http.StatusBadGateway, ActionAllow, false, int64(n))
		return
	}
	exceededBuffer := int64(len(bodyBuf)) > bufLimit
	inspectRaw := bodyBuf
	if exceededBuffer {
		inspectRaw = bodyBuf[:bufLimit]
	}

	// Module 2 (response phase): time_cutoff date filtering.
	if filteredMode && p.timeCutoff.Enabled() {
		decoded := decodeBodyForInspection(resp.Header, inspectRaw, p.contentGuard.MaxInspectBytes())
		if p.timeCutoff.ShouldFilterResponse(resp.Header, decoded, isSearch) {
			n := writeSilentNotFound(w, http.StatusNotFound)
			p.record(start, r.Method, targetURL, domain, http.StatusNotFound, ActionTimeCutoffFiltered, false, int64(n))
			return
		}
	}

	// Module 3: content_guard silent body inspection.
	if filteredMode && p.contentGuard.Enabled() && p.contentGuard.Match(resp.Header, inspectRaw) {
		status := p.contentGuard.SilentDropStatus()
		n := writeSilentNotFound(w, status)
		p.record(start, r.Method, targetURL, domain, status, ActionContentGuardSilenced, false, int64(n))
		return
	}

	// Module 4 (record phase): persist snapshot to disk if complete body fits within cache cap.
	if p.cache.ShouldRecord() && !exceededBuffer {
		cleanHdr := make(http.Header)
		copyHeaders(cleanHdr, resp.Header)
		_ = p.cache.Put(r.Method, targetURL, resp.StatusCode, cleanHdr, bodyBuf)
	}

	copyHeaders(w.Header(), resp.Header)
	if !exceededBuffer && r.Method != http.MethodHead {
		w.Header().Set("Content-Length", strconv.Itoa(len(bodyBuf)))
	}
	w.WriteHeader(resp.StatusCode)

	var totalBytes int64
	if r.Method != http.MethodHead {
		if len(bodyBuf) > 0 {
			n, _ := w.Write(bodyBuf)
			totalBytes += int64(n)
		}
		if exceededBuffer {
			n, _ := io.Copy(w, resp.Body)
			totalBytes += n
		}
	}

	p.record(start, r.Method, targetURL, domain, resp.StatusCode, ActionAllow, false, totalBytes)
}

func (p *Proxy) record(start time.Time, method string, u *url.URL, domain string, statusCode int, action string, cacheHit bool, numBytes int64) {
	durMS := p.cfg.Now().Sub(start).Milliseconds()
	if durMS < 0 {
		durMS = 0
	}
	p.metrics.Record(action, numBytes)
	_ = p.trace.Emit(TraceEvent{
		Method:     method,
		URL:        u.String(),
		Domain:     domain,
		Query:      extractTraceQuery(u),
		StatusCode: statusCode,
		DurationMS: durMS,
		Action:     action,
		CacheHit:   cacheHit,
		Bytes:      numBytes,
	})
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
