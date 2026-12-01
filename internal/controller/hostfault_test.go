package controller

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/config"
	"github.com/savak1990/vk-llm-on-demand/internal/provider"
	"github.com/savak1990/vk-llm-on-demand/internal/store"
)

const (
	cdiHost   = int64(388199)
	daemonErr = "Error response from daemon: failed to create task for container: failed to create shim task: " +
		"OCI runtime create failed: runc create failed: unable to start container process: error during container init: " +
		"failed to inject CDI devices: unresolvable CDI devices nvidia.com/gpu=1"
	pullErr = "Error response from daemon: pull access denied for example/worker, repository does not exist"
)

func hostDoc(gen, host int64, state State) store.Document {
	d, _ := store.NewDocument("iid")
	d.Generation, d.Desired = gen, store.DesiredRunning
	p := store.Profile{Slots: 1, ContextPerSlot: 4096, KVCacheType: "f16", GPURAMMiB: 49140}
	d.Instance = &store.Instance{State: state.String(), ProviderID: "77", Profile: &p,
		Offer: store.Offer{MachineID: 146261, HostID: host, GPU: "RTX 6000Ada", GPURAMMiB: 49140}}
	d.Ops = []store.Op{{Key: createOpKey(gen), Outcome: "created"}}
	return d
}

// carry moves the host records and the cache of one generation's document into the next one.
func carry(next, prev store.Document) store.Document {
	next.HostFaults, next.Cache = prev.HostFaults, prev.Cache
	return next
}

func hostRecord(d store.Document, host int64) (store.HostFault, bool) {
	i := slices.IndexFunc(d.HostFaults, func(h store.HostFault) bool { return h.HostID == host })
	if i < 0 {
		return store.HostFault{}, false
	}
	return d.HostFaults[i], true
}

func TestHostErrorFailsFast(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		state  State
		status provider.InstanceStatus
	}{
		{Booting, provider.StatusOther},
		{Booting, provider.StatusRunning},
		{Booting, provider.StatusExited},
		{Creating, provider.StatusOther},
	} {
		ev := Event{Kind: EvProviderObserved, Gen: 5, Status: tc.status, SSHHost: "h", SSHPort: 22, StatusMsg: daemonErr}
		next, doc, err := applyEvent(t, tc.state, ev, hostDoc(5, cdiHost, tc.state), now)
		if err != nil || next != Destroying || doc.Instance.State != Destroying.String() || doc.Desired != store.DesiredRunning {
			t.Fatalf("%v/%v: next=%v err=%v doc=%+v", tc.state, tc.status, next, err, doc.Instance)
		}
		if op := findOp(&doc, createOpKey(5)); op == nil || op.Outcome != "host_error" {
			t.Fatalf("%v/%v: op = %+v", tc.state, tc.status, op)
		}
		if len(doc.MachineDenylist) != 1 || doc.MachineDenylist[0].MachineID != 146261 || !doc.MachineDenylist[0].Until.Equal(now.Add(30*24*time.Hour)) {
			t.Fatalf("%v/%v: denylist = %+v", tc.state, tc.status, doc.MachineDenylist)
		}
		if h, ok := hostRecord(doc, cdiHost); !ok || h.Faults != 1 || !h.BlockedUntil.IsZero() {
			t.Fatalf("%v/%v: host record = %+v", tc.state, tc.status, doc.HostFaults)
		}
		// a second observation of the same generation must not count again
		_, again, err := applyEvent(t, tc.state, ev, doc, now)
		if h, _ := hostRecord(again, cdiHost); !errors.Is(err, errStale) || h.Faults != 1 || len(again.MachineDenylist) != 1 {
			t.Fatalf("%v/%v: repeat err=%v host=%+v", tc.state, tc.status, err, again.HostFaults)
		}
	}
	for _, msg := range []string{"Pulling image", pullErr} {
		plain := Event{Kind: EvProviderObserved, Gen: 5, Status: provider.StatusOther, StatusMsg: msg}
		if next, doc, err := applyEvent(t, Booting, plain, hostDoc(5, cdiHost, Booting), now); err != nil || next != Booting || len(doc.HostFaults) != 0 {
			t.Fatalf("%q: next=%v err=%v faults=%+v", msg, next, err, doc.HostFaults)
		}
	}
	// after Ready a stale message changes nothing
	for _, st := range []State{Loading, Ready, Serving} {
		ev := Event{Kind: EvProviderObserved, Gen: 5, Status: provider.StatusRunning, SSHHost: "h", SSHPort: 22, StatusMsg: daemonErr}
		if next, mutate, effects := decide(st, ev, Facts{Now: now, Doc: hostDoc(5, cdiHost, st)}); next != st || mutate != nil || effects != nil {
			t.Fatalf("%v: next=%v mutate=%v effects=%v", st, next, mutate != nil, effects)
		}
	}
}

// A stale OCI-runtime status_msg on a stopped bid instance is an outbid, not a host fault.
func TestOutbidWithDaemonErrorIsNotAHostFault(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	ev := Event{Kind: EvProviderObserved, Gen: 5, Status: provider.StatusOutbid, StatusMsg: daemonErr}
	next, doc, err := applyEvent(t, Booting, ev, hostDoc(5, cdiHost, Booting), now)
	if err != nil || next != Destroying {
		t.Fatalf("next=%v err=%v", next, err)
	}
	if op := findOp(&doc, createOpKey(5)); op == nil || op.Outcome != "outbid" {
		t.Fatalf("op = %+v, want outbid", op)
	}
	if len(doc.HostFaults) != 0 {
		t.Fatalf("host faults = %+v, want none", doc.HostFaults)
	}
}

func refusedEvent(gen int64) Event {
	return Event{Kind: EvCreateFailed, Gen: gen, Class: provider.Terminal, Err: &provider.Error{Op: "create", Class: provider.Terminal, Status: 400, Err: errors.New("no_such_ask")}}
}

func TestHostFaultOutcomes(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		state  State
		ev     Event
		faults int
	}{
		{"deadline", Booting, Event{Kind: EvDeadlineExpired, Gen: 5}, 1},
		{"failed_status", Booting, Event{Kind: EvProviderObserved, Gen: 5, Status: provider.StatusExited}, 1},
		{"refused", Creating, refusedEvent(5), 0},
		{"server_failed", Loading, Event{Kind: EvServerFailed, Gen: 5, LoadLog: []string{"unknown model architecture"}}, 1},
		{"host_error", Booting, Event{Kind: EvProviderObserved, Gen: 5, StatusMsg: daemonErr}, 1},
		{"server_oom", Loading, Event{Kind: EvServerFailed, Gen: 5, LoadLog: oomLog}, 0},
		{"cancelled", Booting, Event{Kind: EvStop}, 0},
	} {
		doc := hostDoc(5, cdiHost, tc.state)
		if tc.state == Creating {
			doc.Instance.ProviderID, doc.Ops[0].Outcome = "", ""
		}
		_, doc, err := applyEvent(t, tc.state, tc.ev, doc, now)
		if op := findOp(&doc, createOpKey(5)); err != nil || op.Outcome != tc.name {
			t.Fatalf("%s: err=%v op=%+v", tc.name, err, op)
		}
		if h, _ := hostRecord(doc, cdiHost); h.Faults != tc.faults {
			t.Fatalf("%s: faults = %d, want %d", tc.name, h.Faults, tc.faults)
		}
	}
	// an offer with no host id records nothing
	_, doc, _ := applyEvent(t, Booting, Event{Kind: EvDeadlineExpired, Gen: 5}, hostDoc(5, 0, Booting), now)
	if len(doc.HostFaults) != 0 {
		t.Fatalf("host 0 recorded: %+v", doc.HostFaults)
	}
}

func TestHostBlockedAfterThreeFaults(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	doc := hostDoc(1, cdiHost, Booting)
	doc.Cache = &store.CacheState{Volumes: []store.CacheVolume{
		{Label: "old", MachineID: 157380, HostID: cdiHost, VolumeID: 9, State: store.CacheReady, ModelURL: "u", SHA256: "s"},
		{Label: "other", MachineID: 3, HostID: 5, VolumeID: 8, State: store.CacheReady, ModelURL: "u", SHA256: "s"},
	}}
	_, doc, _ = applyEvent(t, Booting, Event{Kind: EvDeadlineExpired, Gen: 1}, doc, now)
	_, doc, _ = applyEvent(t, Booting, Event{Kind: EvProviderObserved, Gen: 2, Status: provider.StatusExited}, carry(hostDoc(2, cdiHost, Booting), doc), now)
	if h, _ := hostRecord(doc, cdiHost); h.Faults != 2 || !h.BlockedUntil.IsZero() || len(blockedHosts(doc, now)) != 0 {
		t.Fatalf("after two faults: %+v", doc.HostFaults)
	}
	third := carry(hostDoc(3, cdiHost, Booting), doc)
	third.Cache.Volumes = append(third.Cache.Volumes, store.CacheVolume{Label: "seed", MachineID: 146261, HostID: cdiHost, State: store.CacheSeeding, InUseGen: 3, ModelURL: "u", SHA256: "s"})
	_, doc, _ = applyEvent(t, Booting, Event{Kind: EvProviderObserved, Gen: 3, StatusMsg: daemonErr}, third, now)
	if h, _ := hostRecord(doc, cdiHost); h.Faults != 3 || !h.BlockedUntil.Equal(now.Add(90*24*time.Hour)) {
		t.Fatalf("after three faults: %+v", doc.HostFaults)
	}
	if got := searchFilter(Facts{Now: now, Doc: doc}).ExcludeHostIDs; !slices.Equal(got, []int64{cdiHost}) {
		t.Fatalf("ExcludeHostIDs = %v", got)
	}
	for _, v := range doc.Cache.Volumes {
		want := v.HostID == cdiHost
		if (v.State == store.CacheDeleting) != want || (want && v.DeleteReason != "host_blocked") {
			t.Fatalf("volume %s: state %s reason %q", v.Label, v.State, v.DeleteReason)
		}
	}
	// the volume the failed instance used is freed at destroy, so the sweep can delete it
	_, gone, _ := decide(Destroying, Event{Kind: EvGone, Gen: 3}, Facts{Now: now, Doc: doc})
	if err := withCache(gone, now, 72*time.Hour)(&doc); err != nil {
		t.Fatal(err)
	}
	if v := doc.Cache.Volumes[2]; v.InUseGen != 0 || v.State != store.CacheDeleting || v.DeleteReason != "host_blocked" {
		t.Fatalf("seed volume after destroy = %+v", v)
	}

	// a Ready on the host clears the block and the count, and later faults no longer count
	loading := carry(hostDoc(4, cdiHost, Loading), doc)
	_, doc, err := applyEvent(t, Loading, Event{Kind: EvHealthOK, Gen: 4}, loading, now)
	if h, _ := hostRecord(doc, cdiHost); err != nil || !h.Ready || h.Faults != 0 || !h.BlockedUntil.IsZero() || len(blockedHosts(doc, now)) != 0 {
		t.Fatalf("after ready: err=%v %+v", err, doc.HostFaults)
	}
	_, doc, _ = applyEvent(t, Booting, Event{Kind: EvDeadlineExpired, Gen: 5}, carry(hostDoc(5, cdiHost, Booting), doc), now)
	if h, _ := hostRecord(doc, cdiHost); h.Faults != 0 {
		t.Fatalf("fault after ready counted: %+v", h)
	}
}

func TestHostExpiredBlockReblocksOnOneFault(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	doc := hostDoc(8, cdiHost, Booting)
	doc.HostFaults = []store.HostFault{{HostID: cdiHost, Faults: 3, BlockedUntil: now.Add(-time.Hour)}}
	if len(blockedHosts(doc, now)) != 0 {
		t.Fatal("an expired block is still live")
	}
	_, doc, _ = applyEvent(t, Booting, Event{Kind: EvDeadlineExpired, Gen: 8}, doc, now)
	if h, _ := hostRecord(doc, cdiHost); !h.BlockedUntil.Equal(now.Add(90 * 24 * time.Hour)) {
		t.Fatalf("after one fault past an expired block: %+v", h)
	}
}

func TestUsableReadySkipsBlockedHost(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	d, _ := store.NewDocument("iid")
	d.Cache = &store.CacheState{Volumes: []store.CacheVolume{
		{Label: "a", MachineID: 1, HostID: cdiHost, VolumeID: 9, State: store.CacheReady, ModelURL: "u", SHA256: "s"},
		{Label: "b", MachineID: 2, HostID: 5, VolumeID: 8, State: store.CacheReady, ModelURL: "u", SHA256: "s"},
	}}
	d.HostFaults = []store.HostFault{{HostID: cdiHost, Faults: 3, BlockedUntil: now.Add(time.Hour)}}
	if got := usableReady(d, "u", "s", now); len(got) != 1 || got[2].Label != "b" {
		t.Fatalf("usableReady = %+v, want only machine 2", got)
	}
	if got := usableReady(d, "u", "s", now.Add(2*time.Hour)); len(got) != 2 {
		t.Fatalf("usableReady after the block = %+v, want both", got)
	}
}

func TestSeedRecordsHostID(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	doc, _ := store.NewDocument("iid")
	doc.Desired = store.DesiredRunning
	f := Facts{Now: now, Doc: doc}
	f.Cfg.Cache.MaxCaches = 1
	ev := Event{Kind: EvOfferChosen, Offer: provider.Offer{ID: 1, MachineID: 146261, HostID: cdiHost}, CachePlan: cachePlan{mode: "seed", volumeOfferID: 4, sizeGB: 34}}
	_, mutate, _ := decide(Searching, ev, f)
	if err := mutate(&doc); err != nil {
		t.Fatal(err)
	}
	if doc.Instance.Offer.HostID != cdiHost || len(doc.Cache.Volumes) != 1 || doc.Cache.Volumes[0].HostID != cdiHost {
		t.Fatalf("offer %+v volumes %+v", doc.Instance.Offer, doc.Cache.Volumes)
	}
}

func TestDispatchSearchExcludesBlockedHost(t *testing.T) {
	c, prov, clk, _, _ := newTestController(t)
	logs := captureLog(c)
	putDoc(t, c, func(d *store.Document) {
		d.HostFaults = []store.HostFault{{HostID: cdiHost, Faults: 3, BlockedUntil: clk.Now().Add(time.Hour)}}
	})
	prov.SetOffers(
		provider.Offer{ID: 1, MachineID: 157380, HostID: cdiHost, Hourly: 300000},
		provider.Offer{ID: 2, MachineID: 42, HostID: 5, Hourly: 600000},
	)
	dispatchSearch(context.Background(), c, effSearch{filter: provider.OfferFilter{MaxHourly: 800000}})
	ev, ok := recvEvent(t, c)
	if !ok || ev.Kind != EvOfferChosen || ev.Offer.ID != 2 || !slices.Equal(ev.Filter.ExcludeHostIDs, []int64{cdiHost}) {
		t.Fatalf("event = %+v, ok=%v", ev, ok)
	}
	if got := logs.lines("offer_choice"); len(got) != 1 || !strings.Contains(got[0], "chosen.host_id=5 ") {
		t.Fatalf("offer_choice = %q", got)
	}
}

func TestHostErrorOutcome(t *testing.T) {
	ev := Event{Kind: EvProviderObserved, Gen: 3, Status: provider.StatusExited, StatusMsg: daemonErr}
	if got, ok := provisionOutcome(Booting, Destroying, ev); !ok || got != "host_error" {
		t.Fatalf("provisionOutcome = %q %v", got, ok)
	}
	if got, ok := shutdownReason(Booting, Destroying, ev, 0, store.Document{}, config.Controller{}, time.Time{}); !ok || got != "failure" {
		t.Fatalf("shutdownReason = %q %v", got, ok)
	}
}

func TestDispatchGetCarriesStatusMsg(t *testing.T) {
	c, prov, _, _, _ := newTestController(t)
	prov.AddInstance(provider.Instance{ID: 9, Label: "vkllm:iid:1", Status: provider.StatusOther, StatusMsg: daemonErr})
	dispatchGet(context.Background(), c, effGet{id: 9, gen: 1})
	if ev, ok := recvEvent(t, c); !ok || ev.Kind != EvProviderObserved || ev.StatusMsg != daemonErr {
		t.Fatalf("event = %+v, ok=%v", ev, ok)
	}
}

func TestSlowHostCountSurvivesReadyAndBlocksAtThree(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	const host = int64(134600)
	var prev store.Document
	for gen := int64(1); gen <= 3; gen++ {
		d := carry(hostDoc(gen, host, Loading), prev)
		finishOp(&d, createOpKey(gen), "ready", now)
		recordSlowHost(&d, now)
		prev = d
	}
	h, ok := hostRecord(prev, host)
	if !ok || h.SlowInRow != 3 || !h.BlockedUntil.Equal(now.Add(hostBlockTTL)) {
		t.Fatalf("host = %+v", h)
	}
}

func TestResetSlowHost(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	const host = int64(134600)
	d := hostDoc(1, host, Ready)
	recordSlowHost(&d, now)
	recordSlowHost(&d, now)
	if !resetSlowHost(&d) {
		t.Fatal("reset = false, want true")
	}
	if h, _ := hostRecord(d, host); h.SlowInRow != 0 || !h.BlockedUntil.IsZero() {
		t.Fatalf("host = %+v", h)
	}
	if resetSlowHost(&d) {
		t.Fatal("second reset = true, want false")
	}
}

func TestHostBlockLogsWarn(t *testing.T) {
	c, _, _, _, _ := newTestController(t)
	logs := captureLog(c)
	putDoc(t, c, func(d *store.Document) {
		*d = carry(hostDoc(3, cdiHost, Booting), *d)
		d.HostFaults = []store.HostFault{{HostID: cdiHost, Faults: 2}}
	})
	c.state, c.generation = Booting, 3
	if err := c.processEvent(context.Background(), Event{Kind: EvProviderObserved, Gen: 3, StatusMsg: daemonErr}); err != nil {
		t.Fatal(err)
	}
	got := logs.lines("\"controller: host blocked\"")
	if len(got) != 1 || !strings.Contains(got[0], "host_id=388199") || !strings.Contains(got[0], "faults=3") {
		t.Fatalf("host blocked lines = %q", got)
	}
	if c.state != Destroying {
		t.Fatalf("state = %v", c.state)
	}
}
