package gateway

import (
	"encoding/json"
	"net/http"
	"strconv"
)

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
		aType := mapAnthropicErrorType(status, errType)
		payload := map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    aType,
				"message": msg,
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
