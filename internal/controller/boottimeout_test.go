package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/config"
	"github.com/savak1990/vk-llm-on-demand/internal/store"
)

func bootFacts(now time.Time, doc store.Document) Facts {
	return Facts{Now: now, Doc: doc, Cfg: config.Controller{BootTimeout: 4 * time.Minute, StartupTimeout: 15 * time.Minute}}
}

func applyBoot(t *testing.T, state State, doc store.Document, now time.Time) (State, store.Document, error) {
	t.Helper()
	next, mutate, effects := decide(state, Event{Kind: EvBootTimeout, Gen: doc.Generation}, bootFacts(now, doc))
	if effects != nil {
		t.Fatalf("effects = %v", effects)
	}
	if mutate == nil {
		return next, doc, nil
	}
	return next, doc, mutate(&doc)
}

func TestBootTimeoutDestroysAndCountsHostFault(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for _, st := range []State{Creating, Booting} {
		doc := hostDoc(5, cdiHost, st)
		doc.Instance.CreatedAt = now.Add(-5 * time.Minute)
		next, doc, err := applyBoot(t, st, doc, now)
		if err != nil || next != Destroying || doc.Instance.State != Destroying.String() || doc.Desired != store.DesiredRunning {
			t.Fatalf("%v: next=%v err=%v inst=%+v", st, next, err, doc.Instance)
		}
		if op := findOp(&doc, createOpKey(5)); op.Outcome != "boot_timeout" {
			t.Fatalf("%v: op = %+v", st, op)
		}
		if len(doc.MachineDenylist) != 1 || doc.MachineDenylist[0].MachineID != 146261 || !doc.MachineDenylist[0].Until.Equal(now.Add(24*time.Hour)) {
			t.Fatalf("%v: denylist = %+v", st, doc.MachineDenylist)
		}
		if h, _ := hostRecord(doc, cdiHost); h.Faults != 1 {
			t.Fatalf("%v: host = %+v", st, doc.HostFaults)
		}
		_, again, err := applyBoot(t, st, doc, now)
		if h, _ := hostRecord(again, cdiHost); !errors.Is(err, errStale) || h.Faults != 1 || len(again.MachineDenylist) != 1 {
			t.Fatalf("%v: repeat err=%v host=%+v", st, err, again.HostFaults)
		}
	}
}

func TestBootTimeoutWhileStoppedIsCancelled(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	doc := hostDoc(5, cdiHost, Creating)
	doc.Desired, doc.Instance.ProviderID, doc.Ops[0].Outcome = store.DesiredStopped, "", ""
	doc.Instance.CreatedAt = now.Add(-5 * time.Minute)
	next, doc, err := applyBoot(t, Creating, doc, now)
	if err != nil || next != Destroying || doc.Instance.State != Destroying.String() {
		t.Fatalf("next=%v err=%v inst=%+v", next, err, doc.Instance)
	}
	if op := findOp(&doc, createOpKey(5)); op.Outcome != "cancelled" || len(doc.MachineDenylist) != 0 || len(doc.HostFaults) != 0 {
		t.Fatalf("op %+v deny %+v faults %+v", op, doc.MachineDenylist, doc.HostFaults)
	}
}

func TestRecoveryArmsBootTimerWithGrace(t *testing.T) {
	c, _, clk, _, _ := newTestController(t)
	c.deps.Config.StartupTimeout, c.deps.Config.BootTimeout = 15*time.Minute, 4*time.Minute
	doc := hostDoc(4, cdiHost, Booting)
	doc.Instance.CreatedAt = clk.Now().Add(-10 * time.Minute)
	c.deps.Store.(interface{ Put(store.Document) }).Put(doc)
	if err := c.recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	// past due: the first poll gets a chance to see a worker that booted during the outage
	if at, ok := timerAt(c, timerBoot); c.state != Booting || !ok || !at.Equal(clk.Now().Add(2*pollInterval)) {
		t.Fatalf("state %v, timerBoot %v %v", c.state, at, ok)
	}
}

func TestBootTimeoutNoEffectOnceLinked(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for _, st := range []State{Loading, Ready, Serving, Draining} {
		doc := hostDoc(5, cdiHost, st)
		doc.Instance.CreatedAt = now.Add(-5 * time.Minute)
		if next, _, err := applyBoot(t, st, doc, now); next != st || err != nil {
			t.Fatalf("%v: next=%v err=%v", st, next, err)
		}
	}
	// a pod restart during Loading resumes at Booting with the host key already pinned
	doc := hostDoc(5, cdiHost, Booting)
	doc.Instance.CreatedAt, doc.Instance.HostKeyFingerprint = now.Add(-10*time.Minute), "SHA256:pinned"
	if _, _, err := applyBoot(t, Booting, doc, now); !errors.Is(err, errStale) {
		t.Fatalf("recovered Loading: err = %v, want errStale", err)
	}
	// not yet expired
	doc = hostDoc(5, cdiHost, Booting)
	doc.Instance.CreatedAt = now.Add(-time.Minute)
	if _, _, err := applyBoot(t, Booting, doc, now); !errors.Is(err, errStale) {
		t.Fatalf("early: err = %v, want errStale", err)
	}
}

func TestBootTimerFiresThroughTheLoop(t *testing.T) {
	c, _, clk, _, _ := newTestController(t)
	c.deps.Config.StartupTimeout, c.deps.Config.BootTimeout = 15*time.Minute, 4*time.Minute
	var doc store.Document
	putDoc(t, c, func(d *store.Document) {
		*d = carry(hostDoc(3, cdiHost, Booting), *d)
		d.Instance.CreatedAt = clk.Now()
		doc = *d
	})
	c.state, c.generation = Booting, 3
	c.syncTimers(Creating, Booting, doc)
	if _, ok := timerAt(c, timerBoot); ok {
		t.Fatal("boot timer re-armed inside Creating/Booting")
	}
	c.syncTimers(Idle, Booting, doc)
	if at, ok := timerAt(c, timerBoot); !ok || !at.Equal(clk.Now().Add(4*time.Minute)) {
		t.Fatalf("timerBoot = %v, %v", at, ok)
	}
	c.clearTimer(timerPoll)
	clk.Advance(4 * time.Minute)
	if !c.step(context.Background()) {
		t.Fatal("no timer fired")
	}
	got, _, _ := c.deps.Store.Load(context.Background())
	if c.state != Destroying || findOp(&got, createOpKey(3)).Outcome != "boot_timeout" {
		t.Fatalf("state = %v, op = %+v", c.state, findOp(&got, createOpKey(3)))
	}
	if _, ok := timerAt(c, timerBoot); ok {
		t.Fatal("timerBoot still armed in Destroying")
	}
}

func TestBackoffSkipsCancelledAndCapsAfterMachineDeny(t *testing.T) {
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	op := func(gen int, outcome string) store.Op {
		return store.Op{Key: createOpKey(int64(gen)), Outcome: outcome, FinishedAt: &at}
	}
	if got := nextCreateAllowedAt([]store.Op{op(1, "cancelled")}); !got.IsZero() {
		t.Fatalf("cancelled alone: %v, want no wait", got)
	}
	ops := []store.Op{op(1, "cancelled"), op(2, "cancelled"), op(3, "cancelled"), op(4, "deadline")}
	if got := nextCreateAllowedAt(ops); !got.Equal(at.Add(time.Minute)) {
		t.Fatalf("three cancelled + deadline: %v, want 1 min", got)
	}
	for _, o := range []string{"deadline", "host_error", "boot_timeout"} {
		ops := []store.Op{op(1, "failed_status"), op(2, "failed_status"), op(3, "failed_status"), op(4, o)}
		if got := nextCreateAllowedAt(ops); !got.Equal(at.Add(time.Minute)) {
			t.Fatalf("latest %s: %v, want 1 min", o, got)
		}
	}
	ops = []store.Op{op(1, "deadline"), op(2, "failed_status")}
	if got := nextCreateAllowedAt(ops); !got.Equal(at.Add(2 * time.Minute)) {
		t.Fatalf("failed_status after deadline: %v, want 2 min", got)
	}
}

func TestBootTimerClearedOnLinkAndSkippedOnRecovery(t *testing.T) {
	c, _, clk, _, _ := newTestController(t)
	c.deps.Config.StartupTimeout, c.deps.Config.BootTimeout = 15*time.Minute, 4*time.Minute
	doc := hostDoc(3, cdiHost, Booting)
	doc.Instance.CreatedAt = clk.Now()
	c.syncTimers(Idle, Booting, doc)
	c.syncTimers(Booting, Loading, doc)
	if _, ok := timerAt(c, timerBoot); ok {
		t.Fatal("timerBoot still armed in Loading")
	}

	r, _, rclk, _, _ := newTestController(t)
	r.deps.Config.StartupTimeout, r.deps.Config.BootTimeout = 15*time.Minute, 4*time.Minute
	loading := hostDoc(4, cdiHost, Loading)
	loading.Instance.CreatedAt, loading.Instance.HostKeyFingerprint = rclk.Now().Add(-10*time.Minute), "SHA256:pinned"
	r.deps.Store.(interface{ Put(store.Document) }).Put(loading)
	if err := r.recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := timerAt(r, timerBoot); r.state != Booting || ok {
		t.Fatalf("recovered state = %v, boot timer armed = %v", r.state, ok)
	}
}
