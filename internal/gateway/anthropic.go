package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
)

func isAnthropic(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/v1/messages") || r.Header.Get("anthropic-version") != ""
}

func anthropicErrorType(status int) string {
	switch status {
	case 401:
		return "authentication_error"
	case 403:
		return "permission_error"
	case 404:
		return "not_found_error"
	case 413:
		return "request_too_large"
	case 429:
		return "rate_limit_error"
	}
	if status >= 500 {
		return "api_error"
	}
	return "invalid_request_error"
}

type anthropicErrorBody struct {
	Type  string               `json:"type"`
	Error anthropicErrorDetail `json:"error"`
}

type anthropicErrorDetail struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

func anthropicErrorJSON(status int, message string) []byte {
	b, _ := json.Marshal(anthropicErrorBody{Type: "error", Error: anthropicErrorDetail{Type: anthropicErrorType(status), Message: message}})
	return b
}

func anthropicErrorEvent(message string) string {
	return "event: error\ndata: " + string(anthropicErrorJSON(http.StatusInternalServerError, message)) + "\n\n"
}
