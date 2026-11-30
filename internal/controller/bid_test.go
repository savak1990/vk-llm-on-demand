package controller

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/provider"
)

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
