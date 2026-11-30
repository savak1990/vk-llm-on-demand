package controller

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/provider"
	"github.com/savak1990/vk-llm-on-demand/internal/store"
)

var oomLog = []string{"ggml_backend_cuda_buffer_type_alloc_buffer: allocating 9000.00 MiB on device 0: cudaMalloc failed: out of memory"}

func loadingDoc(gen int64, gpu string, ram int) store.Document {
	d, _ := store.NewDocument("iid")
	d.Generation = gen
	d.Desired = store.DesiredRunning
	p := store.Profile{Slots: 4, ContextPerSlot: 262144, KVCacheType: "q8_0", NeedMiB: 48164, GPURAMMiB: ram}
	d.Instance = &store.Instance{State: Loading.String(), Profile: &p, Offer: store.Offer{GPU: gpu, GPURAMMiB: ram}}
	d.Ops = []store.Op{{Key: createOpKey(gen), Outcome: "created"}}
	return d
}

func applyEvent(t *testing.T, state State, ev Event, doc store.Document, now time.Time) (State, store.Document, error) {
	t.Helper()
	next, mutate, _ := decide(state, ev, Facts{Now: now, Doc: doc})
	if mutate == nil {
		return next, doc, nil
	}
	err := mutate(&doc)
	return next, doc, err
}

func TestServerFailedOOMRaisesFloor(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	doc := loadingDoc(5, "RTX PRO 5000", 48935)
	next, doc, err := applyEvent(t, Loading, Event{Kind: EvServerFailed, Gen: 5, LoadLog: oomLog}, doc, now)
	if err != nil || next != Destroying {
		t.Fatalf("next=%v err=%v", next, err)
	}
	if len(doc.VramFloors) != 1 || doc.VramFloors[0].MinGPURAMMiB != 48936 || doc.ServerFailedInRow != 0 || doc.Desired != store.DesiredRunning {
		t.Fatalf("doc after OOM = floors %+v failed %d desired %s", doc.VramFloors, doc.ServerFailedInRow, doc.Desired)
	}
	if op := findOp(&doc, createOpKey(5)); op == nil || op.Outcome != "server_oom" {
		t.Fatalf("op = %+v", op)
	}
	// a second read of the same failure must not count again
	_, again, err := applyEvent(t, Loading, Event{Kind: EvServerFailed, Gen: 5, LoadLog: oomLog}, doc, now)
	if !errors.Is(err, errStale) || len(again.VramFloors) != 1 {
		t.Fatalf("duplicate event: err %v floors %+v", err, again.VramFloors)
	}
	// the next OOM on the RTX 6000Ada raises the floor again
	doc2 := loadingDoc(6, "RTX 6000Ada", 49140)
	doc2.VramFloors = doc.VramFloors
	_, doc2, _ = applyEvent(t, Loading, Event{Kind: EvServerFailed, Gen: 6, LoadLog: oomLog}, doc2, now)
	if len(doc2.VramFloors) != 1 || doc2.VramFloors[0].MinGPURAMMiB != 49141 {
		t.Fatalf("floors after second OOM = %+v", doc2.VramFloors)
	}
}

func TestServerFailedTwiceStops(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	doc := loadingDoc(5, "RTX 6000Ada", 49140)
	_, doc, _ = applyEvent(t, Loading, Event{Kind: EvServerFailed, Gen: 5, LoadLog: []string{"unknown model architecture"}}, doc, now)
	if doc.ServerFailedInRow != 1 || len(doc.PairDenylist) != 1 || doc.PairDenylist[0].GPURAMMiB != 49140 || doc.Desired != store.DesiredRunning {
		t.Fatalf("after one failure: %+v", doc)
	}
	_, dup, err := applyEvent(t, Loading, Event{Kind: EvServerFailed, Gen: 5}, doc, now)
	if !errors.Is(err, errStale) || dup.ServerFailedInRow != 1 {
		t.Fatalf("duplicate event: err %v failed %d", err, dup.ServerFailedInRow)
	}
	doc2 := loadingDoc(6, "RTX PRO 5000", 48935)
	doc2.ServerFailedInRow, doc2.PairDenylist = doc.ServerFailedInRow, doc.PairDenylist
	_, doc2, _ = applyEvent(t, Loading, Event{Kind: EvServerFailed, Gen: 6}, doc2, now)
	if doc2.ServerFailedInRow != 2 || doc2.Desired != store.DesiredStopped {
		t.Fatalf("after two failures: failed %d desired %s", doc2.ServerFailedInRow, doc2.Desired)
	}
}

func TestOOMFloorMovesTheChoice(t *testing.T) {
	c, _, clk, _, _ := newTestController(t)
	inklingConfig(c)
	ranked := rankAll(
		provider.Offer{ID: 1, MachineID: 1, GPUName: "RTX 6000Ada", GPURAMMiB: 49140, Hourly: 640000, InetDownMbps: 1000},
		provider.Offer{ID: 2, MachineID: 2, GPUName: "RTX PRO 5000", GPURAMMiB: 48935, Hourly: 620000, InetDownMbps: 1000},
	)
	doc, _ := store.NewDocument("iid")
	for _, want := range []struct {
		floor, index int
		offer        int64
	}{{0, 0, 2}, {48936, 0, 1}, {49141, 1, 2}} {
		doc.VramFloors = nil
		if want.floor > 0 {
			doc.VramFloors = []store.VramFloor{{ProfileKey: "4x262144-q8_0", MinGPURAMMiB: want.floor, Until: clk.Now().Add(time.Hour)}}
		}
		sel, ok := c.selectProfile(profileNeeds(c.deps.Config, inklingBytes, doc, clk.Now()), ranked, noCache(ranked), doc, clk.Now())
		if !ok || sel.index != want.index || sel.choice.Offer.ID != want.offer {
			t.Fatalf("floor %d: got profile %d offer %d, want %d on %d", want.floor, sel.index, sel.choice.Offer.ID, want.index, want.offer)
		}
	}
}

func TestDemandStartRefusedAfterWorkerFailures(t *testing.T) {
	c, _, clk, _, _ := newTestController(t)
	doc, _ := store.NewDocument("iid")
	doc.ServerFailedInRow = maxServerFailures
	if r := c.gateReason(Idle, Event{Kind: EvStart, Origin: originDemand}, doc, clk.Now()); r != "worker_failed" {
		t.Fatalf("demand start reason = %q, want worker_failed", r)
	}
	if r := c.gateReason(Idle, Event{Kind: EvStart, Origin: originExplicit}, doc, clk.Now()); r == "worker_failed" {
		t.Fatal("an explicit start must not be refused for worker_failed")
	}
}

func TestPrewarmStartRefusedAfterWorkerFailures(t *testing.T) {
	c, _, clk, _, _ := newTestController(t)
	doc, _ := store.NewDocument("iid")
	doc.ServerFailedInRow = maxServerFailures
	if r := c.gateReason(Idle, Event{Kind: EvStart, Origin: originPrewarm}, doc, clk.Now()); r != "worker_failed" {
		t.Fatalf("prewarm start reason = %q, want worker_failed", r)
	}
}

func TestServerFailedInRowResets(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		state State
		ev    Event
		want  int
	}{
		{"ready", Loading, Event{Kind: EvHealthOK, Gen: 5}, 0},
		{"explicit start at idle", Idle, Event{Kind: EvStart}, 0},
		{"demand start at idle", Idle, Event{Kind: EvStart, Origin: originDemand}, 1},
		{"explicit start while destroying", Destroying, Event{Kind: EvStart}, 0},
		{"demand start while destroying", Destroying, Event{Kind: EvStart, Origin: originDemand}, 1},
	} {
		doc := loadingDoc(5, "RTX 6000Ada", 49140)
		doc.Instance.State = tc.state.String()
		if tc.state == Idle {
			doc.Instance, doc.Desired = nil, store.DesiredStopped
		}
		doc.ServerFailedInRow = 1
		_, doc, err := applyEvent(t, tc.state, tc.ev, doc, now)
		if err != nil || doc.ServerFailedInRow != tc.want {
			t.Errorf("%s: failed %d err %v, want %d", tc.name, doc.ServerFailedInRow, err, tc.want)
		}
	}
}

func TestTerminalAfterSpawnCountsAsServerFailure(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	ev := Event{Kind: EvProviderObserved, Gen: 5, Status: provider.StatusExited}
	for _, tc := range []struct {
		stages  []string
		loadLog []string
		outcome string
		failed  int
		floors  int
	}{
		{[]string{"server_spawn"}, nil, "server_failed", 1, 0},
		{[]string{"server_spawn"}, oomLog, "server_oom", 0, 1},
		{[]string{"server_spawn", "server_healthy"}, nil, "failed_status", 0, 0},
		{nil, nil, "failed_status", 0, 0},
	} {
		doc := loadingDoc(5, "RTX 6000Ada", 49140)
		next, mutate, _ := decide(Loading, ev, Facts{Now: now, Doc: doc, WorkerStages: tc.stages, WorkerLoadLog: tc.loadLog})
		if next != Destroying || mutate(&doc) != nil {
			t.Fatalf("stages %v: next %v", tc.stages, next)
		}
		if op := findOp(&doc, createOpKey(5)); op.Outcome != tc.outcome || doc.ServerFailedInRow != tc.failed || len(doc.VramFloors) != tc.floors {
			t.Errorf("stages %v: outcome %q failed %d floors %d, want %q %d %d", tc.stages, op.Outcome, doc.ServerFailedInRow, len(doc.VramFloors), tc.outcome, tc.failed, tc.floors)
		}
	}
}

func TestSecondServerFailureSurfacesWorkerFailed(t *testing.T) {
	c, _, _, _, _ := newTestController(t)
	c.state, c.generation = Loading, 5
	ctx := context.Background()
	doc := loadingDoc(5, "RTX 6000Ada", 49140)
	doc.ServerFailedInRow = 1
	c.deps.Store.(interface{ Put(store.Document) }).Put(doc)

	if err := c.processEvent(ctx, Event{Kind: EvServerFailed, Gen: 5, LoadLog: []string{"a", "b", "c", "d", "e", "unknown model architecture"}}); err != nil {
		t.Fatalf("processEvent: %v", err)
	}
	s := c.Status()
	if s.Unavailable != "worker_failed" || c.getLastError() != "worker_failed: b | c | d | e | unknown model architecture" || s.Public != "FAILED" {
		t.Fatalf("unavailable %q lastError %q public %q", s.Unavailable, c.getLastError(), s.Public)
	}
}

func TestTerminalPathFallsBackToProgressLoadLog(t *testing.T) {
	c, _, _, _, _ := newTestController(t)
	c.state, c.generation = Loading, 5
	var buf bytes.Buffer
	c.deps.Log = slog.New(slog.NewTextHandler(&buf, nil))
	ctx := context.Background()
	doc := loadingDoc(5, "RTX 6000Ada", 49140)
	doc.ServerFailedInRow = 1
	c.deps.Store.(interface{ Put(store.Document) }).Put(doc)
	c.progress = DownloadProgress{Stages: []string{"server_spawn"}, LoadLog: []string{"a", "b", "c", "d", "e", "unknown model architecture"}}
	c.progressGen = 5

	if err := c.processEvent(ctx, Event{Kind: EvProviderObserved, Gen: 5, Status: provider.StatusExited}); err != nil {
		t.Fatalf("processEvent: %v", err)
	}
	s := c.Status()
	if s.Unavailable != "worker_failed" || c.getLastError() != "worker_failed: b | c | d | e | unknown model architecture" {
		t.Fatalf("unavailable %q lastError %q", s.Unavailable, c.getLastError())
	}
	if !strings.Contains(buf.String(), "llama-server failed before ready") {
		t.Fatalf("log = %q, want the server-failure warning on the terminal path too", buf.String())
	}
}

func TestReadProgressPostsServerFailed(t *testing.T) {
	c, _, _, _, w := newTestController(t)
	w.progress = DownloadProgress{Stages: []string{"server_spawn", "fail_server"}, LoadLog: oomLog}
	c.conn = tunnelConnForTest(func() error { return nil })
	c.readProgress(context.Background(), 3)
	ev, ok := recvEvent(t, c)
	if !ok || ev.Kind != EvServerFailed || ev.Gen != 3 || len(ev.LoadLog) != 1 {
		t.Fatalf("event = %+v, %v", ev, ok)
	}
}
