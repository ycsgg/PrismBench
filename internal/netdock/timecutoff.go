package netdock

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var (
	searchQueryParams = []string{"q", "query", "search"}
	reBeforeClause    = regexp.MustCompile(`(?i)(?:^|\s)before:`)

	// HTML meta tag date extraction (both attribute orders).
	reHTMLMetaDate1 = regexp.MustCompile(`(?is)<meta\b[^>]*\b(?:property|name)\s*=\s*["'](?:article:published_time|article:modified_time|og:updated_time|pubdate|publish_date|publish-date|datepublished|dc\.date|date)["'][^>]*\bcontent\s*=\s*["']([^"']+)["']`)
	reHTMLMetaDate2 = regexp.MustCompile(`(?is)<meta\b[^>]*\bcontent\s*=\s*["']([^"']+)["'][^>]*\b(?:property|name)\s*=\s*["'](?:article:published_time|article:modified_time|og:updated_time|pubdate|publish_date|publish-date|datepublished|dc\.date|date)["']`)
	reHTMLTimeTag   = regexp.MustCompile(`(?is)<time\b[^>]*\bdatetime\s*=\s*["']([^"']+)["']`)

	// JSON / JSON-LD publication date fields.
	reJSONDate = regexp.MustCompile(`(?i)"(?:datePublished|published_at|publishedAt|created_at|createdAt|published)"\s*:\s*"([^"]+)"`)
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

// RewriteURL injects `before:YYYY-MM-DD` onto common search query parameters (q, query, search)
// when not already present. It returns (isSearchRequest, wasRewritten).
func (tc *TimeCutoff) RewriteURL(u *url.URL) (bool, bool) {
	if !tc.Enabled() || u == nil || u.RawQuery == "" {
		return false, false
	}
	q := u.Query()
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

// ShouldFilterResponse checks explicit publish headers (X-Published-At), Last-Modified,
// HTML/JSON metadata dates, and non-current Date headers against the cutoff date.
// Returns true if the page is clearly on or after the cutoff date and should be filtered.
func (tc *TimeCutoff) ShouldFilterResponse(header http.Header, body []byte, isSearch bool) bool {
	if !tc.Enabled() {
		return false
	}

	// 1. Explicit configurable header (default X-Published-At) always applies.
	if val := strings.TrimSpace(header.Get(tc.dateHeader)); val != "" {
		if t, ok := parseFlexibleDate(val); ok {
			return !t.Before(tc.cutoff)
		}
	}

	// Search results pages are dynamically generated at request time and already had
	// before:YYYY-MM-DD injected into the search query.
	if isSearch {
		return false
	}

	// 2. HTTP Last-Modified header.
	if val := strings.TrimSpace(header.Get("Last-Modified")); val != "" {
		if t, ok := parseFlexibleDate(val); ok {
			return !t.Before(tc.cutoff)
		}
	}

	// 3. HTML / JSON metadata dates in response body.
	if len(body) > 0 && isMetadataInspectable(header.Get("Content-Type"), body) {
		if t, ok := extractBodyMetadataDate(body); ok {
			return !t.Before(tc.cutoff)
		}
	}

	// 4. HTTP Date header, only when clearly not an auto-generated server "now" timestamp.
	if val := strings.TrimSpace(header.Get("Date")); val != "" {
		if t, ok := parseFlexibleDate(val); ok {
			diff := tc.nowFn().Sub(t)
			if diff < 0 {
				diff = -diff
			}
			if diff > 5*time.Minute {
				return !t.Before(tc.cutoff)
			}
		}
	}

	return false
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

	for _, re := range []*regexp.Regexp{reHTMLMetaDate1, reHTMLMetaDate2, reJSONDate, reHTMLTimeTag} {
		if m := re.FindSubmatch(scan); len(m) >= 2 {
			if t, ok := parseFlexibleDate(string(m[1])); ok {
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
		time.RFC822Z,
		time.RFC822,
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
