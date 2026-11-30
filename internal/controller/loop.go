package controller

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/obs"
	"github.com/savak1990/vk-llm-on-demand/internal/provider"
	"github.com/savak1990/vk-llm-on-demand/internal/store"
)

const (
	pollInterval        = 5 * time.Second
	metricsPullInterval = 15 * time.Second
	flushDelay          = 10 * time.Second
	requeueDelay        = 5 * time.Second
	callerAttempts      = 8
	maxRefusedOffers    = 5
)

// Same-instant order: deadlines first, so an Admit at the exact idle
// deadline loses to the idle timer.
var timerPriority = []timerKind{
	timerIdle, timerStartup, timerBoot, timerDemand, timerDrain,
	timerDestroyRetry, timerReconcile, timerPoll, timerFlush, timerMetricsPull,
}

func (c *Controller) armTimer(k timerKind, at time.Time) {
	c.timersMu.Lock()
	c.timers[k] = at
	c.timersMu.Unlock()
	c.signalWake()
}

func (c *Controller) clearTimer(k timerKind) {
	c.timersMu.Lock()
	delete(c.timers, k)
	c.timersMu.Unlock()
}

func (c *Controller) dueTimer() (timerKind, bool) {
	now := c.deps.Clock.Now()
	c.timersMu.Lock()
	defer c.timersMu.Unlock()
	for _, k := range timerPriority {
		if due, ok := c.timers[k]; ok && !due.After(now) {
			return k, true
		}
	}
	return 0, false
}

func (c *Controller) nextDue() time.Time {
	c.timersMu.Lock()
	defer c.timersMu.Unlock()
	var next time.Time
	for _, due := range c.timers {
		if next.IsZero() || due.Before(next) {
			next = due
		}
	}
	return next
}

func (c *Controller) effCtx() context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runCtx != nil {
		return c.runCtx
	}
	return context.Background()
}

func holdsConn(s State) bool {
	switch s {
	case Booting, Loading, Ready, Serving, Draining:
		return true
	default:
		return false
	}
}

func inService(s State) bool { return s == Ready || s == Serving }

// processEvent is the one path through decide for the loop and for
// Start/Stop alike. errStale is returned, not swallowed: the loop drops
// it (the next tick re-reads), a caller has no next tick and retries.
func (c *Controller) processEvent(ctx context.Context, ev Event) error {
	c.procMu.Lock()
	defer c.procMu.Unlock()

	c.mu.Lock()
	state, inFlight := c.state, c.inFlight
	c.mu.Unlock()

	doc, _, err := c.deps.Store.Load(ctx)
	if err != nil {
		return err
	}
	if ev.Kind == EvStop && ev.Origin == originDemand && (doc.StartOrigin != originDemand || inService(state)) {
		return nil
	}
	if ev.Err != nil {
		c.setLastError(ev.Err.Error())
	}

	now := c.deps.Clock.Now()
	ev.Reason = c.gateReason(state, ev, doc, now)
	stages, loadLog := c.progressFor(doc.Generation)
	// EvProviderObserved never carries its own log, so the provider-terminal
	// path falls back to the generation's own progress read.
	ll := ev.LoadLog
	if len(ll) == 0 {
		ll = loadLog
	}
	next, mutate, effects := decide(state, ev, Facts{
		Now: now, Doc: doc, InFlight: inFlight, WorkerStages: stages, WorkerLoadLog: loadLog,
		Cfg: c.deps.Config, Budget: c.deps.Budget,
	})

	outcome, outcomeOK := provisionOutcome(state, next, ev)
	if outcome == "boot_timeout" && doc.Desired == store.DesiredStopped {
		outcome = "cancelled"
	}
	loss := ""
	if (state == Ready || state == Serving) && (next == Destroying || next == Idle) &&
		(ev.Kind == EvWorkerFailed || ev.Kind == EvVanished || (ev.Kind == EvProviderObserved && ev.Status.Terminal())) {
		loss = "lost"
		if ev.Status == provider.StatusOutbid {
			loss = "interrupted"
		}
	}
	if state == Ready && next == Draining && ev.Kind == EvSlowHost {
		loss = "slow_host"
	}
	var change rentalChange
	workerFailed := false
	in := rentalInput{now: now, searchStart: ev.SearchStarted, outcome: outcome, loss: loss, worker: c.workerStagesFor(doc.Generation),
		tokensPerSecond: c.tokensPerSecondFor(doc.Generation), modelAlias: c.deps.ModelAlias, modelSHA256: c.deps.ModelSHA256}

	if mutate != nil {
		committed, txErr := store.Transition(ctx, c.deps.Store, c.flushAndRun(withRental(withCache(mutate, now, c.deps.Config.Cache.Retention), in, &change)))
		switch {
		case errors.Is(txErr, errStale):
			return errStale
		case errors.Is(txErr, store.ErrRetriesExhausted):
			c.requeue(ev)
			return nil
		case errors.Is(txErr, store.ErrStoreReset):
			c.dispatchReconcile(c.effCtx())
			return nil
		case txErr != nil:
			return txErr
		}
		if next == Idle && state != Searching && doc.Instance != nil && doc.Instance.ProviderID != "" {
			gpuUptimeSecondsTotal.Add(now.Sub(doc.Instance.CreatedAt).Seconds())
		}
		if state == Creating && refusedOffer(ev) && doc.Desired == store.DesiredRunning && doc.Instance != nil && c.deps.Log != nil {
			c.deps.Log.Warn("controller: offer refused, machine denylisted for 1h", "machine_id", doc.Instance.Offer.MachineID,
				"refused_in_row", doc.RefusedInRow+1, "start_ended", ev.Reason == "offers_refused", "err", ev.Err)
		}
		terminalFailure := ev.Kind == EvProviderObserved && ev.Status.Terminal() && ev.Status != provider.StatusOutbid && spawnedNotHealthy(stages)
		if (ev.Kind == EvServerFailed || terminalFailure) && isCreatingBootingOrLoading(state) && c.deps.Log != nil {
			c.deps.Log.Warn("controller: llama-server failed before ready", "gen", ev.Gen, "load_log", strings.Join(ll, " | "))
		}
		if hostErrorObserved(state, ev) && doc.Instance != nil {
			c.warn("controller: host error before ready, destroying", "gen", ev.Gen, "machine_id", doc.Instance.Offer.MachineID,
				"host_id", doc.Instance.Offer.HostID, "status_msg", ev.StatusMsg)
		}
		if ev.Kind == EvBootTimeout && doc.Instance != nil && doc.Desired == store.DesiredRunning {
			c.warn("controller: boot timeout, destroying", "gen", ev.Gen, "machine_id", doc.Instance.Offer.MachineID,
				"host_id", doc.Instance.Offer.HostID, "boot_timeout", c.deps.Config.BootTimeout)
		}
		for _, h := range newlyBlocked(doc, committed, now) {
			c.warn("controller: host blocked", "host_id", h.HostID, "faults", h.Faults, "slow_in_row", h.SlowInRow, "until", h.BlockedUntil)
		}
		if ev.Kind == EvSlowHost && doc.Instance != nil && doc.Instance.SlowHost == nil && committed.Instance != nil && committed.Instance.SlowHost != nil {
			c.warn("controller: slow host", "gen", ev.Gen, "machine_id", committed.Instance.Offer.MachineID,
				"host_id", committed.Instance.Offer.HostID, "tokens_per_second", ev.TokensPerSecond,
				"floor", c.deps.Config.Model.MinDecodeTokensPerSecond)
		}
		workerFailed = doc.ServerFailedInRow < maxServerFailures && committed.ServerFailedInRow >= maxServerFailures
		doc = committed
		// A retry still wanted after the destroy runs on this tick; the start gate's backoff decides whether it waits.
		if state == Destroying && next == Idle && doc.Desired == store.DesiredRunning {
			gen := doc.Generation
			c.spawn(func() { c.postEvent(Event{Kind: EvTick, Gen: gen}) })
		}
		if state == Searching && next == Creating && doc.Instance != nil && (c.deps.Config.Cache.MaxCaches > 0 || doc.Instance.Cache == "hit") {
			result := "miss"
			if doc.Instance.Cache == "hit" {
				result = "hit"
			}
			cacheLookupsTotal.WithLabelValues(result).Inc()
		}
		if change.stage != "" {
			coldstartStageSeconds.WithLabelValues(change.stage).Observe(float64(change.secs))
		}
		if ev.Kind == EvStop && ev.Origin == originDemand && c.deps.Log != nil {
			c.deps.Log.Info("gpu_start_cancelled", "reason", "demand_expired", "generation", doc.Generation, "state", state.String())
		}
		if reason, ok := shutdownReason(state, next, ev, inFlight, doc, c.deps.Config, now); ok {
			shutdownsTotal.WithLabelValues(reason).Inc()
		}
		if until, ok := noOfferBackoffEnds(state, next, ev, now); ok {
			c.noOfferMu.Lock()
			c.noOfferUntil = until
			c.noOfferMu.Unlock()
		}
	}
	if outcomeOK {
		provisionAttemptsTotal.WithLabelValues(outcome).Inc()
	}

	// Nothing can be admitted before a generation reaches Ready, so a new
	// generation starts with no requests and no suspect probe of its own.
	c.mu.Lock()
	if doc.Generation != c.generation {
		c.inFlight = 0
		c.suspect = false
		c.stagesMu.Lock()
		c.stages = make(map[string]time.Duration)
		c.stagesMu.Unlock()
	}
	c.generation = doc.Generation
	if next == Destroying {
		c.failing = ev.Kind == EvProviderObserved || ev.Kind == EvWorkerFailed || ev.Kind == EvServerFailed || ev.Kind == EvBootTimeout ||
			(ev.Kind == EvDeadlineExpired && state != Draining)
	}
	if (ev.Kind == EvStart || next == Idle) && isUnavailableReason(ev.Reason) {
		c.unavailable = ev.Reason
	}
	if next == Searching || (ev.Kind == EvStart && ev.Reason == "") {
		c.unavailable = ""
	}
	if workerFailed {
		c.unavailable = "worker_failed"
	}
	if next != state {
		c.state = next
		c.since = now
		setGPUState(PublicState(next, c.failing))
	}
	recordDocGauges(doc, next, c.inFlight, now)
	c.publishCostMetrics(doc)
	c.mu.Unlock()
	if next == Searching {
		c.setLastError("")
	}
	if workerFailed {
		tail := "llama-server exited before ready"
		if n := len(ll); n > 0 {
			tail = strings.Join(ll[max(0, n-5):], " | ")
		}
		c.setLastError("worker_failed: " + tail)
	}

	if next == Destroying && state != Destroying {
		c.destroyRetryMu.Lock()
		c.destroyRetryN = 0
		c.destroyRetryMu.Unlock()
		c.armTimer(timerDestroyRetry, c.deps.Clock.Now())
	}
	if holdsConn(state) && !holdsConn(next) {
		c.spawn(func() { dispatchCloseConn(c) })
	}
	c.syncTimers(state, next, doc)

	c.queueEffects(effects)
	if state == Loading && next == Ready {
		gen := doc.Generation
		c.spawn(func() { c.readWorkerStages(c.effCtx(), gen) })
	}
	if state == Idle && next == Searching && c.deps.Log != nil {
		keyID := ev.KeyID
		if keyID == "" && doc.StartOrigin == originDemand {
			c.demandMu.Lock()
			keyID = c.demandKeyID
			c.demandMu.Unlock()
		}
		c.deps.Log.Info("gpu_start", "origin", doc.StartOrigin, "key_id", keyID, "generation", doc.Generation)
	}
	if ev.Kind == EvStart && isDenial(ev.Reason) {
		return ErrGPUUnavailable
	}
	return nil
}

func isDenial(reason string) bool { return reason != "" && reason != "backoff" }

// isUnavailableReason is isDenial narrowed to Snapshot.Unavailable's own
// enum; "provider_error" and "backoff" are denials but not that.
func isUnavailableReason(reason string) bool {
	switch reason {
	case "no_offer", "budget_exhausted", "balance_low", "attempts_exhausted", "offers_refused", "worker_failed":
		return true
	default:
		return false
	}
}

// gateReason is the admission gate: budget and the attempts cap apply
// both to a fresh Start/Tick/Gone and to an offer arriving while
// Searching (T6's own recheck); no_offer/create backoff apply only to the former.
func (c *Controller) gateReason(state State, ev Event, doc store.Document, now time.Time) string {
	if ev.Reason != "" {
		return ev.Reason
	}
	if state == Creating && refusedOffer(ev) && doc.Desired == store.DesiredRunning && doc.RefusedInRow+1 >= maxRefusedOffers {
		return "offers_refused"
	}
	offer := state == Searching && ev.Kind == EvOfferChosen
	if !offer && ev.Kind != EvStart && ev.Kind != EvTick && ev.Kind != EvGone {
		return ""
	}
	if !offer && state != Idle && state != Draining && state != Destroying {
		return ""
	}
	if ev.Kind == EvStart && originOf(ev) != originExplicit && doc.ServerFailedInRow >= maxServerFailures {
		return "worker_failed"
	}
	if c.deps.Budget != nil {
		c.balanceMu.Lock()
		balance, known := c.lastBalance, c.lastBalanceKnown
		c.balanceMu.Unlock()
		if r := c.deps.Budget.Allow(doc, balance, known); r != "" {
			return r
		}
		if offer && c.deps.Budget.Exhausted(doc, ev.Breakdown.DownloadUSD.USD()) {
			return "budget_exhausted"
		}
	}
	a := doc.AttemptsThisHour
	if a.Hour == now.UTC().Format("2006-01-02T15") && a.Count >= c.deps.Config.MaxProvisionAttemptsPerHour {
		return "attempts_exhausted"
	}
	if offer {
		return ""
	}
	c.noOfferMu.Lock()
	noOfferUntil := c.noOfferUntil
	c.noOfferMu.Unlock()
	if now.Before(noOfferUntil) {
		return "no_offer"
	}
	if now.Before(nextCreateAllowedAt(doc.Ops)) {
		return "backoff"
	}
	return ""
}

// noOfferBackoffEnds is T6's own 60s search backoff window, started the
// moment a no_offer transition commits; a provider_error is not a
// no_offer and never starts it.
func noOfferBackoffEnds(state, next State, ev Event, now time.Time) (time.Time, bool) {
	if state == Searching && next == Idle && ev.Kind == EvNoOffer && ev.Err == nil {
		return now.Add(60 * time.Second), true
	}
	return time.Time{}, false
}

// syncTimers arms each state-scoped timer on entry and clears it on
// exit. Startup and drain both raise DeadlineExpired, so neither may
// outlive its own state.
func (c *Controller) syncTimers(prev, next State, doc store.Document) {
	now := c.deps.Clock.Now()

	if isCreatingBootingOrLoading(next) && !isCreatingBootingOrLoading(prev) {
		c.armTimer(timerPoll, now.Add(pollInterval))
		if doc.Instance != nil && c.deps.Config.StartupTimeout > 0 {
			c.armTimer(timerStartup, doc.Instance.CreatedAt.Add(c.deps.Config.StartupTimeout))
		}
	} else if !isCreatingBootingOrLoading(next) {
		c.clearTimer(timerStartup)
	}
	// A pinned host key means the link was up before a restart, so boot is over.
	// A deadline that passed during an outage waits two polls (the boot timer
	// wins a same-instant tie), so a worker that booted meanwhile is seen first.
	booting := func(s State) bool { return s == Creating || s == Booting }
	if booting(next) && !booting(prev) {
		if doc.Instance != nil && doc.Instance.HostKeyFingerprint == "" && c.deps.Config.BootTimeout > 0 {
			c.armTimer(timerBoot, maxTime(doc.Instance.CreatedAt.Add(c.deps.Config.BootTimeout), now.Add(2*pollInterval)))
		}
	} else if !booting(next) {
		c.clearTimer(timerBoot)
	}

	if next == Draining && prev != Draining {
		// Armed under mu so a RequestEnd's "drain now" can't be overwritten by a stale full deadline.
		c.mu.Lock()
		at := now.Add(c.deps.Config.ShutdownDrainTimeout)
		if c.inFlight == 0 {
			at = now
		}
		c.armTimer(timerDrain, at)
		c.mu.Unlock()
	} else if next != Draining {
		c.clearTimer(timerDrain)
	}

	if inService(next) {
		if !inService(prev) {
			c.armTimer(timerMetricsPull, now.Add(metricsPullInterval))
		}
		// Only Ready, never Serving: an already-past IdleDeadline would
		// re-arm forever while InFlight>0 blocks T20; RequestEnd's own
		// flush re-arms it once InFlight reaches 0.
		if next == Ready {
			c.armIdle(doc)
		}
	} else {
		c.clearTimer(timerIdle)
		c.clearTimer(timerMetricsPull)
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (c *Controller) armIdle(doc store.Document) {
	if c.deps.Config.IdleShutdownEnabled && doc.Instance != nil && doc.Instance.IdleDeadline != nil {
		c.armTimer(timerIdle, *doc.Instance.IdleDeadline)
	}
}

// requeue retries an event whose CAS exhausted its conflict budget.
func (c *Controller) requeue(ev Event) {
	ctx := c.effCtx()
	c.spawn(func() {
		select {
		case <-c.deps.Clock.After(requeueDelay):
			c.postEvent(ev)
		case <-ctx.Done():
		}
	})
}

func (c *Controller) flushAndRun(mutate func(*store.Document) error) func(*store.Document) error {
	return func(d *store.Document) error {
		if at, pending := c.pendingActivity(); pending && d.Instance != nil {
			t := at
			d.Instance.LastInferenceFinishedAt = &t
			if c.deps.Config.IdleShutdownEnabled {
				if dl := computeIdleDeadline(d.Instance.ReadyAt, &t, c.deps.Config.IdleShutdownTimeout); !dl.IsZero() {
					d.Instance.IdleDeadline = &dl
				}
			}
		}
		return mutate(d)
	}
}

func (c *Controller) flushActivity(ctx context.Context) {
	at, pending := c.pendingActivity()
	if !pending {
		return
	}
	committed, err := store.Transition(ctx, c.deps.Store, c.flushAndRun(func(d *store.Document) error {
		if d.Instance == nil {
			return errStale
		}
		return nil
	}))
	if err != nil && !errors.Is(err, errStale) {
		c.armTimer(timerFlush, c.deps.Clock.Now().Add(flushDelay))
		return
	}
	if !c.clearActivity(at) {
		c.armTimer(timerFlush, c.deps.Clock.Now().Add(flushDelay))
	}
	c.mu.Lock()
	state := c.state
	c.mu.Unlock()
	if err == nil && inService(state) {
		c.armIdle(committed)
	}
}

func (c *Controller) queueEffects(effects []Effect) {
	ctx := c.effCtx()
	for _, e := range effects {
		c.spawn(func() { c.runEffect(ctx, e) })
	}
}

func (c *Controller) runEffect(ctx context.Context, e Effect) {
	switch v := e.(type) {
	case effSearch:
		dispatchSearch(ctx, c, v)
	case effCreate:
		dispatchCreate(ctx, c, v)
	case effGet:
		dispatchGet(ctx, c, v)
	case effDial:
		dispatchDial(ctx, c, v)
	case effProbe:
		dispatchProbe(ctx, c, v)
	}
}

func dispatchCloseConn(c *Controller) {
	c.mu.Lock()
	conn := c.conn
	c.conn = nil
	c.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (c *Controller) armDestroyRetry() {
	c.destroyRetryMu.Lock()
	c.destroyRetryN++
	n := c.destroyRetryN
	c.destroyRetryMu.Unlock()
	backoff := 5 * time.Minute
	if n < 6 {
		backoff = min(backoff, 10*time.Second*time.Duration(int64(1)<<uint(n-1)))
	}
	c.armTimer(timerDestroyRetry, c.deps.Clock.Now().Add(backoff))
}

func providerIDOf(doc store.Document) (provider.InstanceID, bool) {
	if doc.Instance == nil || doc.Instance.ProviderID == "" {
		return 0, false
	}
	id, err := strconv.ParseInt(doc.Instance.ProviderID, 10, 64)
	if err != nil {
		return 0, false
	}
	return provider.InstanceID(id), true
}

func (c *Controller) currentProviderID(ctx context.Context) (provider.InstanceID, bool) {
	doc, _, err := c.deps.Store.Load(ctx)
	if err != nil {
		return 0, false
	}
	return providerIDOf(doc)
}

func destroyConfirmed(ctx context.Context, c *Controller, id provider.InstanceID) bool {
	err := c.deps.Provider.DestroyInstance(ctx, id)
	if errors.Is(err, provider.ErrNotFound) {
		destroyAttemptsTotal.WithLabelValues("ok").Inc()
		return true
	}
	if err != nil {
		destroyAttemptsTotal.WithLabelValues(destroyErrorOutcome(err)).Inc()
		return false
	}
	_, getErr := c.deps.Provider.GetInstance(ctx, id)
	if errors.Is(getErr, provider.ErrNotFound) {
		destroyAttemptsTotal.WithLabelValues("ok").Inc()
		return true
	}
	destroyAttemptsTotal.WithLabelValues("retryable").Inc()
	return false
}

// destroyErrorOutcome is T30's provider-error-class mapping for destroy_attempts_total.
func destroyErrorOutcome(err error) string {
	var perr *provider.Error
	if errors.As(err, &perr) {
		switch perr.Class {
		case provider.Fatal:
			return "fatal"
		case provider.Terminal:
			return "terminal"
		}
	}
	return "retryable"
}

// dispatchDestroy is one destroy round. With no provider id (a duplicate
// label, or a create whose outcome never came back) the targets are every
// instance under the exact label; a prefix match alone would also catch gen 30 for gen 3.
func dispatchDestroy(ctx context.Context, c *Controller, gen int64, label string, id provider.InstanceID, hasID bool) {
	ids := []provider.InstanceID{id}
	if !hasID {
		insts, err := c.deps.Provider.ListInstances(ctx, label)
		if err != nil {
			c.armDestroyRetry()
			return
		}
		ids = ids[:0]
		for _, inst := range insts {
			if inst.Label == label {
				ids = append(ids, inst.ID)
			}
		}
	}
	for _, target := range ids {
		if !destroyConfirmed(ctx, c, target) {
			c.armDestroyRetry()
			return
		}
	}
	c.postEvent(Event{Kind: EvGone, Gen: gen})
}

// fireDestroyRetry treats a failed read as a failed round, refuses any
// label the fence rejects, and records the destroy op before the first
// provider call so a restart knows a destroy was under way.
func (c *Controller) fireDestroyRetry(ctx context.Context) {
	doc, _, err := c.deps.Store.Load(ctx)
	if err != nil {
		c.armDestroyRetry()
		return
	}
	if doc.Instance == nil {
		c.mu.Lock()
		gen := c.generation
		c.mu.Unlock()
		c.handleEvent(ctx, Event{Kind: EvGone, Gen: gen})
		return
	}
	gen, label := doc.Generation, doc.Instance.Label
	if !mayDestroy(label, c.deps.InstallationID, gen) {
		if c.deps.Log != nil {
			c.deps.Log.Error("controller: destroy refused by label fence", "label", label, "gen", gen)
		}
		c.armDestroyRetry()
		return
	}
	if findOp(&doc, destroyOpKey(gen)) == nil {
		now := c.deps.Clock.Now()
		_, err := store.Transition(ctx, c.deps.Store, func(d *store.Document) error {
			if d.Instance == nil || d.Generation != gen || findOp(d, destroyOpKey(gen)) != nil {
				return nil
			}
			d.Ops = append(d.Ops, store.Op{Key: destroyOpKey(gen), StartedAt: now})
			return nil
		})
		if err != nil {
			c.armDestroyRetry()
			return
		}
	}
	id, hasID := providerIDOf(doc)
	effCtx := c.effCtx()
	c.spawn(func() { dispatchDestroy(effCtx, c, gen, label, id, hasID) })
}

func (c *Controller) pollTick(ctx context.Context) {
	c.mu.Lock()
	state, gen := c.state, c.generation
	c.mu.Unlock()
	switch state {
	case Creating, Booting:
		if id, ok := c.currentProviderID(ctx); ok {
			effCtx := c.effCtx()
			c.spawn(func() { dispatchGet(effCtx, c, effGet{id: id, gen: gen}) })
		}
	case Loading:
		effCtx := c.effCtx()
		c.spawn(func() { dispatchProbe(effCtx, c, effProbe{gen: gen}) })
		c.spawn(func() { c.readProgress(effCtx, gen) })
		if interruptible(c.deps.Config) {
			if id, ok := c.currentProviderID(ctx); ok {
				c.spawn(func() { dispatchGet(effCtx, c, effGet{id: id, gen: gen}) })
			}
		}
	}
	if isCreatingBootingOrLoading(state) {
		c.armTimer(timerPoll, c.deps.Clock.Now().Add(pollInterval))
	}
}

func (c *Controller) dispatchScrape(ctx context.Context) {
	c.mu.Lock()
	conn, gen := c.conn, c.generation
	c.mu.Unlock()
	if conn == nil {
		return
	}
	c.spawn(func() {
		seed, err := c.deps.WorkerSeed()
		if err != nil {
			obs.IncInferenceScrapeErrors()
			return
		}
		key := c.deps.Worker.WorkerKey(seed, c.deps.InstallationID, gen)
		tp, err := c.deps.Worker.Scrape(ctx, conn.RoundTripper(), key)
		if err != nil {
			obs.IncInferenceScrapeErrors()
			if c.deps.Log != nil {
				c.deps.Log.Warn("controller: metrics scrape failed", "err", err)
			}
			return
		}
		c.throughputMu.Lock()
		c.throughput, c.throughputGen = tp, gen
		c.throughputMu.Unlock()
		c.judgeSpeed(gen, tp)
	})
}

// handleEvent retries a real failure only for EvDeadlineExpired/
// EvIdleTimer/EvGone: each has no other resend path — their own timer is
// gone, and Destroying (EvGone's state) has no periodic Tick fallback.
func (c *Controller) handleEvent(ctx context.Context, ev Event) {
	err := c.processEvent(ctx, ev)
	if err == nil || errors.Is(err, errStale) || errors.Is(err, ErrGPUUnavailable) {
		return
	}
	if c.deps.Log != nil {
		c.deps.Log.Error("controller: process event failed", "kind", ev.Kind, "err", err)
	}
	if ev.Kind == EvDeadlineExpired || ev.Kind == EvIdleTimer || ev.Kind == EvGone || ev.Kind == EvBootTimeout {
		c.requeue(ev)
	}
}

func (c *Controller) currentGen() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generation
}

func (c *Controller) fireTimer(ctx context.Context, k timerKind) {
	switch k {
	case timerIdle:
		c.clearTimer(timerIdle)
		c.handleEvent(ctx, Event{Kind: EvIdleTimer, Gen: c.currentGen()})
	case timerStartup, timerDrain:
		c.clearTimer(k)
		c.handleEvent(ctx, Event{Kind: EvDeadlineExpired, Gen: c.currentGen()})
	case timerBoot:
		c.clearTimer(timerBoot)
		c.handleEvent(ctx, Event{Kind: EvBootTimeout, Gen: c.currentGen()})
	case timerDemand:
		c.clearTimer(timerDemand)
		c.cancelUnattendedStart(ctx)
	case timerDestroyRetry:
		c.clearTimer(timerDestroyRetry)
		c.fireDestroyRetry(ctx)
	case timerReconcile:
		c.armTimer(timerReconcile, c.deps.Clock.Now().Add(c.deps.Config.ReconcileInterval))
		c.dispatchReconcile(c.effCtx())
	case timerPoll:
		c.clearTimer(timerPoll)
		c.pollTick(ctx)
	case timerFlush:
		c.clearTimer(timerFlush)
		c.flushActivity(ctx)
	case timerMetricsPull:
		c.clearTimer(timerMetricsPull)
		c.mu.Lock()
		state := c.state
		c.mu.Unlock()
		if inService(state) {
			c.armTimer(timerMetricsPull, c.deps.Clock.Now().Add(metricsPullInterval))
			c.dispatchScrape(c.effCtx())
		}
	}
}

// step runs at most one due timer, in same-instant priority order, or
// else one queued event, and reports whether it did anything.
func (c *Controller) step(ctx context.Context) bool {
	if k, ok := c.dueTimer(); ok {
		c.fireTimer(ctx, k)
		return true
	}
	select {
	case ev := <-c.events:
		c.handleEvent(ctx, ev)
		return true
	default:
		return false
	}
}

// Run drives the loop until ctx ends. It never destroys on the way
// out: the persisted deadline still binds the next process.
func (c *Controller) Run(ctx context.Context) error {
	c.mu.Lock()
	c.runCtx = ctx
	c.mu.Unlock()

	if err := c.recover(ctx); err != nil {
		return err
	}
	c.rearmDemandAfterRecovery(ctx)
	c.mu.Lock()
	setGPUState(PublicState(c.state, c.failing))
	c.mu.Unlock()

	for {
		for c.step(ctx) {
		}
		var timer <-chan time.Time
		if due := c.nextDue(); !due.IsZero() {
			timer = c.deps.Clock.After(max(due.Sub(c.deps.Clock.Now()), 0))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.wake:
		case ev := <-c.events:
			c.handleEvent(ctx, ev)
		case <-timer:
		}
	}
}

// Start records desired=RUNNING through processEvent and returns within
// the CAS time; the loop dispatches whatever effect that produced.
func (c *Controller) Start(ctx context.Context) (Snapshot, error) {
	return c.callerEvent(ctx, Event{Kind: EvStart})
}

// Stop drains or cancels through processEvent; force is rejected unless
// lifecycle.shutdown.allowForce is set.
func (c *Controller) Stop(ctx context.Context, force bool) (Snapshot, error) {
	if force && !c.deps.Config.ShutdownAllowForce {
		return c.Status(), ErrForceNotEnabled
	}
	return c.callerEvent(ctx, Event{Kind: EvStop})
}

// callerEvent re-decides against the current document when a racing
// write made the guard stale; a run of stale attempts is reported, not
// passed off as success.
func (c *Controller) callerEvent(ctx context.Context, ev Event) (Snapshot, error) {
	for attempt := 0; attempt < callerAttempts; attempt++ {
		err := c.processEvent(ctx, ev)
		if !errors.Is(err, errStale) {
			return c.Status(), err
		}
	}
	return c.Status(), store.ErrRetriesExhausted
}
