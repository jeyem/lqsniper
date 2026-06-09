package monitor

import (
	"math/big"
	"time"

	"lqsniper/src/config"
)

// signal is the snapshot the exit strategy decides from. gain and dropPeak are
// fractional (0.10 == +10%, -0.20 == 20% below); price is the live raw ratio
// (base per target) used to size the dynamic recover sell; liqDrop is the base
// reserve vs its peak (-0.40 == 40% of the liquidity gone); age is time since
// entry; remaining is the tokens still held.
type signal struct {
	gain      float64
	dropPeak  float64
	price     float64
	liqDrop   float64
	age       time.Duration
	remaining *big.Int
}

// seller turns signals into sell decisions for one position. It keeps only the
// state a decision needs across ticks: the entry capital (sizes the recover
// leg) and whether recover has already fired (so it fires at most once). The
// trailing stop and time exit are always on regardless. It decides; it does not
// execute — the caller records or fires the returned decisions.
type seller struct {
	cfg       config.ExitConfig
	entryBase *big.Int // base capital spent at entry, wei — sizes the recover sell
	recovered bool     // recover leg already fired → don't fire it again
}

func newSeller(cfg config.ExitConfig, entryBase *big.Int) *seller {
	return &seller{cfg: cfg, entryBase: entryBase}
}

// decision is one sell the strategy wants: how many tokens and why.
type decision struct {
	Tokens *big.Int
	Reason string
}

// evaluate returns the sells to make for the given signal, in priority order:
//
//	rug guard → stop loss → time exit → recover leg → trailing stop.
//
// The first three are emergencies/floors that dump everything held and return
// immediately. Recover scales out once to bank capital. The trailing stop is
// ALWAYS active (recover or not): it dumps whatever is still held on a pullback
// from the peak — a profit-protecting reversal exit, not just a free-bag trailer.
// Sizes are clamped to what's held, so nothing can oversell.
func (s *seller) evaluate(sig signal) []decision {
	if sig.remaining == nil || sig.remaining.Sign() <= 0 {
		return nil
	}
	all := func(reason string) []decision {
		return []decision{{Tokens: new(big.Int).Set(sig.remaining), Reason: reason}}
	}

	// 1. Rug guard — base reserve collapsed (LP pull). Highest priority.
	if s.cfg.RugLiquidityDropPercent > 0 && sig.liqDrop <= -s.cfg.RugLiquidityDropPercent/100 {
		return all("rug")
	}
	// 2. Stop loss — hard floor vs entry.
	if s.cfg.StopLossPercent > 0 && sig.gain <= -s.cfg.StopLossPercent/100 {
		return all("stop_loss")
	}
	// 3. Time exit — past the max hold, dump whatever's left. A universal
	//    backstop: a de-risked free bag that just goes flat (never reverses enough
	//    to trip the trailing stop, never rugs) still gets realized instead of
	//    being held forever.
	if s.cfg.MaxHoldSeconds > 0 && sig.age >= time.Duration(s.cfg.MaxHoldSeconds)*time.Second {
		return all("time_exit")
	}

	var out []decision
	held := new(big.Int).Set(sig.remaining)

	// 4. Recover leg — fire once; sell just enough to bank the target capital.
	if !s.recovered && s.cfg.Recover.BasePercent > 0 && sig.gain >= s.cfg.Recover.GainPercent/100 {
		amt := tokensForBase(s.entryBase, s.cfg.Recover.BasePercent, sig.price)
		if amt.Cmp(held) > 0 {
			amt = new(big.Int).Set(held)
		}
		if amt.Sign() > 0 {
			out = append(out, decision{Tokens: amt, Reason: "recover"})
			held.Sub(held, amt)
		}
		s.recovered = true // de-risked: arm trailing even if the clamp left nothing
	}

	// 5. Trailing stop — ALWAYS active, recover or not: dump whatever is still held
	//    on a pullback of TrailingStopPercent from the peak. Early on (peak ≈ entry)
	//    it behaves like the stop loss; as the price ratchets up it becomes a
	//    profit-protecting reversal exit. After a recover leg, `held` is just the
	//    free bag, so it trails only that.
	if held.Sign() > 0 && s.cfg.TrailingStopPercent > 0 && sig.dropPeak <= -s.cfg.TrailingStopPercent/100 {
		out = append(out, decision{Tokens: new(big.Int).Set(held), Reason: "trailing_stop"})
	}
	return out
}

// tokensForBase returns how many target tokens to sell to realize `percent` of
// entryBase at `price` (base per target, raw ratio): (entryBase * percent/100) / price.
// Decimals cancel — entryBase is base wei and price is base-wei per target-wei,
// so the result is target wei. Returns 0 on a non-positive price.
func tokensForBase(entryBase *big.Int, percent, price float64) *big.Int {
	if price <= 0 || entryBase == nil {
		return big.NewInt(0)
	}
	target := new(big.Float).Mul(new(big.Float).SetInt(entryBase), big.NewFloat(percent/100))
	n := new(big.Float).Quo(target, big.NewFloat(price))
	out, _ := n.Int(nil)
	if out.Sign() < 0 {
		return big.NewInt(0)
	}
	return out
}
