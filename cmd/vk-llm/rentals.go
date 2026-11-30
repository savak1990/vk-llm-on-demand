package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"text/tabwriter"
	"time"
)

type rentalDoc struct {
	Gen          int64            `json:"gen"`
	StartedAt    time.Time        `json:"startedAt"`
	Origin       string           `json:"origin"`
	ReadyAt      *time.Time       `json:"readyAt"`
	Outcome      string           `json:"outcome"`
	Geo          string           `json:"geo"`
	DPH          float64          `json:"dph"`
	RentalType   string           `json:"rentalType"`
	BidPrice     float64          `json:"bidPrice"`
	Stages       map[string]int64 `json:"stages"`
	DownloadMBps float64          `json:"downloadMBps"`
	Profile      *struct {
		Slots          int `json:"slots"`
		ContextPerSlot int `json:"contextPerSlot"`
		EstimateMiB    int `json:"estimateMiB"`
	} `json:"profile"`
	VRAMUsedMiB     int     `json:"vramUsedMiB"`
	TokensPerSecond float64 `json:"tokensPerSecond"`
}

type rentalsDoc struct {
	Rentals []rentalDoc `json:"rentals"`
}

func cmdRentals(c *client, stdout, stderr io.Writer, jsonOut bool) int {
	res, code, err := c.rentals(context.Background())
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return code
	}
	if jsonOut {
		renderJSON(stdout, res.raw)
		return 0
	}
	var doc rentalsDoc
	if err := json.Unmarshal(res.raw, &doc); err != nil {
		_, _ = fmt.Fprintln(stderr, "decode rentals:", err)
		return 1
	}
	renderRentals(stdout, doc.Rentals)
	return 0
}

func renderRentals(w io.Writer, rentals []rentalDoc) {
	if len(rentals) == 0 {
		_, _ = fmt.Fprintln(w, "No rentals recorded yet.")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "GEN\tSTARTED\tORIGIN\tWHERE\t$/H\tPROFILE\tVRAM\tBOOT\tDOWNLOAD\tLOAD\tTOTAL\tTOK/S\tOUTCOME")
	for _, r := range rentals {
		origin := r.Origin
		if origin == "" {
			origin = "explicit"
		}
		download := stageMMSS(r.Stages, "download")
		if download != "-" && r.DownloadMBps > 0 {
			download += fmt.Sprintf(" %.1fMB/s", r.DownloadMBps)
		}
		total := "-"
		if r.ReadyAt != nil {
			total = mmss(int64(r.ReadyAt.Sub(r.StartedAt).Round(time.Second) / time.Second))
		}
		speed := "-"
		if r.TokensPerSecond > 0 {
			speed = fmt.Sprintf("%.1f", r.TokensPerSecond)
		}
		outcome := r.Outcome
		if outcome == "" {
			outcome = "starting"
		}
		profile, vram := "-", "-"
		if r.Profile != nil {
			profile = fmt.Sprintf("%d×%d", r.Profile.Slots, r.Profile.ContextPerSlot)
			if r.VRAMUsedMiB > 0 {
				vram = fmt.Sprintf("%d/%d", r.Profile.EstimateMiB, r.VRAMUsedMiB)
			}
		}
		price := fmt.Sprintf("%.3f", r.DPH)
		if r.BidPrice > 0 {
			price += fmt.Sprintf(" (bid %.2f)", r.BidPrice)
		}
		_, _ = fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			r.Gen, r.StartedAt.UTC().Format("01-02 15:04")+" UTC", origin, r.Geo, price, profile, vram,
			stageMMSS(r.Stages, "boot"), download, stageMMSS(r.Stages, "load"), total, speed, outcome)
	}
	_ = tw.Flush()
}

func stageMMSS(stages map[string]int64, name string) string {
	v, ok := stages[name]
	if !ok {
		return "-"
	}
	return mmss(v)
}

func mmss(seconds int64) string {
	return fmt.Sprintf("%d:%02d", seconds/60, seconds%60)
}
