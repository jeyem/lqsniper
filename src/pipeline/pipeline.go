package pipeline

import (
	"context"
	"time"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"

	"lqsniper/src/cache"
	"lqsniper/src/config"
	"lqsniper/src/decoder"
	"lqsniper/src/executor"
	"lqsniper/src/store"
)

// Pipeline is an ordered list of stages. Each pair is run through the stages in
// order; the first stage to reject it logs the skip and stops the chain. There
// are no channels — concurrency comes from running Run in its own goroutine per
// pair (see main), so pairs are processed independently while each pair's own
// stages run sequentially.
type Pipeline struct {
	stages []Stage
}

// New builds the pipeline. Stage order IS the funnel: cheap gates first, RPC
// enrichment only for survivors, the terminal trading stage last. Every stage
// constructor is total (no errors), so the funnel reads as one plain list.
func New(
	client *ethclient.Client,
	decoders []decoder.Decoder,
	cfg *config.Config,
	tokenCache *cache.TokenCache,
	blocklist *cache.Blocklist,
	st *store.Store,
	exec *executor.Executor,
	ledger *executor.Ledger,
) *Pipeline {
	return &Pipeline{stages: []Stage{
		NewDecodeStage(decoders, cfg),
		NewReserveStage(client, cfg),
		NewTokenStage(client, tokenCache),
		NewScoreStage(client, cfg, blocklist),
		NewLPCheckStage(client, cfg),
		NewHoneypotStage(client, cfg),
		NewOutputStage(client, cfg),
		tradingStage(client, cfg, st, blocklist, exec, ledger),
	}}
}

// tradingStage is the terminal stage that acts on survivors: paper (sandbox) by
// default, or the real executor when sandbox is off. The executor and ledger are
// non-nil only in live mode.
func tradingStage(client *ethclient.Client, cfg *config.Config, st *store.Store, blocklist *cache.Blocklist, exec *executor.Executor, ledger *executor.Ledger) Stage {
	if cfg.Execution.IsSandbox() {
		return NewSandboxStage(client, cfg, st, blocklist)
	}
	return NewLiveStage(client, cfg, st, blocklist, exec, ledger)
}

// Run processes one raw PairCreated log through every stage in order. The first
// stage to reject the candidate logs the skip and stops. receivedAt is when the
// log was read off the wire (UTC), used for latency measurement.
//
// Run is meant to be called in its own goroutine per pair.
func (p *Pipeline) Run(ctx context.Context, raw types.Log, receivedAt time.Time) {
	c := &Candidate{Raw: raw, ReceivedAt: receivedAt}
	for _, s := range p.stages {
		keep, detail := s.Process(ctx, c)
		if !keep {
			logSkip(s.Name(), c, detail)
			return
		}
	}
}
