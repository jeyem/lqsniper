package pipeline

import (
	"context"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/ethclient"

	"lqsniper/src/config"
)

// OutputStage is the terminal sink: it fetches the pair's block time (for the
// network-latency line), computes latencies, and prints the candidate. It only
// runs for pairs that survived every gate, so its header RPC is never spent on
// rejected junk. Returns true purely to satisfy the Stage contract; nothing is
// downstream.
type OutputStage struct {
	client       *ethclient.Client
	baseTokenMap map[string]config.BaseToken
}

func NewOutputStage(client *ethclient.Client, baseTokenMap map[string]config.BaseToken) *OutputStage {
	return &OutputStage{client: client, baseTokenMap: baseTokenMap}
}

func (s *OutputStage) Name() string { return "output" }

func (s *OutputStage) Process(ctx context.Context, c *Candidate) (bool, string) {
	bt, ok := s.baseTokenMap[strings.ToLower(c.Event.TokenBase.Hex())]
	if !ok {
		// ReserveStage already validated this; guard defensively.
		return false, "base token not in config"
	}

	blockTime := s.blockTime(ctx, c.Event.BlockNum)

	networkLatency := time.Duration(0)
	if !blockTime.IsZero() {
		networkLatency = c.ReceivedAt.Sub(blockTime)
		if networkLatency < 0 {
			networkLatency = 0
		}
	}
	pipelineLatency := time.Since(c.ReceivedAt)

	s.print(c, bt, blockTime, networkLatency, pipelineLatency)
	return true, ""
}

// blockTime fetches the timestamp of the pair-creation block. On RPC failure it
// returns the zero time, which the caller treats as "unknown" (latency = 0).
func (s *OutputStage) blockTime(ctx context.Context, blockNum uint64) time.Time {
	header, err := s.client.HeaderByNumber(ctx, new(big.Int).SetUint64(blockNum))
	if err != nil {
		return time.Time{}
	}
	return time.Unix(int64(header.Time), 0).UTC()
}

func (s *OutputStage) print(
	c *Candidate,
	bt config.BaseToken,
	blockTime time.Time,
	networkLatency time.Duration,
	pipelineLatency time.Duration,
) {
	event, reserves, token := c.Event, c.Reserves, c.Token

	priceStr := calcLaunchPrice(
		reserves.ReserveBase,
		reserves.ReserveTarget,
		bt.Decimals,
		int(token.Decimals),
		bt.Symbol,
	)

	blockTimeStr := "unknown"
	if !blockTime.IsZero() {
		blockTimeStr = blockTime.Format("2006-01-02 15:04:05 UTC")
	}

	header := "🟡 New Pair"
	if c.Score >= suspiciousThreshold {
		header = "⚠️  Suspicious Pair"
	}

	fmt.Println("─────────────────────────────────────────────")
	fmt.Printf("  %s  [%s]\n", header, event.Factory)
	fmt.Printf("  Score           : %d %s\n", c.Score, formatHits(c.Signals))
	fmt.Printf("  Block Time      : %s\n", blockTimeStr)
	fmt.Printf("  Detected At     : %s\n", c.ReceivedAt.Format("2006-01-02 15:04:05.000 UTC"))
	fmt.Printf("  Net Latency     : ~%s\n", networkLatency.Round(time.Millisecond))
	fmt.Printf("  Pipeline Latency: %s\n", pipelineLatency.Round(time.Millisecond))
	fmt.Printf("  Block           : %d\n", event.BlockNum)
	fmt.Printf("  Pair #          : %d\n", event.PairIndex)
	fmt.Printf("  Pair Addr       : %s\n", event.PairAddr.Hex())
	fmt.Printf("  TokenBase       : %s (%s)\n", bt.Symbol, event.TokenBase.Hex())
	fmt.Printf("  TokenTarget     : %s / %s (%s)\n", token.Symbol, token.Name, event.TokenTarget.Hex())
	fmt.Printf("  Decimals        : %d\n", token.Decimals)
	fmt.Printf("  Reserve         : %s %s / %s %s in pool\n",
		toHuman(reserves.ReserveBase, bt.Decimals), bt.Symbol,
		toHuman(reserves.ReserveTarget, int(token.Decimals)), token.Symbol,
	)
	fmt.Printf("  Launch Price    : 1 %s = %s\n", token.Symbol, priceStr)
	fmt.Printf("  Tx Hash         : %s\n", event.TxHash.Hex())
	fmt.Println("─────────────────────────────────────────────")
}
