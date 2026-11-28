package controller

import (
	"regexp"
	"slices"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/store"
)

const (
	maxServerFailures = 2
	serverFailureTTL  = 24 * time.Hour
)

var oomLine = regexp.MustCompile(`(?i)out of memory|failed to allocate`)

func opOpen(d *store.Document, key string) bool {
	op := findOp(d, key)
	return op != nil && (op.Outcome == "" || op.Outcome == "created")
}

func spawnedNotHealthy(s []string) bool {
	return slices.Contains(s, "server_spawn") && !slices.Contains(s, "server_healthy")
}

// serverFailure records a llama-server exit before Ready. An out-of-memory
// load asks for a bigger card for this profile and does not count toward
// the stop; any other failure denies the pair and counts.
func serverFailure(d *store.Document, loadLog []string, now time.Time) {
	key := createOpKey(d.Generation)
	p := d.Instance.Profile
	until := now.Add(serverFailureTTL)
	if p != nil && slices.ContainsFunc(loadLog, oomLine.MatchString) {
		finishOp(d, key, "server_oom", now)
		floor := p.GPURAMMiB + 1
		var kept []store.VramFloor
		for _, fl := range d.VramFloors {
			switch {
			case !now.Before(fl.Until):
			case fl.ProfileKey == p.Key():
				floor = max(floor, fl.MinGPURAMMiB)
			default:
				kept = append(kept, fl)
			}
		}
		d.VramFloors = append(kept, store.VramFloor{ProfileKey: p.Key(), MinGPURAMMiB: floor, Until: until})
		return
	}
	finishOp(d, key, "server_failed", now)
	if p != nil {
		live := slices.DeleteFunc(slices.Clone(d.PairDenylist), func(e store.PairDeny) bool { return !now.Before(e.Until) })
		d.PairDenylist = append(live, store.PairDeny{ProfileKey: p.Key(), GPUName: d.Instance.Offer.GPU, GPURAMMiB: p.GPURAMMiB, Until: until})
	}
	d.ServerFailedInRow++
	if d.ServerFailedInRow >= maxServerFailures {
		d.Desired = store.DesiredStopped
	}
}
