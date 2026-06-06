package pipeline

import (
	"context"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"

	"lqsniper/src/cache"
	"lqsniper/src/chain"
)

// TokenStage resolves the target token's metadata (symbol, decimals) and
// attaches it as c.Token. It is an enricher: it never rejects a candidate — a
// token whose metadata can't be read falls back to UNKNOWN/18 and flows on, so
// later stages (scoring) can judge it. Only survivors of ReserveStage reach
// here, so token RPC is never spent on out-of-range junk.
type TokenStage struct {
	client     *ethclient.Client
	tokenCache *cache.TokenCache
}

func NewTokenStage(client *ethclient.Client, tokenCache *cache.TokenCache) *TokenStage {
	return &TokenStage{client: client, tokenCache: tokenCache}
}

func (s *TokenStage) Name() string { return "token" }

func (s *TokenStage) Process(ctx context.Context, c *Candidate) (bool, string) {
	c.Token = s.resolveTokenInfo(ctx, c.Event.TokenTarget)
	return true, ""
}

// resolveTokenInfo returns cached metadata if present, otherwise fetches it and
// caches the result. On fetch failure it returns safe UNKNOWN/18 defaults
// (uncached, so a later attempt can still succeed).
func (s *TokenStage) resolveTokenInfo(ctx context.Context, addr common.Address) *chain.TokenInfo {
	if info, ok := s.tokenCache.Get(addr); ok {
		return info
	}
	info, err := chain.FetchTokenInfo(ctx, s.client, addr)
	if err != nil {
		return &chain.TokenInfo{
			Address:  addr,
			Symbol:   "UNKNOWN",
			Name:     "UNKNOWN",
			Decimals: 18,
		}
	}
	s.tokenCache.Set(addr, info)
	return info
}
