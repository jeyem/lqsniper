package pipeline

import (
	"context"
	"fmt"
	"math"
	"math/big"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"

	"lqsniper/src/chain"
	"lqsniper/src/config"
	"lqsniper/src/decoder"
)

// liquidityTimeout caps how long we wait for an empty pair to be funded before
// giving up. An idle Sync subscription is nearly free, so this can be generous.
const liquidityTimeout = 2 * time.Minute

// ReserveStage resolves the pair's reserves and gates on them. If the pool is
// empty at detection (liquidity not added yet), it subscribes to the pair's
// Sync events and waits for the funding one — each pair has its own goroutine,
// so this just blocks that one. A base reserve outside the configured window is
// skipped.
type ReserveStage struct {
	client       *ethclient.Client
	baseTokenMap map[string]config.BaseToken // lowercase base address → token config
}

func NewReserveStage(client *ethclient.Client, cfg *config.Config) *ReserveStage {
	return &ReserveStage{client: client, baseTokenMap: cfg.Chain.BaseTokenMap()}
}

func (s *ReserveStage) Name() string { return "reserve" }

func (s *ReserveStage) Process(ctx context.Context, c *Candidate) (bool, string) {
	reserves, err := chain.FetchReserves(ctx, s.client, c.Event)
	if err != nil {
		return false, fmt.Sprintf("fetch failed: %v", err)
	}

	// Empty pool — wait for the funding Sync instead of dropping it.
	if reserves.ReserveBase.Sign() == 0 {
		reserves, err = s.waitForLiquidity(ctx, c.Event)
		if err != nil {
			return false, err.Error()
		}
	}
	c.Reserves = reserves

	bt, ok := s.baseTokenMap[strings.ToLower(c.Event.TokenBase.Hex())]
	if !ok {
		return false, "base token not in config"
	}

	reserveNormal := normalizedReserve(reserves.ReserveBase, bt)
	if reserveNormal < bt.MinReserve || reserveNormal > bt.MaxReserve {
		return false, fmt.Sprintf("%s reserve=%.4f range=%.1f-%.1f",
			bt.Symbol, reserveNormal, bt.MinReserve, bt.MaxReserve)
	}

	return true, ""
}

// normalizedReserve scales a base reserve down by the base token's decimals to a
// human float for range checks.
func normalizedReserve(reserveBase *big.Int, bt config.BaseToken) float64 {
	f, _ := new(big.Float).SetInt(reserveBase).Float64()
	return f / math.Pow(10, float64(bt.Decimals))
}

// waitForLiquidity subscribes to the pair's Sync events and blocks until the
// first one carrying real reserves (the liquidity add) or the timeout. The Sync
// payload IS the reserves, so no follow-up getReserves call is needed.
func (s *ReserveStage) waitForLiquidity(ctx context.Context, event *decoder.PairEvent) (*decoder.ReserveState, error) {
	wctx, cancel := context.WithTimeout(ctx, liquidityTimeout)
	defer cancel()

	ch := make(chan types.Log, 4)
	sub, err := s.client.SubscribeFilterLogs(wctx, ethereum.FilterQuery{
		Addresses: []common.Address{event.PairAddr},
		Topics:    [][]common.Hash{{decoder.SyncTopic}},
	}, ch)
	if err != nil {
		return nil, fmt.Errorf("sync subscribe failed: %w", err)
	}
	defer sub.Unsubscribe()

	for {
		select {
		case <-wctx.Done():
			return nil, fmt.Errorf("no liquidity within %s", liquidityTimeout)
		case err := <-sub.Err():
			return nil, fmt.Errorf("sync sub error: %w", err)
		case lg := <-ch:
			r0, r1 := decoder.DecodeSyncReserves(lg.Data)
			if r0.Sign() == 0 && r1.Sign() == 0 {
				continue // empty Sync — keep waiting
			}
			base, target := r0, r1
			if !event.Token0IsBase {
				base, target = r1, r0
			}
			return &decoder.ReserveState{
				ReserveBase:   base,
				ReserveTarget: target,
				FetchedAt:     time.Now().UTC(),
			}, nil
		}
	}
}
