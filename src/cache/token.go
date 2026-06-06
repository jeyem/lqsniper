package cache

import (
	"sync"

	"lqsniper/src/chain"

	"github.com/ethereum/go-ethereum/common"
)

// TokenCache is a thread-safe in-memory cache for token metadata
type TokenCache struct {
	mu    sync.RWMutex
	store map[common.Address]*chain.TokenInfo
}

func NewTokenCache() *TokenCache {
	return &TokenCache{
		store: make(map[common.Address]*chain.TokenInfo),
	}
}

func (c *TokenCache) Get(addr common.Address) (*chain.TokenInfo, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	info, ok := c.store[addr]
	return info, ok
}

func (c *TokenCache) Set(addr common.Address, info *chain.TokenInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.store[addr] = info
}
