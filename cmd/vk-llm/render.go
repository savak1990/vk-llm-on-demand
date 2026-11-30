package main

import (
	"fmt"
	"io"
	"text/tabwriter"
	"time"
)

func renderStatus(w io.Writer, doc statusDoc) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	defer func() { _ = tw.Flush() }()

	_, _ = fmt.Fprintf(tw, "Provider\t%s\n", doc.Provider)

	state := doc.State
	if implied, ok := stateImplied(doc.State); ok && doc.Desired != "" && doc.Desired != implied {
		state = fmt.Sprintf("%s (desired %s)", state, doc.Desired)
	}
	_, _ = fmt.Fprintf(tw, "State\t%s\n", state)

	switch {
	case doc.Instance == nil:
		_, _ = fmt.Fprintf(tw, "GPU\t—\n")
	case doc.Model.Profile != nil:
		gb := (doc.Model.Profile.GPURAMMiB + 512) / 1024
		_, _ = fmt.Fprintf(tw, "GPU\t%s (%d GB)\n", doc.Instance.GPU, gb)
	default:
		_, _ = fmt.Fprintf(tw, "GPU\t%s\n", doc.Instance.GPU)
	}

	if p := doc.Model.Profile; p != nil {
		_, _ = fmt.Fprintf(tw, "Model\t%s, profile %d × %d %s\n", doc.Model.Alias, p.Slots, p.ContextPerSlot, p.KVCacheType)
	} else {
		_, _ = fmt.Fprintf(tw, "Model\t%s (%d tokens per session)\n", doc.Model.Alias, doc.Model.ContextSize)
	}

	readyStr := "no"
	if doc.Ready {
		readyStr = "yes"
	}
	_, _ = fmt.Fprintf(tw, "Ready\t%s\n", readyStr)

	if t := doc.Throughput; t != nil {
		suffix := ""
		if doc.SlowHost != nil {
			suffix = fmt.Sprintf(" (below floor %.0f: replacing when idle)", doc.SlowHost.Floor)
		}
		_, _ = fmt.Fprintf(tw, "Speed\t%.1f tok/s generation, %.0f tok/s prompt%s\n", t.GeneratedTokensPerSecond, t.PromptTokensPerSecond, suffix)
	}

	switch {
	case doc.Instance == nil:
		_, _ = fmt.Fprintf(tw, "Price\t—\n")
	case doc.Instance.Prices != nil:
		p := doc.Instance.PriceUSDPerHour
		g := doc.Instance.Prices.GPUUSDPerHour
		_, _ = fmt.Fprintf(tw, "Price\t$%.2f/h (GPU $%.2f + storage $%.2f)\n", p, g, p-g)
	default:
		_, _ = fmt.Fprintf(tw, "Price\t$%.2f/h\n", doc.Instance.PriceUSDPerHour)
	}

	if doc.Instance != nil && doc.Instance.BidUSDPerHour > 0 {
		_, _ = fmt.Fprintf(tw, "Rental\tinterruptible, bid $%.2f/h\n", doc.Instance.BidUSDPerHour)
	}

	if doc.Instance != nil && doc.Instance.Prices != nil && doc.Cost.Selection != nil {
		s := doc.Cost.Selection
		_, _ = fmt.Fprintf(tw, "Download\t$%.2f (%.1f GB × $%.3f/GB, est. %s)\n",
			s.EstimatedDownloadUSD, float64(s.ModelBytes)/1e9, doc.Instance.Prices.DownloadUSDPerGB, formatDuration(s.EstimatedDownloadSeconds))
	}

	if doc.UptimeSeconds == 0 {
		_, _ = fmt.Fprintf(tw, "Uptime\t0s\n")
	} else {
		_, _ = fmt.Fprintf(tw, "Uptime\t%s\n", formatDuration(doc.UptimeSeconds))
	}

	costStr := fmt.Sprintf("$%.2f this instance, $%.2f / $%.2f this month (estimate)",
		doc.Cost.EstimatedInstanceUSD, doc.Cost.EstimatedMonthUSD, doc.Cost.BudgetMonthUSD)
	_, _ = fmt.Fprintf(tw, "Est. cost\t%s\n", costStr)

	for _, v := range doc.CacheVolumes {
		line := fmt.Sprintf("machine %d %s", v.MachineID, v.State)
		if v.ExpiresAt != nil {
			line += ", expires " + v.ExpiresAt.UTC().Format("01-02 15:04") + " UTC"
		}
		_, _ = fmt.Fprintf(tw, "Cache:\t%s\n", line)
	}

	if doc.LastInferenceFinishedAt == nil {
		_, _ = fmt.Fprintf(tw, "Last inference\tnever\n")
	} else {
		_, _ = fmt.Fprintf(tw, "Last inference\t%s\n", doc.LastInferenceFinishedAt.Local().Format(time.DateTime))
	}

	if doc.SecondsUntilIdleShutdown == nil {
		_, _ = fmt.Fprintf(tw, "Idle shutdown in\t—\n")
	} else {
		_, _ = fmt.Fprintf(tw, "Idle shutdown in\t%s\n", formatDuration(*doc.SecondsUntilIdleShutdown))
	}

	if doc.Unavailable != "" {
		_, _ = fmt.Fprintf(tw, "Unavailable\t%s\n", doc.Unavailable)
	}
}

func renderBudget(w io.Writer, doc statusDoc) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	defer func() { _ = tw.Flush() }()
	_, _ = fmt.Fprintf(tw, "Budget\t$%.2f / month\n", doc.Cost.BudgetMonthUSD)
	_, _ = fmt.Fprintf(tw, "Spent\t$%.2f this month (estimate)\n", doc.Cost.EstimatedMonthUSD)
}

func renderJSON(w io.Writer, raw []byte) {
	_, _ = w.Write(raw)
}

func formatDuration(seconds int64) string {
	d := time.Duration(seconds) * time.Second
	hours := d / time.Hour
	d -= hours * time.Hour
	minutes := d / time.Minute
	d -= minutes * time.Minute
	secs := d / time.Second

	if hours > 0 {
		return fmt.Sprintf("%dh%02dm%02ds", hours, minutes, secs)
	}
	if minutes > 0 {
		return fmt.Sprintf("%dm%02ds", minutes, secs)
	}
	return fmt.Sprintf("%ds", secs)
}

// Running/progressing states imply desired=RUNNING, stopping/stopped states
// imply desired=STOPPED; FAILED can occur under either desired value, so it
// implies neither (ok=false suppresses the mismatch display for it).
func stateImplied(state string) (desired string, ok bool) {
	switch state {
	case "ALLOCATING", "STARTING", "LOADING_MODEL", "READY":
		return "RUNNING", true
	case "STOPPED", "DRAINING", "DELETING":
		return "STOPPED", true
	default:
		return "", false
	}
}
