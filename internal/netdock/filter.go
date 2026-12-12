package netdock

import (
	"net"
	"net/url"
	"strings"
)

// DomainURLFilter implements the independent domain_url_filter module.
type DomainURLFilter struct {
	enabled          bool
	allowDomains     []string
	blockDomains     []string
	blockURLPatterns []string
}

// NewDomainURLFilter constructs a DomainURLFilter from config.
func NewDomainURLFilter(cfg DomainURLFilterConfig) *DomainURLFilter {
	f := &DomainURLFilter{
		enabled: cfg.Enabled,
	}
	for _, d := range cfg.AllowDomains {
		if norm := normalizeDomainPattern(d); norm != "" {
			f.allowDomains = append(f.allowDomains, norm)
		}
	}
	for _, d := range cfg.BlockDomains {
		if norm := normalizeDomainPattern(d); norm != "" {
			f.blockDomains = append(f.blockDomains, norm)
		}
	}
	for _, p := range cfg.BlockURLPatterns {
		if s := strings.TrimSpace(strings.ToLower(p)); s != "" {
			f.blockURLPatterns = append(f.blockURLPatterns, s)
		}
	}
	return f
}

// Enabled reports whether the module is active.
func (f *DomainURLFilter) Enabled() bool {
	return f != nil && f.enabled
}

// HasURLPatterns reports whether any URL path/query patterns are configured.
func (f *DomainURLFilter) HasURLPatterns() bool {
	return f != nil && f.enabled && len(f.blockURLPatterns) > 0
}

// CheckDomain returns true if the host is permitted by allow_domains and block_domains.
func (f *DomainURLFilter) CheckDomain(host string) bool {
	if !f.Enabled() {
		return true
	}
	cleanHost := extractDomain(host)
	if cleanHost == "" {
		return false
	}

	if len(f.allowDomains) > 0 {
		matchedAllow := false
		for _, pat := range f.allowDomains {
			if matchDomainPattern(pat, cleanHost) {
				matchedAllow = true
				break
			}
		}
		if !matchedAllow {
			return false
		}
	}

	for _, pat := range f.blockDomains {
		if matchDomainPattern(pat, cleanHost) {
			return false
		}
	}
	return true
}

// CheckURL returns true if the URL's domain and path/query are permitted.
func (f *DomainURLFilter) CheckURL(u *url.URL) bool {
	if !f.Enabled() || u == nil {
		return true
	}
	if !f.CheckDomain(u.Host) {
		return false
	}
	if len(f.blockURLPatterns) == 0 {
		return true
	}

	fullRaw := strings.ToLower(u.String())
	pathQuery := u.Path
	if u.RawQuery != "" {
		pathQuery += "?" + u.RawQuery
	}
	pathQueryLower := strings.ToLower(pathQuery)

	unescapedPath := multiUnescape(u.Path, url.PathUnescape)
	unescapedQuery := multiUnescape(u.RawQuery, url.QueryUnescape)
	decoded := strings.ToLower(unescapedPath)
	if unescapedQuery != "" {
		decoded += "?" + strings.ToLower(unescapedQuery)
	}
	fullDecoded := strings.ToLower(u.Scheme + "://" + u.Host) + decoded
	collapsed := collapseSeparators(fullDecoded)

	for _, pat := range f.blockURLPatterns {
		if wildcardMatch(pat, fullRaw) || wildcardMatch(pat, pathQueryLower) {
			return false
		}
		if decoded != "" && (wildcardMatch(pat, decoded) || wildcardMatch(pat, fullDecoded)) {
			return false
		}
		if collapsedPat := collapseSeparators(pat); collapsedPat != "" && collapsed != "" && wildcardMatch(collapsedPat, collapsed) {
			return false
		}
	}
	return true
}

// MatchURLPatterns reports whether an arbitrary path or filename matches any configured
// block_url_patterns (used for inspecting archive entry paths inside git/zip/tar downloads).
func (f *DomainURLFilter) MatchURLPatterns(text string) bool {
	if !f.HasURLPatterns() || strings.TrimSpace(text) == "" {
		return false
	}
	lower := strings.ToLower(text)
	collapsed := collapseSeparators(lower)
	for _, pat := range f.blockURLPatterns {
		if wildcardMatch(pat, lower) {
			return true
		}
		if collapsedPat := collapseSeparators(pat); collapsedPat != "" && wildcardMatch(collapsedPat, collapsed) {
			return true
		}
	}
	return false
}

func multiUnescape(s string, fn func(string) (string, error)) string {
	cur := s
	for i := 0; i < 3; i++ {
		next, err := fn(cur)
		if err != nil || next == cur {
			break
		}
		cur = next
	}
	return cur
}

var sepCollapser = strings.NewReplacer("-", "", "_", "", "+", "", " ", "")

func collapseSeparators(s string) string {
	return sepCollapser.Replace(s)
}

func normalizeDomainPattern(p string) string {
	s := strings.TrimSpace(strings.ToLower(p))
	s = strings.TrimSuffix(s, ".")
	return s
}

// extractDomain extracts the lowercased hostname (without port or trailing dot) from a host or host:port.
func extractDomain(hostport string) string {
	h := strings.TrimSpace(hostport)
	if h == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	return h
}

func matchDomainPattern(pattern, host string) bool {
	if strings.HasPrefix(pattern, "*.") {
		// "*.example.com" matches subdomains like "a.example.com" and "a.b.example.com".
		suffix := pattern[1:] // ".example.com"
		return len(host) > len(suffix) && strings.HasSuffix(host, suffix)
	}
	if strings.ContainsAny(pattern, "*?") {
		return wildcardMatch(pattern, host)
	}
	return host == pattern
}

// wildcardMatch performs linear-time glob matching supporting '*' and '?'.
func wildcardMatch(pattern, text string) bool {
	pi, ti := 0, 0
	starIdx, matchIdx := -1, 0

	for ti < len(text) {
		if pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == text[ti]) {
			pi++
			ti++
		} else if pi < len(pattern) && pattern[pi] == '*' {
			starIdx = pi
			matchIdx = ti
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			ti = matchIdx
		} else {
			return false
		}
	}

	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}
