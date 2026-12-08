package netdock

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const maxCacheReqBodyBytes = 1 << 20 // 1 MiB

// Volatile headers stripped before recording to VCR cache and when replaying.
var volatileCacheHeaders = map[string]struct{}{
	"Set-Cookie": {},
	"Date":       {},
	"Alt-Svc":    {},
	"Cf-Ray":     {},
}

// CacheEntry is persisted as <cache_dir>/<namespace>/<sha256>.json.
type CacheEntry struct {
	Key        string              `json:"key"`
	Namespace  string              `json:"namespace"`
	Method     string              `json:"method"`
	URL        string              `json:"url"`
	BodySHA256 string              `json:"body_sha256,omitempty"`
	StatusCode int                 `json:"status_code"`
	Header     map[string][]string `json:"header"`
	BodyBase64 string              `json:"body_base64"`
	RecordedAt time.Time           `json:"recorded_at"`
}

// BodyBytes decodes the stored response body bytes.
func (e *CacheEntry) BodyBytes() ([]byte, error) {
	if e.BodyBase64 == "" {
		return nil, nil
	}
	return base64.StdEncoding.DecodeString(e.BodyBase64)
}

// flightResult holds a deduplicated upstream fetch outcome shared across concurrent waiters.
type flightResult struct {
	statusCode  int
	header      http.Header
	body        []byte
	action      string
	silentDrop  bool
	passthrough bool // true for SSE or oversized responses that must not be shared
	err         error
}

type flightCall struct {
	done chan struct{}
	res  *flightResult
}

// SnapshotCache implements the independent snapshot_cache (VCR) module
// with canonicalized request body hashing, volatile header stripping, and
// per-key singleflight deduplication.
type SnapshotCache struct {
	enabled      bool
	mode         CacheMode
	namespace    string
	dir          string
	maxBodyBytes int64
	mu           sync.RWMutex

	sfMu     sync.Mutex
	inFlight map[string]*flightCall
}

// NewSnapshotCache initializes a SnapshotCache backed by cache_dir/<namespace>/.
func NewSnapshotCache(cacheDir string, cfg SnapshotCacheConfig) (*SnapshotCache, error) {
	sc := &SnapshotCache{
		enabled:      cfg.Enabled,
		mode:         cfg.Mode,
		namespace:    sanitizeNamespace(cfg.CacheNamespace),
		maxBodyBytes: cfg.MaxBodyBytes,
		inFlight:     make(map[string]*flightCall),
	}
	if sc.maxBodyBytes <= 0 {
		sc.maxBodyBytes = 16 << 20
	}
	if !cfg.Enabled {
		return sc, nil
	}
	sc.dir = filepath.Join(cacheDir, sc.namespace)
	if err := os.MkdirAll(sc.dir, 0o755); err != nil {
		return nil, fmt.Errorf("create snapshot_cache dir %q: %w", sc.dir, err)
	}
	return sc, nil
}

// Enabled reports whether snapshot_cache is active.
func (sc *SnapshotCache) Enabled() bool {
	return sc != nil && sc.enabled
}

// Mode returns the configured cache mode (record_or_replay | replay_only | record_only).
func (sc *SnapshotCache) Mode() CacheMode {
	if sc == nil {
		return ""
	}
	return sc.mode
}

// ShouldReplay reports whether cache lookups should be served before contacting upstream.
func (sc *SnapshotCache) ShouldReplay() bool {
	return sc.Enabled() && (sc.mode == CacheModeRecordOrReplay || sc.mode == CacheModeReplayOnly)
}

// ShouldRecord reports whether upstream responses should be persisted to cache.
func (sc *SnapshotCache) ShouldRecord() bool {
	return sc.Enabled() && (sc.mode == CacheModeRecordOrReplay || sc.mode == CacheModeRecordOnly)
}

// ReplayOnly reports whether misses must return 404 without contacting upstream.
func (sc *SnapshotCache) ReplayOnly() bool {
	return sc.Enabled() && sc.mode == CacheModeReplayOnly
}

// Do executes fn at most once concurrently per cache key. Concurrent callers for the
// same key wait for the leader and receive (result, shared=true).
func (sc *SnapshotCache) Do(key string, fn func() *flightResult) (*flightResult, bool) {
	sc.sfMu.Lock()
	if call, ok := sc.inFlight[key]; ok {
		sc.sfMu.Unlock()
		<-call.done
		return call.res, true
	}
	call := &flightCall{done: make(chan struct{})}
	sc.inFlight[key] = call
	sc.sfMu.Unlock()

	defer func() {
		sc.sfMu.Lock()
		delete(sc.inFlight, key)
		sc.sfMu.Unlock()
		close(call.done)
	}()

	call.res = fn()
	return call.res, false
}

// CacheKey computes the deterministic SHA-256 key over (namespace, method, normalized_url[, canonical_body_sha256]).
func (sc *SnapshotCache) CacheKey(method string, u *url.URL, reqBody []byte) string {
	norm := NormalizeCacheURL(u)
	raw := sc.namespace + "\n" + strings.ToUpper(method) + "\n" + norm
	if bodyHash := CanonicalBodySHA256(reqBody); bodyHash != "" {
		raw += "\n" + bodyHash
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// CanonicalBodySHA256 returns the hex SHA-256 of the canonicalized request body
// (sorting JSON keys & stripping whitespace when body is valid JSON), or "" if empty.
func CanonicalBodySHA256(reqBody []byte) string {
	if len(reqBody) == 0 {
		return ""
	}
	canon := reqBody
	if json.Valid(reqBody) {
		var parsed any
		if err := json.Unmarshal(reqBody, &parsed); err == nil {
			if remarshed, err := json.Marshal(parsed); err == nil {
				canon = remarshed
			}
		}
	}
	sum := sha256.Sum256(canon)
	return hex.EncodeToString(sum[:])
}

// Get fetches a cached response entry if present, stripping any volatile headers before replay.
func (sc *SnapshotCache) Get(method string, u *url.URL, reqBody []byte) (*CacheEntry, bool, error) {
	if !sc.Enabled() {
		return nil, false, nil
	}
	key := sc.CacheKey(method, u, reqBody)
	path := filepath.Join(sc.dir, key+".json")

	sc.mu.RLock()
	data, err := os.ReadFile(path)
	sc.mu.RUnlock()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read cache entry %q: %w", path, err)
	}

	var entry CacheEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return nil, false, fmt.Errorf("decode cache entry %q: %w", path, err)
	}
	if entry.Header != nil {
		entry.Header = sanitizeCacheHeaders(http.Header(entry.Header))
	}
	return &entry, true, nil
}

// Put atomically writes a response snapshot to disk after stripping volatile & hop-by-hop headers.
func (sc *SnapshotCache) Put(method string, u *url.URL, reqBody []byte, statusCode int, header http.Header, body []byte) error {
	if !sc.Enabled() {
		return nil
	}
	if int64(len(body)) > sc.maxBodyBytes {
		return nil
	}
	key := sc.CacheKey(method, u, reqBody)
	path := filepath.Join(sc.dir, key+".json")

	cleanHdr := sanitizeCacheHeaders(header)

	entry := CacheEntry{
		Key:        key,
		Namespace:  sc.namespace,
		Method:     strings.ToUpper(method),
		URL:        NormalizeCacheURL(u),
		BodySHA256: CanonicalBodySHA256(reqBody),
		StatusCode: statusCode,
		Header:     cleanHdr,
		BodyBase64: base64.StdEncoding.EncodeToString(body),
		RecordedAt: time.Now().UTC(),
	}
	payload, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal cache entry: %w", err)
	}

	sc.mu.Lock()
	defer sc.mu.Unlock()

	tmp, err := os.CreateTemp(sc.dir, key+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp cache file: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(payload); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("write temp cache file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("close temp cache file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("rename cache file: %w", err)
	}
	return nil
}

// sanitizeCacheHeaders removes hop-by-hop and volatile headers (Set-Cookie, Date, Alt-Svc, CF-Ray).
func sanitizeCacheHeaders(src http.Header) map[string][]string {
	dst := make(http.Header)
	copyHeaders(dst, src)
	for k := range volatileCacheHeaders {
		dst.Del(k)
	}
	out := make(map[string][]string, len(dst))
	for k, vals := range dst {
		cp := make([]string, len(vals))
		copy(cp, vals)
		out[k] = cp
	}
	return out
}

// NormalizeCacheURL canonicalizes scheme, host, default port, sorted query parameters, and strips fragment.
func NormalizeCacheURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	cp := *u
	cp.Scheme = strings.ToLower(cp.Scheme)
	cp.Host = strings.ToLower(cp.Host)
	if cp.Scheme == "http" && strings.HasSuffix(cp.Host, ":80") {
		cp.Host = strings.TrimSuffix(cp.Host, ":80")
	} else if cp.Scheme == "https" && strings.HasSuffix(cp.Host, ":443") {
		cp.Host = strings.TrimSuffix(cp.Host, ":443")
	}
	if cp.Path == "" {
		cp.Path = "/"
	}
	if cp.RawQuery != "" {
		// Go's Values.Encode sorts keys lexicographically for deterministic cache keys.
		cp.RawQuery = cp.Query().Encode()
	}
	cp.Fragment = ""
	cp.RawFragment = ""
	return cp.String()
}

func sanitizeNamespace(ns string) string {
	ns = strings.TrimSpace(ns)
	if ns == "" {
		return "default"
	}
	var b strings.Builder
	for i := 0; i < len(ns); i++ {
		c := ns[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" || out == "." || out == ".." {
		return "default"
	}
	return out
}
