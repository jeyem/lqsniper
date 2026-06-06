// Package monitor follows the live price of open positions. Each Sync event on a
// pair carries fresh reserves → a fresh price; the monitor tracks that price
// against the entry and against the running peak (the high-water mark the
// trailing stop keys off). It only TRACKS — the sell decisions live in the
// trailing-sell step that consumes this state.
package monitor

import "math/big"

// PriceFromReserves is the pool price as a raw reserve ratio: base per target.
// We deliberately skip decimal normalization — decimals are constant for a pair,
// so they cancel in every comparison the monitor makes (gain vs entry, drop from
// peak). Working in raw ratios keeps the math decimal-free and self-contained.
// Exported so the sandbox buy records the entry price with the SAME formula the
// monitor tracks live, keeping entry and live prices directly comparable.
func PriceFromReserves(reserveBase, reserveTarget *big.Int) float64 {
	if reserveTarget.Sign() == 0 {
		return 0
	}
	r, _ := new(big.Float).Quo(
		new(big.Float).SetInt(reserveBase),
		new(big.Float).SetInt(reserveTarget),
	).Float64()
	return r
}

// tracker follows one position's price: the entry reference, the latest price,
// and the peak. All exit ratios are derived from these.
type tracker struct {
	entry float64
	peak  float64
	last  float64
}

func newTracker(entry float64) *tracker {
	return &tracker{entry: entry, peak: entry, last: entry}
}

// update records a new price and lifts the peak if it's a new high.
func (t *tracker) update(price float64) {
	t.last = price
	if price > t.peak {
		t.peak = price
	}
}

// gainVsEntry is the fractional change from entry (0.10 == +10%). Drives the
// take-profit tiers.
func (t *tracker) gainVsEntry() float64 {
	if t.entry == 0 {
		return 0
	}
	return t.last/t.entry - 1
}

// dropFromPeak is the fractional change from the peak (-0.20 == 20% below the
// high). Drives the trailing stop.
func (t *tracker) dropFromPeak() float64 {
	if t.peak == 0 {
		return 0
	}
	return t.last/t.peak - 1
}
