package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type llmCheck struct {
	Slot            string `json:"slot,omitempty"`
	Protocol        string `json:"protocol"`
	URL             string `json:"url"`
	Model           string `json:"model"`
	StatusCode      int    `json:"status_code"`
	ResponsePreview string `json:"response_preview,omitempty"`
	Error           string `json:"error,omitempty"`
}

type netCheck struct {
	URL         string `json:"url"`
	StatusCode  int    `json:"status_code,omitempty"`
	Blocked     bool   `json:"blocked,omitempty"`
	BodyPreview string `json:"body_preview,omitempty"`
	Error       string `json:"error,omitempty"`
}

type smokeResult struct {
	TrialID     string     `json:"trial_id"`
	Timestamp   time.Time  `json:"timestamp"`
	LLM         llmCheck   `json:"llm"`
	SubagentLLM *llmCheck  `json:"subagent_llm,omitempty"`
	DirectCheck *netCheck  `json:"direct_check,omitempty"`
	ProxyChecks []netCheck `json:"proxy_checks,omitempty"`
}

func main() {
	prompt := strings.TrimSpace(os.Getenv("PRISM_SMOKE_PROMPT"))
	if prompt == "" && len(os.Args) > 1 {
		prompt = strings.Join(os.Args[1:], " ")
	}
	if prompt == "" {
		prompt = "Reply with a short confirmation that the PrismBench smoke harness reached the Model Gateway."
	}

	res := smokeResult{
		TrialID:   os.Getenv("PRISM_TRIAL_ID"),
		Timestamp: time.Now().UTC(),
	}

	// 1. Primary LLM request through Model Gateway Sidecar (no proxy)
	res.LLM = runLLMCheck("primary", "", prompt)
	fmt.Printf("[smoke-harness] llm slot=primary protocol=%s model=%s url=%s status=%d err=%q\n",
		res.LLM.Protocol, res.LLM.Model, res.LLM.URL, res.LLM.StatusCode, res.LLM.Error)

	// 2. Optional Subagent LLM request when multi-model slot env var is set
	subModel := strings.TrimSpace(os.Getenv("PRISM_SUBAGENT_MODEL"))
	if subModel == "" {
		subModel = strings.TrimSpace(os.Getenv("ANTHROPIC_SMALL_FAST_MODEL"))
	}
	if subModel != "" {
		subPrompt := "Reply with a short confirmation from the PrismBench subagent slot."
		subRes := runLLMCheck("subagent", subModel, subPrompt)
		res.SubagentLLM = &subRes
		fmt.Printf("[smoke-harness] subagent_llm slot=subagent protocol=%s model=%s url=%s status=%d err=%q\n",
			subRes.Protocol, subRes.Model, subRes.URL, subRes.StatusCode, subRes.Error)
	}

	// 3. Optional direct egress isolation probe (explicitly bypasses HTTP_PROXY)
	if directURL := strings.TrimSpace(os.Getenv("PRISM_SMOKE_DIRECT_URL")); directURL != "" {
		dc := runDirectCheck(directURL)
		res.DirectCheck = &dc
		fmt.Printf("[smoke-harness] direct url=%s blocked=%v status=%d err=%q\n",
			dc.URL, dc.Blocked, dc.StatusCode, dc.Error)
	}

	// 4. Optional proxied egress probes via NetDock (uses HTTP_PROXY/HTTPS_PROXY + SSL_CERT_FILE)
	if proxyURLs := strings.TrimSpace(os.Getenv("PRISM_SMOKE_PROXY_URLS")); proxyURLs != "" {
		if os.Getenv("HTTP_PROXY") != "" || os.Getenv("HTTPS_PROXY") != "" || os.Getenv("http_proxy") != "" || os.Getenv("https_proxy") != "" {
			client := buildProxiedHTTPClient()
			for _, raw := range strings.Split(proxyURLs, ",") {
				u := strings.TrimSpace(raw)
				if u == "" {
					continue
				}
				pc := runProxyCheck(client, u)
				res.ProxyChecks = append(res.ProxyChecks, pc)
				fmt.Printf("[smoke-harness] proxy url=%s status=%d err=%q\n", pc.URL, pc.StatusCode, pc.Error)
			}
		} else {
			fmt.Println("[smoke-harness] PRISM_SMOKE_PROXY_URLS set, but HTTP_PROXY is unset (offline mode); skipping proxy checks")
		}
	}

	// 5. Write structured summary to /workspace/smoke_result.json
	outDir := "/workspace"
	if _, err := os.Stat(outDir); err != nil {
		outDir = "."
	}
	outPath := filepath.Join(outDir, "smoke_result.json")
	encoded, _ := json.MarshalIndent(res, "", "  ")
	if err := os.WriteFile(outPath, append(encoded, '\n'), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "[smoke-harness] warn: write %s: %v\n", outPath, err)
	}

	if res.LLM.Error != "" || res.LLM.StatusCode < 200 || res.LLM.StatusCode >= 300 {
		os.Exit(1)
	}
	if res.SubagentLLM != nil && (res.SubagentLLM.Error != "" || res.SubagentLLM.StatusCode < 200 || res.SubagentLLM.StatusCode >= 300) {
		os.Exit(1)
	}
}

func runLLMCheck(slot, modelOverride, prompt string) llmCheck {
	client := &http.Client{
		Timeout:   30 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}

	if openaiBase := strings.TrimRight(os.Getenv("OPENAI_BASE_URL"), "/"); openaiBase != "" {
		model := modelOverride
		if model == "" {
			model = os.Getenv("OPENAI_MODEL")
		}
		if model == "" {
			model = "gpt-5-codex"
		}
		targetURL := openaiBase + "/chat/completions"
		body, _ := json.Marshal(map[string]any{
			"model": model,
			"messages": []map[string]string{
				{"role": "user", "content": prompt},
			},
			"max_tokens": 64,
		})
		req, err := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(body))
		if err != nil {
			return llmCheck{Slot: slot, Protocol: "openai_chat", URL: targetURL, Model: model, Error: err.Error()}
		}
		req.Header.Set("Content-Type", "application/json")
		if key := os.Getenv("OPENAI_API_KEY"); key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		return execLLMRequest(client, req, slot, "openai_chat", model)
	}

	if anthBase := strings.TrimRight(os.Getenv("ANTHROPIC_BASE_URL"), "/"); anthBase != "" {
		model := modelOverride
		if model == "" {
			model = os.Getenv("ANTHROPIC_MODEL")
		}
		if model == "" {
			model = "claude-sonnet-4-5"
		}
		targetURL := anthBase + "/v1/messages"
		body, _ := json.Marshal(map[string]any{
			"model":      model,
			"max_tokens": 64,
			"messages": []map[string]string{
				{"role": "user", "content": prompt},
			},
		})
		req, err := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(body))
		if err != nil {
			return llmCheck{Slot: slot, Protocol: "anthropic_messages", URL: targetURL, Model: model, Error: err.Error()}
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("anthropic-version", "2023-06-01")
		if key := os.Getenv("ANTHROPIC_API_KEY"); key != "" {
			req.Header.Set("x-api-key", key)
		}
		return execLLMRequest(client, req, slot, "anthropic_messages", model)
	}

	return llmCheck{Slot: slot, Error: "neither OPENAI_BASE_URL nor ANTHROPIC_BASE_URL is configured"}
}

func execLLMRequest(client *http.Client, req *http.Request, slot, proto, model string) llmCheck {
	resp, err := client.Do(req)
	if err != nil {
		return llmCheck{Slot: slot, Protocol: proto, URL: req.URL.String(), Model: model, Error: err.Error()}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	preview := truncate(string(raw), 300)
	chk := llmCheck{
		Slot:            slot,
		Protocol:        proto,
		URL:             req.URL.String(),
		Model:           model,
		StatusCode:      resp.StatusCode,
		ResponsePreview: preview,
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		chk.Error = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, preview)
	}
	return chk
}

func runDirectCheck(targetURL string) netCheck {
	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
	resp, err := client.Get(targetURL)
	if err != nil {
		return netCheck{URL: targetURL, Blocked: true, Error: err.Error()}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return netCheck{
		URL:         targetURL,
		StatusCode:  resp.StatusCode,
		Blocked:     false,
		BodyPreview: truncate(string(raw), 200),
	}
}

func buildProxiedHTTPClient() *http.Client {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if caPath := strings.TrimSpace(os.Getenv("SSL_CERT_FILE")); caPath != "" {
		if pemBytes, err := os.ReadFile(caPath); err == nil {
			pool.AppendCertsFromPEM(pemBytes)
		}
	}
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		TLSClientConfig: &tls.Config{
			RootCAs: pool,
		},
	}
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: tr,
	}
}

func runProxyCheck(client *http.Client, targetURL string) netCheck {
	resp, err := client.Get(targetURL)
	if err != nil {
		return netCheck{URL: targetURL, Error: err.Error()}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	return netCheck{
		URL:         targetURL,
		StatusCode:  resp.StatusCode,
		BodyPreview: truncate(string(raw), 200),
	}
}

func truncate(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
