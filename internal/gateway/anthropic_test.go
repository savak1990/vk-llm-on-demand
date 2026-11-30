package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/controller"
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

// A chat request carrying anthropic-version (as some Anthropic-compatible
// clients do) must still get the OpenAI error shape, not the Anthropic one.
func TestChatRequestWithAnthropicVersionStaysOpenAI(t *testing.T) {
	g := newTestGateway(t)
	req := chatReq(`{}`)
	req.Header.Del("Authorization")
	req.Header.Set("anthropic-version", "2023-06-01")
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

func TestModelsAnthropicShape(t *testing.T) {
	g := newTestGateway(t)
	req := httptest.NewRequest(http.MethodGet, "/v1/models?limit=1000", nil)
	req.Header.Set("Authorization", "Bearer sk-vkllm-aaaaaaaa1111")
	req.Header.Set("anthropic-version", "2023-06-01")
	rec := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec, req)
	var got anthropicModelList
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v; body %s", err, rec.Body)
	}
	if rec.Code != 200 || len(got.Data) != 1 || got.Data[0].Type != "model" || got.Data[0].ID != "qwen3.6-35b-a3b" ||
		got.Data[0].DisplayName != "qwen3.6-35b-a3b" || got.HasMore || got.FirstID != "qwen3.6-35b-a3b" || got.LastID != "qwen3.6-35b-a3b" {
		t.Fatalf("body %s", rec.Body)
	}
	if _, err := time.Parse(time.RFC3339, got.Data[0].CreatedAt); err != nil {
		t.Fatalf("created_at %q: %v", got.Data[0].CreatedAt, err)
	}
	if strings.Contains(rec.Body.String(), `"object"`) {
		t.Fatalf("OpenAI field leaked: %s", rec.Body)
	}
}

func anthropicFixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/anthropic_stream.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func readyMessages(t *testing.T, worker fakeRoundTripper) (*Gateway, *fakeController) {
	t.Helper()
	fc := &fakeController{admitRT: worker, status: controller.Snapshot{Generation: 3}}
	g, err := New(testDepsWith(t, fc))
	if err != nil {
		t.Fatal(err)
	}
	return g, fc
}

func sseResponse(body io.ReadCloser) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body}
}

// brokenStreamBody returns one chunk, then a read error, like a worker connection that drops mid-stream.
type brokenStreamBody struct{ sent bool }

func (b *brokenStreamBody) Read(p []byte) (int, error) {
	if b.sent {
		return 0, io.ErrUnexpectedEOF
	}
	b.sent = true
	return copy(p, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"), nil
}
func (b *brokenStreamBody) Close() error { return nil }

func TestMessagesForwardedOnReadyGPU(t *testing.T) {
	fixture := anthropicFixture(t)
	var gotPath, gotAuth string
	var gotBody map[string]json.RawMessage
	g, fc := readyMessages(t, func(r *http.Request) (*http.Response, error) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		return sseResponse(io.NopCloser(strings.NewReader(fixture))), nil
	})
	rec := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec, messagesReq(`{"model":"qwen3.6-35b-a3b","max_tokens":32000,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if rec.Code != 200 || rec.Body.String() != fixture {
		t.Fatalf("code %d, body differs from fixture:\n%s", rec.Code, rec.Body)
	}
	if gotPath != "/v1/messages" || !strings.HasPrefix(gotAuth, "Bearer ") || gotAuth == "Bearer sk-vkllm-aaaaaaaa1111" {
		t.Fatalf("upstream path %q auth %q", gotPath, gotAuth)
	}
	if mt, _ := getIntField(t, gotBody, "max_tokens"); mt != 8192 {
		t.Fatalf("max_tokens = %d, want 8192", mt)
	}
	if admits, ends := fc.snapshot(); len(admits) != 1 || len(ends) != 1 {
		t.Fatalf("admits %v ends %v", admits, ends)
	}
}

func TestMessagesRequestErrors(t *testing.T) {
	never := fakeRoundTripper(func(*http.Request) (*http.Response, error) { t.Fatal("worker called"); return nil, nil })
	cases := []struct {
		name       string
		req        func() *http.Request
		wantStatus int
		wantType   string
	}{
		{"wrong model", func() *http.Request { return messagesReq(`{"model":"claude-haiku-4-5","max_tokens":5,"messages":[]}`) }, 404, "not_found_error"},
		{"stream not bool", func() *http.Request { return messagesReq(`{"model":"qwen3.6-35b-a3b","stream":"yes","messages":[]}`) }, 400, "invalid_request_error"},
		{"body too large", func() *http.Request {
			return messagesReq(`{"model":"qwen3.6-35b-a3b","messages":[{"role":"user","content":"` + strings.Repeat("x", 1<<20) + `"}]}`)
		}, 413, "request_too_large"},
		{"wrong method", func() *http.Request { r := messagesReq(""); r.Method = http.MethodGet; return r }, 405, "invalid_request_error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g, _ := readyMessages(t, never)
			rec := httptest.NewRecorder()
			g.Handler().ServeHTTP(rec, c.req())
			if rec.Code != c.wantStatus {
				t.Fatalf("code %d want %d: %s", rec.Code, c.wantStatus, rec.Body)
			}
			if typ, _ := decodeAnthropicError(t, rec.Body.Bytes()); typ != c.wantType {
				t.Fatalf("type %q want %q", typ, c.wantType)
			}
		})
	}
}

func TestMessagesRateLimitAnthropicShape(t *testing.T) {
	g, _ := readyMessages(t, func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})
	var rec *httptest.ResponseRecorder
	for range 61 {
		rec = httptest.NewRecorder()
		g.Handler().ServeHTTP(rec, messagesReq(`{"model":"qwen3.6-35b-a3b","max_tokens":5,"messages":[]}`))
	}
	if rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("61st request: code %d", rec.Code)
	}
	if typ, _ := decodeAnthropicError(t, rec.Body.Bytes()); typ != "rate_limit_error" {
		t.Fatalf("type %q", typ)
	}
}

func TestMessagesExplicitModeStoppedGPU(t *testing.T) {
	for _, stream := range []string{"true", "false"} {
		fc := &fakeController{admitErr: controller.ErrBackendUnavailable}
		g, err := New(testDepsWith(t, fc))
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		g.Handler().ServeHTTP(rec, messagesReq(`{"model":"qwen3.6-35b-a3b","max_tokens":5,"stream":`+stream+`,"messages":[]}`))
		typ, msg := decodeAnthropicError(t, rec.Body.Bytes())
		if rec.Code != 503 || typ != "api_error" || msg != backendUnavailableMessage {
			t.Fatalf("stream=%s: code %d type %q msg %q", stream, rec.Code, typ, msg)
		}
	}
}

func TestMessagesUpstream400Rewritten(t *testing.T) {
	const upstream = `{"error":{"code":400,"message":"request (15041 tokens) exceeds the available context size (2048 tokens), try increasing it","type":"exceed_context_size_error","n_prompt_tokens":15041,"n_ctx":2048}}`
	g, _ := readyMessages(t, func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(upstream))}, nil
	})
	rec := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec, messagesReq(`{"model":"qwen3.6-35b-a3b","max_tokens":5,"stream":true,"messages":[]}`))
	typ, msg := decodeAnthropicError(t, rec.Body.Bytes())
	if rec.Code != 400 || typ != "invalid_request_error" || !strings.Contains(msg, "exceeds the available context size") {
		t.Fatalf("code %d type %q msg %q", rec.Code, typ, msg)
	}
}

func TestMessagesMidStreamDropIsErrorEvent(t *testing.T) {
	g, fc := readyMessages(t, func(*http.Request) (*http.Response, error) { return sseResponse(&brokenStreamBody{}), nil })
	rec := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec, messagesReq(`{"model":"qwen3.6-35b-a3b","max_tokens":5,"stream":true,"messages":[]}`))
	body := rec.Body.String()
	if !strings.HasSuffix(body, anthropicErrorEvent("connection to the worker was lost")) || strings.Contains(body, "[DONE]") {
		t.Fatalf("tail wrong:\n%s", body)
	}
	if len(fc.upstreamErr) != 1 {
		t.Fatalf("ReportUpstreamFailure calls = %v", fc.upstreamErr)
	}
}

func TestStripAnthropicProgress(t *testing.T) {
	const in = `{"model":"m","messages":[
	 {"role":"user","content":[{"type":"text","text":"hi"}]},
	 {"role":"system","content":"hook output"},
	 {"role":"assistant","content":[
	   {"type":"text","text":"⏳ Starting the GPU (3–6 min). Progress is in the thinking block.\n\n"},
	   {"type":"thinking","thinking":"vk-llm › Looking for a GPU offer\n\nvk-llm › Ready.\n\n","signature":""},
	   {"type":"thinking","thinking":"the model's own reasoning","signature":""},
	   {"type":"text","text":"answer"}]},
	 {"role":"user","content":"more"},
	 {"role":"assistant","content":[{"type":"text","text":"⏳ Starting the GPU (3–6 min). Progress is in the thinking block.\n\n"},{"type":"thinking","thinking":"[vk-llm] old","signature":""}]},
	 {"role":"user","content":"again"}]}`
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(in), &body); err != nil {
		t.Fatal(err)
	}
	stripAnthropicProgress(body)
	var msgs []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(body["messages"], &msgs); err != nil {
		t.Fatal(err)
	}
	roles := []string{}
	for _, m := range msgs {
		roles = append(roles, m.Role)
	}
	if strings.Join(roles, ",") != "user,system,assistant,user,user" {
		t.Fatalf("roles %v", roles)
	}
	got := string(msgs[2].Content)
	if strings.Contains(got, "Starting the GPU") || strings.Contains(got, "vk-llm ›") ||
		!strings.Contains(got, "the model's own reasoning") || !strings.Contains(got, `"answer"`) {
		t.Fatalf("assistant content %s", got)
	}
}

func TestCountTokensOnReadyGPU(t *testing.T) {
	var gotPath string
	worker := fakeRoundTripper(func(r *http.Request) (*http.Response, error) {
		gotPath = r.URL.Path
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"input_tokens":43}`))}, nil
	})
	fc := &fakeController{transportRT: worker, status: controller.Snapshot{Generation: 3}}
	g, err := New(testDepsWith(t, fc))
	if err != nil {
		t.Fatal(err)
	}
	req := messagesReq(`{"model":"qwen3.6-35b-a3b","messages":[{"role":"user","content":"hi"}]}`)
	req.URL.Path = "/v1/messages/count_tokens"
	rec := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != `{"input_tokens":43}` || gotPath != "/v1/messages/count_tokens" {
		t.Fatalf("code %d body %s path %q", rec.Code, rec.Body, gotPath)
	}
	if admits, ends := fc.snapshot(); len(admits) != 0 || len(ends) != 0 || len(fc.transportCalls) != 1 {
		t.Fatalf("admits %v ends %v transport %v", admits, ends, fc.transportCalls)
	}
}

func TestCountTokensOnStoppedGPUNeverStartsOne(t *testing.T) {
	fc := &fakeController{transportErr: controller.ErrBackendUnavailable}
	g, err := New(onDemandDeps(t, fc))
	if err != nil {
		t.Fatal(err)
	}
	req := messagesReq(`{"model":"qwen3.6-35b-a3b","messages":[]}`)
	req.URL.Path = "/v1/messages/count_tokens"
	rec := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec, req)
	if typ, _ := decodeAnthropicError(t, rec.Body.Bytes()); rec.Code != 404 || typ != "not_found_error" {
		t.Fatalf("code %d type %q", rec.Code, typ)
	}
	if len(fc.demandCalls) != 0 {
		t.Fatalf("Demand called %d times", len(fc.demandCalls))
	}
}

func TestStripAnthropicProgressLeavesCleanBodyAlone(t *testing.T) {
	const in = `{"messages":[{"role":"assistant","content":[{"type":"text","text":"hi"}]}],"z":1}`
	var body map[string]json.RawMessage
	_ = json.Unmarshal([]byte(in), &body)
	before := string(body["messages"])
	stripAnthropicProgress(body)
	if string(body["messages"]) != before {
		t.Fatalf("changed: %s", body["messages"])
	}
}

type sseEv struct {
	name string
	data map[string]any
}

// parseAnthropicStream fails the test on anything a strict Anthropic client would reject.
func parseAnthropicStream(t *testing.T, body string) []sseEv {
	t.Helper()
	var evs []sseEv
	open, seen := map[int]bool{}, map[int]bool{}
	starts := 0
	for _, raw := range strings.Split(strings.TrimSpace(body), "\n\n") {
		lines := strings.Split(raw, "\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[0], "event: ") || !strings.HasPrefix(lines[1], "data: ") {
			t.Fatalf("malformed event %q in:\n%s", raw, body)
		}
		name := strings.TrimPrefix(lines[0], "event: ")
		var d map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[1], "data: ")), &d); err != nil || d["type"] != name {
			t.Fatalf("event %q data %q", name, lines[1])
		}
		i := -1
		if f, ok := d["index"].(float64); ok {
			i = int(f)
		}
		switch name {
		case "message_start":
			starts++
		case "content_block_start":
			if open[i] || seen[i] {
				t.Fatalf("block %d reopened:\n%s", i, body)
			}
			open[i], seen[i] = true, true
		case "content_block_delta":
			if !open[i] {
				t.Fatalf("delta for closed block %d:\n%s", i, body)
			}
		case "content_block_stop":
			if !open[i] {
				t.Fatalf("stop for closed block %d:\n%s", i, body)
			}
			delete(open, i)
		}
		evs = append(evs, sseEv{name, d})
	}
	if starts != 1 || evs[0].name != "message_start" {
		t.Fatalf("message_start count %d, first %q", starts, evs[0].name)
	}
	return evs
}

func TestHeldShift(t *testing.T) {
	extra := "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t1\",\"name\":\"Read\",\"input\":{}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{}\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n"
	fixture := anthropicFixture(t)
	cut := strings.Index(fixture, "event: message_delta")
	in := fixture[:cut] + extra + fixture[cut:]
	out, err := io.ReadAll(newHeldShift(strings.NewReader(in)))
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Contains(s, "message_start") || strings.Contains(s, `"index":0`) || strings.Contains(s, `"index":1`) {
		t.Fatalf("not shifted:\n%s", s)
	}
	if !strings.Contains(s, `"index":2`) || !strings.Contains(s, `"index":3`) || !strings.Contains(s, "event: message_stop") {
		t.Fatalf("missing events:\n%s", s)
	}
	prefix := anthropicHoldStart("msg_vkllm_test", "m", "x") + anthropicThinkingStop()
	parseAnthropicStream(t, prefix+s)
	if bytes.Count(out, []byte("event: content_block_delta")) != 13 { // 12 in the fixture + 1 tool delta
		t.Fatalf("delta count %d", bytes.Count(out, []byte("event: content_block_delta")))
	}
}

const heldMessages = `{"model":"qwen3.6-35b-a3b","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hi"}]}`

// heldController holds until the scripted snapshots reach Ready, then serves worker.
func heldController(worker fakeRoundTripper, snaps ...controller.Snapshot) *fakeController {
	var admits atomic.Int32
	fc := &fakeController{
		demandSnap: controller.Snapshot{Public: "ALLOCATING", Desired: "RUNNING"},
		admitFn: func(int64) (http.RoundTripper, error) {
			if admits.Add(1) == 1 {
				return nil, controller.ErrBackendUnavailable
			}
			return worker, nil
		},
	}
	fc.statusFn = scripted(snaps...)
	return fc
}

func allocating(n int) []controller.Snapshot {
	s := make([]controller.Snapshot, n)
	for i := range s {
		s[i] = controller.Snapshot{Public: "ALLOCATING", Desired: "RUNNING"}
	}
	return s
}

var readySnap = controller.Snapshot{Public: "READY", Desired: "RUNNING", Ready: true, Generation: 4}

func TestMessagesHeldStreamThenAnswer(t *testing.T) {
	fixture := anthropicFixture(t)
	fc := heldController(func(*http.Request) (*http.Response, error) {
		return sseResponse(io.NopCloser(strings.NewReader(fixture))), nil
	}, append(allocating(10), readySnap)...)
	req := messagesReq(heldMessages)
	reqID := strings.Repeat("ab", 16)
	req.Header.Set("X-Request-Id", reqID)
	h := startHoldWith(t, fc, req)
	body := h.run(t, 60*time.Second)
	evs := parseAnthropicStream(t, body)
	if evs[1].name != "content_block_start" || evs[2].data["delta"].(map[string]any)["text"] != visibleStatusLineText {
		t.Fatalf("status block wrong:\n%s", body)
	}
	if id := evs[0].data["message"].(map[string]any)["id"]; id != "msg_vkllm_"+reqID {
		t.Fatalf("message id = %v, want msg_vkllm_%s", id, reqID)
	}
	if !strings.Contains(body, `"thinking":"vk-llm › Looking for a GPU offer`) || !strings.Contains(body, "event: ping") {
		t.Fatalf("progress or ping missing:\n%s", body)
	}
	if !strings.Contains(body, `"index":2`) || !strings.Contains(body, `"text":"an"`) || evs[len(evs)-1].name != "message_stop" {
		t.Fatalf("answer not shifted or missing:\n%s", body)
	}
}

func TestMessagesHeldStartFailure(t *testing.T) {
	never := fakeRoundTripper(func(*http.Request) (*http.Response, error) { t.Fatal("worker called"); return nil, nil })
	fc := heldController(never, controller.Snapshot{Public: "ALLOCATING", Desired: "RUNNING"},
		controller.Snapshot{Public: "FAILED", Desired: "RUNNING", Unavailable: "no_offer"})
	h := startHoldWith(t, fc, messagesReq(heldMessages))
	body := h.run(t, 10*time.Second)
	evs := parseAnthropicStream(t, body)
	last := evs[len(evs)-1]
	if last.name != "error" || evs[len(evs)-2].name != "content_block_stop" || !strings.Contains(body, unavailableMessage("no_offer")) {
		t.Fatalf("tail wrong:\n%s", body)
	}
	delta := evs[len(evs)-3]
	if delta.name != "content_block_delta" || delta.data["delta"].(map[string]any)["type"] != "thinking_delta" ||
		!strings.Contains(delta.data["delta"].(map[string]any)["thinking"].(string), unavailableMessage("no_offer")) {
		t.Fatalf("thinking delta wrong:\n%s", body)
	}
}

func TestMessagesHeldMaxWait(t *testing.T) {
	never := fakeRoundTripper(func(*http.Request) (*http.Response, error) { t.Fatal("worker called"); return nil, nil })
	fc := heldController(never, allocating(1)...)
	h := startHoldWith(t, fc, messagesReq(heldMessages))
	body := h.run(t, 700*time.Second)
	evs := parseAnthropicStream(t, body)
	if len(evs) < 3 {
		t.Fatalf("too few events:\n%s", body)
	}
	delta, stop, errEv := evs[len(evs)-3], evs[len(evs)-2], evs[len(evs)-1]
	const wantMsg = "The GPU is still starting"
	if delta.name != "content_block_delta" || delta.data["delta"].(map[string]any)["type"] != "thinking_delta" ||
		!strings.Contains(delta.data["delta"].(map[string]any)["thinking"].(string), wantMsg) {
		t.Fatalf("thinking delta wrong:\n%s", body)
	}
	if stop.name != "content_block_stop" || stop.data["index"] != float64(1) {
		t.Fatalf("content_block_stop wrong:\n%s", body)
	}
	if errEv.name != "error" || !strings.Contains(errEv.data["error"].(map[string]any)["message"].(string), wantMsg) {
		t.Fatalf("error event wrong:\n%s", body)
	}
}

func TestMessagesHeldFailuresAfterReady(t *testing.T) {
	const upstream400 = `{"error":{"code":400,"message":"request (15041 tokens) exceeds the available context size (2048 tokens), try increasing it","type":"exceed_context_size_error"}}`
	cases := map[string]fakeRoundTripper{
		"upstream 400": func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(upstream400))}, nil
		},
		"dropped mid-stream": func(*http.Request) (*http.Response, error) { return sseResponse(&brokenStreamBody{}), nil },
	}
	for name, worker := range cases {
		t.Run(name, func(t *testing.T) {
			h := startHoldWith(t, heldController(worker, readySnap), messagesReq(heldMessages))
			body := h.run(t, 10*time.Second)
			evs := parseAnthropicStream(t, body)
			if evs[len(evs)-1].name != "error" {
				t.Fatalf("no error event:\n%s", body)
			}
			stop := strings.Index(body, `{"index":1,"type":"content_block_stop"}`) // json.Marshal sorts map keys
			if stop < 0 || strings.Contains(body[stop:], "thinking_delta") {
				t.Fatalf("thinking after block 1 closed:\n%s", body)
			}
		})
	}
}

func TestMessagesOnDemandNonStreamRefused(t *testing.T) {
	fc := &fakeController{admitErr: controller.ErrBackendUnavailable, status: controller.Snapshot{Public: "STOPPED"}}
	g, err := New(onDemandDeps(t, fc))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec, messagesReq(`{"model":"qwen3.6-35b-a3b","max_tokens":5,"messages":[]}`))
	typ, _ := decodeAnthropicError(t, rec.Body.Bytes())
	if rec.Code != 503 || typ != "api_error" || rec.Header().Get("Retry-After") != "360" || len(fc.demandCalls) != 1 {
		t.Fatalf("code %d type %q retry %q demand %d", rec.Code, typ, rec.Header().Get("Retry-After"), len(fc.demandCalls))
	}
}
