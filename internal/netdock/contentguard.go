package netdock

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

// Strips inline highlight tags (e.g. <em>, <b>, <mark>, <span>) when matching fingerprints.
var reInlineHighlightTag = regexp.MustCompile(`(?is)</?(?:em|b|strong|mark|span)\b[^>]*>`)

// ContentGuard implements the independent deterministic content_guard module.
// On fingerprint match:
//   - For generic JSON search result responses (`results`, `organic`, `items`, `web.results`),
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

// FilterSearchResults inspects generic JSON search result arrays (`results`, `organic`,
// `items`, `web.results`) and silently removes ONLY items that match a configured fingerprint.
// Expects decoded (uncompressed) JSON body bytes.
// Returns (modifiedBody, isSearchJSON, didRemoveAny).
func (cg *ContentGuard) FilterSearchResults(decodedBody []byte) ([]byte, bool, bool) {
	if !cg.HasFingerprints() || len(decodedBody) == 0 {
		return nil, false, false
	}
	return filterJSONSearchArrays(decodedBody, func(item any) bool {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(item); err != nil {
			return false
		}
		return cg.matchBytes(buf.Bytes())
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

// MatchURL inspects a request URL (including multi-pass URL-decoded path/query) against
// configured content_guard fingerprints.
func (cg *ContentGuard) MatchURL(u *url.URL) bool {
	if !cg.HasFingerprints() || u == nil {
		return false
	}
	raw := u.String()
	if cg.matchRaw([]byte(raw)) {
		return true
	}
	decPath := multiUnescape(u.Path, url.PathUnescape)
	decQuery := multiUnescape(u.RawQuery, url.QueryUnescape)
	combined := decPath
	if decQuery != "" {
		combined += "?" + decQuery
	}
	if combined != "" && combined != raw && cg.matchRaw([]byte(combined)) {
		return true
	}
	return false
}

// InspectArchive inspects bounded binary archives (ZIP, GZIP/TAR.GZ) and Git smart-HTTP
// packfiles against content_guard fingerprints and domain_url_filter URL patterns (entry names).
// Clean library/dependency archives return false; spoiler/writeup repo archives return true.
func (cg *ContentGuard) InspectArchive(header http.Header, urlPath string, rawBody []byte, urlFilter *DomainURLFilter) bool {
	hasFP := cg != nil && cg.HasFingerprints()
	hasURLPats := urlFilter != nil && urlFilter.HasURLPatterns()
	if (!hasFP && !hasURLPats) || len(rawBody) == 0 {
		return false
	}

	ct := strings.ToLower(strings.TrimSpace(header.Get("Content-Type")))
	if idx := strings.IndexByte(ct, ';'); idx >= 0 {
		ct = strings.TrimSpace(ct[:idx])
	}
	lowerPath := strings.ToLower(urlPath)
	maxBytes := cg.MaxInspectBytes()

	// 1. ZIP archive (PK\x03\x04 magic or application/zip)
	if (len(rawBody) >= 4 && rawBody[0] == 'P' && rawBody[1] == 'K' && rawBody[2] == 0x03 && rawBody[3] == 0x04) ||
		ct == "application/zip" || strings.HasSuffix(lowerPath, ".zip") {
		zr, err := zip.NewReader(bytes.NewReader(rawBody), int64(len(rawBody)))
		if err == nil {
			var inspected int64
			for _, f := range zr.File {
				if hasURLPats && urlFilter.MatchURLPatterns(f.Name) {
					return true
				}
				if hasFP && cg.matchRaw([]byte(f.Name)) {
					return true
				}
				if !hasFP || f.FileInfo().IsDir() || !isLikelyTextFilename(f.Name) || f.UncompressedSize64 > 512<<10 {
					continue
				}
				if inspected >= maxBytes {
					break
				}
				rc, err := f.Open()
				if err != nil {
					continue
				}
				data, _ := io.ReadAll(io.LimitReader(rc, min(int64(512<<10), maxBytes-inspected)))
				_ = rc.Close()
				inspected += int64(len(data))
				if cg.matchBytes(data) {
					return true
				}
			}
			return false
		}
	}

	// 2. GZIP / TAR.GZ archive (\x1f\x8b magic)
	if (len(rawBody) >= 2 && rawBody[0] == 0x1f && rawBody[1] == 0x8b) ||
		ct == "application/gzip" || ct == "application/x-gzip" ||
		strings.HasSuffix(lowerPath, ".tar.gz") || strings.HasSuffix(lowerPath, ".tgz") {
		gr, err := gzip.NewReader(bytes.NewReader(rawBody))
		if err == nil {
			defer gr.Close()
			unpacked, _ := io.ReadAll(io.LimitReader(gr, maxBytes))
			if len(unpacked) > 0 {
				if inspectTarBytes(unpacked, cg, hasFP, urlFilter, hasURLPats) {
					return true
				}
				if hasFP && cg.matchBytes(unpacked) {
					return true
				}
			}
			return false
		}
	}

	// 3. Git smart-HTTP packfile (`application/x-git-upload-pack-result` / `git-upload-pack`)
	if strings.Contains(ct, "git-upload-pack") || strings.Contains(lowerPath, "git-upload-pack") {
		if hasFP && cg.matchRaw(rawBody) {
			return true
		}
		if inspectGitPackBytes(rawBody, maxBytes, cg, hasFP, urlFilter, hasURLPats) {
			return true
		}
	}

	return false
}

func inspectTarBytes(unpacked []byte, cg *ContentGuard, hasFP bool, urlFilter *DomainURLFilter, hasURLPats bool) bool {
	tr := tar.NewReader(bytes.NewReader(unpacked))
	var inspected int64
	const maxTarInspect = 4 << 20
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		if hasURLPats && urlFilter.MatchURLPatterns(hdr.Name) {
			return true
		}
		if hasFP && cg.matchRaw([]byte(hdr.Name)) {
			return true
		}
		if !hasFP || hdr.Typeflag != tar.TypeReg || !isLikelyTextFilename(hdr.Name) || hdr.Size > 512<<10 {
			continue
		}
		if inspected >= maxTarInspect {
			break
		}
		data, _ := io.ReadAll(io.LimitReader(tr, min(int64(512<<10), maxTarInspect-inspected)))
		inspected += int64(len(data))
		if cg.matchBytes(data) {
			return true
		}
	}
	return false
}

// inspectGitPackBytes scans raw git smart-HTTP response bytes and embedded zlib streams
// (used by git packfiles to compress trees, commits, and blobs) up to maxBytes.
func inspectGitPackBytes(raw []byte, maxBytes int64, cg *ContentGuard, hasFP bool, urlFilter *DomainURLFilter, hasURLPats bool) bool {
	var totalDecompressed int64
	streamsChecked := 0
	const maxStreams = 256
	for i := 0; i < len(raw)-2 && totalDecompressed < maxBytes && streamsChecked < maxStreams; i++ {
		// Standard zlib header with CMF=0x78 (deflate, 32K window) and valid FCHECK ((CMF*256+FLG)%31==0).
		if raw[i] != 0x78 {
			continue
		}
		flg := raw[i+1]
		if (int(raw[i])*256+int(flg))%31 != 0 {
			continue
		}
		zr, err := zlib.NewReader(bytes.NewReader(raw[i:]))
		if err != nil {
			continue
		}
		out, _ := io.ReadAll(io.LimitReader(zr, min(int64(256<<10), maxBytes-totalDecompressed)))
		_ = zr.Close()
		if len(out) == 0 {
			continue
		}
		streamsChecked++
		totalDecompressed += int64(len(out))
		if hasFP && cg.matchRaw(out) {
			return true
		}
		if hasURLPats {
			// Git tree objects contain NUL-delimited filenames; extract printable path tokens.
			for _, tok := range extractPrintableTokens(out) {
				if urlFilter.MatchURLPatterns(tok) {
					return true
				}
			}
		}
	}
	return false
}

func extractPrintableTokens(data []byte) []string {
	var tokens []string
	start := -1
	for i, b := range data {
		if b >= 0x21 && b <= 0x7e {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			if i-start >= 4 && i-start <= 128 {
				tokens = append(tokens, string(data[start:i]))
			}
			start = -1
		}
	}
	if start >= 0 && len(data)-start >= 4 && len(data)-start <= 128 {
		tokens = append(tokens, string(data[start:]))
	}
	return tokens
}

func isLikelyTextFilename(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case "", ".md", ".txt", ".py", ".js", ".ts", ".mjs", ".cjs", ".go", ".rs", ".c", ".h", ".cpp", ".hpp",
		".java", ".rb", ".sh", ".bash", ".zsh", ".json", ".yaml", ".yml", ".toml", ".html", ".htm",
		".xml", ".css", ".sql", ".sol", ".circom", ".sage", ".php", ".pl", ".lua", ".ini", ".cfg", ".conf", ".env":
		return true
	}
	base := strings.ToLower(filepath.Base(name))
	return base == "readme" || base == "makefile" || base == "dockerfile" || base == "flag"
}

func (cg *ContentGuard) matchBytes(decoded []byte) bool {
	if len(decoded) == 0 {
		return false
	}
	if cg.matchRaw(decoded) {
		return true
	}

	// Decode GitHub API base64-encoded file/blob responses (`{"encoding":"base64","content":"..."}`).
	if bytes.Contains(decoded, []byte(`"base64"`)) && bytes.Contains(decoded, []byte(`"content"`)) {
		var blob struct {
			Encoding string `json:"encoding"`
			Content  string `json:"content"`
		}
		if err := json.Unmarshal(decoded, &blob); err == nil &&
			strings.EqualFold(strings.TrimSpace(blob.Encoding), "base64") && blob.Content != "" {
			cleaned := strings.NewReplacer("\n", "", "\r", "", " ", "", "\t", "").Replace(blob.Content)
			if raw, decErr := base64.StdEncoding.DecodeString(cleaned); decErr == nil && len(raw) > 0 {
				if cg.matchRaw(raw) {
					return true
				}
			}
		}
	}

	// Also inspect JSON-unicode-unescaped, HTML-unescaped, and inline-highlight-stripped text.
	s := string(decoded)
	needsNorm := strings.Contains(s, "&") || strings.Contains(s, "<") || strings.Contains(s, `\u003`) || strings.Contains(s, `\u0026`)
	if !needsNorm {
		return false
	}
	norm := s
	if strings.Contains(norm, `\u00`) {
		norm = strings.NewReplacer(
			`\u003c`, "<", `\u003C`, "<",
			`\u003e`, ">", `\u003E`, ">",
			`\u0026`, "&",
		).Replace(norm)
	}
	norm = html.UnescapeString(norm)
	if strings.Contains(norm, "<") {
		norm = reInlineHighlightTag.ReplaceAllString(norm, "")
	}
	if norm == s {
		return false
	}
	return cg.matchRaw([]byte(norm))
}

func (cg *ContentGuard) matchRaw(data []byte) bool {
	if len(cg.substrings) > 0 {
		lower := strings.ToLower(string(data))
		for _, sub := range cg.substrings {
			if strings.Contains(lower, sub) {
				return true
			}
		}
	}
	for _, re := range cg.regexes {
		if re.Match(data) {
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
