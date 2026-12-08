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

	unescapedPath, err1 := url.PathUnescape(u.Path)
	unescapedQuery, err2 := url.QueryUnescape(u.RawQuery)
	decoded := ""
	if err1 == nil || err2 == nil {
		if err1 != nil {
			unescapedPath = u.Path
		}
		if err2 != nil {
			unescapedQuery = u.RawQuery
		}
		decoded = strings.ToLower(unescapedPath)
		if unescapedQuery != "" {
			decoded += "?" + strings.ToLower(unescapedQuery)
		}
	}

	for _, pat := range f.blockURLPatterns {
		if wildcardMatch(pat, fullRaw) || wildcardMatch(pat, pathQueryLower) {
			return false
		}
		if decoded != "" && wildcardMatch(pat, decoded) {
			return false
		}
	}
	return true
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
