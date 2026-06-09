package store

import (
	"math/big"
	"path/filepath"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func sampleBuy() Position {
	return Position{
		Pair:        "0xpair",
		Token:       "0xtoken",
		Symbol:      "FOO",
		Base:        "WBNB",
		BaseAddress: "0xbase",
		Factory:     "PancakeSwap V2",
		Mode:        "sandbox",
		EntryTime:   time.Now().UTC().Truncate(time.Nanosecond),
		BaseIn:      big.NewInt(5e16), // 0.05 WBNB
		Tokens:      big.NewInt(1000),
		EntryPrice:  6.02e-10,
	}
}

// A buy round-trips, and starts fully open with all tokens remaining.
func TestRecordBuyRoundTrip(t *testing.T) {
	st := newStore(t)
	in := sampleBuy()

	id, err := st.RecordBuy(in)
	if err != nil {
		t.Fatalf("record buy: %v", err)
	}

	open, err := st.OpenPositions()
	if err != nil {
		t.Fatalf("open positions: %v", err)
	}
	if len(open) != 1 {
		t.Fatalf("want 1 open position, got %d", len(open))
	}
	got := open[0]
	if got.ID != id || got.Symbol != in.Symbol || got.Mode != in.Mode {
		t.Errorf("fields mismatch: %+v", got)
	}
	if got.BaseIn.Cmp(in.BaseIn) != 0 || got.Tokens.Cmp(in.Tokens) != 0 {
		t.Errorf("amounts: BaseIn=%s Tokens=%s", got.BaseIn, got.Tokens)
	}
	if got.TokensRemaining.Cmp(in.Tokens) != 0 {
		t.Errorf("remaining should equal entry tokens, got %s", got.TokensRemaining)
	}
	if !got.EntryTime.Equal(in.EntryTime) {
		t.Errorf("entry time: got %v want %v", got.EntryTime, in.EntryTime)
	}
}

// The blocklist persists deployers and reads them back (what seeds the in-memory
// blocklist after a restart). A repeat add is idempotent.
func TestBlocklistRoundTrip(t *testing.T) {
	st := newStore(t)
	now := time.Now().UTC()

	if err := st.AddBlockedDeployer("0xDEAD", "rug", now); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := st.AddBlockedDeployer("0xBEEF", "rug", now); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := st.AddBlockedDeployer("0xDEAD", "rug", now); err != nil { // duplicate — must not error
		t.Fatalf("re-add: %v", err)
	}

	got, err := st.BlockedDeployers("", 10)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 blocked deployers, got %d: %v", len(got), got)
	}
	seen := map[string]bool{got[0]: true, got[1]: true}
	if !seen["0xDEAD"] || !seen["0xBEEF"] {
		t.Errorf("missing addresses: %v", got)
	}

	// Keyset pagination: a page of 1 returns the lowest address; the next page,
	// keyed off it, returns the rest; then it's exhausted. ("0xBEEF" < "0xDEAD")
	p1, _ := st.BlockedDeployers("", 1)
	if len(p1) != 1 || p1[0] != "0xBEEF" {
		t.Fatalf("page 1: want [0xBEEF], got %v", p1)
	}
	p2, _ := st.BlockedDeployers(p1[0], 1)
	if len(p2) != 1 || p2[0] != "0xDEAD" {
		t.Fatalf("page 2: want [0xDEAD], got %v", p2)
	}
	if last, _ := st.BlockedDeployers(p2[0], 1); len(last) != 0 {
		t.Fatalf("page 3: want empty, got %v", last)
	}
}

// Tiered exit: a partial sell shrinks remaining but keeps the position open; the
// final sell drains it and closes the position. Both sells are recorded.
func TestTieredExit(t *testing.T) {
	st := newStore(t)
	id, err := st.RecordBuy(sampleBuy()) // 1000 tokens
	if err != nil {
		t.Fatalf("record buy: %v", err)
	}

	// Sell 400 → still open, 600 remaining.
	if err := st.RecordSell(Sell{
		PositionID: id, Time: time.Now().UTC(), TokensSold: big.NewInt(400),
		BaseOut: big.NewInt(2e16), Price: 7e-10, Reason: "take_profit_1",
	}); err != nil {
		t.Fatalf("sell 1: %v", err)
	}
	open, _ := st.OpenPositions()
	if len(open) != 1 {
		t.Fatalf("position should still be open, got %d open", len(open))
	}
	if open[0].TokensRemaining.Cmp(big.NewInt(600)) != 0 {
		t.Errorf("remaining: got %s want 600", open[0].TokensRemaining)
	}

	// Sell the remaining 600 → closed, none open.
	if err := st.RecordSell(Sell{
		PositionID: id, Time: time.Now().UTC(), TokensSold: big.NewInt(600),
		BaseOut: big.NewInt(4e16), Price: 9e-10, Reason: "trailing_stop",
	}); err != nil {
		t.Fatalf("sell 2: %v", err)
	}
	open, _ = st.OpenPositions()
	if len(open) != 0 {
		t.Errorf("position should be closed, got %d open", len(open))
	}

	sells, err := st.Sells(id)
	if err != nil {
		t.Fatalf("sells: %v", err)
	}
	if len(sells) != 2 {
		t.Fatalf("want 2 sells recorded, got %d", len(sells))
	}
	if sells[0].Reason != "take_profit_1" || sells[1].Reason != "trailing_stop" {
		t.Errorf("sell reasons/order wrong: %q, %q", sells[0].Reason, sells[1].Reason)
	}
}
