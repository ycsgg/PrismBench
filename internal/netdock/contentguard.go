package netdock

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

// ContentGuard implements the independent content_guard module.
// On fingerprint match, responses are silently dropped with an ordinary 404 (or configured status)
// with zero anti-cheat or spoiler-block meta-information.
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

// Match inspects an HTTP response body (transparently decoding gzip when needed)
// against configured fingerprints. Returns true if a fingerprint matches.
func (cg *ContentGuard) Match(header http.Header, rawBody []byte) bool {
	if !cg.Enabled() || (len(cg.substrings) == 0 && len(cg.regexes) == 0) || len(rawBody) == 0 {
		return false
	}
	if !isTextInspectable(header.Get("Content-Type")) {
		return false
	}

	decoded := decodeBodyForInspection(header, rawBody, cg.maxInspectBytes)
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

// decodeBodyForInspection decodes gzip responses (bounded to maxBytes) for inspection
// while leaving rawBody untouched.
func decodeBodyForInspection(header http.Header, rawBody []byte, maxBytes int64) []byte {
	if maxBytes <= 0 {
		maxBytes = 4 << 20
	}
	encoding := strings.ToLower(header.Get("Content-Encoding"))
	if strings.Contains(encoding, "gzip") {
		gr, err := gzip.NewReader(bytes.NewReader(rawBody))
		if err == nil {
			defer gr.Close()
			if out, err := io.ReadAll(io.LimitReader(gr, maxBytes)); err == nil {
				return out
			}
		}
	}
	if int64(len(rawBody)) > maxBytes {
		return rawBody[:maxBytes]
	}
	return rawBody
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
