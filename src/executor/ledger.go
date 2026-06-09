package executor

import (
	"context"
	"log"
	"maps"
	"math/big"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"lqsniper/src/config"
)

// Ledger tracks the wallet's spendable capital for live trading. It snapshots
// on-chain balances on a ticker and gates each buy: a base token is affordable
// only when the wallet holds enough of it AND enough native coin for gas. It also
// reserves capital for in-flight buys, so concurrent pairs can't commit the same
// funds twice (reserve before the swap, release on failure; a mined buy simply
// shows up as a lower balance on the next refresh).
type Ledger struct {
	wallet     *Wallet
	wnative    common.Address // a base at this address is paid in the native coin (buy + gas share one balance)
	feeReserve *big.Int       // native wei always kept back for gas, never spent
	bases      []config.BaseToken

	mu       sync.Mutex
	native   *big.Int                    // last polled native balance
	erc20    map[common.Address]*big.Int // base address → last polled balance
	reserved map[common.Address]*big.Int // base address → wei committed to in-flight buys

	lastReady map[string]bool // base symbol → last logged readiness (refresh goroutine only) — log only on change
}

// pollInterval is how often the ledger refreshes on-chain balances. Balances move
// slowly relative to detection, so this is a background heartbeat, not a hot path.
const pollInterval = 30 * time.Second

// NewLedger builds the ledger. feeReserveNative is the gas reserve in the native
// coin's units (e.g. 0.05 BNB); native coins are 18 decimals on every EVM chain.
func NewLedger(wallet *Wallet, chain config.ChainConfig, feeReserveNative float64) *Ledger {
	return &Ledger{
		wallet:     wallet,
		wnative:    common.HexToAddress(chain.WNativeAddress),
		feeReserve: toWei(feeReserveNative, 18),
		bases:      chain.BaseTokens,
		native:     new(big.Int),
		erc20:      map[common.Address]*big.Int{},
		reserved:   map[common.Address]*big.Int{},
		lastReady:  map[string]bool{},
	}
}

// Run refreshes balances immediately, then on every tick until ctx is cancelled.
// Meant to run in its own goroutine for the life of the process.
func (l *Ledger) Run(ctx context.Context) {
	l.refresh(ctx)
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			l.refresh(ctx)
		}
	}
}

// CanAfford reports whether a fresh buy of base can be funded right now, after the
// gas reserve and capital already committed to in-flight buys.
func (l *Ledger) CanAfford(base config.BaseToken) bool {
	buy := toWei(base.SimBuyAmount, base.Decimals)
	addr := common.HexToAddress(base.Address)

	l.mu.Lock()
	defer l.mu.Unlock()
	if addr == l.wnative {
		// Native base: the buy and the gas reserve come out of one balance.
		avail := new(big.Int).Sub(l.native, l.feeReserve)
		avail.Sub(avail, l.reservedLocked(addr))
		return avail.Cmp(buy) >= 0
	}
	// ERC20 base: spend the token, but still need native for gas.
	if l.native.Cmp(l.feeReserve) < 0 {
		return false
	}
	bal := l.erc20[addr]
	if bal == nil {
		return false
	}
	return new(big.Int).Sub(bal, l.reservedLocked(addr)).Cmp(buy) >= 0
}

// Reserve commits amount of base to an in-flight buy; Release returns it if the
// buy fails. The buy executor brackets a swap with these so concurrent pairs see
// capital already in flight.
func (l *Ledger) Reserve(base common.Address, amount *big.Int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reserved[base] = new(big.Int).Add(l.reservedLocked(base), amount)
}

func (l *Ledger) Release(base common.Address, amount *big.Int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cur := new(big.Int).Sub(l.reservedLocked(base), amount)
	if cur.Sign() < 0 {
		cur = big.NewInt(0)
	}
	l.reserved[base] = cur
}

// refresh polls native + each base balance and logs per-base readiness so the
// operator can see when the wallet is funded enough to trade.
func (l *Ledger) refresh(ctx context.Context) {
	native, err := l.wallet.NativeBalance(ctx)
	if err != nil {
		log.Printf("[ledger] native balance: %v", err)
		return
	}
	erc20 := make(map[common.Address]*big.Int, len(l.bases))
	for _, bt := range l.bases {
		addr := common.HexToAddress(bt.Address)
		if addr == l.wnative {
			continue // native, tracked separately
		}
		bal, err := l.wallet.TokenBalance(ctx, addr)
		if err != nil {
			log.Printf("[ledger] %s balance: %v", bt.Symbol, err)
			continue
		}
		erc20[addr] = bal
	}

	l.mu.Lock()
	l.native = native
	maps.Copy(l.erc20, erc20)
	l.mu.Unlock()

	// Log readiness only when it flips (ready↔holding) — once at startup, then
	// quiet until a base actually crosses the affordability line, so the ticker
	// doesn't spam the log every poll.
	for _, bt := range l.bases {
		ready := l.CanAfford(bt)
		if prev, seen := l.lastReady[bt.Symbol]; seen && prev == ready {
			continue
		}
		l.lastReady[bt.Symbol] = ready
		if ready {
			log.Printf("[ledger] %s ready to trade", bt.Symbol)
		} else {
			log.Printf("[ledger] %s holding — need %g %s + gas reserve", bt.Symbol, bt.SimBuyAmount, bt.Symbol)
		}
	}
}

// reservedLocked returns the wei reserved for base; caller must hold l.mu.
func (l *Ledger) reservedLocked(base common.Address) *big.Int {
	if r := l.reserved[base]; r != nil {
		return r
	}
	return big.NewInt(0)
}

// toWei scales a human amount by its decimals to a raw integer.
func toWei(amount float64, decimals int) *big.Int {
	pow := new(big.Float).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil))
	wei, _ := new(big.Float).Mul(big.NewFloat(amount), pow).Int(nil)
	return wei
}
