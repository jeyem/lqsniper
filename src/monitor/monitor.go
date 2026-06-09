// Package monitor follows the live price of open positions. Each Sync event on a
// pair carries fresh reserves → a fresh price; the monitor tracks that price
// against the entry and against the running peak (the high-water mark the
// trailing stop keys off). It only TRACKS — the sell decisions live in the
// trailing-sell step that consumes this state.
package monitor

import "math/big"

// tracker follows one position's price: the entry reference, the latest price,
// and the peak. All exit ratios are derived from these.
type tracker struct {
	entry float64
	peak  float64
	last  float64
}

// feeDen is the basis-point denominator for AmountOut's swap fee.
const feeDen = 10000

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

// AmountOut is the exact Uniswap/PancakeSwap V2 router output for swapping
// amountIn of the input token into the output token, given the pool's reserves
// and swap fee:
//
//	out = (amountIn·(feeDen−feeBps)·reserveOut) / (reserveIn·feeDen + amountIn·(feeDen−feeBps))
//
// feeBps is the pool's swap fee in basis points (PancakeSwap V2 = 25 → 0.25%;
// Uniswap V2 = 30). All amounts are wei (*big.Int), so there's no precision
// loss. Unlike PriceFromReserves (the marginal mid price), this walks the
// constant-product curve, so a non-trivial amountIn yields LESS than mid — that
// price impact is exactly what makes a sandbox fill honest (an entry buys fewer
// tokens; dumping a bag into a thin/dead pool returns less base). Returns 0 if
// amountIn or either reserve is non-positive — an empty/rugged pool fills nothing.
func AmountOut(amountIn, reserveIn, reserveOut *big.Int, feeBps int64) *big.Int {
	if amountIn == nil || reserveIn == nil || reserveOut == nil ||
		amountIn.Sign() <= 0 || reserveIn.Sign() <= 0 || reserveOut.Sign() <= 0 {
		return big.NewInt(0)
	}
	inWithFee := new(big.Int).Mul(amountIn, big.NewInt(feeDen-feeBps)) // amountIn·(feeDen−feeBps)
	numerator := new(big.Int).Mul(inWithFee, reserveOut)               // ·reserveOut
	denominator := new(big.Int).Mul(reserveIn, big.NewInt(feeDen))     // reserveIn·feeDen
	denominator.Add(denominator, inWithFee)                            // + amountIn·(feeDen−feeBps)
	return numerator.Div(numerator, denominator)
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
