package executor

import (
	"context"
	"fmt"
	"math/big"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
)

// Executor submits real swap transactions for one wallet. It is V2-router- and
// EVM-chain-agnostic: the router address, base/target tokens, and chain id all
// come from config and the chain, so any Uniswap-V2-style DEX on any EVM chain
// works without code changes. A V3 router (different swap surface) is where a
// swap-builder interface would slot in — not needed for V2.
type Executor struct {
	client   *ethclient.Client
	wallet   *Wallet
	nonce    *nonceManager
	chainID  *big.Int
	gasLimit uint64

	mu       sync.Mutex
	approved map[string]bool // "base:router" → base already approved to that router
}

// BuyRequest is one buy, fully described by config + the candidate so nothing is
// chain- or DEX-specific in code.
type BuyRequest struct {
	Router       common.Address
	Base         common.Address // base token; equal to WNative for a native-coin buy
	Target       common.Address
	WNative      common.Address // base == WNative → spend the native coin directly
	AmountIn     *big.Int       // base wei to spend
	AmountOutMin *big.Int       // minimum target wei to accept (slippage floor)
}

// BuyResult reports what a completed buy actually did.
type BuyResult struct {
	TxHash         common.Hash
	TokensReceived *big.Int // measured from the balanceOf delta, so it reflects any transfer tax
}

const (
	defaultGasLimit = 350_000
	swapDeadline    = 2 * time.Minute // how long the router will still accept the swap
)

// NewExecutor reads the chain id once (for EIP-155 signing) and builds the
// executor. gasLimit caps each swap's gas; 0 falls back to defaultGasLimit.
func NewExecutor(ctx context.Context, client *ethclient.Client, wallet *Wallet, gasLimit uint64) (*Executor, error) {
	chainID, err := client.ChainID(ctx)
	if err != nil {
		return nil, fmt.Errorf("executor: chain id: %w", err)
	}
	if gasLimit == 0 {
		gasLimit = defaultGasLimit
	}
	return &Executor{
		client:   client,
		wallet:   wallet,
		nonce:    newNonceManager(client, wallet.addr),
		chainID:  chainID,
		gasLimit: gasLimit,
		approved: map[string]bool{},
	}, nil
}

// Buy executes one swap base→target and waits for it to mine. For an ERC20 base
// it approves the router once first. Returns the tx hash and the tokens actually
// received (the balanceOf delta). A revert or a failed broadcast is an error, and
// the caller should release any capital it reserved.
func (e *Executor) Buy(ctx context.Context, req BuyRequest) (*BuyResult, error) {
	native := req.Base == req.WNative
	deadline := big.NewInt(time.Now().UTC().Add(swapDeadline).Unix())

	if !native {
		if err := e.ensureApproved(ctx, req.Base, req.Router); err != nil {
			return nil, err
		}
	}

	before, err := e.wallet.TokenBalance(ctx, req.Target)
	if err != nil {
		return nil, fmt.Errorf("executor: target balance before: %w", err)
	}

	var data []byte
	value := big.NewInt(0)
	if native {
		data, err = buyNativeCalldata(req.WNative, req.Target, e.wallet.addr, req.AmountOutMin, deadline)
		value = req.AmountIn
	} else {
		data, err = swapTokensCalldata(req.Base, req.Target, e.wallet.addr, req.AmountIn, req.AmountOutMin, deadline)
	}
	if err != nil {
		return nil, err
	}

	receipt, err := e.send(ctx, req.Router, value, data)
	if err != nil {
		return nil, err
	}
	if receipt.Status != types.ReceiptStatusSuccessful {
		return nil, fmt.Errorf("executor: buy reverted (tx %s)", receipt.TxHash.Hex())
	}

	after, err := e.wallet.TokenBalance(ctx, req.Target)
	if err != nil {
		return nil, fmt.Errorf("executor: target balance after: %w", err)
	}
	return &BuyResult{TxHash: receipt.TxHash, TokensReceived: new(big.Int).Sub(after, before)}, nil
}

// ensureApproved approves the router to spend base, once per base+router pair.
func (e *Executor) ensureApproved(ctx context.Context, base, router common.Address) error {
	key := base.Hex() + ":" + router.Hex()
	e.mu.Lock()
	done := e.approved[key]
	e.mu.Unlock()
	if done {
		return nil
	}

	data, err := approveCalldata(router, math.MaxBig256)
	if err != nil {
		return err
	}
	receipt, err := e.send(ctx, base, big.NewInt(0), data)
	if err != nil {
		return fmt.Errorf("executor: approve %s: %w", base.Hex(), err)
	}
	if receipt.Status != types.ReceiptStatusSuccessful {
		return fmt.Errorf("executor: approve reverted for %s", base.Hex())
	}

	e.mu.Lock()
	e.approved[key] = true
	e.mu.Unlock()
	return nil
}

// send builds, signs, broadcasts a legacy tx to `to`, and waits for the receipt.
// Legacy gas (gasPrice) works on BSC and is accepted by EIP-1559 chains too, so
// it stays chain-agnostic. A broadcast failure resets the nonce sequence so a
// locally-burned nonce can't wedge later sends.
func (e *Executor) send(ctx context.Context, to common.Address, value *big.Int, data []byte) (*types.Receipt, error) {
	gasPrice, err := e.client.SuggestGasPrice(ctx)
	if err != nil {
		return nil, fmt.Errorf("executor: gas price: %w", err)
	}
	nonce, err := e.nonce.acquire(ctx)
	if err != nil {
		return nil, err
	}

	tx := types.NewTx(&types.LegacyTx{
		Nonce:    nonce,
		GasPrice: gasPrice,
		Gas:      e.gasLimit,
		To:       &to,
		Value:    value,
		Data:     data,
	})
	signed, err := types.SignTx(tx, types.LatestSignerForChainID(e.chainID), e.wallet.key)
	if err != nil {
		return nil, fmt.Errorf("executor: sign: %w", err)
	}
	if err := e.client.SendTransaction(ctx, signed); err != nil {
		e.nonce.reset()
		return nil, fmt.Errorf("executor: send: %w", err)
	}
	receipt, err := bind.WaitMined(ctx, e.client, signed)
	if err != nil {
		return nil, fmt.Errorf("executor: wait mined %s: %w", signed.Hash().Hex(), err)
	}
	return receipt, nil
}
