package provider

import "slices"

const cent = Money(10_000)

// Reprice turns bid-search offers into the price we pay: min_bid plus the
// margin, rounded up to the cent, plus the offer's storage part.
func Reprice(offers []Offer, marginPercent int) []Offer {
	offers = slices.DeleteFunc(offers, func(o Offer) bool { return o.MinBid <= 0 })
	for i := range offers {
		o := &offers[i]
		storage := Money(0)
		if o.DphBase > 0 && o.DphBase <= o.Hourly {
			storage = o.Hourly - o.DphBase
		}
		scaled := int64(o.MinBid) * int64(100+marginPercent)
		bid := Money((scaled + 100*int64(cent) - 1) / (100 * int64(cent)) * int64(cent))
		o.BidPrice, o.DphBase, o.Hourly = bid, bid, bid+storage
	}
	return offers
}
