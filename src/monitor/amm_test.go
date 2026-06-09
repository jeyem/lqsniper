package monitor

import (
	"math/big"
	"testing"
)

// With no fee, swapping an amount equal to the input reserve must return exactly
// half the output reserve — a clean constant-product checkpoint (k preserved).
func TestAmountOutNoFeeExact(t *testing.T) {
	got := AmountOut(big.NewInt(1000), big.NewInt(1000), big.NewInt(2000), 0)
	if got.Cmp(big.NewInt(1000)) != 0 {
		t.Errorf("got %s, want 1000", got)
	}
}

// A trade tiny relative to the pool fills ~ at mid (reserveOut/reserveIn), minus
// the fee — price impact is negligible, so AmountOut ≈ amountIn/mid.
func TestAmountOutSmallTradeNearMid(t *testing.T) {
	in := e18(1) // 0.1% of a deep 1000/1000 pool, mid = 1.0
	got := AmountOut(in, e18(1000), e18(1000), 25)

	// Expect a hair under 1e18, dominated by the 0.25% fee — within (0.99e18, 1e18].
	lo := new(big.Int).Mul(big.NewInt(99), big.NewInt(1e16)) // 0.99e18
	if got.Cmp(lo) <= 0 || got.Cmp(wei) > 0 {
		t.Errorf("got %s, want within (%s, %s]", got, lo, wei)
	}
}

// The 宇漂 launch from the log: a 3 WBNB / 50M-token pool, buying 0.05 WBNB. Spot
// math says ~833,333 tokens; the curve + 0.25% fee gives strictly fewer. This is
// the entry slippage the sandbox currently misses.
func TestAmountOutBelowSpotFill(t *testing.T) {
	reserveBase := e18(3)                                          // 3 WBNB
	reserveTarget := new(big.Int).Mul(big.NewInt(50_000_000), wei) // 50,000,000 tokens
	baseIn := new(big.Int).Div(e18(5), big.NewInt(100))            // 0.05 WBNB

	spot := new(big.Int).Div( // baseIn · T / B — the no-impact fill ≈ 833,333e18
		new(big.Int).Mul(baseIn, reserveTarget),
		reserveBase,
	)

	got := AmountOut(baseIn, reserveBase, reserveTarget, 25)
	if got.Sign() <= 0 {
		t.Fatalf("got non-positive fill %s", got)
	}
	if got.Cmp(spot) >= 0 {
		t.Errorf("AMM fill %s must be below spot fill %s (slippage+fee)", got, spot)
	}
}

// A dead/rugged pool (a reserve at zero) fills nothing — this is what lets the
// monitor mark a position to a real loss instead of a frozen mid price.
func TestAmountOutDeadPoolZero(t *testing.T) {
	if got := AmountOut(e18(1), big.NewInt(0), e18(1000), 25); got.Sign() != 0 {
		t.Errorf("zero reserveIn: got %s, want 0", got)
	}
	if got := AmountOut(e18(1), e18(1000), big.NewInt(0), 25); got.Sign() != 0 {
		t.Errorf("zero reserveOut: got %s, want 0", got)
	}
	if got := AmountOut(big.NewInt(0), e18(1000), e18(1000), 25); got.Sign() != 0 {
		t.Errorf("zero amountIn: got %s, want 0", got)
	}
}
