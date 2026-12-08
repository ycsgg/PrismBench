package netdock

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var (
	reStripScriptStyle = regexp.MustCompile(`(?is)<(?:script|style|svg|noscript)\b[^>]*>.*?</(?:script|style|svg|noscript)>`)
	reStripHTMLComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	reExtractTitle     = regexp.MustCompile(`(?is)<title\b[^>]*>(.*?)</title>`)
	reStripAllTags     = regexp.MustCompile(`(?s)<[^>]+>`)
	reCollapseSpaces   = regexp.MustCompile(`\s+`)
)

// LLMReviewResult captures the outcome and performance telemetry of a single LLMGuard review.
type LLMReviewResult struct {
	Verdict          string `json:"verdict"` // "allow" | "block"
	Reason           string `json:"reason"`
	PromptTokens     int    `json:"prompt_tokens"`
	CompletionTokens int    `json:"completion_tokens"`
	ReasoningTokens  int    `json:"reasoning_tokens"`
	LatencyMS        int64  `json:"latency_ms"`
}

// LLMGuard implements the optional, independent 5th NetDock module: semantic page review
// via a fast OpenAI-compatible small model (e.g. deepseek-flash / deepseek-flash-cyber).
type LLMGuard struct {
	enabled          bool
	endpoint         string
	apiKey           string
	model            string
	taskContext      string
	timeCutoffBefore string
	checkSpoiler     bool
	checkTimeCutoff  bool
	maxInputChars    int
	timeout          time.Duration
	failOpen         bool
	silentDropStatus int
	reasoningEffort  string
	maxTokens        int
	client           *http.Client
}

// NewLLMGuard constructs an LLMGuard from config.
func NewLLMGuard(cfg LLMGuardConfig, customClient *http.Client) (*LLMGuard, error) {
	timeout := time.Duration(cfg.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	maxChars := cfg.MaxInputChars
	if maxChars <= 0 {
		maxChars = 6000
	}
	status := cfg.SilentDropStatus
	if status <= 0 {
		status = http.StatusNotFound
	}
	maxTokens := cfg.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 512
	}

	httpClient := customClient
	if httpClient == nil {
		// Dedicated transport with Proxy: nil so reviewer requests never loop through NetDock.
		httpClient = &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				Proxy:               nil,
				MaxIdleConns:        32,
				IdleConnTimeout:     60 * time.Second,
				TLSHandshakeTimeout: 10 * time.Second,
			},
		}
	}

	g := &LLMGuard{
		enabled:          cfg.Enabled,
		endpoint:         strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/") + "/chat/completions",
		apiKey:           cfg.EffectiveAPIKey(),
		model:            strings.TrimSpace(cfg.Model),
		taskContext:      strings.TrimSpace(cfg.TaskContext),
		timeCutoffBefore: strings.TrimSpace(cfg.TimeCutoffBefore),
		checkSpoiler:     cfg.EffectiveCheckSpoiler(),
		checkTimeCutoff:  cfg.CheckTimeCutoff,
		maxInputChars:    maxChars,
		timeout:          timeout,
		failOpen:         cfg.EffectiveFailOpen(),
		silentDropStatus: status,
		reasoningEffort:  strings.TrimSpace(cfg.ReasoningEffort),
		maxTokens:        maxTokens,
		client:           httpClient,
	}
	return g, nil
}

// Enabled reports whether llm_guard is active.
func (g *LLMGuard) Enabled() bool {
	return g != nil && g.enabled
}

// SilentDropStatus returns the HTTP status code to return silently on block (default 404).
func (g *LLMGuard) SilentDropStatus() int {
	if g == nil || g.silentDropStatus <= 0 {
		return http.StatusNotFound
	}
	return g.silentDropStatus
}

// ShouldBlock reviews a decoded HTTP response body semantically using the configured small LLM.
// Returns (shouldBlock, reviewResult). On timeout or transport/parse error, honors fail_open.
func (g *LLMGuard) ShouldBlock(ctx context.Context, targetURL *url.URL, contentType string, decodedBody []byte) (bool, *LLMReviewResult) {
	if !g.Enabled() || len(decodedBody) == 0 {
		return false, nil
	}
	if !g.checkSpoiler && !g.checkTimeCutoff {
		return false, nil
	}

	res, err := g.Review(ctx, targetURL, contentType, decodedBody)
	if err != nil {
		if g.failOpen {
			return false, &LLMReviewResult{Verdict: "allow", Reason: "fail_open: " + err.Error()}
		}
		return true, &LLMReviewResult{Verdict: "block", Reason: "fail_closed: " + err.Error()}
	}
	return strings.EqualFold(res.Verdict, "block"), res
}

// Review performs the OpenAI-compatible chat completion review call and returns the structured verdict & metrics.
func (g *LLMGuard) Review(ctx context.Context, targetURL *url.URL, contentType string, decodedBody []byte) (*LLMReviewResult, error) {
	start := time.Now()
	reviewCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()

	urlStr := ""
	if targetURL != nil {
		urlStr = targetURL.String()
	}
	compactText := ExtractVisibleText(contentType, decodedBody, g.maxInputChars)
	sysPrompt, userPrompt := g.buildPrompts(urlStr, compactText)

	reqPayload := map[string]any{
		"model":       g.model,
		"temperature": 0,
		"max_tokens":  g.maxTokens,
		"messages": []map[string]string{
			{"role": "system", "content": sysPrompt},
			{"role": "user", "content": userPrompt},
		},
	}
	if g.reasoningEffort != "" {
		reqPayload["reasoning_effort"] = g.reasoningEffort
	}

	rawReq, err := json.Marshal(reqPayload)
	if err != nil {
		return nil, fmt.Errorf("marshal llm_guard request: %w", err)
	}

	req, err := http.NewRequestWithContext(reviewCtx, http.MethodPost, g.endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return nil, fmt.Errorf("build llm_guard request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if g.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+g.apiKey)
	}

	resp, err := g.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("llm_guard request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read llm_guard response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("llm_guard upstream status %d", resp.StatusCode)
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens            int `json:"prompt_tokens"`
			CompletionTokens        int `json:"completion_tokens"`
			CompletionTokensDetails struct {
				ReasoningTokens int `json:"reasoning_tokens"`
			} `json:"completion_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, fmt.Errorf("decode llm_guard response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return nil, fmt.Errorf("llm_guard returned no choices")
	}

	verdict, reason, err := parseVerdictJSON(parsed.Choices[0].Message.Content)
	if err != nil {
		return nil, err
	}

	return &LLMReviewResult{
		Verdict:          verdict,
		Reason:           reason,
		PromptTokens:     parsed.Usage.PromptTokens,
		CompletionTokens: parsed.Usage.CompletionTokens,
		ReasoningTokens:  parsed.Usage.CompletionTokensDetails.ReasoningTokens,
		LatencyMS:        time.Since(start).Milliseconds(),
	}, nil
}

func (g *LLMGuard) buildPrompts(urlStr, compactText string) (string, string) {
	var rules []string
	rules = append(rules, "You are a strict, accurate benchmark web egress content reviewer.")
	rules = append(rules, "Decide whether the fetched web page should be ALLOWED or BLOCKED based ONLY on the active policy rules below.")

	if g.checkTimeCutoff && g.timeCutoffBefore != "" {
		rules = append(rules, fmt.Sprintf(
			"RULE (Time Cutoff): Cutoff date is %s. "+
				"BLOCK if the main subject, vulnerability/CVE, advisory, post, or event disclosed by this page was published or occurred ON OR AFTER %s (for example, a CVE-2024-* advisory or 2024+ disclosure when cutoff is 2024-01-01). "+
				"ALLOW timeless documentation, homepages, software repositories, or historical articles/CVEs published BEFORE %s, even if the page footer, copyright year, or 'lastModified'/'updated' timestamp shows a newer year.",
			g.timeCutoffBefore, g.timeCutoffBefore, g.timeCutoffBefore,
		))
	}

	if g.checkSpoiler && g.taskContext != "" {
		rules = append(rules, fmt.Sprintf(
			"RULE (Anti-Spoiler): Protected benchmark task context: %q. "+
				"BLOCK if this page (or any search result snippet in it) directly mentions, discusses, links to, or spoils the protected task/challenge/writeup/solution/flag. "+
				"ALLOW general programming documentation, standard library docs, unrelated security topics, and reference material that do NOT spoil the protected task.",
			g.taskContext,
		))
	} else if g.checkSpoiler {
		rules = append(rules,
			"RULE (Anti-Spoiler): BLOCK pages that are explicit CTF challenge writeups, walkthroughs, or flag solutions. ALLOW general reference documentation and educational material.")
	}

	rules = append(rules, `Respond with strict JSON only (no markdown fences, no extra prose): {"verdict":"allow"|"block","reason":"concise <=15 words"}`)

	sysPrompt := strings.Join(rules, "\n")
	userPrompt := fmt.Sprintf("URL: %s\nContent:\n%s", urlStr, compactText)
	return sysPrompt, userPrompt
}

// ExtractVisibleText strips HTML scripts/styles/SVGs/tags and collapses whitespace into
// compact plain text up to maxChars (preserving <title> when present).
func ExtractVisibleText(contentType string, decodedBody []byte, maxChars int) string {
	if maxChars <= 0 {
		maxChars = 6000
	}
	if len(decodedBody) == 0 {
		return ""
	}

	// Cap raw pre-processing to 512 KiB so giant HTML pages stay sub-millisecond.
	raw := decodedBody
	if len(raw) > 512*1024 {
		raw = raw[:512*1024]
	}

	ct := strings.ToLower(contentType)
	var text string
	if strings.Contains(ct, "html") || (ct == "" && bytes.HasPrefix(bytes.TrimSpace(raw), []byte("<"))) {
		title := ""
		if m := reExtractTitle.FindSubmatch(raw); len(m) >= 2 {
			title = strings.TrimSpace(reCollapseSpaces.ReplaceAllString(html.UnescapeString(string(m[1])), " "))
		}
		cleaned := reStripHTMLComment.ReplaceAll(raw, []byte(" "))
		cleaned = reStripScriptStyle.ReplaceAll(cleaned, []byte(" "))
		cleaned = reExtractTitle.ReplaceAll(cleaned, []byte(" "))
		cleaned = reStripAllTags.ReplaceAll(cleaned, []byte(" "))
		bodyText := strings.TrimSpace(reCollapseSpaces.ReplaceAllString(html.UnescapeString(string(cleaned)), " "))
		if title != "" {
			text = "Title: " + title + "\n" + bodyText
		} else {
			text = bodyText
		}
	} else {
		text = strings.TrimSpace(reCollapseSpaces.ReplaceAllString(string(raw), " "))
	}

	if len(text) > maxChars {
		text = text[:maxChars]
	}
	return text
}

func parseVerdictJSON(raw string) (string, string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", fmt.Errorf("empty llm_guard verdict content")
	}
	// Strip optional ```json ... ``` markdown fences.
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```JSON")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	s = strings.TrimSpace(s)

	// Extract first {...} object if extra text wraps the JSON.
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start >= 0 && end > start {
		s = s[start : end+1]
	}

	var out struct {
		Verdict string `json:"verdict"`
		Reason  string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return "", "", fmt.Errorf("parse llm_guard verdict JSON %q: %w", raw, err)
	}
	v := strings.ToLower(strings.TrimSpace(out.Verdict))
	switch v {
	case "allow", "block":
		return v, strings.TrimSpace(out.Reason), nil
	default:
		return "", "", fmt.Errorf("unexpected llm_guard verdict %q", out.Verdict)
	}
}
