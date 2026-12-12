# TASK 04 — Design the news and earnings module

**Type:** design first, then build (phase 2 below). Produce one markdown document. Do not write Go implementation code
(short Go sketches of types and signatures are fine). Do not edit any file other than the
deliverable below.

**Deliverable:** `docs/design/04-news-earnings.md`

## Context — read these first, in full

1. `docs/task.md` — the hackathon spec (Go alert engine), especially **level 8**: daily rules on
   earnings through `field` (e.g. `earnings.earnings.0.surprise_prc`), and an alert when a symbol
   gets fresh news from the API; a news rule goes through the same rules API and **fires once per
   news item**. Every REST call costs 1 credit; 610 credits/min for the whole engine.
2. `evals/README.md`, the **F-cases** in `evals/public_cases.json`, and the `/earnings` responses
   in `evals/public_candles.json` (AAPL, MSFT).
3. `docs/design/00-contracts.md` — **binding** decisions D1–D13, package ownership, shared types.
   You own package `app/news`. Earnings field rules mostly reuse module 02's `field` operand and
   module 03's fundamentals cache. If you need to break a decision, say so explicitly in the
   "Conflicts" section.

Other modules are designed in parallel: 01 persistence (owns the SQLite schema), 02 calculation
(condition AST, operand/operator registries, three-valued evaluation, field paths), 03 data queue
(REST credit scheduler with priority lanes, caches), 05 engine core (single event loop).
Stay inside your ownership and use their seams.

Check the Twelve Data docs (https://twelvedata.com/docs): which news endpoint exists — if there is
none, say so and propose the closest thing the API offers (earnings calendar, press releases, …) —
plus its response shape, item IDs and credit cost. **Never write an API key into the doc.**

## What the document must cover

1. **Earnings rules via `field`.** What is specific beyond generic fields: freshness (≤ 1 day),
   what happens when a new report lands (index `0` shifts to the new report!), daily evaluation
   and live alerting.
2. **News rule spelling** through the same rules API. Propose the JSON (e.g. a new operand or a
   condition kind) so it fits 02's operand/operator registry **without special-casing the engine**.
   "Fires once per news item" is event semantics, not edge-triggered state: define how it coexists
   with `was_true` and with `all`/`any` (can a news event be combined with price conditions?
   decide and justify — prefer the simplest correct option).
3. **Dedup per news item across restarts:** persisted seen-item set keyed by
   `(rule_id, symbol, item_id)`; specify what you need from module 01's schema. First poll after
   rule creation: do existing items fire, or only items newer than the rule? Decide.
4. **Polling schedule** within the credit budget (lane 3, background), adaptive to the number of
   news symbols; `triggered_at` = item publish time vs detection time.
5. **Testing:** `testing` package only, fakes not mocks.
6. Sections required by 00-contracts.md: responsibilities / non-responsibilities; package layout
   and public API; data structures and complexity (time / space / credits); failure and restart
   behaviour; levels enabled (6 partly, 8) and how to test them.
7. **"Conflicts with contracts / decisions needing the lead"** — an explicit list, even if empty.

## Lead rulings that bind module 04

Read "Lead rulings — round 1" in `docs/design/00-contracts.md`, plus `docs/design/02-calculation.md`
(operand registry, `field` resolution, L2 classification) and `docs/design/05-engine.md` (C1).

- **L5 (user decision — keep it this simple):** a news rule fires one alert for every news item
  Twelve Data returns for a subscribed symbol. No combination with price/indicator conditions.
  You own a seen-set `(rule_id, symbol, item_id)` written in the same transaction as the alert;
  specify the table for module 01 to add. Item 2 of "What the document must cover" is answered by
  this: only propose the JSON spelling.
- **L3 (user decision):** earnings `field` rules are ordinary daily rules, evaluated by the
  scheduled daily worker (`app/daily`); you do not run a separate evaluator for them.
- **L4:** the alerts backstop key is `(rule_id, symbol, fire_seq)`, not `triggered_at`.

## Style

Concrete and opinionated. No speculative abstractions. Standard library before dependencies.

## When done

Append a section `## Summary for the lead` at the end of the doc: ≤ 200 words of key decisions and
the conflicts list verbatim.

## Phase 2 — build (after the design doc)

Implement `app/news` against `app/marketdata/types.go` (use `Client.Endpoint` with lane
Background) and the store's writer. Tests with `testing` only; `go test -race ./app/news/...`
and `gofmt` must pass. Touch no package outside `app/news`; anything you need elsewhere (schema,
rule parsing of the news spelling) goes in your doc's Conflicts section for the lead. Do not
commit.
