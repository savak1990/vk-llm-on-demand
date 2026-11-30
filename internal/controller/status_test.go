package controller

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/provider"
	"github.com/savak1990/vk-llm-on-demand/internal/store"
)

func TestStatusReflectsMemoryAndDocument(t *testing.T) {
	c, _, clk, _, _ := newTestController(t)
	doc, _ := store.NewDocument("iid")
	doc.Generation = 3
	doc.Desired = store.DesiredRunning
	readyAt := clk.Now().Add(-10 * time.Minute)
	deadline := readyAt.Add(30 * time.Minute)
	doc.Instance = &store.Instance{
		State: Ready.String(), Label: "vkllm:iid:3", ProviderID: "9",
		Offer:     store.Offer{GPU: "L40S", MachineID: 42, DPH: 0.60},
		CreatedAt: readyAt, ReadyAt: &readyAt, IdleDeadline: &deadline,
	}
	doc.Ledger.Entries = []store.LedgerEntry{{Gen: 3, DPH: 0.60, EstUSD: 0.10}}
	c.deps.Store.(interface{ Put(store.Document) }).Put(doc)
	c.mu.Lock()
	c.state, c.generation = Ready, 3
	c.mu.Unlock()

	snap := c.Status()
	if snap.State != Ready || snap.Public != "READY" || snap.Generation != 3 {
		t.Fatalf("snap = %+v", snap)
	}
	if snap.GPUName != "L40S" || snap.MachineID != 42 {
		t.Fatalf("offer fields: %+v", snap)
	}
	if !snap.Ready || snap.IdleDeadline == nil || !snap.IdleDeadline.Equal(deadline) {
		t.Fatalf("ready/deadline: %+v", snap)
	}
	if snap.SpendInstanceUSD != 0.10 {
		t.Fatalf("SpendInstanceUSD = %v, want 0.10", snap.SpendInstanceUSD)
	}
}

func TestStatusThroughputOnlyForCurrentInServiceGeneration(t *testing.T) {
	c, _, _, _, _ := newTestController(t)
	tp := Throughput{GeneratedTokensPerSecond: 41.8, PromptTokensPerSecond: 1250}
	c.throughput, c.throughputGen = tp, 3
	for _, tc := range []struct {
		state State
		gen   int64
		want  bool
	}{
		{Ready, 3, true}, {Serving, 3, true}, {Ready, 4, false}, {Draining, 3, false},
	} {
		c.mu.Lock()
		c.state, c.generation = tc.state, tc.gen
		c.mu.Unlock()
		got := c.Status().Throughput
		if (got != nil) != tc.want || (got != nil && *got != tp) {
			t.Fatalf("state %v gen %d: Throughput = %+v, want present=%v", tc.state, tc.gen, got, tc.want)
		}
	}
	c.throughput = Throughput{}
	c.mu.Lock()
	c.state, c.generation = Ready, 3
	c.mu.Unlock()
	if got := c.Status().Throughput; got != nil {
		t.Fatalf("no tokens generated yet: Throughput = %+v, want nil", got)
	}
}

func TestStatusNeverCallsProvider(t *testing.T) {
	c, prov, _, _, _ := newTestController(t)
	_ = c.Status()
	if prov.Calls("get")+prov.Calls("list")+prov.Calls("search")+prov.Calls("create")+prov.Calls("destroy") != 0 {
		t.Fatal("Status must never call the provider")
	}
}

func TestSplitSpendDividesTimeCostByPriceRatio(t *testing.T) {
	e := store.LedgerEntry{DPH: 0.6, FixedUSD: 1.14, EstUSD: 1.14 + 0.3}
	gpu, storage, dl := splitSpend(e, &store.OfferPrices{GPUUSDPerHour: 0.56})
	if math.Abs(gpu-0.28) > 1e-9 || math.Abs(storage-0.02) > 1e-9 || dl != 1.14 {
		t.Fatalf("split = %v %v %v, want 0.28 0.02 1.14", gpu, storage, dl)
	}
	gpu, storage, _ = splitSpend(e, nil)
	if math.Abs(gpu-0.3) > 1e-9 || storage != 0 {
		t.Fatalf("legacy split = %v %v, want all time cost on GPU", gpu, storage)
	}
}

func TestSplitSpendSumsToEstUSD(t *testing.T) {
	e := store.LedgerEntry{DPH: 0.6156, FixedUSD: 1.14, EstUSD: 1.14 + 0.25}
	gpu, storage, dl := splitSpend(e, &store.OfferPrices{GPUUSDPerHour: 0.56})
	if math.Abs(gpu+storage+dl-e.EstUSD) > 1e-9 {
		t.Fatalf("gpu+storage+dl = %v, want %v", gpu+storage+dl, e.EstUSD)
	}
}

func TestStatusProviderBalanceUnknownUntilFirstRead(t *testing.T) {
	c, _, _, _, _ := newTestController(t)
	c.balanceMu.Lock()
	c.lastBalanceKnown = false
	c.balanceMu.Unlock()
	snap := c.Status()
	if snap.ProviderBalanceUSD != nil {
		t.Fatalf("ProviderBalanceUSD = %v, want nil before any successful balance read", snap.ProviderBalanceUSD)
	}
	c.balanceMu.Lock()
	c.lastBalance, c.lastBalanceKnown = provider.Money(12_500_000), true
	c.balanceMu.Unlock()
	snap = c.Status()
	if snap.ProviderBalanceUSD == nil || *snap.ProviderBalanceUSD != 12.5 {
		t.Fatalf("ProviderBalanceUSD = %v, want 12.5", snap.ProviderBalanceUSD)
	}
}

func TestStatusReportsGeolocationAndModelBytes(t *testing.T) {
	c, _, _, _, _ := newTestController(t)
	putDoc(t, c, func(d *store.Document) {
		d.Generation = 1
		d.Instance = &store.Instance{
			State: Creating.String(), Label: "vkllm:iid:1",
			Offer: store.Offer{MachineID: 7, GPU: "L40S", Geo: "Sweden", Estimate: &store.OfferEstimate{ModelBytes: 28_600_000_000}},
		}
	})
	s := c.Status()
	if s.Geolocation != "Sweden" || s.ModelBytes != 28_600_000_000 {
		t.Fatalf("Geolocation %q ModelBytes %d", s.Geolocation, s.ModelBytes)
	}
}

func TestStatusModelBytesZeroWithNoEstimate(t *testing.T) {
	c, _, _, _, _ := newTestController(t)
	putDoc(t, c, func(d *store.Document) {
		d.Generation = 1
		d.Instance = &store.Instance{State: Creating.String(), Label: "vkllm:iid:1", Offer: store.Offer{MachineID: 7, GPU: "L40S"}}
	})
	if s := c.Status(); s.ModelBytes != 0 {
		t.Fatalf("ModelBytes = %d, want 0 with no estimate", s.ModelBytes)
	}
}

// TestStatusStorageMTDAddsClosedTotalAndOpenEstimate exercises the fold-safe
// path: the closed storage cost lives in Ledger.StorageTotalUSD, not in
// Entries, so Status must add it to the one still-open entry's estimate.
func TestStatusStorageMTDAddsClosedTotalAndOpenEstimate(t *testing.T) {
	c, _, _, _, _ := newTestController(t)
	putDoc(t, c, func(d *store.Document) {
		d.Ledger.StorageTotalUSD = 5.0
		end := time.Now()
		d.Ledger.Entries = []store.LedgerEntry{
			{Volume: "vkllm_x_v1", EstUSD: 1.5}, // open: End == nil
			{Volume: "vkllm_x_v2", EstUSD: 9.0, End: &end},
		}
	})
	if s := c.Status(); s.StorageMTDUSD != 6.5 {
		t.Fatalf("StorageMTDUSD = %v, want 6.5 (5.0 closed total + 1.5 open estimate)", s.StorageMTDUSD)
	}
}

func TestLoadingPollReadsDownloadProgress(t *testing.T) {
	c, _, _, _, w := newTestController(t)
	w.progress = DownloadProgress{Bytes: 500, Stages: []string{"download_begin"}}
	c.state, c.generation = Loading, 3
	c.conn = tunnelConnForTest(func() error { return nil })
	putDoc(t, c, func(d *store.Document) {
		d.Generation = 3
		d.Instance = &store.Instance{State: Loading.String(), Label: "vkllm:iid:3", ProviderID: "9"}
	})
	c.pollTick(context.Background())
	waitFor(t, "progress read", func() bool { return c.Status().DownloadedBytes == 500 })
	if got := c.Status().WorkerStages; len(got) != 1 || got[0] != "download_begin" {
		t.Fatalf("WorkerStages = %q", got)
	}
}

func TestStatusHidesStaleProgressAfterNewStart(t *testing.T) {
	c, _, _, _, w := newTestController(t)
	w.progress = DownloadProgress{Bytes: 28_600_000_000, Stages: []string{"download_end", "server_spawn"}}
	c.state, c.generation = Loading, 1
	c.conn = tunnelConnForTest(func() error { return nil })
	putDoc(t, c, func(d *store.Document) {
		d.Generation = 1
		d.Instance = &store.Instance{State: Loading.String(), Label: "vkllm:iid:1", ProviderID: "9"}
	})
	c.readProgress(context.Background(), 1)
	if got := c.Status().DownloadedBytes; got != 28_600_000_000 {
		t.Fatalf("DownloadedBytes = %d, want 28_600_000_000 while still loading", got)
	}

	c.state = Searching
	putDoc(t, c, func(d *store.Document) { d.Instance = nil })

	snap := c.Status()
	if snap.DownloadedBytes != 0 || len(snap.WorkerStages) != 0 {
		t.Fatalf("snap = %+v, want no stale progress from the previous instance while Searching", snap)
	}
}

func TestStatusHidesProgressOnceReady(t *testing.T) {
	c, _, _, _, w := newTestController(t)
	w.progress = DownloadProgress{Bytes: 500, Stages: []string{"download_begin"}}
	c.state, c.generation = Loading, 3
	c.conn = tunnelConnForTest(func() error { return nil })
	putDoc(t, c, func(d *store.Document) {
		d.Generation = 3
		d.Instance = &store.Instance{State: Loading.String(), Label: "vkllm:iid:3", ProviderID: "9"}
	})
	c.readProgress(context.Background(), 3)
	if got := c.Status().DownloadedBytes; got != 500 {
		t.Fatalf("DownloadedBytes = %d, want 500 while loading", got)
	}

	c.state = Ready

	snap := c.Status()
	if snap.DownloadedBytes != 0 || len(snap.WorkerStages) != 0 {
		t.Fatalf("snap = %+v, want no download progress once Ready", snap)
	}
}

func TestOfferChosenStoresGeolocation(t *testing.T) {
	c, _, _, _, _ := newTestController(t)
	c.state = Searching
	putDoc(t, c, func(d *store.Document) { d.Desired = store.DesiredRunning })
	ev := Event{Kind: EvOfferChosen, Offer: provider.Offer{ID: 1, MachineID: 7, GPUName: "L40S", Geolocation: "Sweden", Hourly: 500000}}
	if err := c.processEvent(context.Background(), ev); err != nil {
		t.Fatalf("processEvent: %v", err)
	}
	doc, _, _ := c.deps.Store.Load(context.Background())
	if doc.Instance == nil || doc.Instance.Offer.Geo != "Sweden" {
		t.Fatalf("stored offer = %+v", doc.Instance)
	}
}

func TestOpenEntrySkipsStorage(t *testing.T) {
	d, _ := store.NewDocument("iid")
	d.Generation = 6
	d.Ledger.Entries = []store.LedgerEntry{{Gen: 6, Volume: "vkllm_iid_v6", EstUSD: 9.99}, {Gen: 6, EstUSD: 0.18}}
	if e, ok := openEntry(d); !ok || e.EstUSD != 0.18 {
		t.Fatalf("openEntry = %+v, %v; want the GPU entry", e, ok)
	}
}

func TestStatusSlowHostReason(t *testing.T) {
	floor := 20.0
	verdict := &store.SlowHostVerdict{TokensPerSecond: 8, Floor: 20}
	cases := []struct {
		name string
		doc  store.Document
		want *store.SlowHostVerdict
	}{
		{"verdict on the current instance", store.Document{Desired: store.DesiredRunning, Generation: 3,
			Instance: &store.Instance{SlowHost: verdict}}, verdict},
		{"replacement searching", store.Document{Desired: store.DesiredRunning, Generation: 3,
			Rentals: []store.Rental{{Gen: 3, Outcome: "slow_host", TokensPerSecond: 8}}}, &store.SlowHostVerdict{TokensPerSecond: 8, Floor: floor}},
		{"replacement booting", store.Document{Desired: store.DesiredRunning, Generation: 4, Instance: &store.Instance{},
			Rentals: []store.Rental{{Gen: 3, Outcome: "slow_host", TokensPerSecond: 8}, {Gen: 4}}}, &store.SlowHostVerdict{TokensPerSecond: 8, Floor: floor}},
		{"replacement ready", store.Document{Desired: store.DesiredRunning, Generation: 4, Instance: &store.Instance{ReadyAt: &time.Time{}},
			Rentals: []store.Rental{{Gen: 3, Outcome: "slow_host"}, {Gen: 4, Outcome: "ready"}}}, nil},
		{"stopped", store.Document{Desired: store.DesiredStopped, Generation: 3,
			Rentals: []store.Rental{{Gen: 3, Outcome: "slow_host"}}}, nil},
		{"other outcome", store.Document{Desired: store.DesiredRunning, Generation: 3,
			Rentals: []store.Rental{{Gen: 3, Outcome: "boot_timeout"}}}, nil},
	}
	for _, tc := range cases {
		got := slowHostReason(tc.doc, floor)
		if (got == nil) != (tc.want == nil) || (got != nil && (got.TokensPerSecond != tc.want.TokensPerSecond || got.Floor != tc.want.Floor)) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
	withVerdict := store.Document{Desired: store.DesiredRunning, Generation: 3, Instance: &store.Instance{SlowHost: verdict}}
	if got := slowHostReason(withVerdict, 0); got != nil {
		t.Errorf("floor off, stored verdict: got %+v, want nil", got)
	}
	withRental := store.Document{Desired: store.DesiredRunning, Generation: 3,
		Rentals: []store.Rental{{Gen: 3, Outcome: "slow_host", TokensPerSecond: 8}}}
	if got := slowHostReason(withRental, 0); got != nil {
		t.Errorf("floor off, replacement rental: got %+v, want nil", got)
	}
}
