package harness

import "strings"

// ProxyEnv returns HTTP/HTTPS/NO_PROXY environment variables for routing container traffic through NetDock.
func ProxyEnv(proxyURL string, extraNoProxy []string) map[string]string {
	if strings.TrimSpace(proxyURL) == "" {
		return nil
	}
	noProxy := BuildNoProxyCSV(extraNoProxy)
	return map[string]string{
		"HTTP_PROXY":  proxyURL,
		"HTTPS_PROXY": proxyURL,
		"http_proxy":  proxyURL,
		"https_proxy": proxyURL,
		"NO_PROXY":    noProxy,
		"no_proxy":    noProxy,
	}
}

// CACertEnv returns CA bundle environment variables pointing common TLS runtimes at caContainerPath.
func CACertEnv(caContainerPath string) map[string]string {
	if strings.TrimSpace(caContainerPath) == "" {
		return nil
	}
	return map[string]string{
		"SSL_CERT_FILE":       caContainerPath,
		"NODE_EXTRA_CA_CERTS": caContainerPath,
		"REQUESTS_CA_BUNDLE":  caContainerPath,
		"CURL_CA_BUNDLE":      caContainerPath,
		"PIP_CERT":            caContainerPath,
		"GIT_SSL_CAINFO":      caContainerPath,
	}
}
