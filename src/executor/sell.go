package executor

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// SellRequest is one sell, target→base, fully described by config + the position.
type SellRequest struct {
	Router       common.Address
	Target       common.Address // token being sold
	Base         common.Address // base wanted back; equal to WNative for a native-coin payout
	WNative      common.Address
	AmountIn     *big.Int // target wei to sell
	AmountOutMin *big.Int // minimum base wei to accept (slippage floor)
}

// SellResult reports what a completed sell actually returned.
type SellResult struct {
	TxHash       common.Hash
	BaseReceived *big.Int // base wei received, measured from the balance delta
}

// Sell executes one swap target→base and waits for it to mine, approving the
// router to spend target once first. Returns the tx hash and the base actually
// received. For a native-coin payout the gas this tx spent is added back, so
// BaseReceived is the swap output rather than the net after gas.
func (e *Executor) Sell(ctx context.Context, req SellRequest) (*SellResult, error) {
	if err := e.ensureApproved(ctx, req.Target, req.Router); err != nil {
		return nil, err
	}
	native := req.Base == req.WNative
	deadline := big.NewInt(time.Now().UTC().Add(swapDeadline).Unix())

	before, err := e.baseBalance(ctx, native, req.Base)
	if err != nil {
		return nil, fmt.Errorf("executor: base balance before: %w", err)
	}

	var data []byte
	if native {
		data, err = sellNativeCalldata(req.Target, req.WNative, e.wallet.addr, req.AmountIn, req.AmountOutMin, deadline)
	} else {
		data, err = swapTokensCalldata(req.Target, req.Base, e.wallet.addr, req.AmountIn, req.AmountOutMin, deadline)
	}
	if err != nil {
		return nil, err
	}

	receipt, err := e.send(ctx, req.Router, big.NewInt(0), data)
	if err != nil {
		return nil, err
	}
	if receipt.Status != types.ReceiptStatusSuccessful {
		return nil, fmt.Errorf("executor: sell reverted (tx %s)", receipt.TxHash.Hex())
	}

	after, err := e.baseBalance(ctx, native, req.Base)
	if err != nil {
		return nil, fmt.Errorf("executor: base balance after: %w", err)
	}
	received := new(big.Int).Sub(after, before)
	if native {
		received.Add(received, gasCost(receipt)) // the payout balance also paid this tx's gas
	}
	return &SellResult{TxHash: receipt.TxHash, BaseReceived: received}, nil
}

// baseBalance reads the wallet's balance of the base — the native balance for a
// native payout, otherwise the ERC20 balance.
func (e *Executor) baseBalance(ctx context.Context, native bool, base common.Address) (*big.Int, error) {
	if native {
		return e.wallet.NativeBalance(ctx)
	}
	return e.wallet.TokenBalance(ctx, base)
}

// gasCost is the native coin a tx spent: gas used × the price actually paid.
func gasCost(r *types.Receipt) *big.Int {
	if r.EffectiveGasPrice == nil {
		return big.NewInt(0)
	}
	return new(big.Int).Mul(new(big.Int).SetUint64(r.GasUsed), r.EffectiveGasPrice)
}
