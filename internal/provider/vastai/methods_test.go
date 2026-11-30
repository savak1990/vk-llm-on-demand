package vastai

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	fakeclock "github.com/savak1990/vk-llm-on-demand/internal/clock/fake"
	"github.com/savak1990/vk-llm-on-demand/internal/provider"
)

// counterValue reads one vkllm_provider_requests_total sample by its op and
// outcome labels, via Gather so no direct client_model import is needed.
func counterValue(t *testing.T, reg *prometheus.Registry, op, outcome string) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "vkllm_provider_requests_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			var gotOp, gotOutcome string
			for _, l := range m.GetLabel() {
				switch l.GetName() {
				case "op":
					gotOp = l.GetValue()
				case "outcome":
					gotOutcome = l.GetValue()
				}
			}
			if gotOp == op && gotOutcome == outcome {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

// rateLimitedValue reads the unlabeled vkllm_provider_rate_limited_total.
func rateLimitedValue(t *testing.T, reg *prometheus.Registry) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	for _, mf := range mfs {
		if mf.GetName() == "vkllm_provider_rate_limited_total" {
			return mf.GetMetric()[0].GetCounter().GetValue()
		}
	}
	return 0
}

func serveFile(t *testing.T, path string) http.HandlerFunc {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}
}

func TestSearchFixture(t *testing.T) { // AC1-style: price cap and denylist applied locally
	srv := httptest.NewServer(serveFile(t, "testdata/offer_search.json"))
	defer srv.Close()

	c := fakeclock.New(time.Unix(0, 0))
	cl, _ := newTestClient(t, srv, c)

	f := provider.OfferFilter{MaxHourly: 800000, MaxDownloadPerGB: 100000, MaxStoragePerGBMonth: 1000000, MinDiskGB: 60, ExcludeMachineIDs: []int64{300}}
	offers, err := cl.SearchOffers(context.Background(), f)
	if err != nil {
		t.Fatalf("SearchOffers: %v", err)
	}
	if len(offers) != 1 {
		t.Fatalf("len(offers) = %d, want 1 (price cap and denylist applied): %+v", len(offers), offers)
	}
	o := offers[0]
	if o.ID != 1 || o.MachineID != 100 || o.HostID != 388199 {
		t.Fatalf("unexpected offer: %+v", o)
	}
	if o.Hourly != 750000 || o.DphBase != 740000 || o.DownloadPerGB != 39063 || o.UploadPerGB != 39063 ||
		o.StoragePerGBMonth != 200000 || o.DiskSpaceGB != 120.5 || o.InetDownMbps != 900 {
		t.Fatalf("decoded prices: %+v", o)
	}
	if o.GPURAMMiB != 49140 || o.GPUMemBwGBps != 763.2 || o.DLPerf != 113.0 {
		t.Fatalf("vram fields = %d %v %v", o.GPURAMMiB, o.GPUMemBwGBps, o.DLPerf)
	}
}

func TestGetFixture(t *testing.T) { // AC14
	srv := httptest.NewServer(serveFile(t, "testdata/instance_get.json"))
	defer srv.Close()

	c := fakeclock.New(time.Unix(0, 0))
	cl, _ := newTestClient(t, srv, c)

	inst, err := cl.GetInstance(context.Background(), 555)
	if err != nil {
		t.Fatalf("GetInstance: %v", err)
	}
	if inst.Status != provider.StatusRunning {
		t.Fatalf("Status = %v, want StatusRunning", inst.Status)
	}
	if inst.SSHPort != 41022 {
		t.Fatalf("SSHPort = %d, want 41022", inst.SSHPort)
	}
	want := time.Unix(1700000000, 0)
	if !inst.StartedAt.Equal(want) {
		t.Fatalf("StartedAt = %v, want %v", inst.StartedAt, want)
	}
}

func TestListPagination(t *testing.T) { // AC10, no failure: 12 instances match the prefix
	pages := map[string]string{
		"":      "testdata/instances_page1.json",
		"page2": "testdata/instances_page2.json",
		"page3": "testdata/instances_page3.json",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("after_token")
		body, err := os.ReadFile(pages[cursor])
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	c := fakeclock.New(time.Unix(0, 0))
	cl, _ := newTestClient(t, srv, c)

	instances, err := cl.ListInstances(context.Background(), "vkllm:test:")
	if err != nil {
		t.Fatalf("ListInstances: %v", err)
	}
	if len(instances) != 12 {
		t.Fatalf("len(instances) = %d, want 12", len(instances))
	}
}

func TestListPageFailure(t *testing.T) { // AC10, with failure: error, nil slice
	page1, err := os.ReadFile("testdata/instances_page1.json")
	if err != nil {
		t.Fatal(err)
	}
	page2Attempts := 0
	reqs := make(chan struct{}, 20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("after_token")
		if cursor == "" {
			reqs <- struct{}{}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(page1)
			return
		}
		page2Attempts++
		reqs <- struct{}{}
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	c := fakeclock.New(time.Unix(0, 0))
	cl, _ := newTestClient(t, srv, c)

	done := make(chan error, 1)
	var result []provider.Instance
	go func() {
		var err error
		result, err = cl.ListInstances(context.Background(), "vkllm:test:")
		done <- err
	}()

	<-reqs // page 1
	for i := 0; i < 5; i++ {
		<-reqs // page 2 attempt
		c.BlockUntil(1)
		c.Advance(60 * time.Second)
	}
	<-reqs // page 2, 6th and final attempt

	err = <-done
	if err == nil {
		t.Fatal("expected error from exhausted page-2 retries")
	}
	if result != nil {
		t.Fatalf("result = %v, want nil on failure", result)
	}
	if page2Attempts != 6 {
		t.Fatalf("page2Attempts = %d, want 6", page2Attempts)
	}
}

func TestListPaginationRepeatedTokenGuard(t *testing.T) { // regression: a non-advancing token must not loop forever
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"instances":[],"next_token":"same"}`))
	}))
	defer srv.Close()

	c := fakeclock.New(time.Unix(0, 0))
	cl, _ := newTestClient(t, srv, c)

	_, err := cl.ListInstances(context.Background(), "")
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Class != provider.Terminal {
		t.Fatalf("err = %v, want *provider.Error{Class: Terminal}", err)
	}
	if got := atomic.LoadInt32(&requests); got != 2 {
		t.Fatalf("requests = %d, want 2 (page 1, then the non-advancing page 2 that trips the guard)", got)
	}
}

func TestGetNotFoundCountsOutcome(t *testing.T) { // regression: 404 must not count as "ok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := fakeclock.New(time.Unix(0, 0))
	cl, reg := newTestClient(t, srv, c)

	if _, err := cl.GetInstance(context.Background(), 1); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("GetInstance err = %v, want ErrNotFound", err)
	}

	if notFound := counterValue(t, reg, "get", "not_found"); notFound != 1 {
		t.Fatalf("not_found count = %v, want 1", notFound)
	}
	if ok := counterValue(t, reg, "get", "ok"); ok != 0 {
		t.Fatalf("ok count = %v, want 0", ok)
	}
}

func TestDestroyNotFound(t *testing.T) { // AC11
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodDelete:
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			w.WriteHeader(http.StatusNotFound)
		default:
			http.Error(w, "unexpected method "+r.Method, http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	c := fakeclock.New(time.Unix(0, 0))
	cl, _ := newTestClient(t, srv, c)

	if err := cl.DestroyInstance(context.Background(), 1); err != nil {
		t.Fatalf("DestroyInstance: %v", err)
	}
	_, err := cl.GetInstance(context.Background(), 1)
	if !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("GetInstance err = %v, want ErrNotFound", err)
	}
}

func TestDestroyInstanceDirect404(t *testing.T) { // a 404 on the DELETE itself must surface ErrNotFound
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := fakeclock.New(time.Unix(0, 0))
	cl, reg := newTestClient(t, srv, c)

	if err := cl.DestroyInstance(context.Background(), 1); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("DestroyInstance err = %v, want ErrNotFound", err)
	}
	if notFound := counterValue(t, reg, "destroy", "not_found"); notFound != 1 {
		t.Fatalf("not_found count = %v, want 1", notFound)
	}
}

func TestBalanceFixture(t *testing.T) {
	srv := httptest.NewServer(serveFile(t, "testdata/balance.json"))
	defer srv.Close()

	c := fakeclock.New(time.Unix(0, 0))
	cl, _ := newTestClient(t, srv, c)

	bal, err := cl.Balance(context.Background())
	if err != nil {
		t.Fatalf("Balance: %v", err)
	}
	if bal != 42500000 {
		t.Fatalf("Balance = %d, want 42500000 (42.5 USD in micro-USD)", bal)
	}
}

// A renter-only account keeps balance pinned at 0; spendable funds live in
// credit. Balance must prefer credit when present.
func TestBalancePrefersCreditOverBalance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"balance": 0, "credit": 25.0}`))
	}))
	defer srv.Close()

	c := fakeclock.New(time.Unix(0, 0))
	cl, _ := newTestClient(t, srv, c)

	bal, err := cl.Balance(context.Background())
	if err != nil {
		t.Fatalf("Balance: %v", err)
	}
	if bal != 25000000 {
		t.Fatalf("Balance = %d, want 25000000 (25.0 USD in micro-USD, from credit not balance)", bal)
	}
}

// credit: 0 is a legitimate value, not "absent" — it must not fall back to
// balance, the exact edge case the pointer type exists to distinguish.
func TestBalanceZeroCreditIsNotAbsent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"balance": 42.5, "credit": 0}`))
	}))
	defer srv.Close()

	c := fakeclock.New(time.Unix(0, 0))
	cl, _ := newTestClient(t, srv, c)

	bal, err := cl.Balance(context.Background())
	if err != nil {
		t.Fatalf("Balance: %v", err)
	}
	if bal != 0 {
		t.Fatalf("Balance = %d, want 0 (credit: 0 is real, must not fall back to balance)", bal)
	}
}

// DestroyInstance must dial the trailing-slash form directly: the real API
// 301-redirects the bare form, and Go's http.Client converts a redirected
// DELETE into a GET, which would silently turn destroy into a no-op.
func TestDestroyInstanceUsesTrailingSlashURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/api/v0/instances/1/" {
			t.Errorf("got %s %s, want DELETE /api/v0/instances/1/", r.Method, r.URL.Path)
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := fakeclock.New(time.Unix(0, 0))
	cl, _ := newTestClient(t, srv, c)

	if err := cl.DestroyInstance(context.Background(), 1); err != nil {
		t.Fatalf("DestroyInstance: %v", err)
	}
}

// GetInstance must also dial the trailing-slash form, to avoid a silent
// extra redirect round trip on every poll (it is called every 5s).
func TestGetInstanceUsesTrailingSlashURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v0/instances/1/" {
			t.Errorf("got %s %s, want GET /api/v0/instances/1/", r.Method, r.URL.Path)
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"instances": {"id": 1, "actual_status": "running"}}`))
	}))
	defer srv.Close()

	c := fakeclock.New(time.Unix(0, 0))
	cl, _ := newTestClient(t, srv, c)

	if _, err := cl.GetInstance(context.Background(), 1); err != nil {
		t.Fatalf("GetInstance: %v", err)
	}
}

// ListInstances must also dial the trailing-slash form, for the same reason.
func TestListInstancesUsesTrailingSlashURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/instances/" {
			t.Errorf("got %s %s, want GET /api/v1/instances/", r.Method, r.URL.Path)
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"instances": []}`))
	}))
	defer srv.Close()

	c := fakeclock.New(time.Unix(0, 0))
	cl, _ := newTestClient(t, srv, c)

	if _, err := cl.ListInstances(context.Background(), ""); err != nil {
		t.Fatalf("ListInstances: %v", err)
	}
}

func TestGetOutbidInstance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"instances":{"id":7,"label":"vkllm:t:1","actual_status":"stopped","intended_status":"running","is_bid":true}}`))
	}))
	defer srv.Close()
	c := fakeclock.New(time.Unix(0, 0))
	cl, _ := newTestClient(t, srv, c)
	inst, err := cl.GetInstance(context.Background(), 7)
	if err != nil {
		t.Fatalf("GetInstance: %v", err)
	}
	if inst.Status != provider.StatusOutbid || !inst.IsBid {
		t.Fatalf("Status=%v IsBid=%v, want StatusOutbid and true", inst.Status, inst.IsBid)
	}
	if inst.RawStatus != "stopped" || inst.IntendedStatus != "running" {
		t.Fatalf("RawStatus=%q IntendedStatus=%q, want stopped and running", inst.RawStatus, inst.IntendedStatus)
	}
}

func TestSearchDecodesMinBid(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"offers":[{"id":1,"machine_id":100,"dph_total":0.44,"dph_base":0.40,"min_bid":0.40,"disk_space":120,"inet_down":900}]}`))
	}))
	defer srv.Close()
	c := fakeclock.New(time.Unix(0, 0))
	cl, _ := newTestClient(t, srv, c)
	offers, err := cl.SearchOffers(context.Background(), provider.OfferFilter{MaxHourly: 800000, MaxDownloadPerGB: 100000, MaxStoragePerGBMonth: 1000000, MinDiskGB: 60})
	if err != nil {
		t.Fatalf("SearchOffers: %v", err)
	}
	if len(offers) != 1 || offers[0].MinBid != 400000 {
		t.Fatalf("offers = %+v, want one with MinBid 400000", offers)
	}
}
