package controller

import (
	"context"
	"testing"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/store"
)

var slowNow = time.Date(2026, 11, 30, 14, 0, 0, 0, time.UTC)

func slowDoc(gen int64, state State) store.Document {
	d := hostDoc(gen, 134600, state)
	d.Instance.Offer.MachineID = 157018
	ready := slowNow.Add(-5 * time.Minute)
	d.Instance.ReadyAt = &ready
	d.Ops = []store.Op{{Key: createOpKey(gen), Outcome: "ready"}}
	return d
}

func slowFacts(doc store.Document, inFlight int) Facts {
	f := Facts{Now: slowNow, Doc: doc, InFlight: inFlight}
	f.Cfg.Model.MinDecodeTokensPerSecond = 20
	return f
}

func TestSlowVerdictDenylistsWithoutStopping(t *testing.T) {
	for _, st := range []State{Ready, Serving} {
		doc := slowDoc(5, st)
		next, mutate, effects := decide(st, Event{Kind: EvSlowHost, Gen: 5, TokensPerSecond: 8}, slowFacts(doc, 1))
		if next != st || mutate == nil || effects != nil {
			t.Fatalf("%v: next=%v mutate=%v", st, next, mutate != nil)
		}
		if err := mutate(&doc); err != nil {
			t.Fatalf("%v: mutate: %v", st, err)
		}
		v := doc.Instance.SlowHost
		if v == nil || v.TokensPerSecond != 8 || v.Floor != 20 || !v.At.Equal(slowNow) {
			t.Fatalf("%v: verdict = %+v", st, v)
		}
		if len(doc.MachineDenylist) != 1 || doc.MachineDenylist[0].MachineID != 157018 || !doc.MachineDenylist[0].Until.Equal(slowNow.Add(slowHostDenyTTL)) {
			t.Fatalf("%v: denylist = %+v", st, doc.MachineDenylist)
		}
		if h, _ := hostRecord(doc, 134600); h.SlowInRow != 1 {
			t.Fatalf("%v: host = %+v", st, h)
		}
		if doc.Desired != store.DesiredRunning || doc.Instance.State != st.String() {
			t.Fatalf("%v: desired=%q state=%q", st, doc.Desired, doc.Instance.State)
		}
	}
}

func TestSlowReplaceOnlyWhenIdle(t *testing.T) {
	doc := slowDoc(5, Ready)
	doc.Instance.SlowHost = &store.SlowHostVerdict{TokensPerSecond: 8, Floor: 20, At: slowNow}
	doc.StartOrigin = originExplicit
	ev := Event{Kind: EvSlowHost, Gen: 5, TokensPerSecond: 8}
	if next, mutate, _ := decide(Serving, ev, slowFacts(doc, 1)); next != Serving || mutate != nil {
		t.Fatalf("serving: next=%v mutate=%v", next, mutate != nil)
	}
	next, mutate, _ := decide(Ready, ev, slowFacts(doc, 0))
	if next != Draining || mutate == nil {
		t.Fatalf("ready: next=%v mutate=%v", next, mutate != nil)
	}
	if err := mutate(&doc); err != nil {
		t.Fatalf("mutate: %v", err)
	}
	if doc.Desired != store.DesiredRunning || doc.StartOrigin != originPrewarm || doc.Instance.State != Draining.String() {
		t.Fatalf("desired=%q origin=%q state=%q", doc.Desired, doc.StartOrigin, doc.Instance.State)
	}
	if len(doc.MachineDenylist) != 0 {
		t.Fatalf("a second denylist entry was added: %+v", doc.MachineDenylist)
	}
}

func TestSlowNoReplaceAfterStop(t *testing.T) {
	doc := slowDoc(5, Ready)
	doc.Instance.SlowHost = &store.SlowHostVerdict{TokensPerSecond: 8, Floor: 20, At: slowNow}
	doc.Desired = store.DesiredStopped
	if next, mutate, _ := decide(Ready, Event{Kind: EvSlowHost, Gen: 5}, slowFacts(doc, 0)); next != Ready || mutate != nil {
		t.Fatalf("next=%v mutate=%v", next, mutate != nil)
	}
}

func TestSlowNoSwapWhenLifetimeExpired(t *testing.T) {
	doc := slowDoc(5, Ready)
	doc.Instance.SlowHost = &store.SlowHostVerdict{TokensPerSecond: 8, Floor: 20, At: slowNow}
	doc.Instance.CreatedAt = slowNow.Add(-2 * time.Hour)
	f := slowFacts(doc, 0)
	f.Cfg.MaxLifetime = time.Hour
	if next, mutate, _ := decide(Ready, Event{Kind: EvSlowHost, Gen: 5, TokensPerSecond: 8}, f); next != Ready || mutate != nil {
		t.Fatalf("next=%v mutate=%v, want the lifetime cap to win over the pending verdict", next, mutate != nil)
	}
}

func TestSlowNoSwapWhenIdleDeadlinePassed(t *testing.T) {
	doc := slowDoc(5, Ready)
	doc.Instance.SlowHost = &store.SlowHostVerdict{TokensPerSecond: 8, Floor: 20, At: slowNow}
	deadline := slowNow.Add(-time.Minute)
	doc.Instance.IdleDeadline = &deadline
	f := slowFacts(doc, 0)
	f.Cfg.IdleShutdownEnabled = true
	if next, mutate, _ := decide(Ready, Event{Kind: EvSlowHost, Gen: 5, TokensPerSecond: 8}, f); next != Ready || mutate != nil {
		t.Fatalf("next=%v mutate=%v, want the idle deadline to win over the pending verdict", next, mutate != nil)
	}
}

func TestSlowFloorZeroIsOff(t *testing.T) {
	doc := slowDoc(5, Ready)
	f := slowFacts(doc, 0)
	f.Cfg.Model.MinDecodeTokensPerSecond = 0
	if next, mutate, _ := decide(Ready, Event{Kind: EvSlowHost, Gen: 5, TokensPerSecond: 1}, f); next != Ready || mutate != nil {
		t.Fatalf("next=%v mutate=%v", next, mutate != nil)
	}
}

func TestHostHealthyResetsSlowCount(t *testing.T) {
	doc := slowDoc(5, Ready)
	recordSlowHost(&doc, slowNow)
	recordSlowHost(&doc, slowNow)
	next, mutate, _ := decide(Ready, Event{Kind: EvHostHealthy, Gen: 5}, slowFacts(doc, 0))
	if next != Ready || mutate == nil {
		t.Fatalf("next=%v mutate=%v", next, mutate != nil)
	}
	if err := mutate(&doc); err != nil {
		t.Fatalf("mutate: %v", err)
	}
	if h, _ := hostRecord(doc, 134600); h.SlowInRow != 0 {
		t.Fatalf("host = %+v", h)
	}
	if _, again, _ := decide(Ready, Event{Kind: EvHostHealthy, Gen: 5}, slowFacts(doc, 0)); again != nil {
		t.Fatal("a zero count must not write again")
	}
}

func TestJudgeSpeedPostsEvents(t *testing.T) {
	c, _, _, _, _ := newTestController(t)
	c.deps.Config.Model.MinDecodeTokensPerSecond = 20
	c.judgeSpeed(3, Throughput{GeneratedTokens: 499, GeneratedTokensPerSecond: 5})
	if ev := queuedEvents(c); len(ev) != 0 {
		t.Fatalf("below 500 tokens: %+v", ev)
	}
	c.judgeSpeed(3, Throughput{GeneratedTokens: 500, GeneratedTokensPerSecond: 8})
	if ev := queuedEvents(c); len(ev) != 1 || ev[0].Kind != EvSlowHost || ev[0].Gen != 3 || ev[0].TokensPerSecond != 8 {
		t.Fatalf("slow: %+v", ev)
	}
	// once a generation is judged slow every scrape re-posts, so the swap happens when idle
	c.judgeSpeed(3, Throughput{GeneratedTokens: 900, GeneratedTokensPerSecond: 25})
	if ev := queuedEvents(c); len(ev) != 1 || ev[0].Kind != EvSlowHost {
		t.Fatalf("after verdict: %+v", ev)
	}
	c.judgeSpeed(4, Throughput{GeneratedTokens: 600, GeneratedTokensPerSecond: 40})
	c.judgeSpeed(4, Throughput{GeneratedTokens: 700, GeneratedTokensPerSecond: 40})
	if ev := queuedEvents(c); len(ev) != 1 || ev[0].Kind != EvHostHealthy || ev[0].Gen != 4 {
		t.Fatalf("healthy once: %+v", ev)
	}
	c.deps.Config.Model.MinDecodeTokensPerSecond = 0
	c.judgeSpeed(5, Throughput{GeneratedTokens: 600, GeneratedTokensPerSecond: 1})
	if ev := queuedEvents(c); len(ev) != 0 {
		t.Fatalf("floor 0: %+v", ev)
	}
}

func TestSlowReplaceEndsRentalAsSlowHost(t *testing.T) {
	c := readyController(t)
	c.deps.Config.Model.MinDecodeTokensPerSecond = 20
	putDoc(t, c, func(d *store.Document) {
		*d = carry(slowDoc(3, Ready), *d)
		d.Rentals = []store.Rental{{Gen: 3, Outcome: "ready", MachineID: 157018}}
		d.Instance.SlowHost = &store.SlowHostVerdict{TokensPerSecond: 8, Floor: 20, At: slowNow}
		d.Desired = store.DesiredRunning
	})
	if err := c.processEvent(context.Background(), Event{Kind: EvSlowHost, Gen: 3, TokensPerSecond: 8}); err != nil {
		t.Fatalf("processEvent: %v", err)
	}
	doc := loadDoc(t, c)
	if c.stateNow() != Draining || doc.Desired != store.DesiredRunning || doc.StartOrigin != originPrewarm {
		t.Fatalf("state=%v desired=%q origin=%q", c.stateNow(), doc.Desired, doc.StartOrigin)
	}
	if r := doc.Rentals[0]; r.Outcome != "slow_host" {
		t.Fatalf("rental outcome = %q, want slow_host", r.Outcome)
	}
}

// The swap must not cut a request admitted just before it committed.
// Draining keeps the conn open and waits for in-flight requests up to
// the drain timeout before destroying.
func TestSlowSwapKeepsConnAndWaitsForInFlightBeforeDestroying(t *testing.T) {
	c := readyController(t)
	c.deps.Config.Model.MinDecodeTokensPerSecond = 20
	putDoc(t, c, func(d *store.Document) {
		*d = carry(slowDoc(3, Ready), *d)
		d.Instance.SlowHost = &store.SlowHostVerdict{TokensPerSecond: 8, Floor: 20, At: slowNow}
		d.Desired = store.DesiredRunning
	})
	if err := c.processEvent(context.Background(), Event{Kind: EvSlowHost, Gen: 3, TokensPerSecond: 8}); err != nil {
		t.Fatalf("processEvent: %v", err)
	}
	if c.stateNow() != Draining {
		t.Fatalf("state = %v, want Draining", c.stateNow())
	}
	if !holdsConn(Draining) {
		t.Fatal("holdsConn(Draining) = false, want true: an admitted stream must survive the swap")
	}
	c.mu.Lock()
	open := c.conn != nil
	c.mu.Unlock()
	if !open {
		t.Fatal("conn closed on the swap into Draining; a request admitted just before would be cut")
	}

	// A request that raced an Admit in before the swap committed: Draining
	// must not destroy on a Tick while it is still in flight.
	doc := loadDoc(t, c)
	now := c.deps.Clock.Now()
	if next, _, _ := decide(Draining, Event{Kind: EvTick}, Facts{Now: now, Doc: doc, InFlight: 1}); next != Draining {
		t.Fatalf("next = %v, want Draining to wait for the in-flight request", next)
	}
	if next, mutate, _ := decide(Draining, Event{Kind: EvTick}, Facts{Now: now, Doc: doc, InFlight: 0}); next != Destroying || mutate == nil {
		t.Fatalf("next=%v mutate=%v, want Destroying once nothing is in flight", next, mutate != nil)
	}
}

func TestRecoverRepostsSlowVerdictAfterRestart(t *testing.T) {
	c, _, _, _, _ := newTestController(t)
	c.deps.Config.Model.MinDecodeTokensPerSecond = 20
	doc, _ := store.NewDocument("iid")
	doc.Generation = 3
	doc.Desired = store.DesiredRunning
	doc.Instance = &store.Instance{State: Ready.String(), Offer: store.Offer{MachineID: 157018},
		SlowHost: &store.SlowHostVerdict{TokensPerSecond: 8, Floor: 20, At: slowNow}}
	c.deps.Store.(interface{ Put(store.Document) }).Put(doc)

	if err := c.recover(context.Background()); err != nil {
		t.Fatalf("recover: %v", err)
	}
	queuedEvents(c)
	c.judgeSpeed(3, Throughput{GeneratedTokens: 900, GeneratedTokensPerSecond: 30})
	if ev := queuedEvents(c); len(ev) != 1 || ev[0].Kind != EvSlowHost || ev[0].Gen != 3 {
		t.Fatalf("after restart: %+v", ev)
	}
}
