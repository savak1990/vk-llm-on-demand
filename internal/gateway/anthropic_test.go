package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func messagesReq(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/v1/messages?beta=true", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer sk-vkllm-aaaaaaaa1111")
	r.Header.Set("anthropic-version", "2023-06-01")
	r.Header.Set("Content-Type", "application/json")
	return r
}

func decodeAnthropicError(t *testing.T, body []byte) (typ, msg string) {
	t.Helper()
	var e anthropicErrorBody
	if err := json.Unmarshal(body, &e); err != nil || e.Type != "error" || e.Error.Type == "" {
		t.Fatalf("not an Anthropic error body: %s", body)
	}
	return e.Error.Type, e.Error.Message
}

func TestAnthropicErrorType(t *testing.T) {
	cases := map[int]string{
		400: "invalid_request_error", 405: "invalid_request_error", 401: "authentication_error",
		403: "permission_error", 404: "not_found_error", 413: "request_too_large",
		429: "rate_limit_error", 500: "api_error", 502: "api_error", 503: "api_error", 504: "api_error",
		422: "invalid_request_error",
	}
	for status, want := range cases {
		if got := anthropicErrorType(status); got != want {
			t.Errorf("anthropicErrorType(%d) = %q, want %q", status, got, want)
		}
	}
}

func TestAnthropicErrorShapeFromMiddleware(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*http.Request)
		wantStatus int
		wantType   string
	}{
		{"no key", func(r *http.Request) { r.Header.Del("Authorization") }, 401, "authentication_error"},
		{"management token", func(r *http.Request) { r.Header.Set("Authorization", "Bearer sk-vkllm-mgmtmgmt9999") }, 403, "permission_error"},
		{"unknown path under messages", func(r *http.Request) { r.URL.Path = "/v1/messages/batches" }, 404, "not_found_error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newTestGateway(t)
			req := messagesReq(`{}`)
			c.mutate(req)
			rec := httptest.NewRecorder()
			g.Handler().ServeHTTP(rec, req)
			if rec.Code != c.wantStatus {
				t.Fatalf("code = %d, want %d; body %s", rec.Code, c.wantStatus, rec.Body)
			}
			if typ, _ := decodeAnthropicError(t, rec.Body.Bytes()); typ != c.wantType {
				t.Fatalf("type = %q, want %q", typ, c.wantType)
			}
		})
	}
}

func TestOpenAIErrorShapeUnchanged(t *testing.T) {
	g := newTestGateway(t)
	req := chatReq(`{}`)
	req.Header.Del("Authorization")
	rec := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec, req)
	var e errorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Error.Code != "invalid_api_key" {
		t.Fatalf("OpenAI shape lost: %s", rec.Body)
	}
}

func TestBackendUnavailableAnthropicText(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &statusRecorder{ResponseWriter: rec, status: 200, anthropic: true}
	writeBackendUnavailable(w)
	typ, msg := decodeAnthropicError(t, rec.Body.Bytes())
	if rec.Code != 503 || typ != "api_error" || msg != backendUnavailableMessage {
		t.Fatalf("code %d type %q msg %q", rec.Code, typ, msg)
	}
}
