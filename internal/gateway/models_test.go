package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/controller"
)

// blockingController answers State at once and blocks forever on every
// other method, so /v1/models must never wait on the controller or store.
type blockingController struct {
	state     controller.State
	prewarmed chan struct{}
}

func (b blockingController) State() controller.State { return b.state }
func (blockingController) Admit(int64) (http.RoundTripper, error) {
	select {}
}
func (blockingController) RequestEnd(int64)                       { select {} }
func (blockingController) ObserveFirstToken(int64, time.Duration) { select {} }
func (blockingController) ReportUpstreamFailure(int64)            { select {} }
func (blockingController) Status() controller.Snapshot            { select {} }
func (blockingController) Demand(context.Context, string, time.Time) (controller.Snapshot, error) {
	select {}
}
func (b blockingController) Prewarm(context.Context, string) (controller.Snapshot, error) {
	if b.prewarmed != nil {
		close(b.prewarmed)
	}
	select {}
}
func (blockingController) Start(context.Context) (controller.Snapshot, error) { select {} }
func (blockingController) Stop(context.Context, bool) (controller.Snapshot, error) {
	select {}
}

// TestModelsReadsOnlyState runs the full middleware chain, not just the
// mux, and wires in a controller that blocks on every method but State,
// so /v1/models must never wait on the controller or store.
func TestModelsReadsOnlyState(t *testing.T) {
	d := testDeps(t)
	d.Config.ProvisioningMode = "on-demand"
	d.Config.OnDemand.PrewarmEnabled = true
	prewarmed := make(chan struct{})
	d.Controller = blockingController{state: controller.Ready, prewarmed: prewarmed}
	g, err := New(d)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer sk-vkllm-aaaaaaaa1111")
	req.Header.Set("X-VKLLM-Prewarm", "user-1")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { g.Handler().ServeHTTP(rec, req); close(done) }()
	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("/v1/models waited on the controller")
	}
	select {
	case <-prewarmed:
	case <-time.After(time.Second):
		t.Fatal("/v1/models never called Prewarm")
	}

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var list modelsList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("body %q does not parse: %v", rec.Body.String(), err)
	}
	if len(list.Data) != 1 {
		t.Fatalf("len(data) = %d, want 1", len(list.Data))
	}
	if list.Data[0].ID != "qwen3.6-35b-a3b" {
		t.Fatalf("data[0].id = %q, want %q", list.Data[0].ID, "qwen3.6-35b-a3b")
	}
	if list.Data[0].Status == nil || list.Data[0].Status.Value != "loaded" {
		t.Fatalf("status = %+v, want loaded", list.Data[0].Status)
	}
}

func TestModelsNoController(t *testing.T) {
	d := testDeps(t)
	fc := &fakeController{status: controller.Snapshot{Public: "STOPPED"}}
	fc.admitErr = controller.ErrBackendUnavailable
	d.Controller = fc

	g, err := New(d)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	g.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if calls, _ := fc.snapshot(); len(calls) != 0 {
		t.Fatalf("Admit called %d times, want 0", len(calls))
	}
	want := `"id":"qwen3.6-35b-a3b"`
	if !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("body %q does not contain %q", rec.Body.String(), want)
	}
}

// TestModelsWithPanickingController wires in a controller whose Status
// panics, so a future change that made /v1/models call it would fail
// this test immediately instead of silently passing.
func TestModelsWithPanickingController(t *testing.T) {
	d := testDeps(t)
	fc := &fakeController{panicOnStatus: true}
	d.Controller = fc

	g, err := New(d)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	g.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
}

func TestModelsLatency(t *testing.T) {
	g := newTestGateway(t)
	const n = 1000
	durations := make([]time.Duration, n)
	for i := 0; i < n; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		start := time.Now()
		g.mux.ServeHTTP(rec, req)
		durations[i] = time.Since(start)
		if rec.Code != http.StatusOK {
			t.Fatalf("iteration %d: status = %d, want 200", i, rec.Code)
		}
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	p99 := durations[989] // 990th-fastest of 1000
	if p99 > 50*time.Millisecond {
		t.Fatalf("p99 latency = %v, want under 50ms", p99)
	}
}
