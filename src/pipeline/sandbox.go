package pipeline

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/ethclient"

	"lqsniper/src/cache"
	"lqsniper/src/config"
	"lqsniper/src/monitor"
	"lqsniper/src/store"
)

// SandboxStage is the paper-trading terminal stage: every survivor is recorded
// as an open position and handed to the monitor, which runs the exit strategy
// and (later) records the sells. This is how we measure whether the bot would
// actually profit, with no on-chain risk.
//
// The entry fill is AMM-accurate: tokens received are computed along the pool's
// constant-product curve (slippage + the factory's swap fee), not at the spot
// mid. The token transfer tax is still not modeled, so P&L remains a (tighter)
// upper bound. EntryPrice stays the spot mid — the monitor's gain/stop triggers
// read mid, while the recorded token balance is the honest fill.
type SandboxStage struct {
	baseTokenMap map[string]config.BaseToken
	factoryMap   map[string]config.FactoryConfig
	monitor      *monitor.Monitor
	store        *store.Store
}

// NewSandboxStage builds the stage and its own collaborators from config: the
// base-token and factory lookups (fills + per-DEX swap fee) and its own monitor
// (seeded with the exit strategy). The blocklist is the exception — it's shared
// (the score stage reads it, the monitor writes it on a rug), so it's threaded in
// rather than derived.
func NewSandboxStage(client *ethclient.Client, cfg *config.Config, st *store.Store, blocklist *cache.Blocklist) *SandboxStage {
	return &SandboxStage{
		baseTokenMap: cfg.Chain.BaseTokenMap(),
		factoryMap:   cfg.Chain.FactoryMap(),
		monitor:      monitor.New(client, cfg.Exit, st, blocklist),
		store:        st,
	}
}

func (s *SandboxStage) Name() string { return "sandbox" }

func (s *SandboxStage) Process(ctx context.Context, c *Candidate) (bool, string) {
	bt, ok := s.baseTokenMap[strings.ToLower(c.Event.TokenBase.Hex())]
	if !ok {
		return false, "base token not in config"
	}

	// The pair's factory (the log emitter) carries the swap fee for the fill math.
	factory, ok := s.factoryMap[strings.ToLower(c.Raw.Address.Hex())]
	if !ok {
		return false, "factory not in config"
	}

	baseIn := toWei(bt.SimBuyAmount, bt.Decimals)
	entryPrice := monitor.PriceFromReserves(c.Reserves.ReserveBase, c.Reserves.ReserveTarget)
	if entryPrice <= 0 {
		return false, "non-positive entry price"
	}

	// AMM fill: swap baseIn through the constant-product curve — fewer tokens than
	// the spot mid would imply, by exactly the slippage + swap fee.
	tokens := monitor.AmountOut(baseIn, c.Reserves.ReserveBase, c.Reserves.ReserveTarget, factory.SwapFeeBps)
	if tokens.Sign() <= 0 {
		return false, "non-positive fill"
	}

	pos := store.Position{
		Pair:            c.Event.PairAddr.Hex(),
		Token:           c.Event.TokenTarget.Hex(),
		Symbol:          c.Token.Symbol,
		Base:            bt.Symbol,
		BaseAddress:     bt.Address,
		Factory:         c.Event.Factory,
		Deployer:        c.deployerHex(),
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
		if err := s.monitor.Watch(ctx, pos, c.Reserves, factory.SwapFeeBps, monitor.PaperFill{}); err != nil {
			log.Printf("[trader] %s watch ended: %v", pos.Symbol, err)
		}
	}()

	return true, ""
}
