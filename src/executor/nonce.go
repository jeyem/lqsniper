package executor

import (
	"context"
	"fmt"
	"sync"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
)

// nonceManager hands out strictly increasing nonces for one wallet so concurrent
// buys never collide on the same value. It syncs from the chain's pending nonce
// on first use, then tracks the next value locally under a mutex. A failed
// broadcast leaves a local gap, so the caller calls reset after a send error;
// the next acquire then re-reads the chain.
type nonceManager struct {
	client *ethclient.Client
	addr   common.Address

	mu     sync.Mutex
	next   uint64
	synced bool
}

func newNonceManager(client *ethclient.Client, addr common.Address) *nonceManager {
	return &nonceManager{client: client, addr: addr}
}

// acquire returns the next nonce to use, syncing from the chain on first use (or
// after a reset). Concurrent callers get distinct, ordered values.
func (n *nonceManager) acquire(ctx context.Context) (uint64, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.synced {
		pending, err := n.client.PendingNonceAt(ctx, n.addr)
		if err != nil {
			return 0, fmt.Errorf("executor: pending nonce: %w", err)
		}
		n.next = pending
		n.synced = true
	}
	nonce := n.next
	n.next++
	return nonce, nil
}

// reset forces a re-sync from the chain on the next acquire. Call it after a
// broadcast fails, so a locally-burned nonce can't wedge the sequence.
func (n *nonceManager) reset() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.synced = false
}
