package pipeline

import (
	"context"
	"fmt"
	"math"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"

	"lqsniper/src/config"
	"lqsniper/src/honeypot"
)

// HoneypotStage is the hard safety gate: it simulates a buy→sell round trip and
// rejects anything we couldn't sell, or that taxes us past the factory's ceiling.
// Unlike scoring (which adds points), a failure here is an outright skip — we
// never want a token we can't exit. It runs last before output, so the sim (the
// most expensive check, ~3 RPC) only touches pairs that already passed everything
// cheaper.
type HoneypotStage struct {
	sim          *honeypot.Simulator
	baseTokenMap map[string]config.BaseToken     // lowercase base address → base config
	factoryMap   map[string]config.FactoryConfig // lowercase factory address → factory config
}

func NewHoneypotStage(
	client *ethclient.Client,
	baseTokenMap map[string]config.BaseToken,
	factoryMap map[string]config.FactoryConfig,
) (*HoneypotStage, error) {
	sim, err := honeypot.New(client)
	if err != nil {
		return nil, err
	}
	return &HoneypotStage{sim: sim, baseTokenMap: baseTokenMap, factoryMap: factoryMap}, nil
}

func (s *HoneypotStage) Name() string { return "honeypot" }

func (s *HoneypotStage) Process(ctx context.Context, c *Candidate) (bool, string) {
	base, ok := s.baseTokenMap[strings.ToLower(c.Event.TokenBase.Hex())]
	if !ok {
		return false, "base token not in config"
	}

	// The pair's factory is the log emitter; it carries the router + tax ceiling.
	factory, ok := s.factoryMap[strings.ToLower(c.Raw.Address.Hex())]
	if !ok {
		return false, "factory not in config"
	}
	router := common.HexToAddress(factory.Router)
	amountIn := toWei(base.SimBuyAmount, base.Decimals)

	res, err := s.sim.Simulate(ctx, router, c.Event.TokenBase, c.Event.TokenTarget, amountIn)
	if err != nil {
		return false, fmt.Sprintf("sim error: %v", err) // fail-closed: can't verify → don't pass
	}
	if res.BuyReverted {
		return false, "buy reverted (no liquidity / buys blocked)"
	}
	if res.SellReverted {
		return false, "HONEYPOT: sell reverted"
	}

	taxPct := roundTripTax(amountIn, res.Returned)
	if taxPct > factory.MaxTaxPct {
		return false, fmt.Sprintf("tax %.1f%% > max %.1f%%", taxPct, factory.MaxTaxPct)
	}
	return true, ""
}

// roundTripTax is the percentage of base lost across the buy→sell round trip
// (swap fees + token tax). Negative would mean we came out ahead; it just passes.
func roundTripTax(amountIn, returned *big.Int) float64 {
	loss := new(big.Int).Sub(amountIn, returned)
	pct, _ := new(big.Float).Quo(new(big.Float).SetInt(loss), new(big.Float).SetInt(amountIn)).Float64()
	return pct * 100
}

// toWei scales a human amount up by its decimals to a raw on-chain integer.
func toWei(amount float64, decimals int) *big.Int {
	scaled := new(big.Float).Mul(big.NewFloat(amount), big.NewFloat(math.Pow(10, float64(decimals))))
	wei, _ := scaled.Int(nil)
	return wei
}
