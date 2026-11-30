package controller

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/config"
	"github.com/savak1990/vk-llm-on-demand/internal/offercost"
	"github.com/savak1990/vk-llm-on-demand/internal/provider"
	"github.com/savak1990/vk-llm-on-demand/internal/store"
	"github.com/savak1990/vk-llm-on-demand/internal/tunnel"
)

var (
	errOfferOutsideFilter = errors.New("controller: offer above a price cap or below the disk size")
	errDiskBelowModel     = errors.New("controller: disk below the model's need")
)

// dispatchSearch is saga step 1: size the model and the disk, search once per
// distinct VRAM need, rank by session cost, then take the first fitting profile.
func dispatchSearch(ctx context.Context, c *Controller, e effSearch) {
	started := c.deps.Clock.Now()
	cfg := c.deps.Config
	bytes, err := c.deps.ModelSize.Bytes(ctx, c.deps.ModelURL)
	if err != nil {
		c.warn("controller: offer search skipped", "reason", "model_size_unknown", "err", err)
		c.postEvent(Event{Kind: EvNoOffer, Err: err, Reason: "provider_error"})
		return
	}
	disk := offercost.DiskGB(bytes, cfg.ProviderFilter.MinDiskGB)
	if disk > cfg.MaxDiskGB {
		c.warn("controller: offer search skipped", "reason", "model_too_large", "diskGB", disk, "maxDiskGB", cfg.MaxDiskGB)
		c.postEvent(Event{Kind: EvNoOffer, Reason: "no_offer"})
		return
	}
	doc, _, docErr := c.deps.Store.Load(ctx)
	if docErr != nil {
		c.warn("controller: offer search skipped", "reason", "store_load_failed", "err", docErr)
		c.postEvent(Event{Kind: EvNoOffer, Err: docErr, Reason: "provider_error"})
		return
	}
	needs := profileNeeds(cfg, bytes, doc, started)
	f := e.filter
	f.MinDiskGB = disk
	// The fresh load also sees a block that the transition queuing this search just wrote.
	f.ExcludeHostIDs = blockedHosts(doc, started)
	seen := map[int64]bool{}
	searched := map[int]bool{}
	var offers []provider.Offer
	for _, n := range needs {
		if searched[n.need] {
			continue
		}
		searched[n.need] = true
		f.MinGPURAMMiB = n.need
		got, err := c.deps.Provider.SearchOffers(ctx, f)
		if err != nil {
			c.postEvent(Event{Kind: EvNoOffer, Err: err, Reason: "provider_error"})
			return
		}
		for _, o := range got {
			if !seen[o.ID] {
				seen[o.ID] = true
				offers = append(offers, o)
			}
		}
	}
	if interruptible(cfg) {
		offers = slices.DeleteFunc(provider.Reprice(offers, cfg.BidMarginPercent), func(o provider.Offer) bool { return o.Hourly > f.MaxHourly })
	}
	ranked := offercost.Rank(offers, offercost.Inputs{ModelBytes: bytes, Horizon: horizon(cfg), DiskGB: disk})
	if cfg.MaxInstanceSpendUSD > 0 {
		ranked = slices.DeleteFunc(ranked, func(r offercost.Ranked) bool {
			return r.Breakdown.DownloadUSD.USD() >= cfg.MaxInstanceSpendUSD
		})
	}
	if len(ranked) == 0 {
		c.postEvent(Event{Kind: EvNoOffer, Reason: "no_offer"})
		return
	}
	g := c.gatherCache(ctx, doc, docErr, ranked, bytes, disk)
	sel, ok := c.selectProfile(needs, ranked, g, doc, started)
	c.logOfferChoice(ranked, sel)
	if !ok {
		c.postEvent(Event{Kind: EvNoOffer, Reason: "no_offer"})
		return
	}
	n := needs[sel.index]
	f.MinGPURAMMiB = n.need
	prof := store.Profile{Slots: n.profile.Slots, ContextPerSlot: n.profile.ContextPerSlot, KVCacheType: n.profile.KVCacheType,
		Cache: n.profile.Cache, NeedMiB: n.need, EstimateMiB: n.estimate, GPURAMMiB: sel.choice.Offer.GPURAMMiB}
	c.postEvent(Event{Kind: EvOfferChosen, Offer: sel.choice.Offer, Breakdown: sel.choice.Breakdown, Filter: f,
		SearchStarted: started, CachePlan: sel.plan, Profile: prof})
}

func formatUSD(usd float64) string {
	return strconv.FormatFloat(usd, 'f', 4, 64)
}

func (c *Controller) logOfferChoice(ranked []offercost.Ranked, sel profileChoice) {
	if c.deps.Log == nil {
		return
	}
	tries := make([]any, 0, len(sel.tries))
	for i, t := range sel.tries {
		tries = append(tries, slog.Group(strconv.Itoa(i), "profile", t.key, "candidates", t.candidates, "reason", t.reason))
	}
	if sel.log.machines == nil {
		c.deps.Log.Info("offer_choice", "gen_next", c.currentGen()+1, "offers", len(ranked), "rule", "no_profile", slog.Group("profiles", tries...))
		return
	}
	choice, cl := sel.choice, sel.log
	planMode := sel.plan.mode
	if planMode == "" {
		planMode = "none"
	}
	args := []any{
		"gen_next", c.currentGen() + 1,
		"offers", len(ranked),
		"rule", cl.decision.rule,
		slog.Group("chosen",
			"id", choice.Offer.ID, "machine_id", choice.Offer.MachineID, "host_id", choice.Offer.HostID, "geo", choice.Offer.Geolocation,
			"dph", formatUSD(choice.Offer.Hourly.USD()), "download_s", choice.Breakdown.DownloadSeconds,
			"download_usd", formatUSD(choice.Breakdown.DownloadUSD.USD()), "session_usd", formatUSD(choice.Breakdown.SessionUSD.USD()),
			"plan", planMode, "profile", sel.tries[len(sel.tries)-1].key),
	}
	if cl.decision.hasCompare {
		args = append(args, slog.Group("compare",
			"pref_usd", formatUSD(cl.decision.prefUSD), "other_usd", formatUSD(cl.decision.otherUSD), "threshold", cl.decision.threshold))
	}
	args = append(args, topOffersAttr(ranked, choice.Offer.ID, cl.machines), slog.Group("profiles", tries...))
	c.deps.Log.Info("offer_choice", args...)
}

func topOffersAttr(ranked []offercost.Ranked, chosenID int64, machines map[int64]machineCache) slog.Attr {
	var groups []any
	for _, r := range ranked {
		if r.Offer.ID == chosenID || len(groups) >= 5 {
			continue
		}
		groups = append(groups, offerAttr(strconv.Itoa(len(groups)), r, machines[r.Offer.MachineID]))
	}
	return slog.Group("top", groups...)
}

func offerAttr(key string, r offercost.Ranked, mc machineCache) slog.Attr {
	attrs := []any{
		"id", r.Offer.ID, "machine_id", r.Offer.MachineID, "host_id", r.Offer.HostID, "geo", r.Offer.Geolocation,
		"dph", formatUSD(r.Offer.Hourly.USD()), "download_s", r.Breakdown.DownloadSeconds,
		"download_usd", formatUSD(r.Breakdown.DownloadUSD.USD()), "session_usd", formatUSD(r.Breakdown.SessionUSD.USD()),
		"cache", string(mc.reason),
	}
	switch mc.reason {
	case reasonSeedable:
		attrs = append(attrs, "cache_volume_offer_id", mc.volumeOfferID, "cache_price_usd", formatUSD(mc.priceUSD), "cache_size_gb", mc.sizeGB)
	case reasonOverPriceCap, reasonOverBudget:
		attrs = append(attrs, "cache_price_usd", formatUSD(mc.priceUSD))
	}
	return slog.Group(key, attrs...)
}

func interruptible(cfg config.Controller) bool { return cfg.RentalType == provider.RentalInterruptible }

func horizon(cfg config.Controller) time.Duration {
	if cfg.IdleShutdownEnabled {
		return cfg.IdleShutdownTimeout
	}
	return cfg.MaxLifetime
}

func (c *Controller) warn(msg string, args ...any) {
	if c.deps.Log != nil {
		c.deps.Log.Warn(msg, args...)
	}
}

// Price and filter are asserted before the provider call so an over-cap offer never reaches it.
func dispatchCreate(ctx context.Context, c *Controller, e effCreate) {
	if err := c.deps.Budget.AssertPrice(e.offer.Hourly.USD(), c.deps.Config.MaxHourlyPriceUSD); err != nil {
		c.postEvent(Event{Kind: EvCreateFailed, Gen: e.gen, Err: err, Class: provider.Fatal})
		return
	}
	if !provider.Admit(e.offer, e.filter) {
		c.postEvent(Event{Kind: EvCreateFailed, Gen: e.gen, Err: errOfferOutsideFilter, Class: provider.Fatal})
		return
	}
	if e.breakdown.DiskGB <= 0 || e.breakdown.DiskGB < e.filter.MinDiskGB {
		c.postEvent(Event{Kind: EvCreateFailed, Gen: e.gen, Err: errDiskBelowModel, Class: provider.Fatal})
		return
	}
	seed, err := c.deps.WorkerSeed()
	if err != nil {
		c.postEvent(Event{Kind: EvCreateFailed, Gen: e.gen, Err: err, Class: provider.Fatal})
		return
	}
	key := c.deps.Worker.WorkerKey(seed, c.deps.InstallationID, e.gen)
	req := c.deps.Worker.BuildCreate(e.offer, e.profile, e.breakdown.DiskGB, e.label, key)
	req.BidPrice = e.offer.BidPrice
	req.Volume = c.volumeAttachFor(ctx, e.gen)
	id, err := c.deps.Provider.CreateInstance(ctx, req)
	dropped := false
	if err != nil && req.Volume != nil && refusedRequest(err) && !errors.Is(err, provider.ErrDuplicateLabel) {
		// A refused volume must not fail the start, and a retry with it
		// would pick the same volume again.
		req.Volume, dropped = nil, true
		id, err = c.deps.Provider.CreateInstance(ctx, req)
	}
	if err != nil {
		c.postEvent(Event{Kind: EvCreateFailed, Gen: e.gen, Err: err, Class: createClass(err), Duplicate: errors.Is(err, provider.ErrDuplicateLabel)})
		return
	}
	c.postEvent(Event{Kind: EvCreated, Gen: e.gen, ProviderID: id, VolumeDropped: dropped})
}

func createClass(err error) provider.Class {
	var perr *provider.Error
	if errors.As(err, &perr) {
		return perr.Class
	}
	return provider.Retryable
}

// A failed read posts nothing, so the next poll tick retries instead of this goroutine retrying blindly.
func dispatchGet(ctx context.Context, c *Controller, e effGet) {
	inst, err := c.deps.Provider.GetInstance(ctx, e.id)
	if err != nil {
		return
	}
	if inst.Status.Terminal() {
		c.logTerminal(e.gen, inst)
	}
	if !c.confirmPollStatus(e.gen, inst.Status.Terminal()) {
		return
	}
	c.postEvent(Event{
		Kind: EvProviderObserved, Gen: e.gen,
		Status: inst.Status, StatusMsg: inst.StatusMsg,
		SSHHost: inst.SSHHost, SSHPort: inst.SSHPort,
	})
}

// logTerminal records Vast's raw status words, which decide how a stopped bid instance must be mapped.
func (c *Controller) logTerminal(gen int64, inst provider.Instance) {
	c.warn("controller: terminal provider status", "gen", gen, "instance_id", inst.ID, "actual_status", inst.RawStatus,
		"intended_status", inst.IntendedStatus, "is_bid", inst.IsBid, "status_msg", inst.StatusMsg)
}

// confirmPollStatus holds back a terminal status until two consecutive gets
// for the same generation report one; a destroy is never one observation.
func (c *Controller) confirmPollStatus(gen int64, terminal bool) bool {
	c.pollTerminalMu.Lock()
	defer c.pollTerminalMu.Unlock()
	if gen != c.pollTerminalGen || !terminal {
		c.pollTerminalGen, c.pollTerminalSeen = gen, 0
	}
	if !terminal {
		return true
	}
	c.pollTerminalSeen++
	if c.pollTerminalSeen < 2 {
		return false
	}
	c.pollTerminalSeen = 0
	return true
}

// Dials the address the caller just observed, never one read back from
// the document. A repeat poll can start a second dial while the first
// is still in flight; only the one that lands first wins, so a late or duplicate success is closed instead of overwriting the live Conn.
func dispatchDial(ctx context.Context, c *Controller, e effDial) {
	conn, err := c.deps.Dialer.Dial(ctx, e.inst)
	if err != nil {
		if errors.Is(err, tunnel.ErrHostKeyMismatch) {
			c.postEvent(Event{Kind: EvWorkerFailed, Gen: e.gen, Err: err})
		}
		return
	}
	c.mu.Lock()
	stillBooting := e.gen == c.generation && c.state == Booting
	duplicate := stillBooting && c.conn != nil
	installed := c.conn
	if stillBooting && c.conn == nil {
		c.conn, installed = conn, conn
	}
	c.mu.Unlock()
	if !stillBooting {
		_ = conn.Close()
		return
	}
	if duplicate {
		// A second dial lands after an earlier one already installed a
		// Conn: close this one, but still re-post EvLinkUp against the
		// installed Conn so a dropped first EvLinkUp self-heals here
		// instead of stalling until StartupTimeout.
		_ = conn.Close()
	}
	c.postEvent(Event{Kind: EvLinkUp, Gen: e.gen, HostKey: installed.HostKey()})
}

// dispatchProbe is saga step 6. Unreachable/Loading posts nothing — the
// caller's own timer (poll while Loading, suspect while Ready/Serving)
// decides what a non-Ready result means; this function only reports success.
func dispatchProbe(ctx context.Context, c *Controller, e effProbe) {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return
	}
	seed, err := c.deps.WorkerSeed()
	if err != nil {
		return
	}
	key := c.deps.Worker.WorkerKey(seed, c.deps.InstallationID, e.gen)
	status, err := c.deps.Worker.Probe(ctx, conn.RoundTripper(), key, c.deps.ModelAlias)
	if err != nil || status != ProbeReady {
		return
	}
	c.postEvent(Event{Kind: EvHealthOK, Gen: e.gen})
}

// nextCreateAllowedAt paces creates after failures since the last Ready, skipping refused,
// cancelled and outbid ones: the first retry runs at once, the second after 1 min, later ones after 5 min.
func nextCreateAllowedAt(ops []store.Op) time.Time {
	n := 0
	var lastFinish time.Time
	for i := len(ops) - 1; i >= 0; i-- {
		op := ops[i]
		if !strings.HasPrefix(op.Key, "create-") {
			continue
		}
		if op.Outcome == "ready" {
			break
		}
		if op.Outcome == "refused" || op.Outcome == "cancelled" || op.Outcome == "outbid" {
			continue
		}
		n++
		if op.FinishedAt != nil && op.FinishedAt.After(lastFinish) {
			lastFinish = *op.FinishedAt
		}
	}
	switch {
	case n <= 1:
		return time.Time{}
	case n == 2:
		return lastFinish.Add(time.Minute)
	default:
		return lastFinish.Add(5 * time.Minute)
	}
}

// refusedRequest is a definitive 4xx: the provider created nothing, so a
// second create without the volume cannot make a second instance.
func refusedRequest(err error) bool {
	var perr *provider.Error
	return errors.As(err, &perr) && perr.Op == "create" && perr.Status >= 400 && perr.Status < 500 && perr.Status != 429
}
