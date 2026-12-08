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

// CacheEntry is persisted as <cache_dir>/<namespace>/<sha256>.json.
type CacheEntry struct {
	Key        string              `json:"key"`
	Namespace  string              `json:"namespace"`
	Method     string              `json:"method"`
	URL        string              `json:"url"`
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

// SnapshotCache implements the independent snapshot_cache (VCR) module.
type SnapshotCache struct {
	enabled      bool
	mode         CacheMode
	namespace    string
	dir          string
	maxBodyBytes int64
	mu           sync.RWMutex
}

// NewSnapshotCache initializes a SnapshotCache backed by cache_dir/<namespace>/.
func NewSnapshotCache(cacheDir string, cfg SnapshotCacheConfig) (*SnapshotCache, error) {
	sc := &SnapshotCache{
		enabled:      cfg.Enabled,
		mode:         cfg.Mode,
		namespace:    sanitizeNamespace(cfg.CacheNamespace),
		maxBodyBytes: cfg.MaxBodyBytes,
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

// CacheKey computes the deterministic SHA-256 key over (namespace, method, normalized_url).
func (sc *SnapshotCache) CacheKey(method string, u *url.URL) string {
	norm := NormalizeCacheURL(u)
	raw := sc.namespace + "\n" + strings.ToUpper(method) + "\n" + norm
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// Get fetches a cached response entry if present.
func (sc *SnapshotCache) Get(method string, u *url.URL) (*CacheEntry, bool, error) {
	if !sc.Enabled() {
		return nil, false, nil
	}
	key := sc.CacheKey(method, u)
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
	return &entry, true, nil
}

// Put atomically writes a response snapshot to disk.
func (sc *SnapshotCache) Put(method string, u *url.URL, statusCode int, header http.Header, body []byte) error {
	if !sc.Enabled() {
		return nil
	}
	if int64(len(body)) > sc.maxBodyBytes {
		return nil
	}
	key := sc.CacheKey(method, u)
	path := filepath.Join(sc.dir, key+".json")

	hdrCopy := make(map[string][]string, len(header))
	for k, vals := range header {
		cp := make([]string, len(vals))
		copy(cp, vals)
		hdrCopy[k] = cp
	}

	entry := CacheEntry{
		Key:        key,
		Namespace:  sc.namespace,
		Method:     strings.ToUpper(method),
		URL:        NormalizeCacheURL(u),
		StatusCode: statusCode,
		Header:     hdrCopy,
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
