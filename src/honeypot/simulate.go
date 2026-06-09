// Package honeypot simulates a buy→sell round trip via eth_simulateV1 to detect
// honeypots (sell blocked) and measure sell tax — with no on-chain helper
// contract, because eth_simulateV1 runs a SEQUENCE of calls in one RPC with state
// carried between them.
package honeypot

import (
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
)

// --- eth_simulateV1 wire types ---

type simCall struct {
	From  common.Address `json:"from"`
	To    common.Address `json:"to"`
	Value *hexutil.Big   `json:"value,omitempty"`
	Data  hexutil.Bytes  `json:"data"`
}

type stateOverride struct {
	Balance   *hexutil.Big                `json:"balance,omitempty"`
	StateDiff map[common.Hash]common.Hash `json:"stateDiff,omitempty"` // override specific storage slots, leave the rest
}

type blockStateCall struct {
	StateOverrides map[common.Address]stateOverride `json:"stateOverrides,omitempty"`
	Calls          []simCall                        `json:"calls"`
}

type simPayload struct {
	BlockStateCalls []blockStateCall `json:"blockStateCalls"`
	Validation      bool             `json:"validation"`
	TraceTransfers  bool             `json:"traceTransfers"`
}

type callResult struct {
	Status     hexutil.Uint64 `json:"status"`
	ReturnData hexutil.Bytes  `json:"returnData"`
	GasUsed    hexutil.Uint64 `json:"gasUsed"`
	Error      *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type simBlock struct {
	Calls []callResult `json:"calls"`
}

// simSender is the fabricated account we run the simulation from. We override its
// native balance (below) so it can fund the buy. Any non-precompile address works
// — nothing real is spent.
var simSender = common.HexToAddress("0x1111111111111111111111111111111111111111")

// simBalance is the native balance we grant simSender for gas headroom. The base
// token used to buy is funded separately via a storage-slot override. Simulation
// only, never real funds.
var simBalance = new(big.Int).Mul(big.NewInt(100), big.NewInt(1e18)) // 100 native

// abiJSON is the minimal set of calls the round trip needs: the fee-tolerant
// token→token swap (used for both buy and sell), plus approve + balanceOf on the
// ERC20s.
const abiJSON = `[
  {"name":"swapExactTokensForTokensSupportingFeeOnTransferTokens","type":"function","stateMutability":"nonpayable",
   "inputs":[{"name":"amountIn","type":"uint256"},{"name":"amountOutMin","type":"uint256"},{"name":"path","type":"address[]"},{"name":"to","type":"address"},{"name":"deadline","type":"uint256"}],
   "outputs":[]},
  {"name":"approve","type":"function","stateMutability":"nonpayable",
   "inputs":[{"name":"spender","type":"address"},{"name":"amount","type":"uint256"}],
   "outputs":[{"name":"","type":"bool"}]},
  {"name":"balanceOf","type":"function","stateMutability":"view",
   "inputs":[{"name":"account","type":"address"}],
   "outputs":[{"name":"","type":"uint256"}]}
]`

// Simulator runs honeypot simulations. It owns the parsed ABI, the client it
// calls through, and a cache of each base token's balances storage slot (so we
// can fund simSender with the base — detected once per token, then reused).
type Simulator struct {
	client *ethclient.Client

	mu    sync.Mutex
	slots map[common.Address]uint64 // base token → balances storage slot
}

// parsedABI is parsed once at load from the hardcoded abiJSON. A failure could
// only mean that constant is malformed — a programmer error — so it panics,
// rather than forcing every caller to thread an impossible parse error through.
var parsedABI = mustParseABI(abiJSON)

func mustParseABI(s string) abi.ABI {
	parsed, err := abi.JSON(strings.NewReader(s))
	if err != nil {
		panic("honeypot: invalid hardcoded ABI: " + err.Error())
	}
	return parsed
}

func New(client *ethclient.Client) *Simulator {
	return &Simulator{client: client, slots: map[common.Address]uint64{}}
}

// baseSlot returns the balances storage slot for a base token, detecting it once
// and caching the result. Concurrent pair goroutines share the cache.
func (s *Simulator) baseSlot(ctx context.Context, token common.Address) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slot, ok := s.slots[token]; ok {
		return slot, nil
	}
	slot, err := s.detectBalanceSlot(ctx, token)
	if err != nil {
		return 0, err
	}
	s.slots[token] = slot
	log.Printf("[honeypot] detected balances slot %d for base %s", slot, token.Hex())
	return slot, nil
}

// detectBalanceSlot finds the slot of an ERC20's balances mapping by probing: for
// each candidate slot it overrides storage[keccak(holder, slot)] with a sentinel
// and checks whether balanceOf(holder) returns it. Standard Solidity mapping
// layout. Returns the slot, or an error if none in range match.
func (s *Simulator) detectBalanceSlot(ctx context.Context, token common.Address) (uint64, error) {
	sentinel := big.NewInt(0xBEEF)
	probe, err := s.call(token, nil, "balanceOf", simSender)
	if err != nil {
		return 0, err
	}
	for slot := range uint64(30) {
		override := map[common.Address]stateOverride{
			token: {StateDiff: map[common.Hash]common.Hash{
				balanceSlotKey(simSender, slot): common.BigToHash(sentinel),
			}},
		}
		var result hexutil.Bytes
		if err := s.client.Client().CallContext(ctx, &result, "eth_call", probe, "latest", override); err != nil {
			continue
		}
		if new(big.Int).SetBytes(result).Cmp(sentinel) == 0 {
			return slot, nil
		}
	}
	return 0, fmt.Errorf("honeypot: balances slot not found for %s", token.Hex())
}

// balanceSlotKey is the storage key of balances[holder] for a mapping at the given
// slot: keccak256(pad32(holder) || pad32(slot)).
func balanceSlotKey(holder common.Address, slot uint64) common.Hash {
	var buf [64]byte
	copy(buf[12:32], holder.Bytes())
	binary.BigEndian.PutUint64(buf[56:64], slot)
	return crypto.Keccak256Hash(buf[:])
}

// Result holds the raw facts of the round trip. Tax policy (the threshold) is
// applied by the caller from Returned vs the amountIn it passed in.
type Result struct {
	Bought       *big.Int // target tokens received from the buy
	Returned     *big.Int // base received back from the sell
	BuyReverted  bool     // buy failed (no liquidity, or buys blocked)
	SellReverted bool     // sell failed — the classic honeypot
}

// Simulate runs the buy→sell round trip for any base token: fund simSender with
// exactly amountIn of base (via a balances-slot override), buy target, then sell
// all of it back to base. amountIn is in the base's wei. Returns the raw amounts;
// the caller decides on tax. Both passes are pinned to one block so the buy is
// deterministic and the sell can spend exactly what the buy yielded.
func (s *Simulator) Simulate(ctx context.Context, router, base, target common.Address, amountIn *big.Int) (*Result, error) {
	slot, err := s.baseSlot(ctx, base)
	if err != nil {
		return nil, err
	}

	bn, err := s.client.BlockNumber(ctx)
	if err != nil {
		return nil, fmt.Errorf("honeypot: block number: %w", err)
	}
	tag := hexutil.EncodeUint64(bn)

	// Give simSender exactly amountIn of base (so its post-sell base balance IS the
	// amount returned) plus native for gas headroom.
	overrides := map[common.Address]stateOverride{
		simSender: {Balance: (*hexutil.Big)(simBalance)},
		base: {StateDiff: map[common.Hash]common.Hash{
			balanceSlotKey(simSender, slot): common.BigToHash(amountIn),
		}},
	}

	approveBase, err := s.call(base, nil, "approve", router, math.MaxBig256)
	if err != nil {
		return nil, err
	}
	buy, err := s.call(router, nil, "swapExactTokensForTokensSupportingFeeOnTransferTokens",
		amountIn, big.NewInt(0), []common.Address{base, target}, simSender, deadline())
	if err != nil {
		return nil, err
	}
	balTarget, err := s.call(target, nil, "balanceOf", simSender)
	if err != nil {
		return nil, err
	}

	// Pass 1 — approve + buy, then read the REAL tokens held (reflects any
	// buy-side fee-on-transfer; the router's quoted amount would overstate it).
	p1, err := s.run(ctx, []simCall{approveBase, buy, balTarget}, tag, overrides)
	if err != nil {
		return nil, err
	}
	if p1[1].Status == 0 {
		return &Result{BuyReverted: true}, nil
	}
	bought := new(big.Int).SetBytes(p1[2].ReturnData)

	approveTarget, err := s.call(target, nil, "approve", router, math.MaxBig256)
	if err != nil {
		return nil, err
	}
	sell, err := s.call(router, nil, "swapExactTokensForTokensSupportingFeeOnTransferTokens",
		bought, big.NewInt(0), []common.Address{target, base}, simSender, deadline())
	if err != nil {
		return nil, err
	}
	balBase, err := s.call(base, nil, "balanceOf", simSender)
	if err != nil {
		return nil, err
	}

	// Pass 2 — same block, so the buy yields exactly `bought` again: approve + buy,
	// approve the target, sell all of it, then read the base we got back.
	p2, err := s.run(ctx, []simCall{approveBase, buy, approveTarget, sell, balBase}, tag, overrides)
	if err != nil {
		return nil, err
	}
	if p2[3].Status == 0 {
		return &Result{Bought: bought, SellReverted: true}, nil
	}
	returned := new(big.Int).SetBytes(p2[4].ReturnData)

	return &Result{Bought: bought, Returned: returned}, nil
}

// call packs one method into a simCall from simSender. value may be nil for
// non-payable calls.
func (s *Simulator) call(to common.Address, value *big.Int, method string, args ...any) (simCall, error) {
	data, err := parsedABI.Pack(method, args...)
	if err != nil {
		return simCall{}, fmt.Errorf("honeypot: pack %s: %w", method, err)
	}
	var v *hexutil.Big
	if value != nil {
		v = (*hexutil.Big)(value)
	}
	return simCall{From: simSender, To: to, Value: v, Data: data}, nil
}

// deadline is a swap deadline an hour out — generous, since this is a simulation.
func deadline() *big.Int {
	return big.NewInt(time.Now().UTC().Add(time.Hour).Unix())
}

// run executes a sequence of calls in one eth_simulateV1 at blockTag, applying the
// given state overrides. State carries across the calls in the sequence. Returns
// each call's result, in order.
func (s *Simulator) run(ctx context.Context, calls []simCall, blockTag string, overrides map[common.Address]stateOverride) ([]callResult, error) {
	payload := simPayload{
		BlockStateCalls: []blockStateCall{{
			StateOverrides: overrides,
			Calls:          calls,
		}},
		Validation:     false,
		TraceTransfers: false,
	}

	var blocks []simBlock
	if err := s.client.Client().CallContext(ctx, &blocks, "eth_simulateV1", payload, blockTag); err != nil {
		return nil, fmt.Errorf("honeypot: eth_simulateV1 failed: %w", err)
	}
	if len(blocks) != 1 {
		return nil, fmt.Errorf("honeypot: expected 1 simulated block, got %d", len(blocks))
	}
	return blocks[0].Calls, nil
}
