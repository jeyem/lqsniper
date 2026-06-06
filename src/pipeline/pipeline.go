package pipeline

import (
	"context"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"

	"lqsniper/src/cache"
	"lqsniper/src/config"
	"lqsniper/src/decoder"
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
// enrichment only for survivors. Adding a check later (e.g. honeypot) is one
// line in this slice.
func New(
	client *ethclient.Client,
	decoders []decoder.Decoder,
	cfg *config.Config,
	tokenCache *cache.TokenCache,
	st *store.Store,
) (*Pipeline, error) {
	chainCfg, err := cfg.ActiveChain()
	if err != nil {
		return nil, err
	}

	// Two views of the base tokens: symbol-only for decode direction resolution,
	// full config for reserve-range and display.
	baseTokens := make(map[string]string)
	baseTokenMap := make(map[string]config.BaseToken)
	for _, bt := range chainCfg.BaseTokens {
		key := strings.ToLower(bt.Address)
		baseTokens[key] = bt.Symbol
		baseTokenMap[key] = bt
	}

	// Factory address → config, so the honeypot stage can find the router and tax
	// ceiling for whichever factory emitted the pair.
	factoryMap := make(map[string]config.FactoryConfig)
	for _, f := range chainCfg.Factories {
		factoryMap[strings.ToLower(f.Address)] = f
	}

	honeypotStage, err := NewHoneypotStage(client, baseTokenMap, factoryMap)
	if err != nil {
		return nil, err
	}

	return &Pipeline{stages: []Stage{
		NewDecodeStage(decoders, baseTokens),
		NewReserveStage(client, baseTokenMap),
		NewTokenStage(client, tokenCache),
		NewScoreStage(client, baseTokenMap),
		honeypotStage,
		NewOutputStage(client, baseTokenMap),
		NewSandboxStage(client, baseTokenMap, cfg.Exit, st),
	}}, nil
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
