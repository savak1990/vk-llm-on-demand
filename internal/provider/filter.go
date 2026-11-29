package provider

import (
	"slices"
	"strings"
)

// Admit applies the price caps, the disk minimum and the denylist locally;
// the server filter is not the guarantee.
func Admit(o Offer, f OfferFilter) bool {
	if o.Hourly > f.MaxHourly || o.DownloadPerGB > f.MaxDownloadPerGB || o.StoragePerGBMonth > f.MaxStoragePerGBMonth {
		return false
	}
	if o.DiskSpaceGB < float64(f.MinDiskGB) {
		return false
	}
	if len(f.GPUNames) > 0 && !slices.Contains(f.GPUNames, o.GPUName) {
		return false
	}
	if o.GPURAMMiB < f.MinGPURAMMiB {
		return false
	}
	// Vast writes the country code last, as in "China, CN".
	for _, cc := range f.ExcludeCountries {
		if o.Geolocation == cc || strings.HasSuffix(o.Geolocation, ", "+cc) {
			return false
		}
	}
	return !slices.Contains(f.ExcludeMachineIDs, o.MachineID) && !slices.Contains(f.ExcludeHostIDs, o.HostID)
}

// Filter reuses offers' backing array; callers pass a slice they own.
func Filter(offers []Offer, f OfferFilter) []Offer {
	return slices.DeleteFunc(offers, func(o Offer) bool { return !Admit(o, f) })
}
