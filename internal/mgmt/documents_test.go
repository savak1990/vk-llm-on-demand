package mgmt

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/config"
	"github.com/savak1990/vk-llm-on-demand/internal/controller"
	"github.com/savak1990/vk-llm-on-demand/internal/provider"
	"github.com/savak1990/vk-llm-on-demand/internal/store"
)

func TestBuildStatusDocumentReadySnapshot(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	readyAt := now.Add(-30 * time.Minute)
	deadline := now.Add(24 * time.Minute)
	snap := controller.Snapshot{
		Provider: "vastai", Public: "READY", Desired: "RUNNING", Generation: 7,
		GPUName: "L40S", MachineID: 12345, Hourly: provider.Money(710000),
		CreatedAt: readyAt, ReadyAt: &readyAt, IdleDeadline: &deadline,
		InstallationID: "4f2c1a9b0e77", LabelPrefix: "vkllm:4f2c1a9b0e77:",
		Profiles: []config.Profile{{ContextPerSlot: 32768}},
	}
	cfg := config.Mgmt{ProviderName: "vastai", ModelAlias: "qwen3.6-35b-a3b"}
	doc := buildStatusDocument(snap, cfg, now)

	if doc.State != "READY" || doc.Desired != "RUNNING" || !doc.Ready {
		t.Fatalf("doc = %+v", doc)
	}
	if doc.SecondsUntilIdleShutdown == nil || *doc.SecondsUntilIdleShutdown != 1440 {
		t.Fatalf("SecondsUntilIdleShutdown = %v, want 1440", doc.SecondsUntilIdleShutdown)
	}
	if doc.UptimeSeconds != 1800 {
		t.Fatalf("UptimeSeconds = %v, want 1800", doc.UptimeSeconds)
	}
	if doc.Instance == nil || doc.Instance.GPU != "L40S" || doc.Instance.MachineID != 12345 {
		t.Fatalf("Instance = %+v", doc.Instance)
	}
	if doc.Model.Alias != "qwen3.6-35b-a3b" || doc.Model.ContextSize != 32768 {
		t.Fatalf("Model = %+v", doc.Model)
	}
}

func TestBuildStatusDocumentStoppedSnapshot(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	snap := controller.Snapshot{Provider: "vastai", Public: "STOPPED", Desired: "STOPPED"}
	doc := buildStatusDocument(snap, config.Mgmt{}, now)
	if doc.Instance != nil || doc.IdleDeadline != nil || doc.SecondsUntilIdleShutdown != nil {
		t.Fatalf("stopped doc = %+v, want instance/idleDeadline/secondsUntilIdleShutdown all nil", doc)
	}
	if doc.UptimeSeconds != 0 || doc.Ready {
		t.Fatalf("doc = %+v", doc)
	}
}

func TestBuildStatusDocumentNextCreateAtOnlyWhenFuture(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Hour)
	future := now.Add(time.Minute)

	doc := buildStatusDocument(controller.Snapshot{NextCreateAt: past}, config.Mgmt{}, now)
	if doc.NextCreateAt != nil {
		t.Fatalf("NextCreateAt = %v, want nil for a past timestamp", doc.NextCreateAt)
	}
	doc = buildStatusDocument(controller.Snapshot{NextCreateAt: future}, config.Mgmt{}, now)
	if doc.NextCreateAt == nil || !doc.NextCreateAt.Equal(future) {
		t.Fatalf("NextCreateAt = %v, want %v", doc.NextCreateAt, future)
	}
	doc = buildStatusDocument(controller.Snapshot{}, config.Mgmt{}, now) // zero value
	if doc.NextCreateAt != nil {
		t.Fatalf("NextCreateAt = %v, want nil for the zero time", doc.NextCreateAt)
	}
}

func TestBuildCostDocument(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	createdAt := now.Add(-30 * time.Minute)
	balance := 12.5
	snap := controller.Snapshot{
		Hourly: provider.Money(710000), CreatedAt: createdAt,
		SpendInstanceUSD: 0.36, SpendMTDUSD: 3.42, ProviderBalanceUSD: &balance, BudgetMonthUSD: 30,
	}
	doc := buildCostDocument(snap, config.Mgmt{}, now)
	if !doc.Estimates || doc.PriceUSDPerHour != 0.71 || doc.UptimeSeconds != 1800 {
		t.Fatalf("doc = %+v", doc)
	}
	if doc.EstimatedInstanceUSD != 0.36 || doc.EstimatedMonthUSD != 3.42 || doc.BudgetMonthUSD != 30 {
		t.Fatalf("doc = %+v", doc)
	}
	if doc.ProviderBalanceUSD == nil || *doc.ProviderBalanceUSD != 12.5 {
		t.Fatalf("ProviderBalanceUSD = %v", doc.ProviderBalanceUSD)
	}
	if doc.Limitations == "" {
		t.Fatal("Limitations must be non-empty")
	}
}

func TestBuildCostDocumentNoInstance(t *testing.T) {
	doc := buildCostDocument(controller.Snapshot{BudgetMonthUSD: 30}, config.Mgmt{}, time.Now())
	if doc.PriceUSDPerHour != 0 || doc.EstimatedInstanceUSD != 0 || doc.ProviderBalanceUSD != nil {
		t.Fatalf("doc = %+v", doc)
	}
}

func TestStatusAndCostDocumentsCarryPricesBreakdownSelection(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	created := now.Add(-25 * time.Minute)
	snap := controller.Snapshot{
		Provider: "vastai", Public: "READY", GPUName: "RTX 6000Ada", MachineID: 40508, Hourly: provider.Money(615556),
		CreatedAt: created, InetDownMbps: 889.4,
		Prices:           &store.OfferPrices{GPUUSDPerHour: 0.56, StorageUSDPerGBMonth: 0.667, DownloadUSDPerGB: 0.039, UploadUSDPerGB: 0.039},
		Estimate:         &store.OfferEstimate{ModelBytes: 29_200_000_000, DiskGB: 60, HorizonSeconds: 1800, DownloadSeconds: 263, DownloadUSD: 1.14, SessionUSD: 1.49},
		SpendInstanceUSD: 1.40, SpendGPUUSD: 0.24, SpendStorageUSD: 0.02, SpendDownloadUSD: 1.14,
	}
	for name, raw := range map[string]any{
		"status": buildStatusDocument(snap, config.Mgmt{}, now),
		"cost":   buildCostDocument(snap, config.Mgmt{}, now),
	} {
		b, _ := json.Marshal(raw)
		for _, key := range []string{`"gpuUSD":0.24`, `"storageUSD":0.02`, `"downloadUSD":1.14`, `"estimatedDownloadSeconds":263`, `"estimatedSessionUSD":1.49`, `"estimatedDownloadUSD":1.14`, `"modelBytes":29200000000`} {
			if !strings.Contains(string(b), key) {
				t.Fatalf("%s document lacks %s: %s", name, key, b)
			}
		}
	}
	sd := buildStatusDocument(snap, config.Mgmt{}, now)
	if sd.Instance.Prices == nil || sd.Instance.Prices.DownloadUSDPerGB != 0.039 || sd.Instance.InetDownMbps != 889.4 {
		t.Fatalf("instance = %+v", sd.Instance)
	}
}

func TestStoppedDocumentHasNoBreakdown(t *testing.T) {
	doc := buildStatusDocument(controller.Snapshot{Public: "STOPPED"}, config.Mgmt{}, time.Now())
	if doc.Cost.Breakdown != nil || doc.Cost.Selection != nil {
		t.Fatalf("stopped cost = %+v, want no breakdown or selection", doc.Cost)
	}
}

func TestResultFor(t *testing.T) {
	cases := []struct {
		op, public, want string
	}{
		{"start", "READY", "already_running"},
		{"start", "ALLOCATING", "accepted"},
		{"start", "STOPPED", "accepted"}, // e.g. desired=RUNNING during a create backoff
		{"stop", "STOPPED", "already_stopped"},
		{"stop", "DRAINING", "accepted"},
	}
	for _, c := range cases {
		if got := resultFor(c.op, controller.Snapshot{Public: c.public}); got != c.want {
			t.Errorf("resultFor(%q, %q) = %q, want %q", c.op, c.public, got, c.want)
		}
	}
}

func TestBuildStatusDocumentGeolocationAndProgress(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	snap := controller.Snapshot{
		Public: "LOADING_MODEL", CreatedAt: now, Geolocation: "Sweden",
		DownloadedBytes: 500, ModelBytes: 1000, WorkerStages: []string{"download_begin"},
	}
	doc := buildStatusDocument(snap, config.Mgmt{}, now)
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	for _, want := range []string{`"geolocation":"Sweden"`, `"progress":{"downloadedBytes":500,"modelBytes":1000,"workerStages":["download_begin"]}`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("doc = %s, want it to contain %s", raw, want)
		}
	}
}

func TestBuildStatusDocumentNoGeolocationOrProgress(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	snap := controller.Snapshot{Public: "READY", CreatedAt: now}
	doc := buildStatusDocument(snap, config.Mgmt{}, now)
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	for _, unwanted := range []string{`"geolocation"`, `"progress"`} {
		if strings.Contains(string(raw), unwanted) {
			t.Fatalf("doc = %s, want no %s key", raw, unwanted)
		}
	}
}

func TestStatusDocumentBudgetFromSnapshot(t *testing.T) {
	doc := buildStatusDocument(controller.Snapshot{BudgetMonthUSD: 40}, config.Mgmt{}, time.Now())
	if doc.Cost.BudgetMonthUSD != 40 {
		t.Fatalf("Cost.BudgetMonthUSD = %v, want 40 (from the snapshot)", doc.Cost.BudgetMonthUSD)
	}
}

func TestCostDocumentStorage(t *testing.T) {
	doc := buildCostDocument(controller.Snapshot{StorageMTDUSD: 1.25}, config.Mgmt{}, time.Unix(0, 0))
	if doc.EstimatedStorageUSD != 1.25 {
		t.Fatalf("EstimatedStorageUSD = %v", doc.EstimatedStorageUSD)
	}
}

func TestStatusDocumentCacheVolumes(t *testing.T) {
	exp := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	snap := controller.Snapshot{Public: "STOPPED", CacheVolumes: []store.CacheVolume{{Label: "vkllm_x_v1", VolumeID: 9, MachineID: 40508, State: store.CacheReady, ExpiresAt: &exp}}}
	doc := buildStatusDocument(snap, config.Mgmt{}, time.Unix(0, 0))
	if len(doc.CacheVolumes) != 1 || doc.CacheVolumes[0].MachineID != 40508 || doc.CacheVolumes[0].State != "ready" || !doc.CacheVolumes[0].ExpiresAt.Equal(exp) {
		t.Fatalf("CacheVolumes = %+v", doc.CacheVolumes)
	}
}

func TestStatusModelProfile(t *testing.T) {
	p := store.Profile{Slots: 4, ContextPerSlot: 262144, KVCacheType: "q8_0", GPURAMMiB: 73415}
	snap := controller.Snapshot{Profile: &p, Profiles: []config.Profile{{Slots: 4, ContextPerSlot: 262144, KVCacheType: "q8_0", Cache: "any"}}}
	doc := buildStatusDocument(snap, config.Mgmt{ModelAlias: "inkling-2-mini"}, time.Now())
	if doc.Model.ContextSize != 262144 || doc.Model.Profile == nil || len(doc.Model.Profiles) != 1 {
		t.Fatalf("model = %+v", doc.Model)
	}
	idle := buildStatusDocument(controller.Snapshot{Profiles: snap.Profiles}, config.Mgmt{ModelAlias: "inkling-2-mini"}, time.Now())
	if idle.Model.ContextSize != 262144 || idle.Model.Profile != nil {
		t.Fatalf("idle model = %+v", idle.Model)
	}
}

func TestBuildRentalsDocumentNewestFirst(t *testing.T) {
	mark := time.Unix(100, 0)
	snap := controller.Snapshot{Rentals: []store.Rental{{Gen: 1, MarkAt: &mark}, {Gen: 2}}}
	doc := buildRentalsDocument(snap)
	if len(doc.Rentals) != 2 || doc.Rentals[0].Gen != 2 || doc.Rentals[1].Gen != 1 || doc.Rentals[1].MarkAt != nil {
		t.Fatalf("rentals = %+v", doc.Rentals)
	}
	if snap.Rentals[0].MarkAt == nil {
		t.Fatal("buildRentalsDocument changed the snapshot")
	}
}

func TestBuildRentalsDocumentLiveSpeedForRunningRental(t *testing.T) {
	ended := time.Unix(100, 0)
	snap := controller.Snapshot{
		Generation: 2, Throughput: &controller.Throughput{GeneratedTokensPerSecond: 41.83},
		Rentals: []store.Rental{{Gen: 1, EndedAt: &ended, TokensPerSecond: 3.4}, {Gen: 2}},
	}
	doc := buildRentalsDocument(snap)
	if doc.Rentals[0].TokensPerSecond != 41.8 || doc.Rentals[1].TokensPerSecond != 3.4 {
		t.Fatalf("rentals = %+v", doc.Rentals)
	}
}

func TestStatusDocumentThroughput(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	snap := controller.Snapshot{Public: "READY", Throughput: &controller.Throughput{GeneratedTokensPerSecond: 41.8, PromptTokensPerSecond: 1250}}
	raw, _ := json.Marshal(buildStatusDocument(snap, config.Mgmt{}, now))
	if want := `"throughput":{"generatedTokensPerSecond":41.8,"promptTokensPerSecond":1250}`; !strings.Contains(string(raw), want) {
		t.Fatalf("doc = %s, want it to contain %s", raw, want)
	}
	raw, _ = json.Marshal(buildStatusDocument(controller.Snapshot{Public: "STOPPED"}, config.Mgmt{}, now))
	if strings.Contains(string(raw), "throughput") {
		t.Fatalf("doc = %s, want no throughput", raw)
	}
}
