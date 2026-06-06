package pipeline

import (
	"context"
	"log"
	"math/big"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/ethclient"

	"lqsniper/src/config"
	"lqsniper/src/monitor"
	"lqsniper/src/store"
)

// SandboxStage is the paper-trading terminal stage: every survivor is recorded
// as an open position and handed to the monitor, which runs the exit strategy
// and (later) records the sells. This is how we measure whether the bot would
// actually profit, with no on-chain risk.
//
// Pricing here is SPOT (the pool's current reserve ratio) — it does not model
// swap slippage on thin new pools or the token transfer tax. So recorded P&L is
// an optimistic upper bound for now; AMM-accurate fills come in a later slice.
type SandboxStage struct {
	baseTokenMap map[string]config.BaseToken
	monitor      *monitor.Monitor
	store        *store.Store
}

// NewSandboxStage builds the stage and its own monitor from the shared client
// and exit config — it owns that collaborator rather than having it threaded in.
func NewSandboxStage(client *ethclient.Client, baseTokenMap map[string]config.BaseToken, exit config.ExitConfig, st *store.Store) *SandboxStage {
	return &SandboxStage{
		baseTokenMap: baseTokenMap,
		monitor:      monitor.New(client, exit, st),
		store:        st,
	}
}

func (s *SandboxStage) Name() string { return "sandbox" }

func (s *SandboxStage) Process(ctx context.Context, c *Candidate) (bool, string) {
	bt, ok := s.baseTokenMap[strings.ToLower(c.Event.TokenBase.Hex())]
	if !ok {
		return false, "base token not in config"
	}

	baseIn := toWei(bt.SimBuyAmount, bt.Decimals)
	entryPrice := monitor.PriceFromReserves(c.Reserves.ReserveBase, c.Reserves.ReserveTarget)
	if entryPrice <= 0 {
		return false, "non-positive entry price"
	}

	// Spot fill: tokens received = base spent / price (no slippage/tax modeled).
	tokens, _ := new(big.Float).Quo(
		new(big.Float).SetInt(baseIn),
		big.NewFloat(entryPrice),
	).Int(nil)

	pos := store.Position{
		Pair:            c.Event.PairAddr.Hex(),
		Token:           c.Event.TokenTarget.Hex(),
		Symbol:          c.Token.Symbol,
		Base:            bt.Symbol,
		BaseAddress:     bt.Address,
		Factory:         c.Event.Factory,
		Mode:            "sandbox",
		EntryTime:       time.Now().UTC(),
		BaseIn:          baseIn,
		Tokens:          tokens,
		EntryPrice:      entryPrice,
		TokensRemaining: tokens,
		Status:          "open",
	}

	id, err := s.store.RecordBuy(pos)
	if err != nil {
		log.Printf("[trader] %s record buy failed: %v", pos.Symbol, err)
		return true, "" // survived the pipeline; a store hiccup shouldn't read as a reject
	}
	pos.ID = id

	log.Printf("[trader] BUY %s spend=%s %s tokens=%s entry=%.3g pair=%s",
		pos.Symbol, toHuman(baseIn, bt.Decimals), bt.Symbol,
		toHuman(tokens, int(c.Token.Decimals)), entryPrice, pos.Pair)

	go func() {
		if err := s.monitor.Watch(ctx, pos); err != nil {
			log.Printf("[trader] %s watch ended: %v", pos.Symbol, err)
		}
	}()

	return true, ""
}
