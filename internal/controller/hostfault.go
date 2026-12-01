package controller

import (
	"slices"
	"strings"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/provider"
	"github.com/savak1990/vk-llm-on-demand/internal/store"
)

const (
	hostBlockFaults = 3
	hostBlockTTL    = 90 * 24 * time.Hour
	// A machine that failed or ran slow once stays off for a month.
	machineDenyTTL = 30 * 24 * time.Hour
)

var hostFaultOutcomes = []string{"failed_status", "deadline", "server_failed", "host_error", "boot_timeout"}

// Only container-runtime failures blame the host; a pull error is our image reference.
func hostDaemonError(msg string) bool {
	return strings.Contains(msg, "OCI runtime create failed") || strings.Contains(msg, "failed to create task for container")
}

func hostErrorObserved(state State, ev Event) bool {
	return (state == Creating || state == Booting) && ev.Kind == EvProviderObserved &&
		ev.Status != provider.StatusOutbid && hostDaemonError(ev.StatusMsg)
}

// recordHostOutcome runs where a create op gets its final outcome. Faults
// reset only on Ready, so once a host reached three, any later fault (after
// its block expired) blocks it again.
func recordHostOutcome(d *store.Document, outcome string, now time.Time) {
	if d.Instance == nil || d.Instance.Offer.HostID == 0 {
		return
	}
	ready := outcome == "ready"
	if !ready && !slices.Contains(hostFaultOutcomes, outcome) {
		return
	}
	id := d.Instance.Offer.HostID
	h := hostFaultFor(d, id)
	switch {
	case ready:
		*h = store.HostFault{HostID: id, Ready: true, SlowInRow: h.SlowInRow}
	case h.Ready:
	default:
		h.Faults++
		if h.Faults >= hostBlockFaults {
			h.BlockedUntil = now.Add(hostBlockTTL)
			releaseHostVolumes(d, id, now)
		}
	}
}

func hostFaultFor(d *store.Document, id int64) *store.HostFault {
	i := slices.IndexFunc(d.HostFaults, func(h store.HostFault) bool { return h.HostID == id })
	if i < 0 {
		d.HostFaults = append(d.HostFaults, store.HostFault{HostID: id})
		i = len(d.HostFaults) - 1
	}
	return &d.HostFaults[i]
}

// recordSlowHost counts slow machines in a row; a Ready does not reset it,
// only a judged healthy rental on the same host does.
func recordSlowHost(d *store.Document, now time.Time) {
	if d.Instance == nil || d.Instance.Offer.HostID == 0 {
		return
	}
	id := d.Instance.Offer.HostID
	h := hostFaultFor(d, id)
	h.SlowInRow++
	if h.SlowInRow >= hostBlockFaults {
		h.BlockedUntil = now.Add(hostBlockTTL)
		releaseHostVolumes(d, id, now)
	}
}

func resetSlowHost(d *store.Document) bool {
	if d.Instance == nil || d.Instance.Offer.HostID == 0 {
		return false
	}
	id := d.Instance.Offer.HostID
	i := slices.IndexFunc(d.HostFaults, func(h store.HostFault) bool { return h.HostID == id })
	if i < 0 || d.HostFaults[i].SlowInRow == 0 {
		return false
	}
	d.HostFaults[i].SlowInRow = 0
	return true
}

func releaseHostVolumes(d *store.Document, host int64, now time.Time) {
	if d.Cache == nil {
		return
	}
	for i := range d.Cache.Volumes {
		if v := &d.Cache.Volumes[i]; v.HostID == host {
			markDeleting(v, now, "host_blocked")
		}
	}
}

func slowCountOf(d store.Document) int {
	if d.Instance == nil {
		return 0
	}
	for _, h := range d.HostFaults {
		if h.HostID == d.Instance.Offer.HostID {
			return h.SlowInRow
		}
	}
	return 0
}

func blockedHosts(doc store.Document, now time.Time) []int64 {
	var out []int64
	for _, h := range doc.HostFaults {
		if now.Before(h.BlockedUntil) {
			out = append(out, h.HostID)
		}
	}
	return out
}

func newlyBlocked(before, after store.Document, now time.Time) []store.HostFault {
	var out []store.HostFault
	for _, h := range after.HostFaults {
		if !now.Before(h.BlockedUntil) {
			continue
		}
		i := slices.IndexFunc(before.HostFaults, func(b store.HostFault) bool { return b.HostID == h.HostID })
		if i < 0 || !before.HostFaults[i].BlockedUntil.Equal(h.BlockedUntil) {
			out = append(out, h)
		}
	}
	return out
}
