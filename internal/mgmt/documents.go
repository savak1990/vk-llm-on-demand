package mgmt

import (
	"encoding/json"
	"math"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/config"
	"github.com/savak1990/vk-llm-on-demand/internal/controller"
	"github.com/savak1990/vk-llm-on-demand/internal/store"
)

const limitationsText = "Estimates only; provider billing is authoritative. Upload bandwidth and the worker image pull are not counted."

type instanceDoc struct {
	GPU             string             `json:"gpu"`
	MachineID       int64              `json:"machineId"`
	PriceUSDPerHour float64            `json:"priceUSDPerHour"`
	BidUSDPerHour   float64            `json:"bidUSDPerHour,omitempty"`
	Geolocation     string             `json:"geolocation,omitempty"`
	CreatedAt       time.Time          `json:"createdAt"`
	ReadyAt         *time.Time         `json:"readyAt"`
	Prices          *store.OfferPrices `json:"prices,omitempty"`
	InetDownMbps    float64            `json:"inetDownMbps"`
	Cache           string             `json:"cache,omitempty"`
}

type progressDoc struct {
	DownloadedBytes int64    `json:"downloadedBytes,omitempty"`
	ModelBytes      int64    `json:"modelBytes,omitempty"`
	WorkerStages    []string `json:"workerStages,omitempty"`
}

type throughputDoc struct {
	GeneratedTokensPerSecond float64 `json:"generatedTokensPerSecond"`
	PromptTokensPerSecond    float64 `json:"promptTokensPerSecond"`
}

type modelDoc struct {
	Alias       string           `json:"alias"`
	ContextSize int              `json:"contextSize"` // kept for older vk-llm binaries
	Profile     *store.Profile   `json:"profile,omitempty"`
	Profiles    []config.Profile `json:"profiles"`
}

type breakdownDoc struct {
	GPUUSD      float64 `json:"gpuUSD"`
	StorageUSD  float64 `json:"storageUSD"`
	DownloadUSD float64 `json:"downloadUSD"`
}

type selectionDoc struct {
	ModelBytes               int64   `json:"modelBytes"`
	HorizonSeconds           int64   `json:"horizonSeconds"`
	EstimatedDownloadSeconds int64   `json:"estimatedDownloadSeconds"`
	EstimatedDownloadUSD     float64 `json:"estimatedDownloadUSD"`
	EstimatedSessionUSD      float64 `json:"estimatedSessionUSD"`
}

type costSummary struct {
	EstimatedInstanceUSD float64       `json:"estimatedInstanceUSD"`
	EstimatedMonthUSD    float64       `json:"estimatedMonthUSD"`
	BudgetMonthUSD       float64       `json:"budgetMonthUSD"`
	Breakdown            *breakdownDoc `json:"breakdown,omitempty"`
	Selection            *selectionDoc `json:"selection,omitempty"`
}

type cacheVolumeDoc struct {
	MachineID int64      `json:"machineId"`
	State     string     `json:"state"`
	ExpiresAt *time.Time `json:"expiresAt"`
}

type statusDocument struct {
	Provider                 string           `json:"provider"`
	State                    string           `json:"state"`
	Desired                  string           `json:"desired"`
	Generation               int64            `json:"generation"`
	Instance                 *instanceDoc     `json:"instance"`
	Model                    modelDoc         `json:"model"`
	Ready                    bool             `json:"ready"`
	UptimeSeconds            int64            `json:"uptimeSeconds"`
	LastInferenceFinishedAt  *time.Time       `json:"lastInferenceFinishedAt"`
	IdleDeadline             *time.Time       `json:"idleDeadline"`
	SecondsUntilIdleShutdown *int64           `json:"secondsUntilIdleShutdown"`
	Cost                     costSummary      `json:"cost"`
	Unavailable              string           `json:"unavailable"`
	NextCreateAt             *time.Time       `json:"nextCreateAt"`
	InstallationID           string           `json:"installationId"`
	LabelPrefix              string           `json:"labelPrefix"`
	Result                   string           `json:"result,omitempty"`
	Progress                 *progressDoc     `json:"progress,omitempty"`
	CacheVolumes             []cacheVolumeDoc `json:"cacheVolumes,omitempty"`
	Throughput               *throughputDoc   `json:"throughput,omitempty"`
	SlowHost                 *slowHostDoc     `json:"slowHost,omitempty"`
}

type slowHostDoc struct {
	TokensPerSecond float64 `json:"tokensPerSecond"`
	Floor           float64 `json:"floor"`
}

type costDocument struct {
	Estimates            bool          `json:"estimates"`
	PriceUSDPerHour      float64       `json:"priceUSDPerHour"`
	UptimeSeconds        int64         `json:"uptimeSeconds"`
	EstimatedInstanceUSD float64       `json:"estimatedInstanceUSD"`
	EstimatedMonthUSD    float64       `json:"estimatedMonthUSD"`
	EstimatedStorageUSD  float64       `json:"estimatedStorageUSD"`
	BudgetMonthUSD       float64       `json:"budgetMonthUSD"`
	ProviderBalanceUSD   *float64      `json:"providerBalanceUSD"`
	Limitations          string        `json:"limitations"`
	Breakdown            *breakdownDoc `json:"breakdown,omitempty"`
	Selection            *selectionDoc `json:"selection,omitempty"`
}

func buildStatusDocument(snap controller.Snapshot, cfg config.Mgmt, now time.Time) statusDocument {
	model := modelDoc{Alias: cfg.ModelAlias, Profile: snap.Profile, Profiles: snap.Profiles}
	switch {
	case snap.Profile != nil:
		model.ContextSize = snap.Profile.ContextPerSlot
	case len(snap.Profiles) > 0:
		model.ContextSize = snap.Profiles[0].ContextPerSlot
	}
	doc := statusDocument{
		Provider: snap.Provider, State: snap.Public, Desired: snap.Desired,
		Generation: snap.Generation, Model: model,
		Ready: snap.Public == "READY", Cost: costSummary{
			EstimatedInstanceUSD: snap.SpendInstanceUSD, EstimatedMonthUSD: snap.SpendMTDUSD, BudgetMonthUSD: snap.BudgetMonthUSD,
		},
		Unavailable: snap.Unavailable, InstallationID: snap.InstallationID, LabelPrefix: snap.LabelPrefix,
	}
	if !snap.CreatedAt.IsZero() {
		doc.Instance = &instanceDoc{
			GPU: snap.GPUName, MachineID: snap.MachineID, PriceUSDPerHour: snap.Hourly.USD(),
			BidUSDPerHour: snap.BidPrice.USD(),
			Geolocation:   snap.Geolocation, CreatedAt: snap.CreatedAt, ReadyAt: snap.ReadyAt,
			Prices: snap.Prices, InetDownMbps: snap.InetDownMbps,
		}
		if snap.CacheHit {
			doc.Instance.Cache = "hit"
		}
		doc.UptimeSeconds = int64(now.Sub(snap.CreatedAt).Seconds())
	}
	if snap.DownloadedBytes != 0 || snap.ModelBytes != 0 || len(snap.WorkerStages) != 0 {
		doc.Progress = &progressDoc{
			DownloadedBytes: snap.DownloadedBytes, ModelBytes: snap.ModelBytes, WorkerStages: snap.WorkerStages,
		}
	}
	if t := snap.Throughput; t != nil {
		doc.Throughput = &throughputDoc{GeneratedTokensPerSecond: t.GeneratedTokensPerSecond, PromptTokensPerSecond: t.PromptTokensPerSecond}
	}
	if v := snap.SlowHost; v != nil {
		doc.SlowHost = &slowHostDoc{TokensPerSecond: v.TokensPerSecond, Floor: v.Floor}
	}
	for _, v := range snap.CacheVolumes {
		doc.CacheVolumes = append(doc.CacheVolumes, cacheVolumeDoc{MachineID: v.MachineID, State: v.State, ExpiresAt: v.ExpiresAt})
	}
	doc.Cost.Breakdown, doc.Cost.Selection = breakdownOf(snap), selectionOf(snap)
	doc.LastInferenceFinishedAt = snap.LastInferenceFinishedAt
	if snap.Public == "READY" {
		doc.IdleDeadline = snap.IdleDeadline
	}
	if doc.IdleDeadline != nil {
		secs := int64(doc.IdleDeadline.Sub(now).Seconds())
		if secs < 0 {
			secs = 0
		}
		doc.SecondsUntilIdleShutdown = &secs
	}
	if !snap.NextCreateAt.IsZero() && snap.NextCreateAt.After(now) {
		t := snap.NextCreateAt
		doc.NextCreateAt = &t
	}
	return doc
}

func buildCostDocument(snap controller.Snapshot, _ config.Mgmt, now time.Time) costDocument {
	doc := costDocument{
		Estimates: true, EstimatedMonthUSD: snap.SpendMTDUSD, BudgetMonthUSD: snap.BudgetMonthUSD,
		ProviderBalanceUSD: snap.ProviderBalanceUSD, Limitations: limitationsText,
		EstimatedStorageUSD: snap.StorageMTDUSD,
	}
	if !snap.CreatedAt.IsZero() {
		doc.PriceUSDPerHour = snap.Hourly.USD()
		doc.UptimeSeconds = int64(now.Sub(snap.CreatedAt).Seconds())
		doc.EstimatedInstanceUSD = snap.SpendInstanceUSD
	}
	doc.Breakdown, doc.Selection = breakdownOf(snap), selectionOf(snap)
	return doc
}

func breakdownOf(snap controller.Snapshot) *breakdownDoc {
	if snap.CreatedAt.IsZero() {
		return nil
	}
	return &breakdownDoc{GPUUSD: snap.SpendGPUUSD, StorageUSD: snap.SpendStorageUSD, DownloadUSD: snap.SpendDownloadUSD}
}

func selectionOf(snap controller.Snapshot) *selectionDoc {
	e := snap.Estimate
	if snap.CreatedAt.IsZero() || e == nil {
		return nil
	}
	return &selectionDoc{
		ModelBytes: e.ModelBytes, HorizonSeconds: e.HorizonSeconds, EstimatedDownloadSeconds: e.DownloadSeconds,
		EstimatedDownloadUSD: e.DownloadUSD, EstimatedSessionUSD: e.SessionUSD,
	}
}

type rentalsDocument struct {
	Rentals []store.Rental `json:"rentals"`
}

func buildRentalsDocument(snap controller.Snapshot) rentalsDocument {
	out := make([]store.Rental, 0, len(snap.Rentals))
	for i := len(snap.Rentals) - 1; i >= 0; i-- {
		r := snap.Rentals[i]
		r.MarkAt = nil
		if r.Gen == snap.Generation && r.EndedAt == nil && snap.Throughput != nil {
			r.TokensPerSecond = math.Round(snap.Throughput.GeneratedTokensPerSecond*10) / 10
		}
		out = append(out, r)
	}
	return rentalsDocument{Rentals: out}
}

// resultFor classifies an op against the snapshot the caller already
// holds, so start/stop never need a second controller call just to
// tell "already there" apart from "just requested".
func resultFor(op string, snap controller.Snapshot) string {
	switch {
	case op == "start" && snap.Public == "READY":
		return "already_running"
	case op == "stop" && snap.Public == "STOPPED":
		return "already_stopped"
	default:
		return "accepted"
	}
}

// errorBody marshals the management API's fixed error shape; reason
// is omitted when empty.
func errorBody(code, message, reason string) []byte {
	doc := struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Reason  string `json:"reason,omitempty"`
		} `json:"error"`
	}{}
	doc.Error.Code = code
	doc.Error.Message = message
	doc.Error.Reason = reason
	b, _ := json.Marshal(doc)
	return b
}
