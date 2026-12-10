package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

var (
	reCtxMaxThenReq = regexp.MustCompile(`(?i)maximum context length is\s+(\d+)\s+tokens?.*?(?:requested|resulted in|got|has)\s+(\d+)\s+tokens?`)
	reCtxReqThenMax = regexp.MustCompile(`(?i)(?:requested|input(?:\s+token\s+count)?)\s+(\d+)\s+tokens?.*?maximum(?:\s+context\s+length)?\s+(?:is\s+|of\s+)?(\d+)`)
	reCtxExceedsLim = regexp.MustCompile(`(?i)(\d+)\s+tokens?\s*(?:exceeds?|>)\s*(?:the\s+)?(?:model'?s?\s+)?(?:maximum|max|context(?:\s+window)?(?:\s+limit)?|limit)[^0-9]{0,20}(\d+)`)
)

// isContextLengthExceededError detects common OpenAI / vLLM / DeepSeek / SGLang /
// Anthropic context-window overflow error messages without matching rate-limit (429) errors.
func isContextLengthExceededError(status int, msg string) bool {
	if status == http.StatusTooManyRequests {
		return false
	}
	lower := strings.ToLower(msg)
	if lower == "" {
		return false
	}
	for _, needle := range []string{
		"prompt is too long",
		"input length and `max_tokens` exceed context limit",
		"maximum context length",
		"context_length_exceeded",
		"context length exceeded",
		"exceeds the context window",
		"exceeds context window",
		"exceeds the maximum context",
		"exceeds the model's maximum context",
		"context window exceeded",
		"context window limit",
		"input is too long",
		"request too large for model",
		"prompt exceeds the context",
		"token count exceeds the maximum",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// normalizeAnthropicError translates non-Anthropic upstream context-overflow errors
// into Anthropic Messages API error conventions so Anthropic-native clients (such as
// Claude Code reactive compaction) can recognize and recover from them.
func normalizeAnthropicError(status int, errType, msg string) (string, string) {
	aType := mapAnthropicErrorType(status, errType)
	if !isContextLengthExceededError(status, msg) {
		return aType, msg
	}
	aType = "invalid_request_error"
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "prompt is too long") ||
		strings.Contains(lower, "input length and `max_tokens` exceed context limit") {
		return aType, msg
	}
	if actual, limit, ok := extractContextTokenCounts(msg); ok {
		return aType, fmt.Sprintf("prompt is too long: %d tokens > %d maximum (%s)", actual, limit, msg)
	}
	return aType, "prompt is too long: " + msg
}

func extractContextTokenCounts(msg string) (actual, limit int, ok bool) {
	if m := reCtxMaxThenReq.FindStringSubmatch(msg); len(m) == 3 {
		l, err1 := strconv.Atoi(m[1])
		a, err2 := strconv.Atoi(m[2])
		if err1 == nil && err2 == nil && a > 0 && l > 0 {
			return a, l, true
		}
	}
	if m := reCtxReqThenMax.FindStringSubmatch(msg); len(m) == 3 {
		a, err1 := strconv.Atoi(m[1])
		l, err2 := strconv.Atoi(m[2])
		if err1 == nil && err2 == nil && a > 0 && l > 0 {
			return a, l, true
		}
	}
	if m := reCtxExceedsLim.FindStringSubmatch(msg); len(m) == 3 {
		a, err1 := strconv.Atoi(m[1])
		l, err2 := strconv.Atoi(m[2])
		if err1 == nil && err2 == nil && a > 0 && l > 0 {
			return a, l, true
		}
	}
	return 0, 0, false
}

// writeProtocolError writes an HTTP error response formatted in the caller's native protocol.
func writeProtocolError(w http.ResponseWriter, proto Protocol, status int, errType, code, msg string, retryAfterSec int) {
	if status <= 0 {
		status = http.StatusBadGateway
	}
	if retryAfterSec > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSec))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	switch proto {
	case ProtocolAnthropicMessages:
		aType, aMsg := normalizeAnthropicError(status, errType, msg)
		payload := map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    aType,
				"message": aMsg,
			},
		}
		if code != "" {
			payload["error"].(map[string]any)["code"] = code
		}
		_ = json.NewEncoder(w).Encode(payload)
	default:
		// OpenAI Chat Completions and OpenAI Responses share the same error envelope.
		oType := mapOpenAIErrorType(status, errType)
		errObj := map[string]any{
			"message": msg,
			"type":    oType,
			"param":   nil,
			"code":    code,
		}
		if code == "" {
			errObj["code"] = oType
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"error": errObj})
	}
}

func mapAnthropicErrorType(status int, hint string) string {
	if hint != "" {
		return hint
	}
	switch status {
	case http.StatusBadRequest:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusServiceUnavailable, 529:
		return "overloaded_error"
	default:
		return "api_error"
	}
}

func mapOpenAIErrorType(status int, hint string) string {
	if hint != "" {
		return hint
	}
	switch status {
	case http.StatusBadRequest:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	default:
		return "server_error"
	}
}

// extractUpstreamErrorMessage tries to pull a human-readable message from an upstream JSON error body.
func extractUpstreamErrorMessage(body []byte, status int) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &parsed) == nil {
		if parsed.Error.Message != "" {
			return parsed.Error.Message
		}
		if parsed.Message != "" {
			return parsed.Message
		}
		if parsed.Error.Type != "" {
			return parsed.Error.Type
		}
	}
	s := string(body)
	if len(s) > 400 {
		s = s[:400] + "..."
	}
	if s == "" {
		return http.StatusText(status)
	}
	return s
}
