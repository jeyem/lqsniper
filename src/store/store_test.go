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
