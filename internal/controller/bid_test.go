package controller

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/savak1990/vk-llm-on-demand/internal/provider"
)

func mustAtoi(t *testing.T, s string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		t.Fatalf("ParseInt(%q): %v", s, err)
	}
	return n
}

func newBidHarness(t *testing.T) *harness {
	t.Helper()
	h := buildHarness(t)
	h.ctl.deps.Config.RentalType = provider.RentalInterruptible
	h.ctl.deps.Config.BidMarginPercent = 10
	h.run()
	return h
}

func bidOffers() []provider.Offer {
	return []provider.Offer{
		{ID: 31, MachineID: 131, GPUName: "L40S", MinBid: 400000, DphBase: 400000, Hourly: 440000, DiskSpaceGB: 200, InetDownMbps: 900},
		{ID: 32, MachineID: 132, GPUName: "L40S", MinBid: 700000, DphBase: 700000, Hourly: 740000, DiskSpaceGB: 200, InetDownMbps: 900},
	}
}

func TestBidCreateCarriesBidPrice(t *testing.T) { // AC3, AC4 through the controller
	h := newBidHarness(t)
	h.prov.SetOffers(bidOffers()...)
	h.worker.SetProbeSequence(ProbeReady)
	t0 := h.clk.Now()
	if _, err := h.ctl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.Settle(t0.Add(time.Second))
	req := h.prov.LastCreate()
	if req.OfferID != 31 || req.BidPrice != 440000 {
		t.Fatalf("create = offer %d bid %d, want offer 31 at 440000", req.OfferID, req.BidPrice)
	}
	doc, _, _ := h.store.Load(context.Background())
	if o := doc.Instance.Offer; o.BidPrice != 0.44 || o.DPH != 0.48 {
		t.Fatalf("stored offer = %+v, want bidPrice 0.44 and dph 0.48", o)
	}
}

func TestOnDemandCreateHasNoBid(t *testing.T) { // R1
	h := newHarness(t)
	h.prov.SetOffers(bidOffers()[0])
	h.worker.SetProbeSequence(ProbeReady)
	t0 := h.clk.Now()
	if _, err := h.ctl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.Settle(t0.Add(time.Second))
	if req := h.prov.LastCreate(); req.BidPrice != 0 {
		t.Fatalf("on-demand create BidPrice = %d, want 0", req.BidPrice)
	}
	doc, _, _ := h.store.Load(context.Background())
	if doc.Instance.Offer.BidPrice != 0 {
		t.Fatalf("on-demand stored BidPrice = %v", doc.Instance.Offer.BidPrice)
	}
	raw, _ := json.Marshal(doc)
	for _, k := range []string{`"bidPrice"`, `"rentalType"`} {
		if strings.Contains(string(raw), k) {
			t.Fatalf("on-demand document has %s: %s", k, raw)
		}
	}
}

func TestOutbidBeforeReadyTriesNextOffer(t *testing.T) { // AC5
	for _, phase := range []string{"booting", "loading"} {
		t.Run(phase, func(t *testing.T) {
			h := newBidHarness(t)
			h.prov.SetOffers(
				provider.Offer{ID: 31, MachineID: 131, HostID: 900, GPUName: "L40S", MinBid: 400000, DphBase: 400000, Hourly: 440000, DiskSpaceGB: 200, InetDownMbps: 900},
				provider.Offer{ID: 33, MachineID: 133, HostID: 901, GPUName: "L40S", MinBid: 450000, DphBase: 450000, Hourly: 490000, DiskSpaceGB: 200, InetDownMbps: 900},
			)
			h.worker.SetProbeSequence(ProbeLoading)
			// The fake numbers instances from 1. A status sequence set before the
			// first get skips the fake's own "running" step, so Booting never ends.
			if phase == "booting" {
				h.prov.SetStatusSequence(1, provider.StatusOutbid, provider.StatusOutbid, provider.StatusOutbid)
			}
			before := testutil.ToFloat64(provisionAttemptsTotal.WithLabelValues("outbid"))
			t0 := h.clk.Now()
			outbidSetAt := t0
			if _, err := h.ctl.Start(context.Background()); err != nil {
				t.Fatalf("Start: %v", err)
			}
			if phase == "loading" {
				for h.ctl.Status().Public != "LOADING_MODEL" {
					if h.clk.Now().Sub(t0) > time.Minute {
						t.Fatalf("status = %+v, want LOADING_MODEL within 60 s", h.ctl.Status())
					}
					h.Settle(h.clk.Now().Add(time.Second))
				}
				outbidSetAt = h.clk.Now()
				h.prov.SetStatusSequence(1, provider.StatusOutbid, provider.StatusOutbid, provider.StatusOutbid)
			}
			h.Settle(outbidSetAt.Add(15 * time.Second)) // AC5: Destroying with op outbid within 15 s
			{
				doc, _, _ := h.store.Load(context.Background())
				if op := findOp(&doc, createOpKey(1)); op == nil || op.Outcome != "outbid" {
					t.Fatalf("create-1 within 15 s of the outbid status = %+v, want outcome outbid", op)
				}
			}
			h.Settle(t0.Add(30 * time.Second))

			doc, _, _ := h.store.Load(context.Background())
			op := findOp(&doc, createOpKey(1))
			if op == nil || op.Outcome != "outbid" {
				t.Fatalf("create-1 = %+v, want outcome outbid", op)
			}
			if got := testutil.ToFloat64(provisionAttemptsTotal.WithLabelValues("outbid")) - before; got != 1 {
				t.Fatalf("outbid metric delta = %v, want 1", got)
			}
			if len(doc.HostFaults) != 0 {
				t.Fatalf("host faults = %+v, want none", doc.HostFaults)
			}
			if n := h.prov.Calls("create"); n != 2 {
				t.Fatalf("creates = %d, want 2 (next offer at once)", n)
			}
			if doc.AttemptsThisHour.Count != 2 {
				t.Fatalf("AttemptsThisHour = %+v, want 2 (outbid not refunded)", doc.AttemptsThisHour)
			}
			deny := false
			for _, e := range doc.MachineDenylist {
				if e.MachineID == 131 && e.Until.Sub(outbidSetAt) >= 30*24*time.Hour-time.Minute && e.Until.Sub(outbidSetAt) <= 30*24*time.Hour+time.Minute {
					deny = true
				}
			}
			if !deny {
				t.Fatalf("denylist = %+v, want machine 131 for about 1h from %v", doc.MachineDenylist, outbidSetAt)
			}
		})
	}
}

// An outbid landing after server_spawn but before server_healthy must
// resolve as outbid, with no server-failure bookkeeping.
func TestOutbidWinsOverServerFailure(t *testing.T) {
	h := newBidHarness(t)
	h.prov.SetOffers(bidOffers()[0])
	h.worker.SetProbeSequence(ProbeLoading)
	h.worker.SetProgressSequence(DownloadProgress{Stages: []string{"server_spawn"}})
	t0 := h.clk.Now()
	if _, err := h.ctl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	for h.ctl.Status().Public != "LOADING_MODEL" {
		if h.clk.Now().Sub(t0) > time.Minute {
			t.Fatalf("status = %+v, want LOADING_MODEL within 60 s", h.ctl.Status())
		}
		h.Settle(h.clk.Now().Add(time.Second))
	}
	outbidSetAt := h.clk.Now()
	h.prov.SetStatusSequence(1, provider.StatusOutbid, provider.StatusOutbid)
	h.Settle(outbidSetAt.Add(15 * time.Second))

	doc, _, _ := h.store.Load(context.Background())
	op := findOp(&doc, createOpKey(1))
	if op == nil || op.Outcome != "outbid" {
		t.Fatalf("create-1 = %+v, want outcome outbid", op)
	}
	if doc.ServerFailedInRow != 0 {
		t.Fatalf("ServerFailedInRow = %d, want 0", doc.ServerFailedInRow)
	}
	if len(doc.PairDenylist) != 0 || len(doc.VramFloors) != 0 {
		t.Fatalf("doc = PairDenylist %+v VramFloors %+v, want neither", doc.PairDenylist, doc.VramFloors)
	}
}

func TestThreeOutbidsExhaustAttempts(t *testing.T) { // AC6
	h := newBidHarness(t)
	var offers []provider.Offer
	for i := 0; i < 5; i++ {
		offers = append(offers, provider.Offer{ID: int64(40 + i), MachineID: int64(140 + i), HostID: int64(940 + i), GPUName: "L40S",
			MinBid: 400000, DphBase: 400000, Hourly: 440000, DiskSpaceGB: 200, InetDownMbps: 900})
	}
	h.prov.SetOffers(offers...)
	h.worker.SetProbeSequence(ProbeLoading)
	for id := provider.InstanceID(1); id <= 4; id++ {
		h.prov.SetStatusSequence(id, provider.StatusOutbid, provider.StatusOutbid, provider.StatusOutbid)
	}
	t0 := h.clk.Now()
	if _, err := h.ctl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.Settle(t0.Add(5 * time.Minute))
	if n := h.prov.Calls("create"); n != 3 {
		t.Fatalf("creates = %d, want 3", n)
	}
	if s := h.ctl.Status(); s.Unavailable != "attempts_exhausted" {
		t.Fatalf("Unavailable = %q, want attempts_exhausted", s.Unavailable)
	}
}

func TestRequestDuringDestroyStartsNextGPU(t *testing.T) { // AC7
	for _, mode := range []string{provider.RentalOnDemand, provider.RentalInterruptible} {
		t.Run(mode, func(t *testing.T) {
			h := buildHarness(t)
			h.ctl.deps.Config.ProvisioningMode = "on-demand"
			h.ctl.deps.Config.DemandGrace = time.Minute
			h.ctl.deps.Config.RentalType = mode
			h.ctl.deps.Config.BidMarginPercent = 10
			h.run()
			h.prov.SetOffers(bidOffers()[0])
			h.worker.SetProbeSequence(ProbeReady)
			t0 := h.clk.Now()
			if _, err := h.ctl.Start(context.Background()); err != nil {
				t.Fatalf("Start: %v", err)
			}
			h.Settle(t0.Add(time.Minute))
			if s := h.ctl.Status(); s.Public != "READY" {
				t.Fatalf("not READY: %+v", s)
			}
			// processEvent (not postEvent+Settle) stops short of firing
			// timerDestroyRetry, so the controller is still in Destroying
			// when Demand is called below.
			if err := h.ctl.processEvent(context.Background(), Event{Kind: EvWorkerFailed, Gen: h.ctl.Status().Generation}); err != nil {
				t.Fatalf("processEvent: %v", err)
			}
			if s := h.ctl.Status(); s.State != Destroying {
				t.Fatalf("state = %v, want Destroying before Demand", s.State)
			}
			if _, err := h.ctl.Demand(context.Background(), "k1", h.clk.Now().Add(10*time.Minute)); err != nil {
				t.Fatalf("Demand during destroy: %v", err)
			}
			h.Settle(h.clk.Now().Add(3 * time.Minute))
			if n := h.prov.Calls("create"); n != 2 {
				t.Fatalf("creates = %d, want 2 (next GPU after the destroy)", n)
			}
			if s := h.ctl.Status(); s.Public != "READY" || s.Generation != 2 {
				t.Fatalf("status = %+v, want READY on generation 2", s)
			}
		})
	}
}

func TestLossWithoutRequestStartsNothing(t *testing.T) { // AC7, last sentence
	h := newHarness(t)
	h.prov.SetOffers(bidOffers()[0])
	h.worker.SetProbeSequence(ProbeReady)
	t0 := h.clk.Now()
	if _, err := h.ctl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.Settle(t0.Add(time.Minute))
	h.ctl.postEvent(Event{Kind: EvWorkerFailed, Gen: h.ctl.Status().Generation})
	h.Settle(h.clk.Now().Add(5 * time.Minute))
	if n, s := h.prov.Calls("create"), h.ctl.Status(); n != 1 || s.Public != "STOPPED" {
		t.Fatalf("creates %d status %+v, want 1 and STOPPED", n, s)
	}
}

func TestOutbidAfterReadyIsInterrupted(t *testing.T) { // AC8
	h := newBidHarness(t)
	h.prov.SetOffers(bidOffers()[0])
	h.worker.SetProbeSequence(ProbeReady)
	t0 := h.clk.Now()
	if _, err := h.ctl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.Settle(t0.Add(time.Minute))
	doc, _, _ := h.store.Load(context.Background())
	id := provider.InstanceID(mustAtoi(t, doc.Instance.ProviderID))
	inst := h.prov.Instance(id)
	inst.Status, inst.IsBid = provider.StatusOutbid, true
	h.prov.AddInstance(inst)
	h.Settle(h.clk.Now().Add(3 * time.Minute)) // two reconcile passes
	doc, _, _ = h.store.Load(context.Background())
	if doc.Instance != nil {
		t.Fatalf("instance %+v, want destroyed", doc.Instance)
	}
	r := doc.Rentals[len(doc.Rentals)-1]
	if r.Outcome != "interrupted" || r.RentalType != "interruptible" || r.BidPrice != 0.44 {
		t.Fatalf("rental = %+v, want interrupted, interruptible, bid 0.44", r)
	}
}

func TestWorkerFailedOnDemandIsLost(t *testing.T) {
	h := newHarness(t)
	h.prov.SetOffers(bidOffers()[0])
	h.worker.SetProbeSequence(ProbeReady)
	t0 := h.clk.Now()
	if _, err := h.ctl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.Settle(t0.Add(time.Minute))
	h.ctl.postEvent(Event{Kind: EvWorkerFailed, Gen: h.ctl.Status().Generation})
	h.Settle(h.clk.Now().Add(2 * time.Minute))
	doc, _, _ := h.store.Load(context.Background())
	r := doc.Rentals[len(doc.Rentals)-1]
	if r.Outcome != "lost" || r.RentalType != "" {
		t.Fatalf("rental = %+v, want lost with no rental type", r)
	}
}

func TestWorkerFailedBidLabelsInterrupted(t *testing.T) {
	h := newBidHarness(t)
	h.prov.SetOffers(bidOffers()[0])
	h.worker.SetProbeSequence(ProbeReady)
	t0 := h.clk.Now()
	if _, err := h.ctl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.Settle(t0.Add(time.Minute))
	doc, _, _ := h.store.Load(context.Background())
	id := provider.InstanceID(mustAtoi(t, doc.Instance.ProviderID))
	h.prov.SetStatusSequence(id, provider.StatusOutbid)
	h.worker.SetProbeSequence(ProbeUnreachable)
	h.ctl.ReportUpstreamFailure(h.ctl.Status().Generation)
	h.Settle(h.clk.Now().Add(2 * time.Minute))
	doc, _, _ = h.store.Load(context.Background())
	if r := doc.Rentals[len(doc.Rentals)-1]; r.Outcome != "interrupted" {
		t.Fatalf("rental = %+v, want interrupted", r)
	}
}

func TestFirstFailureRetriesAtOnce(t *testing.T) {
	h := newHarness(t)
	h.prov.SetOffers(offersOnMachines(2)...)
	h.prov.SetStatusSequence(1, provider.StatusExited, provider.StatusExited)
	h.worker.SetProbeSequence(ProbeLoading)
	t0 := h.clk.Now()
	if _, err := h.ctl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.Settle(t0.Add(20 * time.Second))
	doc, _, _ := h.store.Load(context.Background())
	if op := findOp(&doc, createOpKey(1)); op == nil || op.Outcome != "failed_status" {
		t.Fatalf("create-1 = %+v, want failed_status", op)
	}
	if n := h.prov.Calls("create"); n != 2 {
		t.Fatalf("creates by t+20s = %d, want 2: the first retry must not wait for the reconcile tick", n)
	}
}

func TestTerminalStatusIsLoggedRaw(t *testing.T) {
	h := buildHarness(t)
	logs := captureLog(h.ctl)
	h.run()
	h.prov.SetOffers(offersOnMachines(1)...)
	h.prov.SetStatusSequence(1, provider.StatusExited, provider.StatusExited)
	h.worker.SetProbeSequence(ProbeLoading)
	t0 := h.clk.Now()
	if _, err := h.ctl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.Settle(t0.Add(15 * time.Second))
	got := logs.lines(`"controller: terminal provider status"`)
	if len(got) == 0 {
		t.Fatal("no terminal provider status line")
	}
	for _, k := range []string{"gen=1", "instance_id=1", "actual_status=", "intended_status=", "is_bid=false", "status_msg="} {
		if !strings.Contains(got[0], k) {
			t.Fatalf("line %q lacks %s", got[0], k)
		}
	}
}

func TestTerminalStatusNotLoggedWhileDestroying(t *testing.T) {
	h := buildHarness(t)
	logs := captureLog(h.ctl)
	h.run()
	h.prov.SetOffers(offersOnMachines(1)...)
	h.prov.SetStatusSequence(1, provider.StatusExited, provider.StatusExited)
	h.prov.FailDestroy(100)
	h.worker.SetProbeSequence(ProbeLoading)
	t0 := h.clk.Now()
	if _, err := h.ctl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.Settle(t0.Add(5 * time.Minute))
	if s := h.ctl.Status(); s.State != Destroying {
		t.Fatalf("state %v, want Destroying while the destroy keeps failing", s.State)
	}
	if got := logs.lines(`"controller: terminal provider status"`); len(got) != 2 {
		t.Fatalf("%d terminal status lines, want the 2 poll observations and none from reconcile during the destroy", len(got))
	}
}

func TestFailedStatusDenylistsMachineForAMonth(t *testing.T) {
	h := newHarness(t)
	h.prov.SetOffers(offersOnMachines(2)...)
	h.prov.SetStatusSequence(1, provider.StatusExited, provider.StatusExited)
	h.worker.SetProbeSequence(ProbeLoading)
	t0 := h.clk.Now()
	if _, err := h.ctl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.Settle(t0.Add(20 * time.Second))
	doc, _, _ := h.store.Load(context.Background())
	if len(doc.MachineDenylist) != 1 || doc.MachineDenylist[0].MachineID != 101 || doc.MachineDenylist[0].Until.Sub(t0) < 30*24*time.Hour {
		t.Fatalf("denylist = %+v, want machine 101 for 30 days", doc.MachineDenylist)
	}
	if n := h.prov.Calls("create"); n != 2 || h.prov.LastCreate().OfferID != 22 {
		t.Fatalf("creates %d last offer %d, want the retry on the other machine", n, h.prov.LastCreate().OfferID)
	}
}

func TestHostBlockLastsNinetyDays(t *testing.T) {
	if hostBlockTTL != 90*24*time.Hour {
		t.Fatalf("hostBlockTTL = %v, want 90 days", hostBlockTTL)
	}
}
