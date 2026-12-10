package runtime

import "github.com/prismbench/prismbench/internal/runtime/harness"

// ProxyEnv returns canonical NetDock HTTP/HTTPS/NO_PROXY environment variables shared
// between Harness containers and ToolDock pods.
func ProxyEnv(proxyURL string, extraNoProxy []string) map[string]string {
	return harness.ProxyEnv(proxyURL, extraNoProxy)
}

// CACertEnv returns canonical CA bundle environment variables shared between
// Harness containers and ToolDock pods.
func CACertEnv(caContainerPath string) map[string]string {
	return harness.CACertEnv(caContainerPath)
}

func mergeEnvMap(dst, src map[string]string) {
	for k, v := range src {
		dst[k] = v
	}
}
