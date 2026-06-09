// Package store is the bot's local persistence: a SQLite file recording every
// position (a buy) and every sell against it. Exits are TIERED — a position is
// reduced by several partial sells (recover capital, take profit, trail the
// rest), so sells are a separate one-to-many table, not columns on the position.
// Both paper-trading (mode "sandbox") and real trading (mode "live") write here,
// so P&L is one query. The DB path comes from config per-instance, so parallel
// instances (different nodes/locations) each keep their own file.
package store

import (
	"database/sql"
	"fmt"
	"math/big"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS positions (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    pair             TEXT NOT NULL,
    token            TEXT NOT NULL,
    symbol           TEXT,
    base             TEXT,                    -- base token symbol (display)
    base_address     TEXT NOT NULL,           -- base token address; with token (target) lets the monitor map Sync reserves to base/target
    factory          TEXT,
    mode             TEXT NOT NULL,           -- 'sandbox' | 'live'
    entry_time       TEXT NOT NULL,
    entry_base_in    TEXT NOT NULL,           -- base spent, wei (no precision loss)
    entry_tokens     TEXT NOT NULL,           -- target tokens bought, wei
    entry_price      REAL NOT NULL,           -- base per token at entry
    tokens_remaining TEXT NOT NULL,           -- decremented by each sell; 0 => closed
    status           TEXT NOT NULL DEFAULT 'open'  -- 'open' | 'closed'
);

CREATE TABLE IF NOT EXISTS sells (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    position_id INTEGER NOT NULL REFERENCES positions(id),
    sell_time   TEXT NOT NULL,
    tokens_sold TEXT NOT NULL,                -- wei
    base_out    TEXT NOT NULL,                -- base received, wei
    price       REAL NOT NULL,                -- base per token at this sell
    reason      TEXT NOT NULL                 -- e.g. 'take_profit_1', 'trailing_stop'
);
CREATE INDEX IF NOT EXISTS idx_sells_position ON sells(position_id);

CREATE TABLE IF NOT EXISTS blocklist (
    address    TEXT PRIMARY KEY,        -- deployer EOA we refuse to buy from again
    reason     TEXT NOT NULL,           -- why it's blocked, e.g. 'rug'
    blocked_at TEXT NOT NULL
);`

// Position is the entry side plus running state. TokensRemaining shrinks as the
// tiered exit fires; when it reaches zero the position is closed.
type Position struct {
	ID              int64
	Pair            string
	Token           string
	Symbol          string
	Base            string // base token symbol (display)
	BaseAddress     string // base token address; with Token (target addr) lets the monitor orient Sync reserves
	Factory         string
	Deployer        string // launcher EOA; transient (live path only, not persisted) — lets the monitor blocklist on a rug
	Mode            string // "sandbox" | "live"
	EntryTime       time.Time
	BaseIn          *big.Int // base spent, wei
	Tokens          *big.Int // target tokens bought, wei
	EntryPrice      float64  // base per token at entry
	TokensRemaining *big.Int // not yet sold
	Status          string   // "open" | "closed"
}

// Sell is one partial exit against a position. The strategy decides how much and
// why; the store just records it.
type Sell struct {
	ID         int64
	PositionID int64
	Time       time.Time
	TokensSold *big.Int
	BaseOut    *big.Int // base received from this sell
	Price      float64  // base per token at this sell
	Reason     string
}

// Store wraps the SQLite handle.
type Store struct {
	db *sql.DB
}

// Open opens (creating if needed) the SQLite file at path and ensures the schema.
// WAL + a busy timeout let the per-pair goroutines and the monitor read/write
// concurrently without tripping "database is locked".
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	for _, pragma := range []string{"PRAGMA journal_mode=WAL", "PRAGMA busy_timeout=5000"} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, fmt.Errorf("store: %s: %w", pragma, err)
		}
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// RecordBuy inserts a new open position (tokens_remaining = entry_tokens) and
// returns its id.
func (s *Store) RecordBuy(p Position) (int64, error) {
	res, err := s.db.Exec(
		`INSERT INTO positions
		   (pair, token, symbol, base, base_address, factory, mode, entry_time, entry_base_in, entry_tokens, entry_price, tokens_remaining, status)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'open')`,
		p.Pair, p.Token, p.Symbol, p.Base, p.BaseAddress, p.Factory, p.Mode,
		p.EntryTime.UTC().Format(time.RFC3339Nano), p.BaseIn.String(), p.Tokens.String(), p.EntryPrice, p.Tokens.String(),
	)
	if err != nil {
		return 0, fmt.Errorf("store: record buy: %w", err)
	}
	return res.LastInsertId()
}

// RecordSell records one partial sell and decrements the position's remaining
// tokens in the same transaction; when nothing remains the position is closed.
func (s *Store) RecordSell(sell Sell) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`INSERT INTO sells (position_id, sell_time, tokens_sold, base_out, price, reason)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		sell.PositionID, sell.Time.UTC().Format(time.RFC3339Nano),
		sell.TokensSold.String(), sell.BaseOut.String(), sell.Price, sell.Reason,
	); err != nil {
		return fmt.Errorf("store: insert sell: %w", err)
	}

	var remStr string
	if err := tx.QueryRow(`SELECT tokens_remaining FROM positions WHERE id = ?`, sell.PositionID).Scan(&remStr); err != nil {
		return fmt.Errorf("store: read remaining: %w", err)
	}
	rem, _ := new(big.Int).SetString(remStr, 10)
	rem.Sub(rem, sell.TokensSold)
	status := "open"
	if rem.Sign() <= 0 {
		rem = big.NewInt(0)
		status = "closed"
	}
	if _, err := tx.Exec(
		`UPDATE positions SET tokens_remaining = ?, status = ? WHERE id = ?`,
		rem.String(), status, sell.PositionID,
	); err != nil {
		return fmt.Errorf("store: update remaining: %w", err)
	}
	return tx.Commit()
}

// OpenPositions returns every position still open — what the price monitor walks.
func (s *Store) OpenPositions() ([]Position, error) {
	rows, err := s.db.Query(
		`SELECT id, pair, token, symbol, base, base_address, factory, mode, entry_time, entry_base_in, entry_tokens, entry_price, tokens_remaining, status
		 FROM positions WHERE status = 'open'`)
	if err != nil {
		return nil, fmt.Errorf("store: open positions: %w", err)
	}
	defer rows.Close()

	var out []Position
	for rows.Next() {
		var p Position
		var entryTime, baseIn, tokens, remaining string
		if err := rows.Scan(&p.ID, &p.Pair, &p.Token, &p.Symbol, &p.Base, &p.BaseAddress, &p.Factory, &p.Mode,
			&entryTime, &baseIn, &tokens, &p.EntryPrice, &remaining, &p.Status); err != nil {
			return nil, fmt.Errorf("store: scan: %w", err)
		}
		p.EntryTime, _ = time.Parse(time.RFC3339Nano, entryTime)
		p.BaseIn, _ = new(big.Int).SetString(baseIn, 10)
		p.Tokens, _ = new(big.Int).SetString(tokens, 10)
		p.TokensRemaining, _ = new(big.Int).SetString(remaining, 10)
		out = append(out, p)
	}
	return out, rows.Err()
}

// AddBlockedDeployer persists a deployer EOA to the blocklist. Idempotent — a
// deployer already blocked (e.g. a second rug) is left as-is, so the original
// reason/time stand. Called asynchronously off the hot path.
func (s *Store) AddBlockedDeployer(address, reason string, at time.Time) error {
	_, err := s.db.Exec(
		`INSERT OR IGNORE INTO blocklist (address, reason, blocked_at) VALUES (?, ?, ?)`,
		address, reason, at.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("store: block deployer %s: %w", address, err)
	}
	return nil
}

// BlockedDeployers returns up to limit blocked addresses ordered after `after`
// (exclusive) — keyset pagination over the address primary key. Pass "" for the
// first page, then the last address of each page to get the next. The blocklist
// only grows, so startup streams it in pages rather than loading the whole table
// in one query.
func (s *Store) BlockedDeployers(after string, limit int) ([]string, error) {
	rows, err := s.db.Query(
		`SELECT address FROM blocklist WHERE address > ? ORDER BY address LIMIT ?`,
		after, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("store: blocked deployers: %w", err)
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var addr string
		if err := rows.Scan(&addr); err != nil {
			return nil, fmt.Errorf("store: scan blocked: %w", err)
		}
		out = append(out, addr)
	}
	return out, rows.Err()
}

// Sells returns every sell recorded against a position, oldest first.
func (s *Store) Sells(positionID int64) ([]Sell, error) {
	rows, err := s.db.Query(
		`SELECT id, position_id, sell_time, tokens_sold, base_out, price, reason
		 FROM sells WHERE position_id = ? ORDER BY id`, positionID)
	if err != nil {
		return nil, fmt.Errorf("store: sells: %w", err)
	}
	defer rows.Close()

	var out []Sell
	for rows.Next() {
		var sell Sell
		var sellTime, tokensSold, baseOut string
		if err := rows.Scan(&sell.ID, &sell.PositionID, &sellTime, &tokensSold, &baseOut, &sell.Price, &sell.Reason); err != nil {
			return nil, fmt.Errorf("store: scan sell: %w", err)
		}
		sell.Time, _ = time.Parse(time.RFC3339Nano, sellTime)
		sell.TokensSold, _ = new(big.Int).SetString(tokensSold, 10)
		sell.BaseOut, _ = new(big.Int).SetString(baseOut, 10)
		out = append(out, sell)
	}
	return out, rows.Err()
}
