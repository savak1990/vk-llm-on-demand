package controller

import (
	"context"
	"testing"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/config"
	"github.com/savak1990/vk-llm-on-demand/internal/modelsize"
	"github.com/savak1990/vk-llm-on-demand/internal/offercost"
	"github.com/savak1990/vk-llm-on-demand/internal/provider"
	"github.com/savak1990/vk-llm-on-demand/internal/store"
)

const inklingBytes = 27_820_099_264

func inklingConfig(c *Controller) {
	c.deps.ModelSize = modelsize.Fixed(inklingBytes)
	c.deps.Config.MaxHourlyPriceUSD = 0.70
	c.deps.Config.Model = config.ModelConfig{MaxContext: 1 << 20, KVBytesPerTokenF16: 32768, PerSlotMiB: 160, OverheadMiB: 1536,
		Profiles: []config.Profile{
			{Slots: 4, ContextPerSlot: 262144, KVCacheType: "q8_0", Cache: "any"},
			{Slots: 2, ContextPerSlot: 262144, KVCacheType: "q8_0", Cache: "any"},
			{Slots: 4, ContextPerSlot: 131072, KVCacheType: "q8_0", Cache: "any"},
		}}
	c.deps.Config.Selection = config.SelectionConfig{VRAMMarginMiB: 2048, MaxDownload: 10 * time.Minute}
}

func rankAll(offers ...provider.Offer) []offercost.Ranked {
	return offercost.Rank(offers, offercost.Inputs{ModelBytes: inklingBytes, Horizon: 30 * time.Minute, DiskGB: 60})
}

func noCache(ranked []offercost.Ranked) cacheGather {
	return cacheGather{in: pickInput{ranked: ranked}, reason: reasonCacheDisabled}
}

func emptyCache(ranked []offercost.Ranked) cacheGather {
	return cacheGather{in: pickInput{ranked: ranked, ready: map[int64]store.CacheVolume{}, hit: map[int64]offercost.Ranked{}, seedable: map[int64]provider.VolumeOffer{}}, enabled: true}
}

func TestProfileNeeds(t *testing.T) {
	c, _, clk, _, _ := newTestController(t)
	inklingConfig(c)
	doc, _ := store.NewDocument("iid")
	doc.VramFloors = []store.VramFloor{
		{ProfileKey: "4x262144-q8_0", MinGPURAMMiB: 49141, Until: clk.Now().Add(time.Hour)},
		{ProfileKey: "2x262144-q8_0", MinGPURAMMiB: 99999, Until: clk.Now().Add(-time.Second)},
	}
	got := profileNeeds(c.deps.Config, inklingBytes, doc, clk.Now())
	if got[0].need != 49141 || got[1].need != 39140 || got[2].need != 39460 || got[0].estimate != 48164-2048 {
		t.Fatalf("needs = %+v", got)
	}
}

func TestSelectProfileFirstWithCandidate(t *testing.T) { // AC3
	c, _, clk, _, _ := newTestController(t)
	inklingConfig(c)
	doc, _ := store.NewDocument("iid")
	needs := profileNeeds(c.deps.Config, inklingBytes, doc, clk.Now())
	ranked := rankAll(
		provider.Offer{ID: 1, MachineID: 1, GPUName: "RTX 6000Ada", GPURAMMiB: 49140, Hourly: 640000, InetDownMbps: 1000},
		provider.Offer{ID: 2, MachineID: 2, GPUName: "RTX PRO 5000", GPURAMMiB: 73415, Hourly: 560000, InetDownMbps: 1000},
	)
	sel, ok := c.selectProfile(needs, ranked, noCache(ranked), doc, clk.Now())
	if !ok || sel.index != 0 || sel.choice.Offer.ID != 2 {
		t.Fatalf("got %+v ok=%v, want profile 0 on offer 2", sel, ok)
	}
	small := rankAll(provider.Offer{ID: 3, MachineID: 3, GPUName: "L40S", GPURAMMiB: 40000, Hourly: 400000, InetDownMbps: 1000})
	sel, ok = c.selectProfile(needs, small, noCache(small), doc, clk.Now())
	if !ok || sel.index != 1 || sel.tries[0].reason != "vram" {
		t.Fatalf("got %+v ok=%v, want profile 1 after profile 0 failed on vram", sel, ok)
	}
}

func TestSelectProfileCacheField(t *testing.T) { // AC4
	c, _, clk, _, _ := newTestController(t)
	inklingConfig(c)
	c.deps.Config.Model.Profiles[0].Cache = "hit"
	doc, _ := store.NewDocument("iid")
	needs := profileNeeds(c.deps.Config, inklingBytes, doc, clk.Now())
	ranked := rankAll(provider.Offer{ID: 1, MachineID: 1, GPUName: "RTX 6000Ada", GPURAMMiB: 49140, Hourly: 640000, InetDownMbps: 1000})
	g := emptyCache(ranked)
	sel, ok := c.selectProfile(needs, ranked, g, doc, clk.Now())
	if !ok || sel.index != 1 || sel.tries[0].reason != "cache" {
		t.Fatalf("no cached machine: got %+v ok=%v, want profile 1", sel, ok)
	}
	g.in.ready[1] = store.CacheVolume{VolumeID: 7, MachineID: 1, State: "ready"}
	sel, ok = c.selectProfile(needs, ranked, g, doc, clk.Now())
	if !ok || sel.index != 0 || sel.plan.mode != "hit" {
		t.Fatalf("cached machine: got %+v ok=%v, want profile 0 as a hit", sel, ok)
	}
}

func TestSelectProfileDownloadLimit(t *testing.T) { // AC5
	c, _, clk, _, _ := newTestController(t)
	inklingConfig(c)
	c.deps.Config.Model.Profiles = c.deps.Config.Model.Profiles[:1]
	doc, _ := store.NewDocument("iid")
	needs := profileNeeds(c.deps.Config, inklingBytes, doc, clk.Now())
	// 27.82e9 bytes * 8 / 337e6 bit/s = 661 s, about 11 min
	ranked := rankAll(provider.Offer{ID: 1, MachineID: 1, GPUName: "RTX 6000Ada", GPURAMMiB: 49140, Hourly: 640000, InetDownMbps: 337})
	g := emptyCache(ranked)
	if sel, ok := c.selectProfile(needs, ranked, g, doc, clk.Now()); ok || sel.tries[0].reason != "download" {
		t.Fatalf("slow host: got %+v ok=%v, want no choice for reason download", sel, ok)
	}
	g.in.ready[1] = store.CacheVolume{VolumeID: 7, MachineID: 1, State: "ready"}
	if sel, ok := c.selectProfile(needs, ranked, g, doc, clk.Now()); !ok || sel.plan.mode != "hit" {
		t.Fatalf("slow host with cache hit: got %+v ok=%v, want a hit", sel, ok)
	}
}

func TestSelectProfileSkipsDeniedPair(t *testing.T) {
	c, _, clk, _, _ := newTestController(t)
	inklingConfig(c)
	doc, _ := store.NewDocument("iid")
	doc.PairDenylist = []store.PairDeny{{ProfileKey: "4x262144-q8_0", GPUName: "RTX 6000Ada", GPURAMMiB: 49140, Until: clk.Now().Add(time.Hour)}}
	needs := profileNeeds(c.deps.Config, inklingBytes, doc, clk.Now())
	ranked := rankAll(provider.Offer{ID: 1, MachineID: 1, GPUName: "RTX 6000Ada", GPURAMMiB: 49140, Hourly: 640000, InetDownMbps: 1000})
	sel, ok := c.selectProfile(needs, ranked, noCache(ranked), doc, clk.Now())
	if !ok || sel.index != 1 || sel.tries[0].reason != "denied" {
		t.Fatalf("got %+v ok=%v, want profile 1 after a denied pair", sel, ok)
	}
}

func TestDispatchSearchOneSearchPerNeed(t *testing.T) {
	c, prov, _, _, _ := newTestController(t)
	inklingConfig(c)
	prov.SetOffers(provider.Offer{ID: 2, MachineID: 2, GPUName: "RTX PRO 5000", GPURAMMiB: 73415, Hourly: 560000})
	dispatchSearch(context.Background(), c, effSearch{filter: provider.OfferFilter{MaxHourly: 700000, MaxDownloadPerGB: 100000, MaxStoragePerGBMonth: 1000000}})
	ev, ok := recvEvent(t, c)
	if !ok || ev.Kind != EvOfferChosen || ev.Profile.Key() != "4x262144-q8_0" || ev.Profile.GPURAMMiB != 73415 || ev.Filter.MinGPURAMMiB != 48164 {
		t.Fatalf("event = %+v ok=%v", ev, ok)
	}
	if n := prov.Calls("search"); n != 3 {
		t.Fatalf("searches = %d, want 3 (three distinct needs)", n)
	}
}
