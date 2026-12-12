# TASK 03 — Design the market-data / data-query-queue module

**Type:** design first, then build (phase 2 below). Produce one markdown document. Do not write Go implementation code
(short Go sketches of types and signatures are fine). Do not edit any file other than the
deliverable below.

**Deliverable:** `docs/design/03-data-queue.md`

## Context — read these first, in full

1. `docs/task.md` — the hackathon spec (Go alert engine, levels 1–9). Key facts: Twelve Data REST +
   WebSocket, **610 credits per minute for the whole engine**, every REST call costs 1 credit
   (fundamentals included), on `429` the engine must wait for the next minute instead of retrying.
2. `evals/README.md` — how daily backtests are graded (trading-day definitions per asset class).
3. `docs/design/00-contracts.md` — **binding** decisions D1–D13, package ownership, shared types.
   You own package `app/marketdata`. If you need to break a decision, say so explicitly in the
   "Conflicts" section instead of silently diverging.

Other modules are designed in parallel: 01 persistence (SQLite schema + writer), 02 calculation
(condition evaluator, indicators, backtest), 04 news/earnings, 05 engine core (single event loop).
Stay inside your ownership and talk to them only through the seams in 00-contracts.md.

## Facts already established (do not re-litigate)

- Batch requests (comma-separated symbols) **do not** save credits: 1 credit per symbol.
- WebSocket has its **own** credit pool, capped at **1,500 symbols** on this plan.
- Warm-up depth is **500 bars** for every indicator series (D6); `outputsize=500` is still 1 credit.
- Total daily budget is ~878k credits; the real risk is **burst starvation**, not total volume.
- Single engine goroutine, no sharding (D1).

Verify against the Twelve Data docs (https://twelvedata.com/docs): endpoint names, `outputsize`
max, the response headers reporting credits used/left, WebSocket subscribe / unsubscribe /
heartbeat message formats and limits, `429` behaviour. **Never write an API key into the doc.**

## What the document must cover

1. **REST client + credit scheduler (D10).** Minute-aligned token bucket at 610/min; staying in
   sync with the server's minute accounting via response headers; priority lanes
   (1 Interactive backtest / rule-create, 2 stream warm-up / gap backfill, 3 background
   daily / fundamentals / news / earnings) and starvation rules (reserved headroom for lane 1?);
   `singleflight` keying; context cancellation when an HTTP caller gives up; `429` → sleep to next
   minute boundary; retries for 5xx/network; timeouts; queue-depth bounds and what callers see when
   the queue is too deep.
2. **Caches (D12).** Daily candles per symbol: staleness = "last trading day" semantics for stocks
   vs crypto/forex; refresh scheduled after each asset class's close. Fundamentals per
   `(symbol, endpoint)` ≤ 24 h with TTL staggered by `hash(symbol)`. Persistence of caches so a
   restart costs 0 credits — propose a table, but note that module 01 owns the schema.
   Cold-start burst: a user creates rules on 300 new symbols at once — expected latency and how
   backtest requests behave.
3. **Stream warm-up and gap backfill (lane 2).** 500 bars (D6). Decide the open question from
   00-contracts: aggregate `1min` into `5min` (2,500 × 1min bars fits one 5,000-bar call) vs fetch
   directly; `1h` must be fetched directly. Alignment of API candle boundaries vs locally built
   candles (forex/crypto, `timezone` param).
4. **WebSocket manager (D11).** Refcounted `Acquire/Release`; batched subscribe; reconnect with
   backoff; heartbeats; resubscribe on reconnect; how ticks reach the engine (channel, backpressure
   — never block the WS reader indefinitely; what is dropped if the engine is slow?); detecting a
   dead stream fast enough for the 30 s restart target; use the exchange timestamp from the
   message as tick time; `400` reason when the 1,500 cap would be exceeded.
5. **Credit budget table** for a plausible load: 3,000 daily symbols × 2 fundamental endpoints,
   500 stream symbols with indicators, news on 300 symbols. Show it fits and the maximum news
   polling rate that remains.
6. **Testing:** `testing` package only — `httptest` fake Twelve Data server, fake clock. No testify,
   no mock generators.
7. Sections required by 00-contracts.md: responsibilities / non-responsibilities; package layout
   (`app/marketdata/{service,repository,worker}` per README conventions) and public API; data
   structures and complexity (time / space / credits); failure and restart behaviour; levels
   enabled (2, 3, 4, 7) and how to test them.
8. **"Conflicts with contracts / decisions needing the lead"** — an explicit list, even if empty.

## Requirements from module 02 (calculation) — `docs/design/02-calculation.md`

Read 02's doc (§9 in particular). Module 03 must:

- Return `Candle.Start` in the **exchange's timezone** (02 treats a daily candle as closed from the
  next local midnight in that timezone).
- Distinguish, in the fundamentals cache, **"no data for this symbol / path absent"** (→ False)
  from **"fetch failed / not loaded yet"** (→ Unknown). Cache the former; never cache the latter
  as an answer.
- Export `FieldEndpoints` (the set of fundamentals endpoints rules reference) as 02 expects.
- For live daily rules: when a new closed daily bar is fetched, send an `engine.DailyBars`
  message to the engine (05 evaluates). A fundamentals refresh alone does **not** trigger
  evaluation.

## Requirements from module 01 (persistence) — `docs/design/01-persistence.md`

Read 01's doc (its "Conflicts" list in particular). Module 03 must:

- Decide on the offered `api_cache` table, and whether daily candles are stored there as raw
  `time_series:1day` bodies or in `candles` with interval `1day`. Say which in your doc.
- Persist fetched warm-up / backfill bars via `WriteOp.Candles`, so a restart does not re-spend
  credits.
- Never case-fold symbols (non-`EVAL:` symbols are uppercase as given in the rule).
- Tick delivery: the writer never drops and may block the engine loop, so the WS reader must
  never block on the engine. Design the overflow policy explicitly. **Caution from the lead:**
  conflating ticks per symbol (keeping only the latest) can hide a `crosses_*` that goes up and
  back down between kept ticks. Prefer a buffer big enough that conflation essentially never
  happens, log and count it when it does, and state the trade-off.

## Lead rulings that bind module 03

Read "Lead rulings — round 1" in `docs/design/00-contracts.md` and `docs/design/05-engine.md`
(its C9 lists what the engine needs from you). In short:

- **L8:** intraday bars in UTC, daily bars in the exchange timezone; `TimeSeries` returns bars
  oldest first **including the in-progress bar**.
- **L3 (user decision, supersedes the `engine.DailyBars` note above):** daily rules run on a
  **schedule**. The daily worker (`app/daily`, built by module 02) calls you at a fixed time per
  asset class to refresh daily bars + fields for all daily-rule symbols, then evaluates. You do
  not push daily updates to the engine. Your refresh API must let the worker wait for "all
  daily symbols of asset class X are fresh" within the credit budget.
- **L11 (user decision):** add `Indicator(ctx, p, symbol, spec, outputsize)` to `Client` for daily
  indicators outside the six local ones (Twelve Data indicator endpoint, 1 credit, cached per
  trading day). The Go signature is fixed in `app/marketdata/types.go`.
- `Acquire`, `Release` and `FieldSource` must never block the engine loop. Capacity errors are
  returned to the engine, which maps them to `400`.
- WS tick channel buffer: 05 assumes 8192. Keep the best timestamp precision the feed gives.

## Style

Concrete and opinionated. No speculative abstractions ("for the future" layers that do nothing
today). Standard library before dependencies; if you propose a dependency (e.g. a WebSocket
library), justify it in one line.

## When done

Append a section `## Summary for the lead` at the end of the doc: ≤ 200 words of key decisions,
anything in the Twelve Data docs that contradicts the established facts above, and the conflicts
list verbatim.

## Phase 2 — build (after the design doc)

Implement `app/marketdata` exactly against the interfaces in `app/marketdata/types.go`
(already in the repo — do not change them without writing the reason in your doc's Conflicts
section). Tests with `testing` + `httptest` only; `go test -race ./app/marketdata/...` and
`gofmt` must pass. Touch no package outside `app/marketdata` and do not commit. Read the API key
from the `TWELVEDATA_API_KEY` environment variable; never log or hard-code it.
