# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Goal

A production-grade liquidity sniper bot on BNB Chain (BSC) that detects new token pair launches in real time, evaluates them via suspicion scoring, and will eventually execute buy/sell orders automatically.

**Current Phase:** Phase 2 (Signal Quality / Noise Filtering)

## Build & Run

```bash
# Build
go build -o lqsniper ./cmd/main.go

# Run (uses config.yml by default)
./lqsniper

# Run with custom config
./lqsniper -c /path/to/config.yml

# Tidy modules
go mod tidy
```

There are no tests, linter configs, or Makefiles in this project yet.

## Tech Stack

- **Language:** Go 1.25+ (module: `lqsniper`)
- **Blockchain SDK:** go-ethereum v1.17
- **Target Chain:** BNB Chain (BSC)
- **Target DEX:** PancakeSwap V2 (V3 planned)
- **Config:** YAML (`config.yml`)
- **Concurrency:** golang.org/x/sync/errgroup

## Architecture

### Data Flow

```
WebSocket (PairCreated event)
    → listener.go        — receives raw logs, pumps into channel (buffer: 64)
    → main.go            — drains channel, spawns goroutine per pair
    → handler/pair.go    — decodes, filters, fetches RPC data, prints
    → chain/chain.go     — getReserves() eth_call
    → chain/token.go     — symbol(), decimals() eth_call (name() skipped, aliased to symbol)
    → cache/token.go     — avoids repeat symbol lookups
```

### Actual File Layout

```
cmd/main.go              — entry point, event loop, decoder registry
src/config/config.go     — config types and YAML loader
src/listener/listener.go — WebSocket subscription, reconnect logic
src/decoder/decoder.go   — PairEvent, ReserveState types, Decoder interface
src/decoder/pancake_v2.go — PancakeSwap V2 ABI + decoder implementation
src/handler/pair.go      — per-pair handler (RPC fetch, filtering, output)
src/chain/chain.go       — FetchReserves() via raw eth_call
src/chain/token.go       — FetchTokenInfo() with bytes32 fallback
src/cache/token.go       — thread-safe token metadata cache (RWMutex)
```

### Design Rules

- **Listener has zero business logic** — only WebSocket connection and log pumping
- **Each decoder owns its own ABI** — no ABI file paths in config
- **Config owns addresses/thresholds/credentials** — code owns logic
- **Handler never opens new RPC connections** — reuses shared ethclient from main
- **Listener never imports handler or decoder** — unidirectional dependency flow
- **Each pair processed in its own goroutine** — `go h.Handle(ctx, raw, time.Now().UTC())`
- **All RPC calls per pair run concurrently** via errgroup (reserves + block header + token info)
- **Two independent WS connections to the same node** — listener dials its own client (`listener.connect`) for the log subscription; main dials a separate shared client for all `eth_call`/`eth_getBlockByNumber` work. Config exposes only `websocket_url` (no separate RPC URL), so both ride the same endpoint.
- **Listener owns the reconnect loop** (`reconnectDelay = 5s`); a dropped subscription returns an error from `connect`, and `Run` re-dials. The handler-side client is never reconnected.

## Coding Conventions

- **All `time.Now()` calls must use `.UTC()`**
- **Never filter aggressively on a single signal** — use suspicion scoring
- **Import paths:** `lqsniper/src/...` (source lives in `src/`, not `internal/`)
- **Logging:** `log.Printf("[module] message")` with module tags: `[main]`, `[listener]`, `[handler]`, `[decoder]`, `[chain]`
- **Big numbers:** `*big.Int` for reserves (no precision loss), `*big.Float` only for display/division
- **Token metadata fallback chain:** try standard string return → fallback to bytes32 → default "UNKNOWN"
- **`name()` is never fetched** — it costs a separate eth_call (plus a bytes32 fallback) and feeds no decision; scoring keys off the symbol pattern. `TokenInfo.Name` is aliased to `Symbol` for display. Only revisit if a name/symbol mismatch becomes a scam signal, gated behind Stage 3/4 of the RPC funnel.
- **Decimals default:** 18 on RPC failure

### Hardcoded EVM Selectors

```
getReserves(): []byte{0x09, 0x02, 0xf1, 0xac}
name():        []byte{0x06, 0xfd, 0xde, 0x03}  // standard selector, intentionally not called
symbol():      []byte{0x95, 0xd8, 0x9b, 0x41}
decimals():    []byte{0x31, 0x3c, 0xe5, 0x67}
```

## Key Types

```go
decoder.PairEvent      // Factory, Token0/1, TokenBase/Target, Token0IsBase, PairAddr, PairIndex, TxHash, BlockNum
decoder.ReserveState   // ReserveBase, ReserveTarget (*big.Int), FetchedAt
chain.TokenInfo        // Address, Name, Symbol, Decimals
decoder.Decoder        // interface: PairCreatedTopic(), DecodePairCreated()
```

## Config Structure

See `config.yml` for the full config. Key sections:
- `chains.bnb.base_tokens[]` — each has `symbol`, `address`, `decimals`, `min_reserve`, `max_reserve`
- `chains.bnb.factories[]` — each has `name`, `address`, `type` (maps to decoder)
- `filters` — duplicate reserve window/max hits, scoring thresholds (Phase 2)
- `telegram` — bot_token, chat_id (not yet implemented)

## Phase Roadmap

| Phase | Focus | Status |
|-------|-------|--------|
| 1 | Real-time pair detection, reserve filtering, latency tracking | Done |
| 2 | Suspicion scoring system, noise filtering (`src/analyzer/scorer.go`, `src/chain/contract.go`) | Current |
| 3 | Honeypot detection (simulated buy/sell, transfer tax, ownership check) | Planned |
| 4 | Execution engine (buy/sell, slippage, gas strategy, auto-sell) | Planned |
| 5 | Telegram alerts (scores, prices, BSCScan/Poocoin links) | Planned |
| 6 | Multi-chain expansion (Ethereum, Arbitrum — config-driven) | Planned |

### Phase 2 Scoring Signals (to implement)

| Signal | Score |
|--------|-------|
| Round reserve amount (e.g. exactly 3000.0000) | +2 |
| Round token supply (e.g. exactly 100,000,000) | +1 |
| Low reserve/supply ratio (priced below threshold) | +2 |
| Random alphanumeric symbol (e.g. ELM7Q) | +2 |
| Token deployed in same block as pair | +3 |
| Duplicate reserve amount seen recently | +3 |
| Token contract too old | +1 |

Score thresholds: 0-2 = clean (opportunity), 3-4 = suspicious (warning), 5+ = noise (skip silently). All configurable in `config.yml` under `filters`.


# lqsniper — Strategy & Logic Notes

Companion to CLAUDE.md. Captures the reasoning behind buy/sell decisions, scam awareness, and the filtering architecture. Read this before building Phase 2+ logic.

---

## Core Edge

The bot only profits from NEW token launches — never established pairs (WBNB/USDC etc).

Reason: established pairs are efficiently priced; thousands of arbitrage bots correct any deviation in milliseconds. Edge = zero.

New tokens have no price discovery yet. The gap between launch price and where the market settles is the only opportunity. That window is ~2-5 minutes.

---

## Launch Lifecycle (mental model)

```
Block 1     pair created (detection point)
Block 1-2   liquidity added by deployer
Block 2-3   first bots enter
Block 3-5   FOMO humans enter
Block 5-10  price peak
Block 10+   deployer dumps / rug
```

Detection happens at Block 1 but liquidity may not exist until Block 2.
Buying at zero reserve = failed tx. Must confirm non-zero reserve first.

---

## Buy Strategy

Preferred: two-stage / pre-arm
```
Stage A: detect → score → if clean, ARM (prepare tx, fetch everything)
Stage B: confirm liquidity → fire buy instantly
```

Buy triggers (all must pass):
- score below threshold
- reserve in configured range
- non-zero reserve confirmed
- honeypot sim passed
- max 0.5 BNB per trade

---

## Sell Strategy (where most bots lose)

Buying is easy. Exit discipline is what determines profit/loss.

Recommended tiered exit:
```
+80%  → sell 60% (recover capital + some profit)
+150% → sell remaining
-25%  → full stop loss (non-negotiable, no emotion)
3 min elapsed and not in profit → exit at market
```

Principle: you will never catch the top. Out-EXIT scammers, don't try to out-analyze them. Take profit and leave.

---

## Scam Types & Defenses

| Scam | Mechanic | Defense |
|---|---|---|
| Rug pull | Deployer drains BNB after buyers enter | LP lock/burn check |
| Honeypot | Buy works, sell blocked for everyone but deployer | Sell simulation (eth_call) — MOST IMPORTANT |
| Wash trading | Self-trades fake volume to lure real buyers | Hard to detect — rely on fast exit |
| High tax | 99% sell tax; sell "works" but you keep ~1% | Tax simulation before buy |
| Hidden mint | Deployer mints new supply, dumps to zero | Contract function analysis |

Key truth: wash trading cannot be detected reliably in real time. Only defense is fast tiered exit. The deployer's model depends on you being greedy and slow.

---

## Scoring System — Realistic Expectations

Scoring is a NOISE REDUCER, not a loss preventer.

Catches:
- obvious bot spam (round-number farms)
- zero/dust liquidity
- laziest scams

Does NOT catch:
- well-crafted honeypots (look perfect)
- imminent rugs
- sophisticated scams engineered to pass scoring

Do NOT trust scoring as a safety net. Real protection = honeypot sim + position sizing + hard stop loss.

---

## RPC Cost Management — Staged Funnel

Problem: full checks = ~10-11 RPC calls per pair. During launch storms (50+ pairs/min) this hammers the node and hits rate limits.

Solution: order checks cheap → expensive, short-circuit early.

```
Stage 1 — FREE (in-memory, 0 RPC)
  base token in list? / symbol pattern / duplicate cache
       ↓ survivors only
Stage 2 — CHEAP (1 RPC)
  getReserves → in range?
       ↓ survivors only
Stage 3 — MEDIUM (2-3 RPC concurrent)
  token info / total supply / ratio
       ↓ survivors only
Stage 4 — EXPENSIVE (real candidates only)
  honeypot sim / tax / LP lock
```

Effect: ~50 pairs → ~71 RPC calls (vs 500+ naive). ~7x reduction.

---

## The Speed vs Safety Tradeoff

Cannot have both. Choose lean:
```
Fast bots → minimal checks, accept losses, win on speed + volume
Safe bots → full checks, miss fast launches, win on avoiding rugs
```

Math favors fast + hard stop loss:
```
Honeypot you can't sell = -100%
Rug you exit fast       = -25%
Speed to exit > perfection at entry
```

For v1: keep honeypot sim as the ONE expensive check always run. Skip LP/tax initially, rely on fast exit. Use a dedicated node (not free tier) for production.

---

## Position Sizing — The Real Safety Net

```
Never risk more than affordable to lose entirely.
0.5 BNB per trade max.
Survive losing streaks via small consistent sizing.
Stop loss saves you more often than entry filters do.
```

---

## Hard Rules
1. New tokens only — never established pairs
2. Honeypot sim before every buy (Phase 3 priority)
3. Hard stop loss always — no "it might recover"
4. Tiered exit — recover capital on first sell
5. Time limit exit — dead tokens rarely revive
6. Paper trade for weeks before real capital
7. Only risk money you can afford to lose entirely
8. Scoring filters noise, it does NOT prevent loss

---

## TODO (deferred) — Token Cache Strategy

Revisit AFTER the strategy/execution systems are started. Decision already reasoned out:

Split signals by scope:
- Token-intrinsic (random symbol, round supply, same-block deploy, decimals, totalSupply)
  → same for the token in ANY base pair. Cacheable and reusable.
- Pair-level (reserves, range, reserve/supply ratio, duplicate reserve)
  → unique per pair. Must be re-run every time.

Two cache jobs:
1. Cache token-intrinsic FACTS (symbol, decimals, supply, deploy block) so a second
   pair of the same token skips those RPC calls.
2. Cache token-intrinsic NOISE verdicts as a skip-list — a token marked noise by
   token-level signals is junk in any base, so skip all its future pairs.

Guardrail: only blocklist a token when the noise verdict came from TOKEN-level signals.
Never blocklist the token for a PAIR-level rejection (bad reserve range, dup reserve) —
that verdict belongs to one pool, not the token.

Persistence: NOT needed for detection (post-restart, launch windows are already over).
Persistence becomes required only at Phase 4 execution (don't re-buy across restarts),
and that's about positions, not token metadata.

Current state: cache/token.go is an in-memory metadata cache; near-useless on the hot
path today (every new token is a unique cache miss).