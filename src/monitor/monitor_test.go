package monitor

import (
	"math"
	"math/big"
	"testing"
)

func approx(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestPriceFromReserves(t *testing.T) {
	if got := PriceFromReserves(big.NewInt(3), big.NewInt(2)); !approx(got, 1.5) {
		t.Errorf("3/2: got %v want 1.5", got)
	}
	// realistic magnitudes: 6 base (1e18) against 10e9 tokens (1e18) → 6e-10
	base := new(big.Int).Mul(big.NewInt(6), big.NewInt(1e18))
	target := new(big.Int).Mul(big.NewInt(10_000_000_000), big.NewInt(1e18))
	if got := PriceFromReserves(base, target); !approx(got, 6e-10) {
		t.Errorf("realistic: got %v want 6e-10", got)
	}
	// zero target must not divide-by-zero
	if got := PriceFromReserves(big.NewInt(5), big.NewInt(0)); got != 0 {
		t.Errorf("zero target: got %v want 0", got)
	}
}

// token0 is the lower address, so whether the base is token0 flips purely on the
// base/target address comparison — that's how the monitor orients Sync reserves.
func TestIsBaseToken0(t *testing.T) {
	low := "0x0000000000000000000000000000000000000001"
	high := "0x0000000000000000000000000000000000000002"

	if !isBaseToken0(low, high) {
		t.Error("base lower than target should be token0")
	}
	if isBaseToken0(high, low) {
		t.Error("base higher than target should not be token0")
	}
	// case-insensitive: same address either casing resolves identically
	if isBaseToken0("0xABc0000000000000000000000000000000000000", "0xabc0000000000000000000000000000000000000") {
		t.Error("equal addresses: base is not strictly lower")
	}
}

// Peak only ratchets up; gain is vs entry, drop is vs peak — the two signals the
// tiered exit needs.
func TestTrackerPeakAndRatios(t *testing.T) {
	tr := newTracker(100)

	tr.update(150) // new high
	if !approx(tr.gainVsEntry(), 0.5) {
		t.Errorf("gain at 150: got %v want 0.5", tr.gainVsEntry())
	}
	if !approx(tr.dropFromPeak(), 0) {
		t.Errorf("drop at peak: got %v want 0", tr.dropFromPeak())
	}

	tr.update(120) // pulled back from the 150 peak
	if tr.peak != 150 {
		t.Errorf("peak should stay 150, got %v", tr.peak)
	}
	if !approx(tr.gainVsEntry(), 0.2) {
		t.Errorf("gain at 120: got %v want 0.2", tr.gainVsEntry())
	}
	if !approx(tr.dropFromPeak(), -0.2) { // 120/150 - 1
		t.Errorf("drop from peak: got %v want -0.2", tr.dropFromPeak())
	}
}
