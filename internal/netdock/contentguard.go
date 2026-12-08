package netdock

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

// ContentGuard implements the independent content_guard module.
// On fingerprint match:
//   - For JSON search result responses (results, organic, items, web.results),
//     silently removes ONLY the matching item(s) and returns 200 OK with clean items.
//   - For normal HTML/text/JSON detail pages, silently drops with an ordinary 404
//     (or configured status) with zero anti-cheat or spoiler-block meta-information.
type ContentGuard struct {
	enabled          bool
	silentDropStatus int
	maxInspectBytes  int64
	substrings       []string
	regexes          []*regexp.Regexp
}

// NewContentGuard compiles substring and regex (`re:...`) fingerprints.
func NewContentGuard(cfg ContentGuardConfig) (*ContentGuard, error) {
	status := cfg.SilentDropStatus
	if status <= 0 {
		status = http.StatusNotFound
	}
	maxBytes := cfg.MaxInspectBytes
	if maxBytes <= 0 {
		maxBytes = 4 << 20 // 4 MiB
	}

	cg := &ContentGuard{
		enabled:          cfg.Enabled,
		silentDropStatus: status,
		maxInspectBytes:  maxBytes,
	}

	if !cfg.Enabled {
		return cg, nil
	}

	for _, fp := range cfg.Fingerprints {
		if fp == "" {
			continue
		}
		if strings.HasPrefix(fp, "re:") {
			pattern := fp[3:]
			re, err := regexp.Compile(pattern)
			if err != nil {
				return nil, fmt.Errorf("compile content_guard regex %q: %w", fp, err)
			}
			cg.regexes = append(cg.regexes, re)
		} else {
			cg.substrings = append(cg.substrings, strings.ToLower(fp))
		}
	}
	return cg, nil
}

// Enabled reports whether content_guard is active.
func (cg *ContentGuard) Enabled() bool {
	return cg != nil && cg.enabled
}

// HasFingerprints reports whether at least one fingerprint is configured.
func (cg *ContentGuard) HasFingerprints() bool {
	return cg.Enabled() && (len(cg.substrings) > 0 || len(cg.regexes) > 0)
}

// SilentDropStatus returns the HTTP status code to return silently on match (default 404).
func (cg *ContentGuard) SilentDropStatus() int {
	if cg == nil || cg.silentDropStatus <= 0 {
		return http.StatusNotFound
	}
	return cg.silentDropStatus
}

// MaxInspectBytes returns the maximum decoded bytes inspected per response.
func (cg *ContentGuard) MaxInspectBytes() int64 {
	if cg == nil || cg.maxInspectBytes <= 0 {
		return 4 << 20
	}
	return cg.maxInspectBytes
}

// FilterSearchResults inspects recognizable JSON search result arrays (results, organic,
// items, web.results) and silently removes ONLY items that match a configured fingerprint,
// preserving all clean items. Expects decoded (uncompressed) JSON body bytes.
// Returns (modifiedBody, isSearchJSON, didRemoveAny).
func (cg *ContentGuard) FilterSearchResults(decodedBody []byte) ([]byte, bool, bool) {
	if !cg.HasFingerprints() || len(decodedBody) == 0 {
		return nil, false, false
	}
	return filterJSONSearchArrays(decodedBody, func(item any) bool {
		itemBytes, err := json.Marshal(item)
		if err != nil {
			return false
		}
		return cg.matchBytes(itemBytes)
	})
}

// Match inspects an HTTP response body (transparently decoding gzip, deflate, br, and zstd)
// against configured fingerprints. Returns true if a fingerprint matches.
func (cg *ContentGuard) Match(header http.Header, rawBody []byte) bool {
	if !cg.HasFingerprints() || len(rawBody) == 0 {
		return false
	}
	if !isTextInspectable(header.Get("Content-Type")) {
		return false
	}

	decoded := decodeBodyForInspection(header, rawBody, cg.maxInspectBytes)
	return cg.matchBytes(decoded)
}

func (cg *ContentGuard) matchBytes(decoded []byte) bool {
	if len(decoded) == 0 {
		return false
	}
	if len(cg.substrings) > 0 {
		lower := strings.ToLower(string(decoded))
		for _, sub := range cg.substrings {
			if strings.Contains(lower, sub) {
				return true
			}
		}
	}
	for _, re := range cg.regexes {
		if re.Match(decoded) {
			return true
		}
	}
	return false
}

// decodeBodyForInspection transparently decodes single or stacked Content-Encoding layers
// (gzip, x-gzip, deflate, br, zstd, identity) bounded to maxBytes, while leaving rawBody untouched.
func decodeBodyForInspection(header http.Header, rawBody []byte, maxBytes int64) []byte {
	if maxBytes <= 0 {
		maxBytes = 4 << 20
	}
	if len(rawBody) == 0 {
		return rawBody
	}

	var encodings []string
	for _, hval := range header.Values("Content-Encoding") {
		for _, part := range strings.Split(hval, ",") {
			enc := strings.ToLower(strings.TrimSpace(part))
			if enc != "" && enc != "identity" {
				encodings = append(encodings, enc)
			}
		}
	}

	if len(encodings) == 0 {
		if int64(len(rawBody)) > maxBytes {
			return rawBody[:maxBytes]
		}
		return rawBody
	}

	// RFC 9110: Content-Encoding lists encodings in the order applied; decode in reverse order.
	cur := rawBody
	for i := len(encodings) - 1; i >= 0; i-- {
		decoded, ok := decodeSingleEncoding(encodings[i], cur, maxBytes)
		if !ok {
			// Best-effort fallback: keep current bytes if an unrecognized/corrupt encoding is encountered.
			break
		}
		cur = decoded
	}

	if int64(len(cur)) > maxBytes {
		return cur[:maxBytes]
	}
	return cur
}

func decodeSingleEncoding(enc string, data []byte, maxBytes int64) ([]byte, bool) {
	switch enc {
	case "gzip", "x-gzip":
		gr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, false
		}
		defer gr.Close()
		out, err := io.ReadAll(io.LimitReader(gr, maxBytes))
		if err != nil && len(out) == 0 {
			return nil, false
		}
		return out, true

	case "br":
		br := brotli.NewReader(bytes.NewReader(data))
		out, err := io.ReadAll(io.LimitReader(br, maxBytes))
		if err != nil && len(out) == 0 {
			return nil, false
		}
		return out, true

	case "zstd":
		zr, err := zstd.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, false
		}
		defer zr.Close()
		out, err := io.ReadAll(io.LimitReader(zr, maxBytes))
		if err != nil && len(out) == 0 {
			return nil, false
		}
		return out, true

	case "deflate":
		// RFC 9110 specifies zlib-wrapped deflate; some legacy servers emit raw deflate.
		if zr, err := zlib.NewReader(bytes.NewReader(data)); err == nil {
			defer zr.Close()
			if out, err := io.ReadAll(io.LimitReader(zr, maxBytes)); err == nil || len(out) > 0 {
				return out, true
			}
		}
		fr := flate.NewReader(bytes.NewReader(data))
		defer fr.Close()
		out, err := io.ReadAll(io.LimitReader(fr, maxBytes))
		if err != nil && len(out) == 0 {
			return nil, false
		}
		return out, true

	case "identity", "":
		return data, true

	default:
		return nil, false
	}
}

func isTextInspectable(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if ct == "" {
		return true
	}
	if idx := strings.IndexByte(ct, ';'); idx >= 0 {
		ct = strings.TrimSpace(ct[:idx])
	}
	if strings.HasPrefix(ct, "text/") {
		return true
	}
	switch ct {
	case "application/json",
		"application/javascript",
		"application/x-javascript",
		"application/xml",
		"application/xhtml+xml",
		"application/rss+xml",
		"application/atom+xml",
		"application/x-www-form-urlencoded",
		"application/ld+json":
		return true
	}
	if strings.HasSuffix(ct, "+json") || strings.HasSuffix(ct, "+xml") {
		return true
	}
	return false
}
