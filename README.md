# LqSniper

A real-time liquidity sniper for BNB Chain (BSC). It watches for brand-new
PancakeSwap pairs the moment they're created, filters out the noise and the
scams, and runs a configurable tiered exit strategy. It currently trades in a
**sandbox (paper) mode** — every buy and sell is simulated and recorded, so you
can measure whether the strategy would actually be profitable before risking a
cent.

> ### ⚠️ Disclaimer
> This is an educational project. Sniping new token launches is **extremely
> high-risk** — most new tokens are scams (rugs, honeypots, hidden mints) and you
> can lose your entire stake. This software is provided **as-is, with no warranty**
> and is **not financial advice**. There is no real-execution trading engine here
> yet; if you add one, you do so entirely at your own risk. Only ever risk money
> you can afford to lose completely.

---

## Why only new tokens?

The bot deliberately ignores established pairs (WBNB/USDC, etc.). Those are
efficiently priced — thousands of arbitrage bots correct any deviation in
milliseconds, so the edge is zero. New tokens have no price discovery yet; the
gap between the launch price and where the market settles is the only
opportunity, and it lasts ~2–5 minutes. The bot's whole job is to enter that
window, avoid the obvious traps, and **exit with discipline**.

The guiding principle: you can't out-analyze a scammer in real time, so don't
try. Recover your capital fast, then ride the rest with a trailing stop. Exit
discipline beats entry perfection.

---

## How it works

```
WebSocket (PairCreated event)
   → listener        receives raw logs, pumps them into a channel
   → main            drains the channel, one goroutine per pair
   → pipeline        a staged funnel of checks (cheap → expensive)
        decode  → reserve → token → score → honeypot → output → sandbox
   → monitor         watches each paper position's price and runs the exit strategy
   → store           SQLite record of every position and sell
```

### The staged funnel

Full checks cost ~10 RPC calls per pair; during launch storms (50+ pairs/min)
that hammers your node. So checks are ordered cheap → expensive and short-circuit
early:

| Stage | Cost | What it does |
|-------|------|--------------|
| **decode** | free | parse the event, resolve which side is our base token |
| **reserve** | 1 RPC | fetch reserves; skip if base liquidity is outside the configured window (waits for the funding `Sync` if the pool is empty at detection) |
| **token** | 2–3 RPC | symbol + decimals (cached) |
| **score** | in-mem + 1 RPC | suspicion scoring (see below); skip silently if it looks like spam |
| **honeypot** | `eth_simulateV1` | simulate a real buy **and** sell in one call; reject if the sell reverts or the round-trip tax is too high |
| **output** | 1 RPC | print the surviving candidate with latency stats |
| **sandbox** | 0 RPC | record a paper buy and start monitoring it |

### Suspicion scoring

Scoring is a **noise reducer, not a loss preventer** — it catches lazy bot spam,
not well-crafted scams. Signals (all configurable):

- round base reserve (e.g. exactly 3000) → `+2`
- duplicate reserve amount seen recently → `+3`
- target token deployed in the same block as the pair → `+3`

`0–2` = clean · `3–4` = suspicious (flagged) · `5+` = skipped as noise.

### Honeypot detection

The most important safety check. Instead of a deployed helper contract, it uses
`eth_simulateV1` to run a sequence of calls in a single RPC with state carried
between them — funding a simulated wallet, buying the token, then selling it
back — and reads real `balanceOf` results. If the sell reverts (a honeypot) or
the buy→sell round trip loses more than `max_tax_percent`, the pair is rejected.

> Requires an RPC node that supports `eth_simulateV1` (e.g. QuickNode).

### Exit strategy

Fully config-driven. On each price update (and a 5s heartbeat, so silent tokens
still get evaluated), sells fire in priority order:

1. **rug guard** — base reserve collapsed (LP pulled) → dump everything
2. **stop loss** — down past your floor vs entry → dump everything
3. **time exit** — too old and not yet de-risked → dump everything
4. **recover** — once up enough, sell *exactly enough* tokens to bank your
   capital + a buffer (dynamic size), turning the rest into a "free bag"
5. **trailing stop** — ride the free bag, sell it on a pullback from the peak

Every sell logs its profit; closing a position logs its net result and the
running cumulative P&L (tallied per base token).

---

## Quick start

Requirements: **Go 1.25+** and a **BSC WebSocket RPC endpoint** (a dedicated node
is strongly recommended — free tiers rate-limit, and the honeypot check needs
`eth_simulateV1`).

```bash
# 1. Configure
cp config.example.yml config.yml
# edit config.yml → set chains.bnb.websocket_url to your endpoint

# 2. Build
go build -o lqsniper ./cmd/main.go

# 3. Run (uses ./config.yml by default)
./lqsniper

# …or point at a specific config / db (one db per instance):
./lqsniper -c /path/to/config.yml
```

`config.yml` is gitignored so your endpoint/key never gets committed.

### What you'll see

```
[trader]  BUY  PEPE spend=0.05 WBNB tokens=1.0e7 entry=5.0e-9 pair=0x…
[monitor] PEPE price=1.1e-8 gain=+120.0% drop=+0.0%
[monitor] PEPE SELL recover profit=+120.0% returned=110% of capital (age=42s)
[monitor] PEPE SELL trailing_stop profit=+80.0% returned=40% of capital (age=1m18s)
[monitor] PEPE CLOSED net=+50.0% (returned 150% of capital) | WBNB cumulative: 3 trades net=+22.0%
```

> **Sandbox pricing is spot** — it does not yet model swap slippage on thin pools
> or transfer tax, so paper P&L is an optimistic upper bound.

---

## Configuration

Everything that varies lives in `config.yml` — addresses, thresholds, sizes,
strategy — so code owns logic and config owns values. See `config.example.yml`
for the fully-commented reference. Key sections:

- `chains.<chain>.base_tokens[]` — capital tokens with per-token reserve windows
  and paper buy size.
- `chains.<chain>.factories[]` — DEX factories to watch, each with its router and
  tax ceiling.
- `exit` — the tiered exit strategy (stop loss, time exit, trailing, rug guard,
  recover leg).
- `database` — SQLite path for positions and paper trades (one per instance, so
  you can run several nodes/locations side by side).

---

## Project layout

```
cmd/main.go              entry point, event loop, decoder registry
src/config/              config types + YAML loader
src/listener/            WebSocket subscription + reconnect (zero business logic)
src/decoder/             PancakeSwap V2 ABI + PairCreated/Sync decoding
src/pipeline/            the staged funnel (one file per stage)
src/chain/               raw eth_call helpers (reserves, token metadata)
src/cache/               token metadata cache
src/honeypot/            eth_simulateV1 buy/sell simulator
src/monitor/             live price tracking + exit strategy
src/store/               SQLite persistence (positions + sells)
```

---

## Roadmap

| Phase | Focus | Status |
|-------|-------|--------|
| 1 | Real-time detection, reserve filtering, latency tracking | ✅ Done |
| 2 | Suspicion scoring / noise filtering | ✅ Done |
| 3 | Honeypot detection (sell sim, tax) | ✅ Done |
| 4 | Sandbox engine: paper buys/sells, live monitoring, tiered exits | 🔨 Current |
| 4+ | AMM-accurate fills (slippage + tax), real on-chain execution | ⏳ Planned |
| 5 | Telegram alerts | ⏳ Planned |
| 6 | Multi-chain (Ethereum, Arbitrum — config-driven) | ⏳ Planned |

---

## Notes for the curious

- **Pure-Go honeypot sim** — no Solidity helper contract; state overrides +
  `eth_simulateV1` do buy→sell in one RPC.
- **Decimal-free price math** — the monitor works in raw reserve ratios; decimals
  are constant per pair and cancel in every comparison (gain, drop, P&L %).
- **Two independent WS connections** — the listener owns its own connection for
  the log subscription; a separate shared client serves all `eth_call` work.

Built incrementally as a learning project. PRs/ideas welcome — but remember the
disclaimer.

---

## License

LqSniper is free software, licensed under the **GNU General Public License v3.0
or later** (GPL-3.0-or-later). See [LICENSE](LICENSE) for the full text.

    Copyright (C) 2026  LqSniper authors

    This program is free software: you can redistribute it and/or modify it
    under the terms of the GNU General Public License as published by the Free
    Software Foundation, either version 3 of the License, or (at your option)
    any later version. This program is distributed WITHOUT ANY WARRANTY; see
    the GNU General Public License for more details.
