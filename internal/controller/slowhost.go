package controller

import (
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/store"
)

const (
	slowCheckMinTokens = 500
	slowHostDenyTTL    = 30 * 24 * time.Hour
)

// judgeSpeed compares the lifetime decode rate of gen with the model's floor
// once enough tokens give a stable reading.
func (c *Controller) judgeSpeed(gen int64, tp Throughput) {
	floor := c.deps.Config.Model.MinDecodeTokensPerSecond
	if floor <= 0 || gen == 0 {
		return
	}
	c.throughputMu.Lock()
	slow := c.slowGen == gen || (tp.GeneratedTokens >= slowCheckMinTokens && tp.GeneratedTokensPerSecond < floor)
	healthy := !slow && tp.GeneratedTokens >= slowCheckMinTokens && c.healthyGen != gen
	if slow {
		c.slowGen = gen
	}
	if healthy {
		c.healthyGen = gen
	}
	c.throughputMu.Unlock()
	switch {
	case slow:
		c.postEvent(Event{Kind: EvSlowHost, Gen: gen, TokensPerSecond: tp.GeneratedTokensPerSecond})
	case healthy:
		c.postEvent(Event{Kind: EvHostHealthy, Gen: gen})
	}
}

func slowVerdict(d *store.Document, ev Event, f Facts) {
	d.MachineDenylist = append(d.MachineDenylist, store.DenyEntry{MachineID: d.Instance.Offer.MachineID, Until: f.Now.Add(slowHostDenyTTL)})
	recordSlowHost(d, f.Now)
	d.Instance.SlowHost = &store.SlowHostVerdict{TokensPerSecond: ev.TokensPerSecond, Floor: f.Cfg.Model.MinDecodeTokensPerSecond, At: f.Now}
}
