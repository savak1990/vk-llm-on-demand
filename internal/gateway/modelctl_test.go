package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/controller"
)

const testKey = "Bearer sk-vkllm-aaaaaaaa1111"

func serve(t *testing.T, g *Gateway, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", testKey)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec, req)
	return rec
}

func prewarmGateway(t *testing.T, mode string, enabled bool) (*Gateway, *fakeController) {
	t.Helper()
	fc := &fakeController{}
	d := testDepsWith(t, fc)
	d.Config.ProvisioningMode = mode
	d.Config.OnDemand.PrewarmEnabled = enabled
	g, err := New(d)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return g, fc
}

func waitPrewarms(fc *fakeController, want int) int {
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && fc.prewarmCount() < want {
		time.Sleep(5 * time.Millisecond)
	}
	return fc.prewarmCount()
}

func TestModelStatusPerState(t *testing.T) {
	cases := map[controller.State]string{
		controller.Idle: "unloaded", controller.Searching: "loading", controller.Creating: "loading",
		controller.Booting: "loading", controller.Loading: "loading", controller.Ready: "loaded",
		controller.Serving: "loaded", controller.Draining: "unloaded", controller.Destroying: "unloaded",
	}
	for st, want := range cases {
		if got := modelStatus(st); got != want {
			t.Errorf("modelStatus(%v) = %q, want %q", st, got, want)
		}
	}
}

func TestPrewarmHeaderStartsDemand(t *testing.T) {
	g, fc := prewarmGateway(t, "on-demand", true)
	rec := serve(t, g, http.MethodGet, "/v1/models", "", map[string]string{"X-VKLLM-Prewarm": "user-1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if n := waitPrewarms(fc, 1); n != 1 {
		t.Fatalf("Prewarm calls = %d, want 1", n)
	}
	if fc.prewarmKeys[0] != "aaaaaaaa" {
		t.Fatalf("keyID = %q, want aaaaaaaa", fc.prewarmKeys[0])
	}
}

func TestPrewarmIgnoredWithoutSignal(t *testing.T) {
	cases := []struct {
		name    string
		mode    string
		enabled bool
		hdr     map[string]string
	}{
		{"no header", "on-demand", true, nil},
		{"empty header", "on-demand", true, map[string]string{"X-VKLLM-Prewarm": ""}},
		{"explicit mode", "explicit", true, map[string]string{"X-VKLLM-Prewarm": "u"}},
		{"disabled", "on-demand", false, map[string]string{"X-VKLLM-Prewarm": "u"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, fc := prewarmGateway(t, tc.mode, tc.enabled)
			serve(t, g, http.MethodGet, "/v1/models", "", tc.hdr)
			time.Sleep(20 * time.Millisecond)
			if n := fc.prewarmCount(); n != 0 {
				t.Fatalf("Prewarm calls = %d, want 0", n)
			}
		})
	}
}

func TestRootModelsNeverPrewarms(t *testing.T) {
	g, fc := prewarmGateway(t, "on-demand", true)
	rec := serve(t, g, http.MethodGet, "/models", "", map[string]string{"X-VKLLM-Prewarm": "u"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	time.Sleep(20 * time.Millisecond)
	if n := fc.prewarmCount(); n != 0 {
		t.Fatalf("Prewarm calls = %d, want 0", n)
	}
}

func TestModelLoadStarts(t *testing.T) {
	g, fc := prewarmGateway(t, "explicit", false)
	rec := serve(t, g, http.MethodPost, "/models/load", `{"model":"qwen3.6-35b-a3b"}`, nil)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"accepted"`) {
		t.Fatalf("load = %d %s", rec.Code, rec.Body.String())
	}
	if fc.startCalls != 1 {
		t.Fatalf("Start calls = %d, want 1", fc.startCalls)
	}
	fc.startSnap = controller.Snapshot{Public: "READY"}
	rec = serve(t, g, http.MethodPost, "/models/load", `{"model":"qwen3.6-35b-a3b"}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"already_running"`) {
		t.Fatalf("load when ready = %d %s", rec.Code, rec.Body.String())
	}
}

func TestModelLoadDenied(t *testing.T) {
	g, fc := prewarmGateway(t, "explicit", false)
	fc.startErr = controller.ErrGPUUnavailable
	fc.startSnap = controller.Snapshot{Unavailable: "budget_exhausted"}
	rec := serve(t, g, http.MethodPost, "/models/load", `{"model":"qwen3.6-35b-a3b"}`, nil)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "gpu_unavailable") {
		t.Fatalf("load denied = %d %s", rec.Code, rec.Body.String())
	}
}

func TestModelUnloadStops(t *testing.T) {
	g, fc := prewarmGateway(t, "on-demand", false)
	rec := serve(t, g, http.MethodPost, "/models/unload", `{"model":"qwen3.6-35b-a3b"}`, nil)
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusAccepted || body["status"] != "accepted" {
		t.Fatalf("unload = %d %s", rec.Code, rec.Body.String())
	}
	if fc.stopCalls != 1 {
		t.Fatalf("Stop calls = %d, want 1", fc.stopCalls)
	}
	fc.stopSnap = controller.Snapshot{Public: "STOPPED"}
	rec = serve(t, g, http.MethodPost, "/models/unload", `{"model":"qwen3.6-35b-a3b"}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"already_stopped"`) {
		t.Fatalf("unload when stopped = %d %s", rec.Code, rec.Body.String())
	}
}

func TestModelControlErrors(t *testing.T) {
	g, fc := prewarmGateway(t, "on-demand", false)
	cases := []struct {
		method, path, body string
		code               int
		errCode            string
	}{
		{http.MethodPost, "/models/load", `{"model":"other"}`, http.StatusNotFound, "model_not_found"},
		{http.MethodPost, "/models/unload", `not json`, http.StatusBadRequest, "invalid_json"},
		{http.MethodPost, "/models", `{"model":"x"}`, http.StatusMethodNotAllowed, "model_fixed"},
		{http.MethodDelete, "/models?model=x", ``, http.StatusMethodNotAllowed, "model_fixed"},
		{http.MethodGet, "/models/sse", ``, http.StatusNotFound, "not_found"},
	}
	for _, tc := range cases {
		rec := serve(t, g, tc.method, tc.path, tc.body, nil)
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.errCode) {
			t.Errorf("%s %s = %d %s, want %d %s", tc.method, tc.path, rec.Code, rec.Body.String(), tc.code, tc.errCode)
		}
	}
	if fc.startCalls != 0 || fc.stopCalls != 0 {
		t.Fatalf("Start=%d Stop=%d, want 0", fc.startCalls, fc.stopCalls)
	}
}

func TestModelControlRejectsManagementToken(t *testing.T) {
	g, fc := prewarmGateway(t, "on-demand", false)
	req := httptest.NewRequest(http.MethodPost, "/models/unload", strings.NewReader(`{"model":"qwen3.6-35b-a3b"}`))
	req.Header.Set("Authorization", "Bearer "+firstLine(t, testMgmtTokensFile))
	rec := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || fc.stopCalls != 0 {
		t.Fatalf("management token = %d, Stop calls %d", rec.Code, fc.stopCalls)
	}
}

func firstLine(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	return strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0])
}
