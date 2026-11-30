package vastai

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/savak1990/vk-llm-on-demand/internal/provider"
)

func defaultFilter() provider.OfferFilter {
	return provider.OfferFilter{
		MinCPURAMGB:          32,
		MinCUDA:              12.8,
		MinDiskGB:            60,
		MaxHourly:            800000,  // $0.80
		MaxDownloadPerGB:     100000,  // $0.10
		MaxStoragePerGBMonth: 1000000, // $1.00
	}
}

func TestFilterBody(t *testing.T) { // AC2
	got, err := json.MarshalIndent(buildFilterBody(defaultFilter()), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/filter_default.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("filter body mismatch:\ngot:  %s\nwant: %s", got, want)
	}
}

func TestFilterBodyProfile(t *testing.T) { // AC2
	f := defaultFilter()
	f.GPUNames = []string{"RTX 6000Ada", "RTX PRO 5000"}
	f.MinGPURAMMiB = 48164
	got, err := json.MarshalIndent(buildFilterBody(f), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/filter_profile.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("filter body mismatch:\ngot:  %s\nwant: %s", got, want)
	}
}

func TestFilterBodyHosts(t *testing.T) {
	f := defaultFilter()
	f.ExcludeMachineIDs = []int64{146261}
	f.ExcludeHostIDs = []int64{388199}
	got, err := json.MarshalIndent(buildFilterBody(f), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/filter_hosts.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("filter body mismatch:\ngot:  %s\nwant: %s", got, want)
	}
}

func TestFilterBodyCountries(t *testing.T) {
	f := defaultFilter()
	f.Geolocation = []string{"US", "CA"}
	f.ExcludeCountries = []string{"CN"}
	got, err := json.MarshalIndent(buildFilterBody(f), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/filter_countries.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("filter body mismatch:\ngot:  %s\nwant: %s", got, want)
	}
}

func TestFilterBodyBid(t *testing.T) {
	f := defaultFilter()
	f.RentalType = provider.RentalInterruptible
	got, err := json.MarshalIndent(buildFilterBody(f), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/filter_bid.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("filter body mismatch:\ngot:  %s\nwant: %s", got, want)
	}
}
