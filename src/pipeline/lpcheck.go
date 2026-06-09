package pipeline

import (
	"context"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
	"golang.org/x/sync/errgroup"

	"lqsniper/src/chain"
	"lqsniper/src/config"
)

// LPCheckStage is the pre-arm / safety gate, and the heart of the "buy proven-safe
// launches" strategy. A launch reveals nothing useful in its first second — LP
// isn't locked yet, and a rug only pulls ~10s later — so this stage POLLS the pair
// over a window (arm_seconds) and confirms two things each tick, exiting the
// moment it can:
//
//   - lock: ≥ lpMinSafePercent of LP supply is burned or in a known locker → can't
//     be rugged → CONFIRM and buy, immediately (a token that locks at 5s is bought
//     at 5s, not after the full window).
//   - drain: reserves below the base's floor → rugged/dumped → skip. This is what
//     actually catches a rug: removeLiquidity burns the deployer's LP and collapses
//     totalSupply to the 1000-wei minimum held at 0x0, so a rugged pool would read
//     ~100% "secured" — only the reserve check exposes it.
//
// If neither resolves within the window, the launch never proved itself → skip.
// Only the LOWER reserve bound is enforced: a pool that GREW past max_reserve just
// means buyers piled in. The poll runs in the pair's own goroutine, so it delays
// only this candidate.
type LPCheckStage struct {
	client       *ethclient.Client
	baseTokenMap map[string]config.BaseToken
	safeHolders  []common.Address // burn addresses + known lockers
	window       time.Duration    // total time to wait for confirmation (arm_seconds)
}

const (
	defaultArmSeconds = 20
	lpPollInterval    = 5 * time.Second // how often to re-check within the window
	lpMinSafePercent  = 50.0            // share of LP that must be burned/locked to pass
)

var (
	totalSupplySelector = []byte{0x18, 0x16, 0x0d, 0xdd} // totalSupply()
	lpBalanceOfSelector = []byte{0x70, 0xa0, 0x82, 0x31} // balanceOf(address)
	burnAddresses       = []common.Address{
		{}, // 0x000…000
		common.HexToAddress("0x000000000000000000000000000000000000dEaD"),
	}
)

// NewLPCheckStage builds the stage from config: the confirmation window
// (arm_seconds, 0 = default), the base-token lookup, and the chain's LP lockers
// (added to the universal burn addresses as "secured" holders).
func NewLPCheckStage(client *ethclient.Client, cfg *config.Config) *LPCheckStage {
	armSeconds := cfg.ArmSeconds
	if armSeconds <= 0 {
		armSeconds = defaultArmSeconds
	}
	safe := append([]common.Address{}, burnAddresses...)
	for _, l := range cfg.Chain.LPLockers {
		safe = append(safe, common.HexToAddress(l))
	}
	return &LPCheckStage{
		client:       client,
		baseTokenMap: cfg.Chain.BaseTokenMap(),
		safeHolders:  safe,
		window:       time.Duration(armSeconds) * time.Second,
	}
}

func (s *LPCheckStage) Name() string { return "lp" }

func (s *LPCheckStage) Process(ctx context.Context, c *Candidate) (bool, string) {
	bt, ok := s.baseTokenMap[strings.ToLower(c.Event.TokenBase.Hex())]
	if !ok {
		return false, "base token not in config"
	}
	deadline := time.Now().Add(s.window)
	for {
		reserves, err := chain.FetchReserves(ctx, s.client, c.Event)
		if err != nil {
			return false, fmt.Sprintf("re-fetch failed: %v", err)
		}
		if norm := normalizedReserve(reserves.ReserveBase, bt); norm < bt.MinReserve {
			return false, fmt.Sprintf("drained: %s liquidity %.4f below %.1f", bt.Symbol, norm, bt.MinReserve)
		}

		secured, err := s.securedPercent(ctx, c.Event.PairAddr)
		if err != nil {
			return false, fmt.Sprintf("LP check: %v", err) // fail closed
		}
		if secured >= lpMinSafePercent {
			c.Reserves = reserves // confirmed: downstream prices on current state
			return true, ""
		}
		if time.Now().After(deadline) {
			return false, fmt.Sprintf("LP not secured within %s (%.0f%% locked)", s.window, secured)
		}
		select {
		case <-ctx.Done():
			return false, "cancelled while confirming"
		case <-time.After(lpPollInterval):
		}
	}
}

// securedPercent is the share of the pair's LP supply held by burn addresses or
// known lockers (concurrent balance reads). Returns 0 when no LP exists yet.
func (s *LPCheckStage) securedPercent(ctx context.Context, pair common.Address) (float64, error) {
	total, err := s.totalSupply(ctx, pair)
	if err != nil {
		return 0, err
	}
	if total.Sign() == 0 {
		return 0, nil
	}
	safe := new(big.Int)
	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	for _, holder := range s.safeHolders {
		g.Go(func() error {
			bal, err := s.balanceOf(gctx, pair, holder)
			if err != nil {
				return err
			}
			mu.Lock()
			safe.Add(safe, bal)
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return 0, err
	}
	return percentOf(safe, total), nil
}

func (s *LPCheckStage) totalSupply(ctx context.Context, token common.Address) (*big.Int, error) {
	out, err := s.client.CallContract(ctx, ethereum.CallMsg{To: &token, Data: totalSupplySelector}, nil)
	if err != nil {
		return nil, err
	}
	return new(big.Int).SetBytes(out), nil
}

func (s *LPCheckStage) balanceOf(ctx context.Context, token, holder common.Address) (*big.Int, error) {
	data := append(append([]byte{}, lpBalanceOfSelector...), common.LeftPadBytes(holder.Bytes(), 32)...)
	out, err := s.client.CallContract(ctx, ethereum.CallMsg{To: &token, Data: data}, nil)
	if err != nil {
		return nil, err
	}
	return new(big.Int).SetBytes(out), nil
}

// percentOf is 100 * part / whole.
func percentOf(part, whole *big.Int) float64 {
	r, _ := new(big.Float).Quo(new(big.Float).SetInt(part), new(big.Float).SetInt(whole)).Float64()
	return r * 100
}
