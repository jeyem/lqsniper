package monitor

import (
	"context"
	"math/big"
)

// Filler realizes a sell decision into base proceeds. The sandbox returns the
// modeled fill (the pool-curve expectation); the live filler executes the swap
// and returns the base actually received. An error means the sell did NOT happen
// — the tokens are still held — so the monitor retries on the next tick.
type Filler interface {
	Fill(ctx context.Context, tokens, expectedBaseOut *big.Int) (baseOut *big.Int, err error)
}

// PaperFill is the sandbox filler: it realizes a sell at the modeled fill with no
// on-chain action, so paper trading needs no wallet.
type PaperFill struct{}

func (PaperFill) Fill(_ context.Context, _, expected *big.Int) (*big.Int, error) {
	return expected, nil
}
