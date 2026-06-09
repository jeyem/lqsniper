package pipeline

import (
	"context"
	"log"
	"math/big"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"

	"lqsniper/src/cache"
	"lqsniper/src/config"
	"lqsniper/src/executor"
	"lqsniper/src/monitor"
	"lqsniper/src/store"
)

// LiveStage is the real-money terminal stage. For each survivor it checks the
// wallet can afford the base, buys on-chain, records the position, and hands it to
// the monitor with a live filler so exits execute as real sells too. It mirrors
// the sandbox stage but spends real funds.
type LiveStage struct {
	exec         *executor.Executor
	ledger       *executor.Ledger
	monitor      *monitor.Monitor
	store        *store.Store
	baseTokenMap map[string]config.BaseToken
	factoryMap   map[string]config.FactoryConfig
	wnative      common.Address
	slippage     float64
}

// liveFill realizes a sell as a real on-chain swap, applying the slippage floor to
// the monitor's expected fill. It satisfies monitor.Filler.
type liveFill struct {
	exec     *executor.Executor
	router   common.Address
	target   common.Address
	base     common.Address
	wnative  common.Address
	slippage float64
}

// NewLiveStage builds the stage and its own monitor; the executor and ledger are
// shared collaborators (the ledger gates affordability, the executor swaps).
func NewLiveStage(client *ethclient.Client, cfg *config.Config, st *store.Store, blocklist *cache.Blocklist, exec *executor.Executor, ledger *executor.Ledger) *LiveStage {
	chain := cfg.Chain
	return &LiveStage{
		exec:         exec,
		ledger:       ledger,
		monitor:      monitor.New(client, cfg.Exit, st, blocklist),
		store:        st,
		baseTokenMap: chain.BaseTokenMap(),
		factoryMap:   chain.FactoryMap(),
		wnative:      common.HexToAddress(chain.WNativeAddress),
		slippage:     cfg.Execution.MaxSlippagePercent,
	}
}

func (s *LiveStage) Name() string { return "live" }

func (s *LiveStage) Process(ctx context.Context, c *Candidate) (bool, string) {
	bt, ok := s.baseTokenMap[strings.ToLower(c.Event.TokenBase.Hex())]
	if !ok {
		return false, "base token not in config"
	}
	factory, ok := s.factoryMap[strings.ToLower(c.Raw.Address.Hex())]
	if !ok {
		return false, "factory not in config"
	}
	if !s.ledger.CanAfford(bt) {
		return false, "insufficient balance for " + bt.Symbol
	}

	entryPrice := monitor.PriceFromReserves(c.Reserves.ReserveBase, c.Reserves.ReserveTarget)
	if entryPrice <= 0 {
		return false, "non-positive entry price"
	}
	baseIn := toWei(bt.SimBuyAmount, bt.Decimals)
	expected := monitor.AmountOut(baseIn, c.Reserves.ReserveBase, c.Reserves.ReserveTarget, factory.SwapFeeBps)
	amountOutMin := applySlippage(expected, s.slippage)

	baseAddr := common.HexToAddress(bt.Address)
	target := c.Event.TokenTarget
	router := common.HexToAddress(factory.Router)

	// Reserve the capital for the in-flight buy so a concurrent pair can't commit
	// the same funds; release once it's mined (the spend shows on the next poll).
	s.ledger.Reserve(baseAddr, baseIn)
	res, err := s.exec.Buy(ctx, executor.BuyRequest{
		Router: router, Base: baseAddr, Target: target, WNative: s.wnative,
		AmountIn: baseIn, AmountOutMin: amountOutMin,
	})
	s.ledger.Release(baseAddr, baseIn)
	if err != nil {
		log.Printf("[trader] %s buy failed: %v", c.Token.Symbol, err)
		return true, "" // survived the pipeline; a failed buy isn't a reject
	}

	pos := store.Position{
		Pair:            c.Event.PairAddr.Hex(),
		Token:           target.Hex(),
		Symbol:          c.Token.Symbol,
		Base:            bt.Symbol,
		BaseAddress:     bt.Address,
		Factory:         c.Event.Factory,
		Deployer:        c.deployerHex(),
		Mode:            "live",
		EntryTime:       time.Now().UTC(),
		BaseIn:          baseIn,
		Tokens:          res.TokensReceived,
		EntryPrice:      entryPrice,
		TokensRemaining: res.TokensReceived,
		Status:          "open",
	}
	id, err := s.store.RecordBuy(pos)
	if err != nil {
		log.Printf("[trader] %s record buy failed: %v", pos.Symbol, err)
		return true, ""
	}
	pos.ID = id

	log.Printf("[trader] BUY %s spend=%s %s tokens=%s entry=%.3g tx=%s",
		pos.Symbol, toHuman(baseIn, bt.Decimals), bt.Symbol,
		toHuman(res.TokensReceived, int(c.Token.Decimals)), entryPrice, res.TxHash.Hex())

	fill := liveFill{exec: s.exec, router: router, target: target, base: baseAddr, wnative: s.wnative, slippage: s.slippage}
	go func() {
		if err := s.monitor.Watch(ctx, pos, c.Reserves, factory.SwapFeeBps, fill); err != nil {
			log.Printf("[trader] %s watch ended: %v", pos.Symbol, err)
		}
	}()
	return true, ""
}

func (f liveFill) Fill(ctx context.Context, tokens, expected *big.Int) (*big.Int, error) {
	res, err := f.exec.Sell(ctx, executor.SellRequest{
		Router: f.router, Target: f.target, Base: f.base, WNative: f.wnative,
		AmountIn: tokens, AmountOutMin: applySlippage(expected, f.slippage),
	})
	if err != nil {
		return nil, err
	}
	return res.BaseReceived, nil
}

// applySlippage returns amount × (1 − pct/100): the minimum output to accept.
func applySlippage(amount *big.Int, pct float64) *big.Int {
	out, _ := new(big.Float).Mul(new(big.Float).SetInt(amount), big.NewFloat(1-pct/100)).Int(nil)
	if out.Sign() < 0 {
		return big.NewInt(0)
	}
	return out
}
