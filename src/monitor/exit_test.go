package monitor

import (
	"math/big"
	"testing"
	"time"

	"lqsniper/src/config"
)

var wei = big.NewInt(1_000_000_000_000_000_000) // 1e18

func e18(n int64) *big.Int { return new(big.Int).Mul(big.NewInt(n), wei) }

func defaultExit() config.ExitConfig {
	return config.ExitConfig{
		StopLossPercent:         25,
		MaxHoldSeconds:          180,
		TrailingStopPercent:     25,
		RugLiquidityDropPercent: 40,
		Recover:                 config.RecoverLeg{GainPercent: 100, BasePercent: 110},
	}
}

func only(t *testing.T, ds []decision, reason string) decision {
	t.Helper()
	if len(ds) != 1 {
		t.Fatalf("want 1 decision (%s), got %d: %+v", reason, len(ds), ds)
	}
	if ds[0].Reason != reason {
		t.Fatalf("want reason %q, got %q", reason, ds[0].Reason)
	}
	return ds[0]
}

// near reports whether two wei amounts agree within tol (big.Float rounding in
// the dynamic recover sizing is sub-wei-relative; tol absorbs it).
func near(a, b, tol *big.Int) bool {
	d := new(big.Int).Sub(a, b)
	d.Abs(d)
	return d.Cmp(tol) <= 0
}

// The README example: 0.1 BNB → 10,000 NEW (entry price 1e-5). Price runs to
// 2.2x; recovering capital + 10% should dynamically size to ~5,000 tokens.
func TestRecoverSizing(t *testing.T) {
	s := newSeller(defaultExit(), e18(0).Add(e18(0), big.NewInt(1e17))) // 0.1 BNB = 1e17 wei

	d := only(t, s.evaluate(signal{
		gain:      1.2,    // +120% vs entry
		dropPeak:  0,      // at a fresh high
		price:     2.2e-5, // entry 1e-5 * 2.2
		age:       10 * time.Second,
		remaining: e18(10000),
	}), "recover")

	want := e18(5000)
	if !near(d.Tokens, want, e18(1)) { // within 1 token
		t.Errorf("recover size: got %s want ~%s", d.Tokens, want)
	}
	if !s.recovered {
		t.Error("recover leg should set recovered (fires once)")
	}
}

// After recover fires, a 25%+ pullback from peak dumps the remaining free bag.
func TestTrailingAfterRecover(t *testing.T) {
	s := newSeller(defaultExit(), big.NewInt(1e17))

	rec := only(t, s.evaluate(signal{gain: 1.2, dropPeak: 0, price: 2.2e-5, remaining: e18(10000)}), "recover")
	held := new(big.Int).Sub(e18(10000), rec.Tokens)

	// Trailing is unconditional: even before any recover, a 25%+ pullback from the
	// peak dumps the WHOLE position (the full 10,000 still held).
	fresh := newSeller(defaultExit(), big.NewInt(1e17))
	d0 := only(t, fresh.evaluate(signal{gain: 0.5, dropPeak: -0.30, price: 1.5e-5, remaining: e18(10000)}), "trailing_stop")
	if d0.Tokens.Cmp(e18(10000)) != 0 {
		t.Errorf("trailing before recover should dump all 10000, got %s", d0.Tokens)
	}

	// Now a 30% drop from peak on the de-risked seller dumps the bag.
	d := only(t, s.evaluate(signal{gain: 0.6, dropPeak: -0.30, price: 1.6e-5, remaining: held}), "trailing_stop")
	if d.Tokens.Cmp(held) != 0 {
		t.Errorf("trailing should dump all %s held, got %s", held, d.Tokens)
	}
}

// Rug guard outranks everything and dumps the whole bag.
func TestRugDumpsAll(t *testing.T) {
	s := newSeller(defaultExit(), big.NewInt(1e17))
	d := only(t, s.evaluate(signal{gain: 2.0, dropPeak: 0, price: 3e-5, liqDrop: -0.50, remaining: e18(10000)}), "rug")
	if d.Tokens.Cmp(e18(10000)) != 0 {
		t.Errorf("rug should dump all, got %s", d.Tokens)
	}
}

func TestStopLoss(t *testing.T) {
	s := newSeller(defaultExit(), big.NewInt(1e17))
	only(t, s.evaluate(signal{gain: -0.30, price: 7e-6, remaining: e18(10000)}), "stop_loss")
}

// Time exit is a universal backstop: it fires for a stalled token, and still
// fires on a de-risked free bag that goes flat (so it can't be held forever).
func TestTimeExit(t *testing.T) {
	s := newSeller(defaultExit(), big.NewInt(1e17))
	only(t, s.evaluate(signal{gain: 0.05, price: 1.05e-5, age: 200 * time.Second, remaining: e18(10000)}), "time_exit")

	// After recover, an old, flat bag (no trailing trip, no rug) still time-exits.
	done := newSeller(defaultExit(), big.NewInt(1e17))
	rec := only(t, done.evaluate(signal{gain: 1.2, price: 2.2e-5, remaining: e18(10000)}), "recover")
	held := new(big.Int).Sub(e18(10000), rec.Tokens)
	d := only(t, done.evaluate(signal{gain: 1.1, dropPeak: -0.05, price: 2.1e-5, age: 999 * time.Second, remaining: held}), "time_exit")
	if d.Tokens.Cmp(held) != 0 {
		t.Errorf("time exit should dump the whole free bag %s, got %s", held, d.Tokens)
	}
}

// Nothing fires while a position is up but below the recover trigger and off no peak.
func TestNoActionWhenQuiet(t *testing.T) {
	s := newSeller(defaultExit(), big.NewInt(1e17))
	if ds := s.evaluate(signal{gain: 0.5, dropPeak: -0.05, price: 1.5e-5, age: 30 * time.Second, remaining: e18(10000)}); len(ds) != 0 {
		t.Errorf("want no decisions, got %+v", ds)
	}
}
