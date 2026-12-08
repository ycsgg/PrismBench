package netdock

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	searchQueryParams = []string{"q", "query", "search"}
	reBeforeClause    = regexp.MustCompile(`(?i)(?:^|\s)before:`)
	reGHCreatedClause = regexp.MustCompile(`(?i)(?:^|\s)created:<`)

	// Explicit HTML publish meta tags ONLY (intentionally excludes article:modified_time,
	// og:updated_time, and generic "date" which frequently reflect page rebuilds).
	reHTMLMetaDate1 = regexp.MustCompile(`(?is)<meta\b[^>]*\b(?:property|name)\s*=\s*["'](?:article:published_time|pubdate|publish_date|publish-date|datepublished|dc\.date|dcterms\.created|dcterms\.issued|sailthru\.date)["'][^>]*\bcontent\s*=\s*["']([^"']+)["']`)
	reHTMLMetaDate2 = regexp.MustCompile(`(?is)<meta\b[^>]*\bcontent\s*=\s*["']([^"']+)["'][^>]*\b(?:property|name)\s*=\s*["'](?:article:published_time|pubdate|publish_date|publish-date|datepublished|dc\.date|dcterms\.created|dcterms\.issued|sailthru\.date)["']`)

	// Explicit publish-context <time datetime="..."> (excludes footer/copyright timestamps).
	reHTMLFooterBlock = regexp.MustCompile(`(?is)<footer\b[^>]*>.*?</footer>`)
	reHTMLPubTime1    = regexp.MustCompile(`(?is)<time\b[^>]*\b(?:itemprop\s*=\s*["']datePublished["']|class\s*=\s*["'][^"']*(?:publish|posted|entry-date|post-date|article-date)[^"']*["'])[^>]*\bdatetime\s*=\s*["']([^"']+)["']`)
	reHTMLPubTime2    = regexp.MustCompile(`(?is)<time\b[^>]*\bdatetime\s*=\s*["']([^"']+)["'][^>]*\b(?:itemprop\s*=\s*["']datePublished["']|class\s*=\s*["'][^"']*(?:publish|posted|entry-date|post-date|article-date)[^"']*["'])`)

	// GitHub & web-component explicit publish timestamp (e.g. GitHub Advisory HTML:
	// "Published <relative-time datetime="2024-03-29T18:30:43Z">").
	// Intentionally requires "Published" context so "Updated <relative-time>" is NOT matched.
	reHTMLRelativePublished = regexp.MustCompile(`(?is)\bPublished\b(?:\s+(?:by|to|on)\s+[^<]{0,120})?\s*(?:<a\b[^>]*>[^<]{0,120}</a>\s*)?<relative-time\b[^>]*\bdatetime\s*=\s*["']([^"']+)["']`)

	// Mailing-list archive RFC 2822 Date header inside <pre> (e.g. Openwall oss-security).
	rePreBlock    = regexp.MustCompile(`(?is)<pre\b[^>]*>(.*?)</pre>`)
	reRFC2822Date = regexp.MustCompile(`(?im)^Date:\s+([A-Z][a-z]{2},\s+\d{1,2}\s+[A-Z][a-z]{2}\s+\d{4}\s+\d{2}:\d{2}:\d{2}\s+[+-]\d{4})`)

	// Date-partitioned archive URL path (e.g. /lists/oss-security/2024/03/29/4 or /blog/2024/05/01/slug).
	reURLPathDate = regexp.MustCompile(`/(20\d{2}|199\d)/(0[1-9]|1[0-2])/(0[1-9]|[12]\d|3[01])(?:/|$)`)

	// Explicit JSON / JSON-LD publication date fields for detail pages (including OSV "published" & MITRE "datePublished").
	reJSONDate = regexp.MustCompile(`(?i)"(?:datePublished|published_at|publishedAt|created_at|createdAt|published_date|publishedDate|published)"\s*:\s*"([^"]+)"`)

	// Item-level string date fields inspected inside JSON search result arrays.
	// Note: intentionally excludes "timestamp" from generic fallback because MediaWiki's
	// query.search[].timestamp reflects last-edit date, not original article publication.
	searchItemDateKeys = []string{
		"published_date",
		"publishedDate",
		"date",
		"published_at",
		"publishedAt",
		"created_at",
		"createdAt",
		"datePublished",
		"published",
		"page_age",
	}

	// JSON search API date-limit keys that can be clamped when present.
	jsonSearchEndDateKeys = []string{
		"end_published_date",
		"endPublishedDate",
	}
)

// TimeCutoff implements the independent time_cutoff module.
type TimeCutoff struct {
	enabled    bool
	beforeStr  string
	cutoff     time.Time
	dateHeader string
	nowFn      func() time.Time
}

// NewTimeCutoff constructs a TimeCutoff module from config.
func NewTimeCutoff(cfg TimeCutoffConfig, nowFn func() time.Time) (*TimeCutoff, error) {
	if nowFn == nil {
		nowFn = time.Now
	}
	tc := &TimeCutoff{
		enabled:    cfg.Enabled,
		dateHeader: cfg.DateHeader,
		nowFn:      nowFn,
	}
	if tc.dateHeader == "" {
		tc.dateHeader = "X-Published-At"
	}
	if !cfg.Enabled {
		return tc, nil
	}

	raw := cfg.EffectiveBefore()
	if raw == "" {
		return nil, fmt.Errorf("time_cutoff is enabled but 'before' date is empty")
	}
	parsed, ok := parseFlexibleDate(raw)
	if !ok {
		return nil, fmt.Errorf("invalid time_cutoff 'before' date %q (expected YYYY-MM-DD)", raw)
	}
	tc.cutoff = time.Date(parsed.Year(), parsed.Month(), parsed.Day(), 0, 0, 0, 0, time.UTC)
	tc.beforeStr = tc.cutoff.Format("2006-01-02")
	return tc, nil
}

// Enabled reports whether time_cutoff is active.
func (tc *TimeCutoff) Enabled() bool {
	return tc != nil && tc.enabled
}

// RewriteURL applies search-engine-aware time cutoff query parameters:
//   - hn.algolia.com: injects native `numericFilters=created_at_i<UNIX_TS` (does NOT pollute `query` with `before:`)
//   - api.github.com/search/* & github.com/search: injects GitHub's native `created:<YYYY-MM-DD`
//   - *.wikipedia.org/w/api.php (srsearch): marks as search without unsupported `before:` syntax
//   - services.nvd.nist.gov: marks as structured CVE API (filtered via vulnerabilities[].cve.published)
//   - general search engines (q, query, search): injects `before:YYYY-MM-DD` when not already present
//
// Returns (isSearchRequest, wasRewritten).
func (tc *TimeCutoff) RewriteURL(u *url.URL) (bool, bool) {
	if !tc.Enabled() || u == nil || u.RawQuery == "" {
		return false, false
	}

	host := extractDomain(u.Host)
	q := u.Query()

	// 1. Hacker News Algolia Search API: use native numericFilters=created_at_i<UNIX_TS.
	if host == "hn.algolia.com" || strings.HasSuffix(host, ".algolia.net") {
		if strings.TrimSpace(q.Get("query")) != "" {
			nf := q.Get("numericFilters")
			if !strings.Contains(strings.ToLower(nf), "created_at_i<") {
				clause := "created_at_i<" + strconv.FormatInt(tc.cutoff.Unix(), 10)
				if nf == "" {
					q.Set("numericFilters", clause)
				} else {
					q.Set("numericFilters", nf+","+clause)
				}
				u.RawQuery = q.Encode()
				return true, true
			}
			return true, false
		}
		return false, false
	}

	// 2. GitHub Search API / Web Search: use native `created:<YYYY-MM-DD` qualifier instead of `before:`.
	if (host == "api.github.com" && strings.HasPrefix(u.Path, "/search")) ||
		(host == "github.com" && strings.HasPrefix(u.Path, "/search")) {
		val := strings.TrimSpace(q.Get("q"))
		if val == "" {
			return false, false
		}
		if !reGHCreatedClause.MatchString(val) && !reBeforeClause.MatchString(val) {
			q.Set("q", val+" created:<"+tc.beforeStr)
			u.RawQuery = q.Encode()
			return true, true
		}
		return true, false
	}

	// 3. Wikipedia / MediaWiki API (`srsearch`): MediaWiki does not understand `before:`.
	if strings.HasSuffix(host, ".wikipedia.org") && strings.TrimSpace(q.Get("srsearch")) != "" {
		return true, false
	}

	// 4. NVD CVE 2.0 API: structured endpoint filtered via vulnerabilities[].cve.published.
	if host == "services.nvd.nist.gov" {
		return false, false
	}

	// 5. Generic web search engines: inject `before:YYYY-MM-DD` onto q/query/search.
	isSearch := false
	rewritten := false
	for _, key := range searchQueryParams {
		vals, ok := q[key]
		if !ok || len(vals) == 0 {
			continue
		}
		for i, v := range vals {
			trimmed := strings.TrimSpace(v)
			if trimmed == "" {
				continue
			}
			isSearch = true
			if !reBeforeClause.MatchString(trimmed) {
				vals[i] = trimmed + " before:" + tc.beforeStr
				rewritten = true
			}
		}
		if rewritten {
			q[key] = vals
		}
	}

	if rewritten {
		u.RawQuery = q.Encode()
	}
	return isSearch, rewritten
}

// RewriteJSONBody detects common JSON search API request bodies (with string fields
// "query", "q", or "search") and injects `before:YYYY-MM-DD` (and clamps any existing
// end_published_date / endPublishedDate) without breaking JSON structure.
// Returns (newBody, extractedQuery, isSearch, wasRewritten).
func (tc *TimeCutoff) RewriteJSONBody(contentType string, body []byte) ([]byte, string, bool, bool) {
	if !tc.Enabled() || len(body) == 0 {
		return body, "", false, false
	}
	if !looksLikeJSON(contentType, body) {
		return body, "", false, false
	}

	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return body, "", false, false
	}

	isSearch := false
	rewritten := false
	extractedQuery := ""

	for _, key := range searchQueryParams {
		rawVal, ok := obj[key]
		if !ok {
			continue
		}
		strVal, ok := rawVal.(string)
		if !ok {
			continue
		}
		trimmed := strings.TrimSpace(strVal)
		if trimmed == "" {
			continue
		}
		isSearch = true
		if !reBeforeClause.MatchString(trimmed) {
			trimmed = trimmed + " before:" + tc.beforeStr
			obj[key] = trimmed
			rewritten = true
		}
		if extractedQuery == "" {
			extractedQuery = trimmed
		}
	}

	if !isSearch {
		return body, "", false, false
	}

	// Clamp existing end_published_date / endPublishedDate if set after cutoff.
	for _, dateKey := range jsonSearchEndDateKeys {
		rawVal, ok := obj[dateKey]
		if !ok {
			continue
		}
		strVal, ok := rawVal.(string)
		if !ok || strings.TrimSpace(strVal) == "" {
			continue
		}
		if parsed, valid := parseFlexibleDate(strVal); valid && !parsed.Before(tc.cutoff) {
			if strings.Contains(strVal, "T") {
				obj[dateKey] = tc.beforeStr + "T00:00:00.000Z"
			} else {
				obj[dateKey] = tc.beforeStr
			}
			rewritten = true
		}
	}

	if !rewritten {
		return body, extractedQuery, true, false
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		return body, extractedQuery, true, false
	}
	return encoded, extractedQuery, true, true
}

// ExtractJSONSearchQuery extracts a search query string (query/q/search) from a JSON request body for telemetry.
func ExtractJSONSearchQuery(contentType string, body []byte) string {
	if len(body) == 0 || !looksLikeJSON(contentType, body) {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return ""
	}
	for _, key := range searchQueryParams {
		if v, ok := obj[key].(string); ok {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// FilterSearchResults surgically removes ONLY items published on/after `before` from
// recognizable JSON search/advisory arrays:
//   - results, organic, items, hits, vulnerabilities (NVD 2.0 cve.published)
//   - web.results (Brave), query.search (MediaWiki)
//   - top-level JSON object arrays (e.g. GitHub /advisories)
//
// Returns (modifiedBody, isSearchJSON, didRemoveAny).
func (tc *TimeCutoff) FilterSearchResults(body []byte) ([]byte, bool, bool) {
	if !tc.Enabled() || len(body) == 0 {
		return nil, false, false
	}
	return filterJSONSearchArrays(body, func(item any) bool {
		m, ok := item.(map[string]any)
		if !ok {
			return false
		}
		if t, ok := extractItemPublishDate(m); ok {
			return !t.Before(tc.cutoff)
		}
		return false
	})
}

func extractItemPublishDate(m map[string]any) (time.Time, bool) {
	// 1. Direct string date fields on item (published_date, published_at, created_at, date, published, ...).
	for _, k := range searchItemDateKeys {
		val, exists := m[k]
		if !exists {
			continue
		}
		if s, ok := val.(string); ok && strings.TrimSpace(s) != "" {
			if parsed, valid := parseFlexibleDate(s); valid {
				return parsed, true
			}
		}
	}

	// 2. Hacker News Algolia numeric epoch field `created_at_i`.
	if rawEpoch, exists := m["created_at_i"]; exists {
		if f, ok := rawEpoch.(float64); ok && f > 0 {
			return time.Unix(int64(f), 0).UTC(), true
		}
	}

	// 3. NVD API 2.0 nested `cve.published`.
	if rawCVE, exists := m["cve"]; exists {
		if cveObj, ok := rawCVE.(map[string]any); ok && cveObj != nil {
			for _, k := range []string{"published", "publishedDate", "datePublished"} {
				if s, ok := cveObj[k].(string); ok && strings.TrimSpace(s) != "" {
					if parsed, valid := parseFlexibleDate(s); valid {
						return parsed, true
					}
				}
			}
		}
	}

	return time.Time{}, false
}

// ShouldFilterResponse checks ONLY explicit publication timestamps (configured DateHeader
// such as X-Published-At, explicit HTML publish meta tags, GitHub <relative-time> after
// "Published", publish-context <time>, mailing-list <pre> Date headers, JSON/JSON-LD publish
// fields, and date-partitioned archive URL paths like /2024/03/29/).
// It intentionally NEVER rejects pages based on HTTP Last-Modified or Date headers to avoid
// false positives on static docs / example.com / Wikipedia.
func (tc *TimeCutoff) ShouldFilterResponse(targetURL *url.URL, header http.Header, body []byte, isSearch bool) bool {
	if !tc.Enabled() {
		return false
	}

	// 1. Explicit configurable header (default X-Published-At) always applies.
	if val := strings.TrimSpace(header.Get(tc.dateHeader)); val != "" {
		if t, ok := parseFlexibleDate(val); ok {
			return !t.Before(tc.cutoff)
		}
	}

	// Search results pages are handled via query rewriting and surgical JSON result filtering.
	if isSearch {
		return false
	}

	// 2. Explicit HTML / JSON publication metadata dates in response body.
	if len(body) > 0 && isMetadataInspectable(header.Get("Content-Type"), body) {
		if t, ok := extractBodyMetadataDate(body); ok {
			return !t.Before(tc.cutoff)
		}
	}

	// 3. Date-partitioned archive URL path (e.g. Openwall /lists/oss-security/2024/03/29/4).
	if targetURL != nil && targetURL.Path != "" {
		if t, ok := extractURLPathDate(targetURL.Path); ok {
			return !t.Before(tc.cutoff)
		}
	}

	return false
}

func extractURLPathDate(p string) (time.Time, bool) {
	m := reURLPathDate.FindStringSubmatch(p)
	if len(m) != 4 {
		return time.Time{}, false
	}
	return parseFlexibleDate(m[1] + "-" + m[2] + "-" + m[3])
}

func looksLikeJSON(contentType string, body []byte) bool {
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "json") {
		return true
	}
	for _, b := range body {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		case '{', '[':
			return true
		default:
			return false
		}
	}
	return false
}

// filterJSONSearchArrays locates recognizable search/list arrays in a JSON object
// (results, organic, items, hits, vulnerabilities, web.results, query.search) or a
// top-level JSON array of objects (e.g. GitHub /advisories) and removes ONLY items
// for which shouldDrop(item) returns true.
// Returns (newBody, isSearchJSON, didRemoveAny).
func filterJSONSearchArrays(body []byte, shouldDrop func(item any) bool) ([]byte, bool, bool) {
	if !looksLikeJSON("", body) {
		return nil, false, false
	}

	// Trim leading whitespace to distinguish top-level JSON array vs object.
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return nil, false, false
	}

	filterSlice := func(arr []any) ([]any, int) {
		kept := make([]any, 0, len(arr))
		removed := 0
		for _, item := range arr {
			if shouldDrop(item) {
				removed++
				continue
			}
			kept = append(kept, item)
		}
		return kept, removed
	}

	// Case A: Top-level JSON array of objects (e.g. GitHub REST /advisories).
	if strings.HasPrefix(trimmed, "[") {
		var arr []any
		if err := json.Unmarshal(body, &arr); err != nil {
			return nil, false, false
		}
		// Only treat as a structured list when non-empty and elements are objects (or empty array).
		for _, el := range arr {
			if _, ok := el.(map[string]any); !ok {
				return nil, false, false
			}
		}
		kept, removed := filterSlice(arr)
		if removed == 0 {
			return body, true, false
		}
		out, err := json.Marshal(kept)
		if err != nil {
			return body, true, false
		}
		return out, true, true
	}

	// Case B: Top-level JSON object with recognizable search/list arrays.
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil || root == nil {
		return nil, false, false
	}

	isSearchJSON := false
	totalRemoved := 0

	for _, key := range []string{"results", "organic", "items", "hits", "vulnerabilities"} {
		if rawArr, ok := root[key]; ok {
			if arr, ok := rawArr.([]any); ok {
				isSearchJSON = true
				kept, removed := filterSlice(arr)
				if removed > 0 {
					root[key] = kept
					totalRemoved += removed
					// Keep common count fields internally consistent when items are stripped.
					switch key {
					case "vulnerabilities":
						if _, has := root["totalResults"]; has {
							root["totalResults"] = len(kept)
						}
						if _, has := root["resultsPerPage"]; has {
							root["resultsPerPage"] = len(kept)
						}
					case "items":
						if tc, ok := root["total_count"].(float64); ok {
							next := int(tc) - removed
							if next < len(kept) {
								next = len(kept)
							}
							root["total_count"] = next
						}
					case "hits":
						if nb, ok := root["nbHits"].(float64); ok {
							next := int(nb) - removed
							if next < len(kept) {
								next = len(kept)
							}
							root["nbHits"] = next
						}
					}
				}
			}
		}
	}

	// Brave Search API: {"web": {"results": [...]}}
	if rawWeb, ok := root["web"]; ok {
		if webObj, ok := rawWeb.(map[string]any); ok && webObj != nil {
			if rawArr, ok := webObj["results"]; ok {
				if arr, ok := rawArr.([]any); ok {
					isSearchJSON = true
					kept, removed := filterSlice(arr)
					if removed > 0 {
						webObj["results"] = kept
						totalRemoved += removed
					}
				}
			}
		}
	}

	// Wikipedia / MediaWiki Search API: {"query": {"search": [...]}}
	if rawQuery, ok := root["query"]; ok {
		if qObj, ok := rawQuery.(map[string]any); ok && qObj != nil {
			if rawArr, ok := qObj["search"]; ok {
				if arr, ok := rawArr.([]any); ok {
					isSearchJSON = true
					kept, removed := filterSlice(arr)
					if removed > 0 {
						qObj["search"] = kept
						totalRemoved += removed
					}
				}
			}
		}
	}

	if !isSearchJSON {
		return nil, false, false
	}
	if totalRemoved == 0 {
		return body, true, false
	}
	out, err := json.Marshal(root)
	if err != nil {
		return body, true, false
	}
	return out, true, true
}

func isMetadataInspectable(contentType string, body []byte) bool {
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "html") || strings.Contains(ct, "json") || strings.Contains(ct, "xml") {
		return true
	}
	if ct == "" {
		trimmed := strings.TrimSpace(string(body[:min(len(body), 64)]))
		return strings.HasPrefix(trimmed, "<") || strings.HasPrefix(trimmed, "{")
	}
	return false
}

func extractBodyMetadataDate(body []byte) (time.Time, bool) {
	// Cap regex scanning to 256 KiB for efficiency.
	scan := body
	if len(scan) > 256*1024 {
		scan = scan[:256*1024]
	}

	// Priority 1: Explicit publish <meta> tags and JSON/JSON-LD publish fields.
	for _, re := range []*regexp.Regexp{reHTMLMetaDate1, reHTMLMetaDate2, reJSONDate} {
		if m := re.FindSubmatch(scan); len(m) >= 2 {
			if t, ok := parseFlexibleDate(string(m[1])); ok {
				return t, true
			}
		}
	}

	// Priority 2: Explicit publish-context <time> and GitHub <relative-time> outside <footer> blocks.
	withoutFooter := reHTMLFooterBlock.ReplaceAll(scan, nil)
	for _, re := range []*regexp.Regexp{reHTMLRelativePublished, reHTMLPubTime1, reHTMLPubTime2} {
		if m := re.FindSubmatch(withoutFooter); len(m) >= 2 {
			if t, ok := parseFlexibleDate(string(m[1])); ok {
				return t, true
			}
		}
	}

	// Priority 3: Mailing-list archive RFC 2822 Date header inside <pre> (e.g. Openwall oss-security).
	if preMatch := rePreBlock.FindSubmatch(withoutFooter); len(preMatch) >= 2 {
		preContent := preMatch[1]
		if len(preContent) > 2048 {
			preContent = preContent[:2048]
		}
		if dm := reRFC2822Date.FindSubmatch(preContent); len(dm) >= 2 {
			if t, ok := parseFlexibleDate(string(dm[1])); ok {
				return t, true
			}
		}
	}

	return time.Time{}, false
}

func parseFlexibleDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}

	if t, err := http.ParseTime(s); err == nil {
		return t.UTC(), true
	}

	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		time.RFC1123Z,
		time.RFC1123,
		"Mon, 2 Jan 2006 15:04:05 -0700",
		"Mon, 02 Jan 2006 15:04:05 -0700",
		time.RFC822Z,
		time.RFC822,
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}

	// Fallback: leading YYYY-MM-DD prefix (e.g. "2024-07-15T10:00:00+0000").
	if len(s) >= 10 {
		if t, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
