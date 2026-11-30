package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
)

func isAnthropic(r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/v1/messages") {
		return true
	}
	return r.Header.Get("anthropic-version") != "" && r.URL.Path != "/v1/chat/completions"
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

func sseEvent(name string, v any) string {
	b, _ := json.Marshal(v)
	return "event: " + name + "\ndata: " + string(b) + "\n\n"
}

func blockStart(index int, block map[string]string) string {
	return sseEvent("content_block_start", map[string]any{"type": "content_block_start", "index": index, "content_block": block})
}

func blockDelta(index int, delta map[string]string) string {
	return sseEvent("content_block_delta", map[string]any{"type": "content_block_delta", "index": index, "delta": delta})
}

func blockStop(index int) string {
	return sseEvent("content_block_stop", map[string]any{"type": "content_block_stop", "index": index})
}

// anthropicHoldStart opens a held stream: block 0 is the visible status text, block 1 stays open for progress.
func anthropicHoldStart(id, alias, text string) string {
	return sseEvent("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": id, "type": "message", "role": "assistant", "content": []any{}, "model": alias,
		"stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 0, "output_tokens": 0},
	}}) +
		blockStart(0, map[string]string{"type": "text", "text": ""}) +
		blockDelta(0, map[string]string{"type": "text_delta", "text": text}) +
		blockStop(0) +
		blockStart(1, map[string]string{"type": "thinking", "thinking": ""})
}

func anthropicThinking(text string) string {
	return blockDelta(1, map[string]string{"type": "thinking_delta", "thinking": text})
}

func anthropicThinkingStop() string { return blockStop(1) }

const anthropicPing = "event: ping\ndata: {\"type\":\"ping\"}\n\n"

// heldShift rewrites the upstream stream to follow the held prefix: its
// message_start is dropped and every block index moves past blocks 0 and 1.
type heldShift struct {
	br  *bufio.Reader
	out []byte
	err error
}

func newHeldShift(r io.Reader) *heldShift { return &heldShift{br: bufio.NewReader(r)} }

func (h *heldShift) Read(p []byte) (int, error) {
	for len(h.out) == 0 && h.err == nil {
		h.out, h.err = h.next()
	}
	if len(h.out) == 0 {
		return 0, h.err
	}
	n := copy(p, h.out)
	h.out = h.out[n:]
	return n, nil
}

func (h *heldShift) next() ([]byte, error) {
	var ev []byte
	for {
		line, err := h.br.ReadBytes('\n')
		ev = append(ev, line...)
		if err != nil {
			return ev, err
		}
		if len(bytes.TrimRight(line, "\r\n")) == 0 {
			return shiftEvent(ev), nil
		}
	}
}

func shiftEvent(ev []byte) []byte {
	var data []byte
	for _, line := range bytes.Split(ev, []byte("\n")) {
		if d, ok := bytes.CutPrefix(bytes.TrimRight(line, "\r"), []byte("data: ")); ok {
			data = d
		}
	}
	var obj map[string]json.RawMessage
	if data == nil || json.Unmarshal(data, &obj) != nil {
		return ev
	}
	var typ string
	_ = json.Unmarshal(obj["type"], &typ)
	if typ == "message_start" {
		return nil
	}
	var idx int
	if raw, ok := obj["index"]; !ok || json.Unmarshal(raw, &idx) != nil {
		return ev
	}
	obj["index"] = json.RawMessage(strconv.Itoa(idx + 2))
	b, _ := json.Marshal(obj)
	return []byte("event: " + typ + "\ndata: " + string(b) + "\n\n")
}
