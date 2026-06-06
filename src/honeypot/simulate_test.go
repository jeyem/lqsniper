package honeypot

import (
	"bytes"
	"encoding/json"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
)

// These tests cover the deterministic encoding the compiler can't check: the
// storage-key math, the ABI selectors, and the eth_simulateV1 JSON shape. They
// need no node, no config, and no real chain addresses — fixtures only. Live sim
// verdicts are verified by running the bot.

// TestBalanceSlotKey cross-checks the hand-built storage key against an
// independent derivation (keccak256(pad32(holder) || pad32(slot))). Guards the
// buffer-offset math in balanceSlotKey.
func TestBalanceSlotKey(t *testing.T) {
	cases := []struct {
		holder common.Address
		slot   uint64
	}{
		{common.HexToAddress("0x1"), 0},
		{common.HexToAddress("0xabc"), 3},
		{common.HexToAddress("0xdeadbeef"), 12},
	}
	for _, c := range cases {
		want := crypto.Keccak256Hash(
			common.LeftPadBytes(c.holder.Bytes(), 32),
			common.LeftPadBytes(new(big.Int).SetUint64(c.slot).Bytes(), 32),
		)
		if got := balanceSlotKey(c.holder, c.slot); got != want {
			t.Errorf("holder %s slot %d: got %s want %s", c.holder.Hex(), c.slot, got.Hex(), want.Hex())
		}
	}
}

// TestCallSelectors verifies each packed call begins with the correct 4-byte
// selector, catching any typo in the ABI signatures.
func TestCallSelectors(t *testing.T) {
	sim, err := New(nil) // New only parses the ABI; no client needed
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	addr := common.HexToAddress("0x1")
	cases := []struct {
		method string
		sig    string
		args   []any
	}{
		{"approve", "approve(address,uint256)", []any{addr, big.NewInt(1)}},
		{"balanceOf", "balanceOf(address)", []any{addr}},
		{
			"swapExactTokensForTokensSupportingFeeOnTransferTokens",
			"swapExactTokensForTokensSupportingFeeOnTransferTokens(uint256,uint256,address[],address,uint256)",
			[]any{big.NewInt(1), big.NewInt(0), []common.Address{addr, addr}, addr, big.NewInt(99)},
		},
	}
	for _, c := range cases {
		call, err := sim.call(addr, nil, c.method, c.args...)
		if err != nil {
			t.Errorf("%s: pack: %v", c.method, err)
			continue
		}
		want := crypto.Keccak256([]byte(c.sig))[:4]
		if !bytes.Equal(call.Data[:4], want) {
			t.Errorf("%s selector: got %x want %x", c.method, call.Data[:4], want)
		}
	}
}

// TestPayloadShape locks the eth_simulateV1 request wire format: the keys the node
// expects must survive JSON marshaling.
func TestPayloadShape(t *testing.T) {
	payload := simPayload{
		BlockStateCalls: []blockStateCall{{
			StateOverrides: map[common.Address]stateOverride{
				simSender: {
					Balance:   (*hexutil.Big)(big.NewInt(1)),
					StateDiff: map[common.Hash]common.Hash{{0x1}: {0x2}},
				},
			},
			Calls: []simCall{{From: simSender, To: simSender, Data: []byte{0xaa}}},
		}},
	}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, key := range []string{"blockStateCalls", "stateOverrides", "balance", "stateDiff", "calls", "validation"} {
		if !bytes.Contains(b, []byte(`"`+key+`"`)) {
			t.Errorf("payload JSON missing %q: %s", key, b)
		}
	}
}
