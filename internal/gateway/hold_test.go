package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	fakeclock "github.com/savak1990/vk-llm-on-demand/internal/clock/fake"
	"github.com/savak1990/vk-llm-on-demand/internal/controller"
	"github.com/savak1990/vk-llm-on-demand/internal/store"
)

const visibleStatusLineBase = "⏳ Starting the GPU (3–6 min). Progress is in the thinking block."
const visibleStatusLineText = visibleStatusLineBase + "\n\n"

// progressChunkContents returns the decoded delta.content of every vkllm-progress chunk in body.
func progressChunkContents(t *testing.T, body string) []string {
	t.Helper()
	var contents []string
	for _, chunk := range strings.Split(body, "data: ") {
		chunk = strings.TrimSpace(chunk)
		if chunk == "" || chunk == "[DONE]" {
			continue
		}
		var c struct {
			ID      string `json:"id"`
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(chunk), &c) != nil || c.ID != "vkllm-progress" {
			continue
		}
		contents = append(contents, c.Choices[0].Delta.Content)
	}
	return contents
}

// firstSSEContent returns the delta.content of the first SSE data chunk in body.
func firstSSEContent(t *testing.T, body string) string {
	t.Helper()
	first, ok := strings.CutPrefix(body, "data: ")
	if !ok {
		t.Fatalf("body does not start with an SSE data line:\n%s", body)
	}
	first = strings.SplitN(first, "\n\n", 2)[0]
	var c struct {
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(first), &c); err != nil {
		t.Fatalf("Unmarshal first chunk: %v", err)
	}
	return c.Choices[0].Delta.Content
}

// holdRun drives one held request; the body is read only after ServeHTTP returns.
type holdRun struct {
	clk  *fakeclock.Clock
	g    *Gateway
	fc   *fakeController
	rec  *httptest.ResponseRecorder
	done chan struct{}
}

func startHold(t *testing.T, fc *fakeController) *holdRun {
	t.Helper()
	clk := fakeclock.New(time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC))
	d := onDemandDeps(t, fc)
	d.Clock = clk
	g, err := New(d)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h := &holdRun{clk: clk, g: g, fc: fc, rec: httptest.NewRecorder(), done: make(chan struct{})}
	go func() {
		g.Handler().ServeHTTP(h.rec, chatReq(`{"model":"qwen3.6-35b-a3b","messages":[],"stream":true}`))
		close(h.done)
	}()
	return h
}

// settle waits until cond holds or the handler returns; it reports whether the handler is still running.
func (h *holdRun) settle(cond func() bool) bool {
	deadline := time.Now().Add(time.Second)
	for !cond() && time.Now().Before(deadline) {
		select {
		case <-h.done:
			return false
		case <-time.After(time.Millisecond):
		}
	}
	select {
	case <-h.done:
		return false
	default:
		return true
	}
}

// run advances the clock one poll at a time; after each advance it waits
// for the handler's Status read, so no ticker fire is dropped.
func (h *holdRun) run(t *testing.T, limit time.Duration) string {
	t.Helper()
	if !h.settle(func() bool { _, ok := h.clk.NextDeadline(); return ok }) {
		return h.rec.Body.String()
	}
	for elapsed := time.Duration(0); elapsed <= limit; elapsed += 2 * time.Second {
		before := h.fc.statusCount()
		h.clk.Advance(2 * time.Second)
		if !h.settle(func() bool { return h.fc.statusCount() > before }) {
			return h.rec.Body.String()
		}
	}
	select {
	case <-h.done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not return")
	}
	return h.rec.Body.String()
}

func scripted(snaps ...controller.Snapshot) func() controller.Snapshot {
	var mu sync.Mutex
	i := 0
	return func() controller.Snapshot {
		mu.Lock()
		defer mu.Unlock()
		s := snaps[min(i, len(snaps)-1)]
		i++
		return s
	}
}

func TestHeldStreamProgressThenAnswer(t *testing.T) {
	worker := fakeRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: &chunkedBody{chunks: [][]byte{[]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")}}}, nil
	})
	var admits atomic.Int32
	fc := &fakeController{
		demandSnap: controller.Snapshot{Public: "ALLOCATING", Desired: "RUNNING"},
		admitFn: func(int64) (http.RoundTripper, error) {
			if admits.Add(1) == 1 {
				return nil, controller.ErrBackendUnavailable // the handler's first Admit, before the hold
			}
			return worker, nil
		},
	}
	fc.statusFn = scripted(
		controller.Snapshot{Public: "ALLOCATING", Desired: "RUNNING"},
		controller.Snapshot{Public: "STARTING", Desired: "RUNNING", MachineID: 7, GPUName: "L40S"},
		controller.Snapshot{Public: "READY", Desired: "RUNNING", Ready: true, Generation: 4},
	)
	h := startHold(t, fc)
	body := h.run(t, 30*time.Second)
	if h.rec.Code != http.StatusOK {
		t.Fatalf("code = %d", h.rec.Code)
	}
	iAlloc := strings.Index(body, "Looking for a GPU offer")
	iOffer := strings.Index(body, "Renting an L40S")
	iReady := strings.Index(body, "vk-llm › Ready.")
	iAnswer := strings.Index(body, `"content":"hi"`)
	if iAlloc < 0 || iOffer < iAlloc || iReady < iOffer || iAnswer < iReady {
		t.Fatalf("order wrong: %d %d %d %d\n%s", iAlloc, iOffer, iReady, iAnswer, body)
	}
	if strings.Count(body, "Looking for a GPU offer") != 1 {
		t.Fatalf("checkpoint repeated:\n%s", body)
	}
}

// A failed create retries under a new generation; its milestones must show again.
func TestHeldStreamResetsProgressOnNewGeneration(t *testing.T) {
	worker := fakeRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: &chunkedBody{chunks: [][]byte{[]byte("data: [DONE]\n\n")}}}, nil
	})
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
	const gb = 1_000_000_000
	fc.statusFn = scripted(
		controller.Snapshot{Public: "STARTING", Desired: "RUNNING", Generation: 3, MachineID: 7, GPUName: "L40S"},
		controller.Snapshot{Public: "LOADING_MODEL", Desired: "RUNNING", Generation: 3, MachineID: 7, GPUName: "L40S", ModelBytes: 10 * gb, DownloadedBytes: 9 * gb},
		controller.Snapshot{Public: "STOPPED", Desired: "RUNNING", Generation: 3},
		controller.Snapshot{Public: "STARTING", Desired: "RUNNING", Generation: 4, MachineID: 8, GPUName: "L40S"},
		controller.Snapshot{Public: "LOADING_MODEL", Desired: "RUNNING", Generation: 4, MachineID: 8, GPUName: "L40S", ModelBytes: 10 * gb, DownloadedBytes: 3 * gb},
		controller.Snapshot{Public: "READY", Desired: "RUNNING", Ready: true, Generation: 4},
	)
	h := startHold(t, fc)
	body := h.run(t, 30*time.Second)
	i7 := strings.Index(body, "(machine 7)")
	i8 := strings.Index(body, "(machine 8)")
	i30 := strings.Index(body, "Downloading the model: 30%")
	if i7 < 0 || i8 < i7 || i30 < i8 || strings.Count(body, "Worker up") != 2 {
		t.Fatalf("milestones not repeated for generation 4: %d %d %d\n%s", i7, i8, i30, body)
	}
}

func TestHeldStreamHeartbeatAndTicker(t *testing.T) {
	fc := &fakeController{admitErr: controller.ErrBackendUnavailable, demandSnap: controller.Snapshot{Public: "ALLOCATING", Desired: "RUNNING"}}
	fc.statusFn = scripted(controller.Snapshot{Public: "ALLOCATING", Desired: "RUNNING"})
	h := startHold(t, fc)
	body := h.run(t, 610*time.Second)
	if n := strings.Count(body, ": keep-alive\n\n"); n < 30 {
		t.Fatalf("keep-alive count = %d, want ≥ 30 over 600 s", n)
	}
	var phrases []string
	for _, line := range strings.Split(body, "\n") {
		for _, p := range defaultTickerPhrases {
			if strings.Contains(line, p) {
				phrases = append(phrases, p)
			}
		}
	}
	if len(phrases) < 15 {
		t.Fatalf("ticker phrases = %d, want ≥ 15 over 600 s", len(phrases))
	}
	for i := 1; i < len(phrases); i++ {
		if phrases[i] == phrases[i-1] {
			t.Fatalf("phrase %q twice in a row", phrases[i])
		}
	}
	if !strings.Contains(body, "still starting") || !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("maxWait tail missing:\n%s", body[max(0, len(body)-400):])
	}
	if len(fc.demandCalls) < 30 {
		t.Fatalf("Demand refreshes = %d, want ≥ 30", len(fc.demandCalls))
	}
	last := fc.demandCalls[len(fc.demandCalls)-1]
	if want := h.clk.Now().Add(longestColdStart); last.Before(want) {
		t.Fatalf("last demand deadline %v, want ≥ %v so the start survives the expiry", last, want)
	}
}

func TestHeldStreamEndsOnShutdown(t *testing.T) {
	fc := &fakeController{admitErr: controller.ErrBackendUnavailable, demandSnap: controller.Snapshot{Public: "ALLOCATING", Desired: "RUNNING"}}
	fc.statusFn = scripted(controller.Snapshot{Public: "ALLOCATING", Desired: "RUNNING"})
	h := startHold(t, fc)
	h.settle(func() bool { _, ok := h.clk.NextDeadline(); return ok })
	h.g.shuttingDown.Store(true)
	body := h.run(t, 10*time.Second)
	if !strings.Contains(body, `"code":"shutting_down"`) || !strings.Contains(body, `"finish_reason":"stop"`) {
		t.Fatalf("body:\n%s", body)
	}
}

func TestHeldStreamDenied(t *testing.T) {
	fc := &fakeController{admitErr: controller.ErrBackendUnavailable, demandErr: controller.ErrGPUUnavailable, demandSnap: controller.Snapshot{Unavailable: "attempts_exhausted"}}
	h := startHold(t, fc)
	body := h.run(t, 4*time.Second)
	if !strings.Contains(body, "vk-llm › Too many GPU start attempts") || !strings.Contains(body, `"finish_reason":"stop"`) || !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("body:\n%s", body)
	}
}

func TestHeldStreamVisibleLineFirst(t *testing.T) {
	worker := fakeRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: &chunkedBody{chunks: [][]byte{[]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")}}}, nil
	})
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
	fc.statusFn = scripted(
		controller.Snapshot{Public: "ALLOCATING", Desired: "RUNNING"},
		controller.Snapshot{Public: "STARTING", Desired: "RUNNING", MachineID: 7, GPUName: "L40S"},
		controller.Snapshot{Public: "READY", Desired: "RUNNING", Ready: true, Generation: 4},
	)
	h := startHold(t, fc)
	body := h.run(t, 30*time.Second)

	if got := firstSSEContent(t, body); got != visibleStatusLineText {
		t.Fatalf("first chunk content = %q, want %q", got, visibleStatusLineText)
	}
	iVisible := strings.Index(body, visibleStatusLineBase)
	iThinking := strings.Index(body, "Looking for a GPU offer")
	if iThinking < iVisible {
		t.Fatalf("thinking line %d before visible line %d", iThinking, iVisible)
	}
	seen := 0
	for _, c := range progressChunkContents(t, body) {
		switch c {
		case "":
		case visibleStatusLineText:
			seen++
		default:
			t.Fatalf("stray content in a progress chunk: %q", c)
		}
	}
	if seen != 1 {
		t.Fatalf("visible line count = %d, want 1\n%s", seen, body)
	}
}

func TestHeldStreamDeniedVisibleLineFirst(t *testing.T) {
	fc := &fakeController{admitErr: controller.ErrBackendUnavailable, demandErr: controller.ErrGPUUnavailable, demandSnap: controller.Snapshot{Unavailable: "attempts_exhausted"}}
	h := startHold(t, fc)
	body := h.run(t, 4*time.Second)
	if got := firstSSEContent(t, body); got != visibleStatusLineText {
		t.Fatalf("first chunk content = %q, want %q", got, visibleStatusLineText)
	}
	iVisible := strings.Index(body, visibleStatusLineBase)
	iReason := strings.Index(body, "vk-llm › Too many GPU start attempts")
	if iReason < iVisible {
		t.Fatalf("reason line %d before visible line %d\n%s", iReason, iVisible, body)
	}
	if !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("missing DONE tail:\n%s", body)
	}
}

func TestHeldStreamStartFails(t *testing.T) {
	fc := &fakeController{admitErr: controller.ErrBackendUnavailable, demandSnap: controller.Snapshot{Public: "ALLOCATING", Desired: "RUNNING"}}
	fc.statusFn = scripted(controller.Snapshot{Public: "STOPPED", Desired: "STOPPED", Unavailable: "no_offer"})
	h := startHold(t, fc)
	body := h.run(t, 10*time.Second)
	if !strings.Contains(body, "No GPU offer matches") || !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("body:\n%s", body)
	}
}

func readyAfterHold(worker http.RoundTripper) *fakeController {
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
	fc.statusFn = scripted(controller.Snapshot{Public: "READY", Desired: "RUNNING", Ready: true, Generation: 4})
	return fc
}

func TestHeldStreamWorkerErrorEndsWithTail(t *testing.T) {
	fc := readyAfterHold(fakeRoundTripper(func(*http.Request) (*http.Response, error) { return nil, errors.New("boom") }))
	h := startHold(t, fc)
	body := h.run(t, 10*time.Second)
	if !strings.Contains(body, "vk-llm › connection to the worker was lost") || !strings.Contains(body, `"finish_reason":"stop"`) || !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("body:\n%s", body)
	}
}

func TestHeldStreamWorkerRejectsEndsWithTail(t *testing.T) {
	fc := readyAfterHold(fakeRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 500, Body: &chunkedBody{}}, nil
	}))
	h := startHold(t, fc)
	body := h.run(t, 10*time.Second)
	if !strings.Contains(body, "vk-llm › the worker rejected the request") || !strings.Contains(body, `"finish_reason":"stop"`) || !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("body:\n%s", body)
	}
}

func TestHeldSlotReleasedWhileAnswering(t *testing.T) {
	var h *holdRun
	var held, pending atomic.Int64
	held.Store(-1)
	fc := readyAfterHold(fakeRoundTripper(func(*http.Request) (*http.Response, error) {
		held.Store(h.g.held.Load())
		pending.Store(int64(testutil.ToFloat64(h.g.metrics.pendingRequests)))
		return &http.Response{StatusCode: 200, Body: &chunkedBody{chunks: [][]byte{[]byte("data: [DONE]\n\n")}}}, nil
	}))
	h = startHold(t, fc)
	h.run(t, 10*time.Second)
	if held.Load() != 0 || pending.Load() != 0 {
		t.Fatalf("while answering: held = %d, pending = %d, want 0 and 0", held.Load(), pending.Load())
	}
	if got := h.g.held.Load(); got != 0 {
		t.Fatalf("after return: held = %d, want 0 (released once)", got)
	}
	if got := testutil.ToFloat64(h.g.metrics.pendingRequests); got != 0 {
		t.Fatalf("after return: pending = %v, want 0", got)
	}
}

type failingWriter struct{ h http.Header }

func (f *failingWriter) Header() http.Header       { return f.h }
func (f *failingWriter) Write([]byte) (int, error) { return 0, errors.New("client gone") }
func (f *failingWriter) WriteHeader(int)           {}

func TestHeldStreamWriteFailureIsClientGone(t *testing.T) {
	fc := &fakeController{admitErr: controller.ErrBackendUnavailable, demandSnap: controller.Snapshot{Public: "ALLOCATING", Desired: "RUNNING"}}
	g, err := New(onDemandDeps(t, fc))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	g.Handler().ServeHTTP(&failingWriter{h: http.Header{}}, chatReq(`{"model":"qwen3.6-35b-a3b","messages":[],"stream":true}`))
	if got := testutil.ToFloat64(g.metrics.coldStartOutcomesTotal.WithLabelValues("client_gone")); got != 1 {
		t.Fatalf("client_gone outcomes = %v, want 1", got)
	}
}

func TestHeldStreamWorker4xxKeepsMessage(t *testing.T) {
	fc := readyAfterHold(fakeRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 400, Body: &chunkedBody{chunks: [][]byte{[]byte(`{"error":{"message":"context too long"}}`)}}}, nil
	}))
	h := startHold(t, fc)
	body := h.run(t, 10*time.Second)
	if !strings.Contains(body, `"code":"upstream_rejected"`) || !strings.Contains(body, "vk-llm › context too long") || !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("body:\n%s", body)
	}
}

func TestHeldStreamSurvivesTransientDemandError(t *testing.T) {
	worker := fakeRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: &chunkedBody{chunks: [][]byte{[]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")}}}, nil
	})
	fc := readyAfterHold(worker)
	snaps := make([]controller.Snapshot, 12)
	for i := range snaps {
		snaps[i] = controller.Snapshot{Public: "ALLOCATING", Desired: "RUNNING"}
	}
	fc.statusFn = scripted(append(snaps, controller.Snapshot{Public: "READY", Desired: "RUNNING", Ready: true, Generation: 4})...)
	h := startHold(t, fc)
	h.settle(func() bool { _, ok := h.clk.NextDeadline(); return ok })
	fc.mu.Lock()
	fc.demandErr = errors.New("store: transient")
	fc.mu.Unlock()
	body := h.run(t, 40*time.Second)
	if len(fc.demandCalls) < 2 {
		t.Fatalf("Demand calls = %d, want a heartbeat refresh", len(fc.demandCalls))
	}
	if !strings.Contains(body, `"content":"hi"`) || strings.Contains(body, `"error"`) {
		t.Fatalf("body:\n%s", body)
	}
}

func TestHeldStreamShuttingDownSkipsDemand(t *testing.T) {
	fc := &fakeController{admitErr: controller.ErrBackendUnavailable}
	g, err := New(onDemandDeps(t, fc))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	g.shuttingDown.Store(true)
	rec := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec, chatReq(`{"model":"qwen3.6-35b-a3b","messages":[],"stream":true}`))
	if len(fc.demandCalls) != 0 || !strings.Contains(rec.Body.String(), `"code":"shutting_down"`) || !strings.HasSuffix(rec.Body.String(), "data: [DONE]\n\n") {
		t.Fatalf("demand calls %d body:\n%s", len(fc.demandCalls), rec.Body)
	}
}

func TestColdStartRefusalShuttingDownSkipsDemand(t *testing.T) {
	fc := &fakeController{admitErr: controller.ErrBackendUnavailable}
	g, err := New(onDemandDeps(t, fc))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	g.shuttingDown.Store(true)
	rec := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec, chatReq(`{"model":"qwen3.6-35b-a3b","messages":[]}`))
	if len(fc.demandCalls) != 0 || rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"backend_unavailable"`) {
		t.Fatalf("demand calls %d code %d body %s", len(fc.demandCalls), rec.Code, rec.Body)
	}
}

func TestStartFailedHoldsThroughDestroy(t *testing.T) {
	cases := []struct {
		public, desired string
		want            bool
	}{
		{"DELETING", "RUNNING", false},
		{"FAILED", "RUNNING", false}, // also a boot_timeout, deadline, host_error or failed_status during a held cold start: the hold continues to the retry
		{"DELETING", "STOPPED", true},
		{"FAILED", "STOPPED", true},
		{"DRAINING", "RUNNING", true},
		{"STOPPED", "STOPPED", true},
		{"STOPPED", "RUNNING", false},
	}
	for _, c := range cases {
		if got := startFailed(controller.Snapshot{Public: c.public, Desired: c.desired}); got != c.want {
			t.Errorf("startFailed(%s, %s) = %v, want %v", c.public, c.desired, got, c.want)
		}
	}
}

// A held stream reaching DELETING with desired STOPPED has no retry coming,
// so it must not print "starting a new one…" before its failure tail.
func TestHeldStreamNoReplaceLineOnFailedHold(t *testing.T) {
	fc := &fakeController{admitErr: controller.ErrBackendUnavailable, demandSnap: controller.Snapshot{Public: "ALLOCATING", Desired: "RUNNING"}}
	fc.statusFn = scripted(controller.Snapshot{Public: "DELETING", Desired: "STOPPED", MachineID: 7, GPUName: "L40S"})
	h := startHold(t, fc)
	body := h.run(t, 4*time.Second)
	if strings.Contains(body, "starting a new one") {
		t.Fatalf("replace line printed for a failed hold:\n%s", body)
	}
	if !strings.Contains(body, `"code":"gpu_unavailable"`) || !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("body:\n%s", body)
	}
}

func TestHeldStreamShowsSlowHostOnce(t *testing.T) {
	worker := fakeRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: &chunkedBody{chunks: [][]byte{[]byte("data: [DONE]\n\n")}}}, nil
	})
	var admits atomic.Int32
	// Demand and Status both read the same document, so a request that lands
	// mid-swap sees the slow verdict on its very first snapshot, not just on later polls.
	slow := &store.SlowHostVerdict{TokensPerSecond: 8, Floor: 20}
	fc := &fakeController{
		demandSnap: controller.Snapshot{Public: "DELETING", Desired: "RUNNING", Generation: 9, SlowHost: slow},
		admitFn: func(int64) (http.RoundTripper, error) {
			if admits.Add(1) == 1 {
				return nil, controller.ErrBackendUnavailable
			}
			return worker, nil
		},
	}
	fc.statusFn = scripted(
		controller.Snapshot{Public: "DELETING", Desired: "RUNNING", Generation: 9, SlowHost: slow},
		controller.Snapshot{Public: "ALLOCATING", Desired: "RUNNING", Generation: 10, SlowHost: slow},
		controller.Snapshot{Public: "STARTING", Desired: "RUNNING", Generation: 10, MachineID: 8, GPUName: "L40S", SlowHost: slow},
		controller.Snapshot{Public: "READY", Desired: "RUNNING", Ready: true, Generation: 10},
	)
	h := startHold(t, fc)
	body := h.run(t, 20*time.Second)
	if strings.Count(body, "The last GPU was slow (8.0 tok/s, floor 20)") != 1 || strings.Contains(body, "starting a new one") {
		t.Fatalf("slow line not shown exactly once:\n%s", body)
	}
}
