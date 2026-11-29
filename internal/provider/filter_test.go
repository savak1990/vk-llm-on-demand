// internal/provider/filter_test.go
package provider

import "testing"

func TestAdmitTable(t *testing.T) {
	f := OfferFilter{MaxHourly: 800000, MaxDownloadPerGB: 100000, MaxStoragePerGBMonth: 1000000, MinDiskGB: 60, ExcludeMachineIDs: []int64{99}, ExcludeHostIDs: []int64{388199}}
	atCaps := Offer{ID: 1, MachineID: 10, HostID: 7, Hourly: 800000, DownloadPerGB: 100000, StoragePerGBMonth: 1000000, DiskSpaceGB: 60}
	cases := []struct {
		name string
		mut  func(*Offer)
		want bool
	}{
		{"at every cap", func(*Offer) {}, true},
		{"hourly above cap", func(o *Offer) { o.Hourly++ }, false},
		{"download above cap", func(o *Offer) { o.DownloadPerGB++ }, false},
		{"storage above cap", func(o *Offer) { o.StoragePerGBMonth++ }, false},
		{"disk below minimum", func(o *Offer) { o.DiskSpaceGB = 59.9 }, false},
		{"denylisted machine", func(o *Offer) { o.MachineID = 99 }, false},
		{"blocked host", func(o *Offer) { o.HostID = 388199 }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := atCaps
			c.mut(&o)
			if got := Admit(o, f); got != c.want {
				t.Fatalf("Admit = %v, want %v for %+v", got, c.want, o)
			}
		})
	}
}

func TestAdmitGPU(t *testing.T) {
	f := OfferFilter{MaxHourly: 700000, MaxDownloadPerGB: 100000, MaxStoragePerGBMonth: 1000000,
		GPUNames: []string{"RTX 6000Ada"}, MinGPURAMMiB: 48164}
	ok := Offer{GPUName: "RTX 6000Ada", GPURAMMiB: 49140, Hourly: 640000}
	if !Admit(ok, f) {
		t.Fatal("admitted offer rejected")
	}
	small := ok
	small.GPURAMMiB = 48000
	if Admit(small, f) {
		t.Fatal("offer below MinGPURAMMiB admitted")
	}
	other := ok
	other.GPUName = "CMP 170HX"
	if Admit(other, f) {
		t.Fatal("offer outside the allow-list admitted")
	}
	f.GPUNames = nil
	if !Admit(other, f) {
		t.Fatal("an empty allow-list must not filter names")
	}
}

func TestFilterKeepsInputOrder(t *testing.T) {
	f := OfferFilter{MaxHourly: 800000}
	offers := []Offer{{ID: 3, Hourly: 700000}, {ID: 1, Hourly: 900000}, {ID: 2, Hourly: 500000}}
	got := Filter(offers, f)
	if len(got) != 2 || got[0].ID != 3 || got[1].ID != 2 {
		t.Fatalf("Filter = %+v, want ids [3 2] in input order", got)
	}
}

func TestAdmitExcludesCountries(t *testing.T) {
	f := OfferFilter{MaxHourly: 800000, ExcludeCountries: []string{"CN"}}
	for geo, want := range map[string]bool{"China, CN": false, "Guangxi Zhuangzu, CN": false, "CN": false, "Japan, JP": true, "": true} {
		if got := Admit(Offer{Geolocation: geo, Hourly: 500000}, f); got != want {
			t.Fatalf("Admit(%q) = %v, want %v", geo, got, want)
		}
	}
}
