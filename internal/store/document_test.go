package store

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestIsFresh(t *testing.T) {
	d, err := NewDocument("4f2c1a9b0e77")
	if err != nil {
		t.Fatalf("NewDocument: %v", err)
	}
	if !d.IsFresh() {
		t.Error("new document should be fresh")
	}
	d.Generation = 3
	if d.IsFresh() {
		t.Error("document with generation 3 should not be fresh")
	}
}

func TestNewDocumentRejectsBadID(t *testing.T) {
	for _, id := range []string{"", "Has-Caps", "has:colon", "-leading-dash", "0123456789012345678901234567890123"} {
		if _, err := NewDocument(id); err == nil {
			t.Errorf("NewDocument(%q): want error, got nil", id)
		}
	}
	if _, err := NewDocument("4f2c1a9b0e77"); err != nil {
		t.Errorf("NewDocument(valid): %v", err)
	}
}

func TestBudgetMonthUSDRoundTrip(t *testing.T) {
	var legacy Document
	if err := json.Unmarshal([]byte(`{"schemaVersion":2,"installationId":"iid","desired":"STOPPED"}`), &legacy); err != nil {
		t.Fatalf("unmarshal legacy: %v", err)
	}
	if legacy.BudgetMonthUSD != nil {
		t.Fatalf("legacy BudgetMonthUSD = %v, want nil", *legacy.BudgetMonthUSD)
	}

	v := 40.0
	b, err := json.Marshal(Document{BudgetMonthUSD: &v})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back Document
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back.BudgetMonthUSD == nil || *back.BudgetMonthUSD != 40 {
		t.Fatalf("round trip = %v, want 40", back.BudgetMonthUSD)
	}
}

func TestDocumentOldJSONHasNoOriginOrGeo(t *testing.T) {
	var d Document
	if err := json.Unmarshal([]byte(`{"schemaVersion":2,"installationId":"iid","instance":{"offer":{"machineId":1,"gpu":"L40S"}}}`), &d); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if d.StartOrigin != "" || d.Instance.Offer.Geo != "" {
		t.Fatalf("StartOrigin %q Geo %q, want both empty", d.StartOrigin, d.Instance.Offer.Geo)
	}
	d.StartOrigin, d.Instance.Offer.Geo = "demand", "Sweden"
	b, _ := json.Marshal(d)
	if !bytes.Contains(b, []byte(`"startOrigin":"demand"`)) || !bytes.Contains(b, []byte(`"geo":"Sweden"`)) {
		t.Fatalf("marshal lost fields: %s", b)
	}
}

func TestDocumentWithoutRentals(t *testing.T) {
	d, err := Decode([]byte(`{"schemaVersion":2,"installationId":"4f2c1a9b0e77","desired":"STOPPED"}`))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if d.Rentals != nil {
		t.Fatalf("Rentals = %v, want nil", d.Rentals)
	}
	b, err := Encode(d)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if strings.Contains(string(b), `"rentals"`) {
		t.Fatalf("encoded document has a rentals key: %s", b)
	}
}

func TestCacheRoundTripAndNullCompat(t *testing.T) {
	d, err := Decode([]byte(`{"schemaVersion":2,"installationId":"abc","desired":"STOPPED","cache":null}`))
	if err != nil || d.Cache != nil {
		t.Fatalf("Decode null cache: %+v, %v", d.Cache, err)
	}
	exp := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	d.Cache = &CacheState{Volumes: []CacheVolume{{Label: "vkllm_abc_v11", VolumeID: 987, MachineID: 40508, State: CacheReady, SizeGB: 34, StorageUSDPerGBMonth: 0.4, ExpiresAt: &exp}}}
	b, err := Encode(d)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	got, err := Decode(b)
	if err != nil || got.Cache == nil || len(got.Cache.Volumes) != 1 || got.Cache.Volumes[0].VolumeID != 987 || !got.Cache.Volumes[0].ExpiresAt.Equal(exp) {
		t.Fatalf("round trip = %+v, %v", got.Cache, err)
	}
}

func TestProfileFieldsRoundTripAndOmit(t *testing.T) {
	d, _ := NewDocument("iid")
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"pairDenylist", "vramFloors", "serverFailedInRow"} {
		if strings.Contains(string(b), k) {
			t.Fatalf("empty %s serialized: %s", k, b)
		}
	}
	p := Profile{Slots: 4, ContextPerSlot: 262144, KVCacheType: "q8_0", Cache: "any", NeedMiB: 48164, EstimateMiB: 46116, GPURAMMiB: 49140}
	if p.Key() != "4x262144-q8_0" {
		t.Fatalf("Key = %q", p.Key())
	}
	until := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	d.Instance = &Instance{Profile: &p, Offer: Offer{GPURAMMiB: 49140, GPUMemBwGBps: 763, DLPerf: 113}}
	d.PairDenylist = []PairDeny{{ProfileKey: p.Key(), GPUName: "RTX 6000Ada", GPURAMMiB: 49140, Until: until}}
	d.VramFloors = []VramFloor{{ProfileKey: p.Key(), MinGPURAMMiB: 49141, Until: until}}
	d.ServerFailedInRow = 1
	d.Rentals = []Rental{{Gen: 1, Profile: &p, VRAMUsedMiB: 45000, VRAMTotalMiB: 49140, KVBufMiB: 8704, TokensPerSecond: 61.5}}
	b, err = json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var back Document
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if *back.Instance.Profile != p || back.VramFloors[0].MinGPURAMMiB != 49141 || back.Rentals[0].KVBufMiB != 8704 || back.ServerFailedInRow != 1 {
		t.Fatalf("round trip lost fields: %s", b)
	}
}
