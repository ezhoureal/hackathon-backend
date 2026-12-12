# 04 — News and Earnings

Package: `app/news`.
Binding inputs: `docs/task.md` (levels 6, 8), `evals/`, `00-contracts.md` (D1–D13, L1–L12), `01-persistence.md`, `02-calculation.md`, `05-engine.md`.

---

## 1. Responsibilities and non-responsibilities

**In scope**
- Polling Twelve Data's `/press_releases` endpoint (the API's closest equivalent to symbol news) via `marketdata.Client.Endpoint` on the `Background` lane.
- Adaptive polling schedule that respects the 610 credits/min engine budget and shares one REST call per symbol across all rules watching that symbol.
- Parsing press-release items, extracting or deriving stable `item_id`s, and filtering out historical items published before a rule's `CreatedAt`.
- Event-semantics alerting for news rules (L5): one alert per `(rule_id, symbol, item_id)`, persisted atomically with the seen-set in `store.WriteOp`.
- Documenting the earnings-specific behaviour of `field` rules (freshness, index-`0` shift, missing paths) on top of `app/condition` and `app/daily`.

**Not in scope**
- Evaluating earnings `field` rules live or in backtest (L3: `app/daily` and `app/backtest` own this; `app/news` runs no separate earnings evaluator).
- Parsing rule JSON or managing rule CRUD/HTTP routes (`app/condition`, `app/rule`, `app/alert`).
- SQLite schema, migrations, or writer goroutine (`internal/store`).
- Credit bucket, `429` sleep, or HTTP transport (`app/marketdata`).

---

## 2. Twelve Data endpoints

### 2.1 News: `/press_releases`

Twelve Data does **not** have a generic `/news` or `/market_news` endpoint. The closest official endpoint in Twelve Data's Fundamental Data API is **`/press_releases`** (`GET https://api.twelvedata.com/press_releases?symbol=<sym>`, available on Basic plan and above).

- **Credit cost:** 1 credit per call (1 credit per symbol per poll, per `docs/task.md`). `/last_change/press_releases` also costs 1 credit, so polling `/press_releases` directly avoids spending 2 credits.
- **Response shape:**
  ```json
  {
    "meta": { "symbol": "AAPL", "name": "Apple Inc", "currency": "USD", "exchange": "NASDAQ" },
    "press_releases": [
      {
        "id": "pr_12345",
        "datetime": "2026-12-12 14:30:00",
        "title": "Apple Announces ...",
        "description": "...",
        "url": "https://...",
        "source": "PR Newswire"
      }
    ],
    "status": "ok"
  }
  ```
- **Item IDs:** Use `id` if present and non-empty. If an item omits `id`, fall back to a deterministic 32-hex-char SHA-256 digest of `symbol + "\x00" + timestamp + "\x00" + title + "\x00" + url`.
- **Timestamps:** Accept `published_at` or `datetime` in RFC 3339 or `2006-01-02 15:04:05` (UTC).

### 2.2 Earnings: `/earnings`

Twelve Data's `/earnings` endpoint returns `{"earnings": [{"date", "time", "eps_estimate", "eps_actual", "difference", "surprise_prc"}, ...]}` sorted newest-first (`0` is the latest report). Credit cost is 1 credit per symbol per refresh (≤ 1/day via `03`'s cache, D12).

---

## 3. Earnings rules via `field` (L3)

Per ruling **L3**, earnings `field` rules (e.g. `earnings.earnings.0.surprise_prc`) are ordinary **daily rules** (`ModeDaily`) evaluated by `app/daily` after market close. What is specific to earnings beyond generic `field` paths:

1. **Freshness (≤ 1 day, D12):** `03` caches `/earnings` for ≤ 24 h (staggered by `hash(symbol)`) and persists it in `api_cache` so restarts cost 0 credits. `app/daily` refreshes `earnings` via `03` before running the cross-sectional pass.
2. **Index `0` shift when a new report lands:** Because `/earnings` orders reports newest-first, `earnings.earnings.0.*` shifts from the previous quarter to the new quarter as soon as `/earnings` updates.
   - `field` is "current value" (`docs/task.md`, L3): both `prev` and `cur` in `app/daily` see the new index-`0` value.
   - A threshold rule (e.g. `surprise_prc > 5`) that was `false` under the old quarter and becomes `true` under the new quarter fires once (`false → true`). If it was already `true` and stays `true`, `was_true` remains `1` and it does not re-fire.
   - A gated crossing (e.g. F01: `surprise_prc < 5` AND `price crosses_below sma(20)`) evaluates the crossing on the last two closed daily bars with the current `field` value.
3. **Missing path (F03, D4):** For ETFs, forex, or crypto without `/earnings` data, `03` returns `ErrNoData` → `FieldSource` returns `ok=false, ready=true` → comparison evaluates to `False` (never `Unknown`, never fires).

---

## 4. News rule spelling (L5)

Per ruling **L5**, a news rule fires one alert for every item returned by `/press_releases` for a subscribed symbol, with **no combination** with price, indicators, or `all`/`any`.

**JSON spelling** via `POST /users/{user_id}/rules`:

```json
{
  "name": "AAPL press releases",
  "symbols": ["AAPL", "MSFT"],
  "condition": {"news": {}}
}
```

- `"news"` is a top-level condition kind in `app/condition.Parse` (alongside `"all"`, `"any"`, and comparison `{"left","op","right"}`).
- `Deps` sets `Mode: ModeNews`, `Backtest: false`, `Endpoints: ["press_releases"]`.
- **Validation (`400`):**
  - `{"news": ...}` not an empty object `{}` → `condition.news: must be an empty object {}`.
  - `"news"` combined with `"all"`, `"any"`, or `"left"/"op"/"right"` → `condition: "news" cannot be combined with all, any, or comparisons`.
  - `EVAL:` symbol on a news rule → `symbols[i]: news rules are not supported for EVAL: symbols`.
  - `GET .../backtest` on a news rule → `rule: news rules do not support backtest`.

---

## 5. Dedup across restarts and first-poll behaviour

### 5.1 Persistence contract (`internal/store`)

Module `01` adds `news_seen` (migration `0002_news_seen.sql`):

```sql
CREATE TABLE news_seen (
  rule_id  TEXT NOT NULL,
  symbol   TEXT NOT NULL,
  item_id  TEXT NOT NULL,
  seen_at  INTEGER NOT NULL,
  PRIMARY KEY (rule_id, symbol, item_id)
) WITHOUT ROWID;
```

`WriteOp` gains `NewsSeen []NewsSeenRow` (`RuleID, Symbol, ItemID string; SeenAt time.Time`). Inside one transaction, `apply.go` runs `INSERT OR IGNORE INTO news_seen ...` together with `INSERT OR IGNORE INTO alerts ...`. `DeleteRules` also runs `DELETE FROM news_seen WHERE rule_id = ?`.

Per **L4**, `alerts` uses unique key `(rule_id, symbol, fire_seq)` (not `triggered_at`), so two distinct press releases sharing the same publish timestamp both persist cleanly. `app/news` tracks `fire_seq` per `(rule_id, symbol)` in memory, initialized at boot from `MAX(fire_seq)` in `alerts` (or `rule_state`).

### 5.2 First poll after rule creation

**Decision: only items with `published_at >= rule.CreatedAt` fire.**

- Historical press releases published before the rule was created are ignored (not written to `news_seen` and not alerted).
- Items published at or after `rule.CreatedAt` fire once and are recorded in `news_seen`, so a restart neither re-fires already-seen items nor misses items published while the engine was down.

---

## 6. Polling schedule and `triggered_at`

- **Shared per-symbol polling:** `app/news` maintains `bySymbol[symbol] -> []*newsRule`. One `Client.Endpoint(ctx, marketdata.Background, "press_releases", symbol)` call (1 credit) fans out to all rules subscribed to `symbol`.
- **Credit budget & adaptive interval:** Reserve at most `B = 120` credits/min (~20% of 610/min) on Lane 3 (`Background`) for news polling. For `N` unique news symbols:
  - `interval = max(60s, time.Duration(N) * time.Minute / B)`
  - `N <= 120`: every symbol polled every **60 s**.
  - `N = 600`: every **5 min**; `N = 1,500`: every **12.5 min**.
  - Polls are paced evenly (`interval / N`, floor 50 ms) to avoid bursting Lane 3. On `429`, `03` sleeps to the next minute boundary (D10); `app/news` logs and moves to the next symbol.
- **`triggered_at`:** Set to the item's publish timestamp (`published_at` / `datetime`, clamped to `now` only if in the future so `triggered_at <= detected_at` always holds). `detected_at` is stamped by the writer at commit (L7). `values` carries `{"item_id", "title", "url", "source"}`.

---

## 7. Package layout and public API

```
app/news/
  worker.go       Worker, rule registry, adaptive pacer, PollOnce
  parse.go        /press_releases JSON decoding, item_id fallback hash, timestamp parser
  worker_test.go  Unit and restart tests (testing stdlib only)
```

```go
type Store interface {
    LoadNewsSeen(ctx context.Context) (map[NewsKey]struct{}, error)
    MaxFireSeq(ctx context.Context) (map[store.RuleSymbol]int64, error)
    Submit(ctx context.Context, op store.WriteOp) error
}

type Worker struct { /* client, store, now, mu, rules, bySymbol, seen, fireSeq */ }

func New(client marketdata.Client, st Store, now func() time.Time) *Worker
func (w *Worker) LoadRules(rules []rule.Rule)
func (w *Worker) AddRule(ctx context.Context, r rule.Rule) error
func (w *Worker) RemoveRule(ctx context.Context, ruleID string) error
func (w *Worker) PollOnce(ctx context.Context, symbol string) error
func (w *Worker) Run(ctx context.Context) error
```

---

## 8. Data structures and complexity

- **In-memory state:** `rules map[string]rule.Rule`, `bySymbol map[string]map[string]rule.Rule`, `seen map[NewsKey]struct{}` (where `NewsKey{RuleID, Symbol, ItemID}`), `fireSeq map[store.RuleSymbol]int64`.
- **Time per poll:** `O(M + R_sym)` where `M` is items in the `/press_releases` response and `R_sym` is rules on that symbol; `O(1)` seen lookup per `(rule, item)`.
- **Space:** `O(S + R + K)` where `S` = unique news symbols, `R` = active news rules, `K` = seen items since rule creation.
- **Credits:** 1 credit per unique news symbol per poll, capped at ≤ 120 credits/min.

---

## 9. Failure and restart behaviour

- **Crash before `WriteOp` commit:** `news_seen` and `alerts` are in the same `WriteOp`, so neither commits. On restart, the next poll sees the item again and fires it once.
- **Crash after `WriteOp` commit:** `LoadNewsSeen` restores `seen` and `MaxFireSeq` restores `fireSeq`, so the item is skipped on restart.
- **API `ErrNoData`:** Normal for symbols without press releases (e.g. crypto/forex/ETF); 0 alerts, no error.
- **Transient API error / `429`:** `seen` is unchanged; next poll retries.

---

## 10. Levels enabled and testing

- **Enables:** Level 8 (news alerts via `/press_releases`, once per item through the rules API; earnings `field` rules are enabled by `app/daily` + `app/backtest` + `03`). Also supports Level 6 (`earnings` field documentation).
- **Tests (`testing` package only, fakes not mocks):**
  1. `parse_test`: `id` extraction, SHA-256 fallback when `id` is missing, RFC 3339 & `2006-01-02 15:04:05` timestamps, malformed JSON.
  2. `first_poll_test`: items before `rule.CreatedAt` do not fire; items at/after `rule.CreatedAt` fire once.
  3. `fanout_and_dedup_test`: two rules on `AAPL` trigger 1 `marketdatatest.Client` call (`Calls["press_releases"] == 1`), both rules fire, re-polling emits 0 new alerts.
  4. `restart_test`: new `Worker` loaded from the same fake/SQLite store does not re-fire seen items and continues `fire_seq` monotonically.
  5. `delete_test`: `RemoveRule` stops future alerts and drops in-memory `seen` entries.
  6. `pacer_test`: adaptive interval scales above 60 s when `N > 120`.

---

## 11. Conflicts with contracts / decisions needing the lead

1. **`internal/store` (01-persistence):** Add `news_seen` table (`0002_news_seen.sql`), `LoadNewsSeen`, `NewsSeen []NewsSeenRow` on `WriteOp`, and `DELETE FROM news_seen WHERE rule_id = ?` in `DeleteRules`. Also confirm L4's `UNIQUE(rule_id, symbol, fire_seq)` on `alerts` (replacing `triggered_at` in `01-persistence.md` §3) and `FireSeq` on `store.Alert`.
2. **`app/condition` (02-calculation):** Add `{"news": {}}` top-level condition kind and `ModeNews` in `Deps` (`Backtest: false`, `Endpoints: ["press_releases"]`), rejecting any combination with `all`, `any`, or comparisons (`400`, per L5).
3. **`app/rule` (01-persistence) / `app/engine` (05-engine):** Reject `EVAL:` symbols on `ModeNews` rules (`400`), and route `ModeNews` rules to `app/news.Worker` (`AddRule`/`RemoveRule`) instead of `app/engine` (or have `app/engine` forward them).
4. **`app/marketdata` (03-data-queue):** `Client.Endpoint(ctx, Background, "press_releases", symbol)` must **not** use the 24 h fundamentals cache (D12); use TTL ≤ 30 s (or bypass cache) so `app/news` sees fresh items on each poll.

---

## Summary for the lead

- **Endpoint:** Twelve Data has no `/news` endpoint; we use `/press_releases` (1 credit/call). Earnings `field` rules are handled by `app/daily` (L3).
- **Rule spelling:** `{"news": {}}` as a standalone condition kind (`ModeNews`, `Backtest: false`), rejecting combinations with `all`/`any`/comparisons (L5) and `EVAL:` symbols.
- **Dedup & first poll:** Persisted `news_seen(rule_id, symbol, item_id)` written atomically with `alerts` in `WriteOp`. Only items with `published_at >= rule.CreatedAt` fire. `triggered_at` = publish time.
- **Pacing:** One shared poll per symbol on Lane 3 (`Background`), adaptive interval `max(60s, N * 60s / 120)` capped at ≤ 120 credits/min.

**Conflicts / decisions needing the lead:**
1. `internal/store` (01): add `news_seen` table, `LoadNewsSeen`, `WriteOp.NewsSeen`, `DeleteRules` cleanup, and L4 `fire_seq` on `alerts`/`store.Alert`.
2. `app/condition` (02): add `{"news": {}}` condition kind and `ModeNews` in `Deps`, rejecting combinations (L5).
3. `app/rule` (01) / `app/engine` (05): reject `EVAL:` on `ModeNews` (`400`) and route `ModeNews` rules to `app/news.Worker`.
4. `app/marketdata` (03): `press_releases` must use TTL ≤ 30 s (not 24 h D12 cache).
