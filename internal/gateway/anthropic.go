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

func isProgressBlock(b map[string]json.RawMessage) bool {
	var typ, text string
	_ = json.Unmarshal(b["type"], &typ)
	switch typ {
	case "text":
		_ = json.Unmarshal(b["text"], &text)
		return strings.TrimSpace(text) == visibleStatusLine
	case "thinking":
		_ = json.Unmarshal(b["thinking"], &text)
		return strings.HasPrefix(text, progressPrefix) || strings.HasPrefix(text, legacyProgressPrefix)
	}
	return false
}

// stripAnthropicProgress removes the held turn's status and progress blocks that
// Claude Code resends; an assistant message left empty is removed.
func stripAnthropicProgress(body map[string]json.RawMessage) {
	var msgs []map[string]json.RawMessage
	if json.Unmarshal(body["messages"], &msgs) != nil {
		return
	}
	kept, changed := msgs[:0], false
	for _, m := range msgs {
		var role string
		_ = json.Unmarshal(m["role"], &role)
		var blocks []map[string]json.RawMessage
		if role != "assistant" || json.Unmarshal(m["content"], &blocks) != nil {
			kept = append(kept, m)
			continue
		}
		out := blocks[:0]
		for _, b := range blocks {
			if isProgressBlock(b) {
				changed = true
				continue
			}
			out = append(out, b)
		}
		if len(out) == 0 && len(blocks) > 0 {
			continue
		}
		m["content"], _ = json.Marshal(out)
		kept = append(kept, m)
	}
	if changed {
		body["messages"], _ = json.Marshal(kept)
	}
}
