package executor

import (
	"bytes"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

// Each calldata builder must pack against the right router method — a typo in a
// signature would change the 4-byte selector and silently call the wrong thing.
func TestSwapCalldataSelectors(t *testing.T) {
	a := common.HexToAddress("0x1")
	b := common.HexToAddress("0x2")
	to := common.HexToAddress("0x3")
	amt := big.NewInt(1000)
	dl := big.NewInt(99)

	buyNative, err := buyNativeCalldata(a, b, to, amt, dl)
	if err != nil {
		t.Fatalf("buy native: %v", err)
	}
	assertSelector(t, buyNative, "swapExactETHForTokensSupportingFeeOnTransferTokens")

	swap, err := swapTokensCalldata(a, b, to, amt, amt, dl)
	if err != nil {
		t.Fatalf("swap tokens: %v", err)
	}
	assertSelector(t, swap, "swapExactTokensForTokensSupportingFeeOnTransferTokens")

	sellNative, err := sellNativeCalldata(a, b, to, amt, amt, dl)
	if err != nil {
		t.Fatalf("sell native: %v", err)
	}
	assertSelector(t, sellNative, "swapExactTokensForETHSupportingFeeOnTransferTokens")

	app, err := approveCalldata(a, amt)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	assertSelector(t, app, "approve")
}

func assertSelector(t *testing.T, data []byte, method string) {
	t.Helper()
	if len(data) < 4 {
		t.Fatalf("%s: calldata too short (%d bytes)", method, len(data))
	}
	want := routerABIParsed.Methods[method].ID
	if !bytes.Equal(data[:4], want) {
		t.Errorf("%s: selector %x, want %x", method, data[:4], want)
	}
}
