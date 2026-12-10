package payment_provider

import "math"

// ToMinorUnits converts a MAJOR-unit amount (₦, $ …) into integer minor units
// (kobo, cents). It ROUNDS half away from zero instead of truncating:
// binary floats cannot represent most decimal fractions exactly, so
// 8192.22*100 evaluates to 819221.9999999999 and a plain int64() conversion
// charged/refunded/transferred one kobo short (819221). Every amount that
// crosses a gateway boundary, and every amount comparison in the settlement
// path, MUST go through this helper so both sides agree to the kobo.
func ToMinorUnits(amount float64) int64 {
	return int64(math.Round(amount * 100))
}

// FromMinorUnits converts integer minor units (kobo) back to major units.
func FromMinorUnits(minor int64) float64 {
	return float64(minor) / 100
}

// SameAmount reports whether two major-unit amounts are identical once
// expressed in integer minor units — the only comparison the settlement
// guards may use (never a float tolerance window).
func SameAmount(a, b float64) bool {
	return ToMinorUnits(a) == ToMinorUnits(b)
}
