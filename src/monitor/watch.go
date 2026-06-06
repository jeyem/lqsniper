package monitor

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"math/big"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"

	"lqsniper/src/config"
	"lqsniper/src/decoder"
	"lqsniper/src/store"
)

// tickInterval is the heartbeat that drives time/staleness exits. A token that
// stops trading emits no Sync, so a price-only loop would never re-evaluate it;
// the ticker guarantees the exit strategy is checked even on a silent pair.
const tickInterval = 5 * time.Second

// Monitor follows the live price of open positions via their pair Sync events,
// runs the exit strategy against each, and records the resulting sells. It
// reuses the shared ethclient; it never opens its own RPC connection. It also
// keeps a running realized-P&L tally per base token (BNB and USDT can't be
// summed, so each base is tallied separately).
type Monitor struct {
	client *ethclient.Client
	exit   config.ExitConfig
	store  *store.Store

	mu  sync.Mutex
	pnl map[string]*basePnL // base symbol → cumulative realized P&L over closed positions
}

// basePnL is the cumulative result of closed positions for one base token.
type basePnL struct {
	invested *big.Int // Σ entry base spent
	returned *big.Int // Σ base received from sells
	trades   int
}

func New(client *ethclient.Client, exit config.ExitConfig, st *store.Store) *Monitor {
	return &Monitor{client: client, exit: exit, store: st, pnl: map[string]*basePnL{}}
}

// addRealized folds one closed position into the per-base tally and returns the
// new cumulative figures for logging.
func (m *Monitor) addRealized(base string, invested, returned *big.Int) (trades int, cumInvested, cumReturned *big.Int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.pnl[base]
	if p == nil {
		p = &basePnL{invested: new(big.Int), returned: new(big.Int)}
		m.pnl[base] = p
	}
	p.invested.Add(p.invested, invested)
	p.returned.Add(p.returned, returned)
	p.trades++
	return p.trades, new(big.Int).Set(p.invested), new(big.Int).Set(p.returned)
}

// Watch tracks one position until it fully exits, ctx is cancelled, or the
// subscription fails. It blocks, so run it per position in its own goroutine.
// Two clocks drive it: each Sync carries fresh reserves (price + liquidity
// reference for the rug guard), and a ticker forces a re-check so time-based
// exits fire even when the pair goes silent. On each, it builds a signal, runs
// the exit strategy, and records + logs any sells (with profit), reporting the
// position's net and the running cumulative when it fully closes.
func (m *Monitor) Watch(ctx context.Context, p store.Position) error {
	baseFirst := isBaseToken0(p.BaseAddress, p.Token)

	ch := make(chan types.Log, 8)
	sub, err := m.client.SubscribeFilterLogs(ctx, ethereum.FilterQuery{
		Addresses: []common.Address{common.HexToAddress(p.Pair)},
		Topics:    [][]common.Hash{{decoder.SyncTopic}},
	}, ch)
	if err != nil {
		return fmt.Errorf("monitor: sync subscribe %s: %w", p.Symbol, err)
	}
	defer sub.Unsubscribe()

	tr := newTracker(p.EntryPrice)
	sell := newSeller(m.exit, p.BaseIn)
	remaining := new(big.Int).Set(p.TokensRemaining)
	totalBaseOut := new(big.Int)    // base realized across this position's sells
	var lastBase, peakBase *big.Int // base reserve now / its high-water, for the rug guard

	// act runs the exit strategy against the current state, records and logs any
	// sells, and shrinks the local remaining. Returns true once the position is
	// drained, logging the position's net result and the running cumulative.
	act := func() bool {
		decisions := sell.evaluate(signal{
			gain:      tr.gainVsEntry(),
			dropPeak:  tr.dropFromPeak(),
			price:     tr.last,
			liqDrop:   reserveDrop(lastBase, peakBase),
			age:       time.Now().UTC().Sub(p.EntryTime),
			remaining: remaining,
		})
		for _, d := range decisions {
			baseOut := mulFloat(d.Tokens, tr.last) // spot: tokens sold * current price
			if err := m.store.RecordSell(store.Sell{
				PositionID: p.ID, Time: time.Now().UTC(),
				TokensSold: d.Tokens, BaseOut: baseOut, Price: tr.last, Reason: d.Reason,
			}); err != nil {
				log.Printf("[monitor] %s record sell failed: %v", p.Symbol, err)
			}
			totalBaseOut.Add(totalBaseOut, baseOut)
			remaining.Sub(remaining, d.Tokens)
			log.Printf("[monitor] %s SELL %s profit=%+.1f%% returned=%.0f%% of capital (age=%s)",
				p.Symbol, d.Reason, tr.gainVsEntry()*100, ratioPct(baseOut, p.BaseIn),
				time.Now().UTC().Sub(p.EntryTime).Round(time.Second))
		}
		if remaining.Sign() <= 0 {
			trades, cumIn, cumOut := m.addRealized(p.Base, p.BaseIn, totalBaseOut)
			log.Printf("[monitor] %s CLOSED net=%+.1f%% (returned %.0f%% of capital) | %s cumulative: %d trades net=%+.1f%%",
				p.Symbol, ratioPct(totalBaseOut, p.BaseIn)-100, ratioPct(totalBaseOut, p.BaseIn),
				p.Base, trades, ratioPct(cumOut, cumIn)-100)
			return true
		}
		return false
	}

	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-sub.Err():
			return fmt.Errorf("monitor: sync sub %s: %w", p.Symbol, err)
		case lg := <-ch:
			r0, r1 := decoder.DecodeSyncReserves(lg.Data)
			base, target := r0, r1
			if !baseFirst {
				base, target = r1, r0
			}
			price := PriceFromReserves(base, target)
			if price == 0 {
				continue // empty/odd Sync — keep waiting
			}
			tr.update(price)
			lastBase = base
			if peakBase == nil || base.Cmp(peakBase) > 0 {
				peakBase = new(big.Int).Set(base)
			}
			log.Printf("[monitor] %s price=%.3g gain=%+.1f%% drop=%+.1f%%",
				p.Symbol, price, tr.gainVsEntry()*100, tr.dropFromPeak()*100)
			if act() {
				return nil
			}
		case <-ticker.C:
			if act() {
				return nil
			}
		}
	}
}

// mulFloat returns n * f as an integer (base wei from tokens × price). big.Float
// keeps it exact enough; the truncation is sub-wei-relative.
func mulFloat(n *big.Int, f float64) *big.Int {
	out, _ := new(big.Float).Mul(new(big.Float).SetInt(n), big.NewFloat(f)).Int(nil)
	return out
}

// ratioPct is 100 * a / b — a percentage. Both are base wei (same decimals), so
// the ratio is decimal-free. Returns 0 when b is zero.
func ratioPct(a, b *big.Int) float64 {
	if b == nil || b.Sign() == 0 {
		return 0
	}
	r, _ := new(big.Float).Quo(new(big.Float).SetInt(a), new(big.Float).SetInt(b)).Float64()
	return r * 100
}

// reserveDrop is the current base reserve as a fraction of its high-water mark,
// minus one (-0.40 == 40% of the liquidity gone). Zero until the first Sync
// gives a reference, so the rug guard simply stays dormant until then.
func reserveDrop(last, peak *big.Int) float64 {
	if last == nil || peak == nil || peak.Sign() == 0 {
		return 0
	}
	r, _ := new(big.Float).Quo(
		new(big.Float).SetInt(last),
		new(big.Float).SetInt(peak),
	).Float64()
	return r - 1
}

// isBaseToken0 reports whether the base token is token0 in the pair. PancakeV2
// sorts a pair's tokens by address (token0 = the lower address), so comparing
// the base and target addresses recovers the Sync reserve ordering with no
// stored flag and no RPC call.
func isBaseToken0(baseAddr, targetAddr string) bool {
	base := common.HexToAddress(baseAddr)
	target := common.HexToAddress(targetAddr)
	return bytes.Compare(base.Bytes(), target.Bytes()) < 0
}
