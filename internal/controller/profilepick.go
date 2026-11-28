package controller

import (
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/config"
	"github.com/savak1990/vk-llm-on-demand/internal/offercost"
	"github.com/savak1990/vk-llm-on-demand/internal/store"
)

type profileNeed struct {
	profile  config.Profile
	need     int
	estimate int
}

type profileTry struct {
	key, reason string
	candidates  int
}

type profileChoice struct {
	index  int
	choice offercost.Ranked
	plan   cachePlan
	log    offerChoiceLog
	tries  []profileTry
}

var profileReasons = [...]string{"vram", "denied", "cache", "download"}

func profileNeeds(cfg config.Controller, fileBytes int64, doc store.Document, now time.Time) []profileNeed {
	v := offercost.VRAM{KVBytesPerTokenF16: cfg.Model.KVBytesPerTokenF16, PerSlotMiB: cfg.Model.PerSlotMiB,
		OverheadMiB: cfg.Model.OverheadMiB, MarginMiB: cfg.Selection.VRAMMarginMiB}
	out := make([]profileNeed, 0, len(cfg.Model.Profiles))
	for _, p := range cfg.Model.Profiles {
		n := offercost.NeedMiB(fileBytes, v, p.Slots, p.ContextPerSlot, p.KVCacheType)
		need := n
		for _, fl := range doc.VramFloors {
			if fl.ProfileKey == p.Key() && now.Before(fl.Until) {
				need = max(need, fl.MinGPURAMMiB)
			}
		}
		out = append(out, profileNeed{profile: p, need: need, estimate: n - cfg.Selection.VRAMMarginMiB})
	}
	return out
}

func pairDenied(doc store.Document, key, gpu string, ram int, now time.Time) bool {
	for _, e := range doc.PairDenylist {
		if e.ProfileKey == key && e.GPUName == gpu && e.GPURAMMiB == ram && now.Before(e.Until) {
			return true
		}
	}
	return false
}

// selectProfile walks the profiles in preference order. stage records the
// furthest filter any offer passed, so a losing profile names why it lost.
func (c *Controller) selectProfile(needs []profileNeed, ranked []offercost.Ranked, g cacheGather, doc store.Document, now time.Time) (profileChoice, bool) {
	maxDL := c.deps.Config.Selection.MaxDownload
	var tries []profileTry
	for i, n := range needs {
		key := n.profile.Key()
		var cand []offercost.Ranked
		stage := 0
		for _, r := range ranked {
			if r.Offer.GPURAMMiB < n.need {
				continue
			}
			stage = max(stage, 1)
			if pairDenied(doc, key, r.Offer.GPUName, r.Offer.GPURAMMiB, now) {
				continue
			}
			stage = max(stage, 2)
			_, hit := g.in.ready[r.Offer.MachineID]
			_, seed := g.in.seedable[r.Offer.MachineID]
			if (n.profile.Cache == "hit" && !hit) || (n.profile.Cache == "cacheable" && !hit && !seed) {
				continue
			}
			stage = max(stage, 3)
			if maxDL > 0 && !hit && time.Duration(r.Breakdown.DownloadSeconds)*time.Second > maxDL {
				continue
			}
			cand = append(cand, r)
		}
		if len(cand) == 0 {
			tries = append(tries, profileTry{key: key, reason: profileReasons[stage]})
			continue
		}
		choice, plan, log := c.pick(g, cand)
		tries = append(tries, profileTry{key: key, candidates: len(cand)})
		return profileChoice{index: i, choice: choice, plan: plan, log: log, tries: tries}, true
	}
	return profileChoice{tries: tries}, false
}
