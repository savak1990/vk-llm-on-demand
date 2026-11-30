package provider

import "testing"

func TestRepriceAndCap(t *testing.T) { // AC3
	in := []Offer{
		{ID: 1, MinBid: 400000, DphBase: 400000, Hourly: 440000, DiskSpaceGB: 100},
		{ID: 2, MinBid: 650000, DphBase: 650000, Hourly: 690000, DiskSpaceGB: 100},
		{ID: 3, MinBid: 0, DphBase: 300000, Hourly: 340000, DiskSpaceGB: 100},
	}
	got := Filter(Reprice(in, 10), OfferFilter{MaxHourly: 700000, MaxDownloadPerGB: 100000, MaxStoragePerGBMonth: 1000000})
	if len(got) != 1 {
		t.Fatalf("got %+v, want only offer 1", got)
	}
	o := got[0]
	if o.ID != 1 || o.BidPrice != 440000 || o.DphBase != 440000 || o.Hourly != 480000 {
		t.Fatalf("offer = %+v, want bid 0.44, base 0.44, hourly 0.48", o)
	}
}

func TestRepriceRoundsUpToCent(t *testing.T) {
	got := Reprice([]Offer{{MinBid: 650000, DphBase: 650000, Hourly: 690000}}, 10)
	if got[0].BidPrice != 720000 || got[0].Hourly != 760000 {
		t.Fatalf("offer = %+v, want bid 0.72 (0.715 rounded up) and hourly 0.76", got[0])
	}
	got = Reprice([]Offer{{MinBid: 400000, DphBase: 400000, Hourly: 440000}}, 0)
	if got[0].BidPrice != 400000 {
		t.Fatalf("margin 0: bid = %d, want exactly min_bid", got[0].BidPrice)
	}
}
