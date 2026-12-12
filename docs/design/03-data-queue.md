# 03 — Market data: REST credit queue, caches, WebSocket (`app/marketdata`)

Status: design + implemented. Binding inputs: `docs/task.md`, `evals/README.md`, `00-contracts.md` (D1–D13 and
lead rulings L1–L12), `01-persistence.md`, `02-calculation.md`, `05-engine.md` (C9). The contract file
`app/marketdata/types.go` is unchanged.

## 0. Key decisions (one screen)

1. **One REST client, one credit scheduler.** A minute-aligned bucket (wall-clock `:00`, as Twelve Data
   resets) of **600** credits (610 minus 10 for clock skew and calls in flight across the boundary). Three
   FIFO lanes with strict priority **and per-lane ceilings**: Warmup may use at most 560 of a minute and
   Background at most 480, so Interactive always has ≥ 40 credits per minute and Warmup ≥ 80 over
   Background.
2. **Server is the source of truth.** Each response's `api-credits-used` / `api-credits-left` headers raise
   our local count (never lower it). `429` → stop all lanes until the next minute boundary + 250 ms and
   put the request back at the **front** of its lane. That is a wait, not a retry.
3. **Own singleflight, stdlib only** (≈60 lines, because `x/sync/singleflight` can neither cancel a queued
   call when all waiters leave nor raise the lane when an Interactive caller joins a Background flight).
   Key = path + canonical query. A queued call whose waiters all gave up leaves the queue and costs 0
   credits. A call already sent finishes in the background and fills the cache: a credit that was spent is
   never wasted.
4. **Caches persisted in 01's `api_cache` table as raw response bodies:** daily `time_series` bodies,
   fundamentals bodies (including "no data" error bodies), and daily indicator bodies. Raw bodies keep
   `meta.exchange_timezone` and `meta.type` and go through the same parser as live responses. After a
   restart, cached data costs 0 credits.
5. **Daily freshness = "fetched after the latest daily close point of the symbol's asset class".**
   Crypto/forex close at 00:00 UTC; US stocks at 16:00 America/New_York + 15 min grace
   (`StockCloseGrace`), Mon–Fri. `AssetClassOf` + `DailyBarClosed` are the single source of truth
   for this; backtest and the daily schedule use them too (lead request). If the fetch does not
   contain the expected bar yet, it counts as fresh for 15 minutes, then we fetch again, for up to 6 h
   after the close point (holidays). `RefreshDaily` lets the daily worker (`app/daily`) fetch everything
   for one asset class and wait. It also reports symbols whose new bar is not out yet.
6. **Warm-up fetches each interval directly** (`1min`, `5min`, `1h`) with `timezone=UTC`. We do not
   aggregate `1min` into `5min`: it saves at most 1 credit per symbol per cold start, and direct bars match
   the API's bars exactly.
7. **WebSocket: one connection, refcounted subscriptions** with a 1,500-symbol cap. `Acquire`/`Release`
   take one mutex and never block. A connection goroutine diffs the desired set against the sent set and
   sends batched subscribe/unsubscribe messages. It sends an app `heartbeat` every 10 s, and a protocol
   ping every 10 s whose missing pong (5 s) means a dead link → reconnect with backoff 0.5 s → 10 s.
   Dependency: `github.com/coder/websocket`. The stdlib has no WS client; this library is small,
   context-aware and has zero dependencies.
8. **Tick delivery never blocks the reader.** Reader → unbounded-by-design-but-capped FIFO (65,536) →
   forwarder → `Ticks()` channel (8,192, as 05 assumes). Only when both are full (≈ 74k ticks behind,
   tens of seconds of engine stall) do ticks conflate to the latest per symbol. Per-symbol order is kept,
   and conflation is counted and logged.

---

## 1. Responsibilities

**Owns**

- All Twelve Data I/O: REST (`/time_series`, per-symbol endpoints, indicator endpoints) and the WS price
  stream.
- The credit scheduler (D10): lanes, ceilings, header sync, `429`, retries, timeouts, queue bounds,
  singleflight.
- Caches (D12): daily candles per symbol, fundamentals per `(endpoint, symbol)`, daily indicators per
  `(symbol, spec)`. Also their persistence (through a consumer-side `CacheStore` interface) and boot
  restore.
- Asset-class detection per symbol (stock / crypto / forex), the daily close points per class, and
  `DailyBarClosed`, which every module uses to decide whether a daily bar is closed.
- `FieldSource` for 02's `field` operand: in-memory, non-blocking, three-valued readiness.
- Tick parsing, exchange timestamps, overflow policy.

**Does not own**

- When daily rules run, or evaluating them (`app/daily`, 02, per L3). I only provide `RefreshDaily`,
  `NextDailyClose` and `AssetClass`.
- Warm-up merge, candle building, persisting warm-up candles (05 §9 already queues the merged ring as
  `WriteOp.Candles`, so 03 does not write them a second time).
- News semantics (04). 04 calls `Endpoint` for its endpoint, which is uncached.
- The SQLite schema (01). I use the offered `api_cache` table as is.

---

## 2. Package layout and public API

Flat package (one import for every consumer; a `service/` sub-package would only add an import cycle
around `types.go`):

```
app/marketdata/
  types.go        contract (fixed)
  clock.go        Clock interface + real clock
  scheduler.go    credit bucket, lanes, ceilings, 429 block, queue bounds              (worker)
  flight.go       singleflight with waiter refcount and lane upgrade
  rest.go         HTTP to Twelve Data: auth header, error bodies, credit headers, retries
  parse.go        time_series / indicator JSON → Candle / IndicatorPoint
  service.go      Service: implements Client; TimeSeries / Endpoint / Indicator         (service)
  cache.go        in-memory caches, freshness rules, CacheStore, LoadCache               (repository)
  assetclass.go   AssetClass, AssetClassOf, DailyBarClosed, close points
  daily.go        RefreshDaily for app/daily
  fields.go       FieldSource implementation
  stream.go       WS manager: Acquire/Release/Ticks, connection loop                     (worker)
  tickqueue.go    non-blocking FIFO + conflation in front of the tick channel
  marketdatatest/ fakes (existing)
```

Exported API beyond `types.go`:

```go
type Clock interface { Now() time.Time; After(d time.Duration) <-chan time.Time }

type Config struct {
    APIKey           string        // from TWELVEDATA_API_KEY; never logged
    BaseURL          string        // default "https://api.twelvedata.com"
    CreditsPerMinute int           // default 600
    HTTPTimeout      time.Duration // default 20s
    HTTPClient       *http.Client  // default &http.Client{}
    Clock            Clock         // default real clock
    Logger           *slog.Logger
    Cache            CacheStore    // nil = no persistence
    Lookup           func(doc any, inner string) (float64, bool) // condition.Lookup
}
func NewService(cfg Config) *Service
func (s *Service) Run(ctx context.Context)          // scheduler dispatcher; returns when ctx ends
// Client (types.go):
func (s *Service) TimeSeries(ctx, p, symbol, iv, outputsize) ([]Candle, error)
func (s *Service) Endpoint(ctx, p, endpoint, symbol) (json.RawMessage, error)
func (s *Service) Indicator(ctx, p, symbol, name, iv, params, outputsize) ([]IndicatorPoint, error)
// FieldSource (02):
func (s *Service) Field(symbol, path string) (v float64, ok, ready bool)
// Daily worker:
func (s *Service) RefreshDaily(ctx context.Context, symbols, endpoints []string) RefreshResult
func AssetClassOf(symbol string) AssetClass
func DailyBarClosed(symbol string, barStart, now time.Time) bool // crypto/forex: next 00:00 UTC; stocks: 16:00 ET + grace on the bar date
func NextDailyClose(c AssetClass, now time.Time) time.Time      // the daily worker's schedule
func LastDailyClose(c AssetClass, now time.Time) time.Time
const StockCloseGrace = 15 * time.Minute
type AssetClass int // Stock, Crypto, Forex
type RefreshResult struct { Fresh []string; Lagging []string; Failed map[string]error }
// Persistence:
type CacheEntry struct { Endpoint, Symbol, Params string; FetchedAt time.Time; Body []byte }
type CacheStore interface { SaveCache(ctx context.Context, e CacheEntry) error }
func (s *Service) LoadCache(e CacheEntry) error     // boot: called per api_cache row
// Stream:
type StreamConfig struct { APIKey, URL string; MaxSymbols, Buffer int; Clock Clock; Logger *slog.Logger }
func NewStream(cfg StreamConfig) *WSStream
func (w *WSStream) Run(ctx context.Context)          // connection loop; returns when ctx ends
func (w *WSStream) Acquire(symbol string) error; Release(symbol string); Ticks() <-chan Tick
func (w *WSStream) Stats() StreamStats               // subscribed, conflated, reconnects, last message
var ErrQueueFull, ErrUnavailable                      // credit queue too deep; TD error that is not "no data"
var UncachedEndpoints = map[string]bool{"news": true, "price": true, "api_usage": true}
```

---

## 3. REST client and credit scheduler (D10)

### 3.1 Verified Twelve Data facts

| Fact | Source / note |
|---|---|
| Base `https://api.twelvedata.com`, auth header `Authorization: apikey <key>` (recommended) | docs intro. We use the header, never the query string: Go's `*url.Error` prints the URL, so a key in the query would leak into logs. |
| `/time_series`: `outputsize` 1–5000 (default 30), `order` default **desc**, `timezone` = `Exchange` (default) / `UTC` / IANA, **applies only to intraday**; `1day` is always exchange-local | docs market-data/time-series |
| Numbers are strings; intraday `datetime` = `"2006-01-02 15:04:05"`, daily = `"2006-01-02"`; `meta.exchange_timezone`, `meta.type` (`Common Stock`, `ETF`, `Digital Currency`, `Physical Currency`, …) | same |
| Indicator endpoints: `/{name}?symbol&interval&time_period&outputsize…`, 1 credit, `values[]` keyed by output name (`rsi`, `macd_signal`, …) plus `datetime` and sometimes OHLCV | docs indicators |
| Error body `{"code":N,"message":"…","status":"error"}`; codes 400/401/403/404/414/429/500 | docs errors. Whether the HTTP status mirrors `code` is not stated, so we read both. |
| Credits are counted per minute and restored at the start of each minute; headers `api-credits-used`, `api-credits-left` | support article "Control over API usage" (not in the main docs) |
| WS `wss://ws.twelvedata.com/v1/quotes/price`, key via `X-TD-APIKEY` header or `apikey` param; ≤ 3 connections per key (a 4th closes the oldest) | docs websocket |
| WS messages: `{"action":"subscribe","params":{"symbols":"A,B"}}`, `unsubscribe`, `reset`, `heartbeat` ("about every 10 s"); events `subscribe-status` (`success[]`, `fails[]`), `price` (`symbol`, `price`, `timestamp` = UNIX seconds, …); 1 WS credit per symbol; input message ≤ 1 MB; "up to 100 events from the client" | docs websocket |

No `TWELVEDATA_API_KEY` was set in my environment, so I made no live calls. The shapes above are from the
docs. Things to confirm on the first live run: the heartbeat reply event, the `fails[]` element shape,
and whether errors arrive with HTTP 200 (the code handles every variant).

### 3.2 Bucket

```go
type scheduler struct {
    mu       sync.Mutex
    limit    int                // 600
    ceil     [3]int             // {600, 560, 480}: lane i may grant only while used < ceil[i]
    window   time.Time          // now.Truncate(time.Minute), UTC
    used     int                // granted this window (raised by headers)
    blocked  time.Time          // 429: no grants before this
    lanes    [3]list.List       // *ticket, FIFO
    maxDepth [3]int             // {1000, 5000, 20000}
    wake     chan struct{}      // cap 1
}
```

- **Dispatcher** (`Run`): roll the window, then grant lane 0, then lane 1, then lane 2, each while
  `used < ceil[lane]`. Granting closes the ticket's `ready` channel. If tickets remain, sleep until the
  next window or `blocked`, whichever is later. Enqueue, cancel and header updates wake it. O(1) per
  grant.
- **Header sync**: after each response in the current window, `used = max(used, api-credits-used)`; if
  `api-credits-left == 0`, then `used = limit`. Our count is never lowered by a header, so a header that
  belongs to the previous server minute only makes us more cautious for one window.
- **`429`** (HTTP status or body `code`): `blocked = window + 1 min + 250 ms`, `used = limit`, ticket
  back at the **front** of its lane, slog Warn. Not counted as a retry.
- **5xx / network / timeout**: 2 retries after 1 s and 3 s, each through the queue again (new credit).
  Other 4xx: no retry. `401`/`403` are logged at Error.
- **HTTP timeout** 20 s per attempt (the request context is detached from callers, see 3.3).
- **Queue bounds**: if a lane already has `maxDepth` waiting tickets, the call fails at once with
  `ErrQueueFull`. Backtest maps it to `503 … retry`; warm-up retries after 30 s (05). In practice
  `RefreshDaily` caps its own concurrency (§4.4), so lane 3 never gets close to the bound.

### 3.3 Singleflight and cancellation

`flight{key, prio, waiters, ticket, done, val, err}`, kept in `map[key]*flight`.

- A join raises `prio` if the new caller's lane is better. A ticket that is still queued moves to the
  back of the better lane.
- A caller whose `ctx` ends gets `ctx.Err()` at once and decrements `waiters`. At 0, if the ticket is
  still queued, it is removed (0 credits spent) and the flight ends with `context.Canceled`. If it was
  already granted, the HTTP call keeps going under `context.WithoutCancel` plus the 20 s timeout, and its
  result fills the cache.
- Keys: `time_series|SYM|1day|500`, `ep|statistics|SYM`, `ind|rsi|SYM|1day|time_period=14|500` (params
  sorted, integers printed without a decimal point). Symbols are never case-folded (01 #8).

---

## 4. Caches (D12)

### 4.1 Daily candles

- Always fetched as `outputsize=500` (D12, 1 credit). Smaller requests are served by slicing the cached
  500. Requests larger than 500 bypass the cache.
- `Candle.Start` is parsed with `time.ParseInLocation("2006-01-02", d, LoadLocation(meta.exchange_timezone))`
  (02 #6, L8). The package imports `time/tzdata` so this works in a slim container. Bars are returned
  oldest first and include the in-progress bar.
- **Fresh** iff `fetchedAt ≥ LastDailyClose(class, now)` and (the newest bar's date ≥ the expected date,
  or `now < fetchedAt + 15 min`, or `fetchedAt ≥ close + 6 h`). The expected date for crypto/forex is the
  UTC day before the 00:00 close. For stocks it is the ET weekday whose 16:00 close it is. On holidays
  we spend 1 credit every 15 min for 6 h at most (~24 calls per stock symbol per holiday), which is
  acceptable and needs no market calendar.
- Close points: crypto/forex `00:00 UTC` daily; stocks `16:15 America/New_York` (16:00 close +
  `StockCloseGrace` 15 min for the API to publish the final bar), Mon–Fri. The class comes from
  `AssetClassOf(symbol)` only, so every module agrees: no `/` → stock; `/` with both sides ISO fiat or
  metals (`EUR`, `USD`, `XAU`, …) → forex; otherwise crypto. `meta.type` is deliberately not used,
  because a second source could disagree with backtest's closed-bar check.
- `DailyBarClosed(symbol, barStart, now)` uses the same close points: crypto/forex bar D is closed from
  D+1 00:00 UTC; a stock bar D is closed from D 16:15 ET. `NextDailyClose` gives the daily worker
  its run time per class.

### 4.2 Fundamentals per `(endpoint, symbol)`

- TTL = `18 h + (fnv32(symbol) mod 6 h)`, so ≤ 24 h, and the 3,000-symbol refresh spreads over 6 hours
  instead of landing in one minute.
- Outcomes:
  - **200 with a body** → cached document.
  - **TD error `400` or `404`** → cached as **no data**: `Endpoint` returns `ErrNoData` wrapped with the
    API's reason, and `Field` returns `ok=false, ready=true` (False). The error body is persisted too,
    so restart keeps it. The same 400/404 → `ErrNoData` rule applies to `TimeSeries` and `Indicator`
    (not cached there), so backtest can answer `400` for a bad symbol or indicator instead of `503`
    (lead request).
  - **Transport error, 5xx, 429, 401/403** → nothing is cached. `Field` returns `ready=false` (Unknown)
    unless an older document is still in memory; a stale document is better than Unknown.
- The decoded document (`json.Decoder.UseNumber`, same as `condition.DecodeDoc`) is kept next to the raw
  bytes. **Path resolution:** `Field` first walks the inner path from the document root. If that
  misses and the root has a key named like the endpoint, it walks from there. Reason: `/statistics`
  returns `{"meta":…,"statistics":{"valuations_metrics":…}}` but the README spells
  `statistics.valuations_metrics.trailing_pe`, while `/earnings` returns `{"earnings":[…]}` and the
  README spells `earnings.earnings.0.surprise_prc`. Both work, and so does the literal
  `statistics.statistics.…`. `Field` is one map read plus `Lookup` under an `RWMutex`, with no allocation on hit.
- `Field` on a cold or expired key starts one deduplicated Background fetch (non-blocking `go`), and
  failures get a 1-minute cool-down so a broken endpoint cannot spin.
- Endpoints in `UncachedEndpoints` (news, price) are never cached: singleflight only.

### 4.3 Indicators (L11)

`1day`: cached with the same freshness rule as daily candles, persisted in `api_cache` with endpoint
`ind:<name>` and params = canonical query. Intraday: cached until the end of the current bar, not
persisted (nothing calls it today; the engine computes the six locally). `IndicatorPoint.Values` holds
every numeric field except `datetime` and OHLCV.

### 4.4 `RefreshDaily` for the daily worker (L3)

```go
res := md.RefreshDaily(ctx, symbols, endpoints) // the worker passes the symbols of one asset class
```

- Runs `TimeSeries(Background, sym, 1day, 500)` and `Endpoint(Background, ep, sym)` for each pair through
  a 64-worker pool. Fresh entries cost 0. Returns when all are done or `ctx` ends.
- `Fresh`: symbols with a daily series that contains the expected bar. `Lagging`: fetched, but the new
  bar is not out yet. The worker can rerun in 15 min; that rerun costs 1 credit per lagging symbol only.
  `Failed`: errors, by symbol.
- Fundamentals within TTL are not refetched (≤ 24 h meets level 7). A symbol is *Failed* only if its
  daily series failed. An endpoint failure is logged and shows as Unknown via `Field`.
- Wall time: N credits ÷ 480/min. 3,000 symbols with nothing cached take ≈ 6.3 min for candles. Due
  fundamentals add on top, but the stagger keeps that to a fraction.

### 4.5 Persistence (01's `api_cache`)

| endpoint | params | body |
|---|---|---|
| `time_series` | `interval=1day&outputsize=500` | raw TD body |
| `statistics`, `earnings`, … | `` | raw TD body (also "no data" error bodies) |
| `ind:rsi` | `interval=1day&outputsize=500&time_period=14` | raw TD body |

Daily candles go to `api_cache` as raw `time_series` bodies, **not** to `candles` with interval `1day`:
the `candles` rows lose `exchange_timezone` and `meta.type` (01 stores `Start` in UTC), and the raw body
reuses the live parser. After each successful fetch, `CacheStore.SaveCache` is called in the fetch
goroutine (never on the engine loop). The lead's adapter turns it into
`writer.Submit(ctx, store.WriteOp{Cache: …})`. At boot, `store.ScanCache` feeds `Service.LoadCache` per
row. Rows that fail to parse are skipped with a Warn. Space: ~40 KB per daily body × 3,000 ≈ 120 MB
worst case, upserted in place.

### 4.6 Cold-start burst: 300 new symbols at once

- Rule creation itself costs no credits. Daily rules are first evaluated at the next scheduled run (L3).
- **Stream rules**: price rules work on the first tick. Warm-up is 300 × ≤ 3 intervals = ≤ 900 credits on
  lane 2 at ≤ 560/min, so ≈ 1.6 min until the last series is warm. Its indicator rules stay Unknown until
  then (D4, no false resets).
- **Backtests** on the new symbols: 1 + E credits per symbol on lane 1, ahead of everything else. For
  300 symbols × (1 + 2) = 900 credits at 600/min, the first ~600 fetches complete within the current
  minute. Requests that hit their 25 s deadline get `503 retry`. Their already-sent fetches still fill the
  cache, so the retry is cheap. Backtests are never starved by lanes 2/3: lane 1 has ≥ 40 credits every
  minute even under full background load, and all 600 when it is busy.

---

## 5. Stream warm-up and gap backfill (lane 2)

- 05 calls `TimeSeries(ctx, Warmup, sym, iv, 500)` for `1min`, `5min`, `1h`. 03 requests
  `interval=iv&outputsize=500&timezone=UTC&order=asc` (we sort anyway) and returns all bars including the
  in-progress one (L8, C9). Not cached: the engine persists the merged ring (05 §9, D7), so a restart
  replays from the DB, and a backfill is a fresh call by definition.
- **Open question decided: fetch `5min` directly, no `1min → 5min` aggregation.**
  - It is 1 credit either way, and it saves nothing unless the symbol also needs `1min`.
  - Aggregation needs 2,500 1min bars in a 5,000-row body (≈ 10× the bytes).
  - It also diverges from the API for illiquid minutes the API omits.
  - `1h` is fetched directly in any case.
- **Alignment:** with `timezone=UTC`, `5min` and `1h` bars for forex/crypto start on UTC boundaries,
  which equals the engine's buckets (05 §5: `Candle.Start = bucket start`). **US stocks' `1h` bars are
  session-aligned (09:30 ET) on TD**, not on the hour, so stock `1h` indicators will not match locally
  built hour-aligned candles (Conflicts #4). This does not affect Saturday's forex/crypto tests.

---

## 6. WebSocket manager (D11)

```go
type WSStream struct {
    mu       sync.Mutex
    refs     map[string]int     // desired set = keys
    sent     map[string]bool    // subscribed on the current connection (sent, not necessarily acked)
    max      int                // 1500
    kick     chan struct{}      // cap 1: desired set changed
    q        *tickQueue         // reader → forwarder
    out      chan Tick          // cap 8192 (05)
    lastMsg  atomic.Int64
    stats    …
}
```

- **Acquire(sym)**: lock. If `refs[sym]==0` and `len(refs) ≥ max` → `ErrCapacity` (the engine maps it to
  `400 "websocket symbol limit (1500) reached"`). Otherwise `refs[sym]++`, and on 0→1 do a non-blocking
  send on `kick`. **Release** mirrors it (1→0 deletes and kicks). O(1), never blocks.
- **Connection loop** (`Run`): connect lazily once the desired set is non-empty. Dial
  `wss://ws.twelvedata.com/v1/quotes/price` with header `X-TD-APIKEY` (the key is never in the URL), 10 s
  dial timeout. On connect, `sent = {}`, then sync. **Sync** waits 50 ms to coalesce a burst of Acquire
  calls, computes `add = refs − sent` and `del = sent − refs`, and sends `unsubscribe` and `subscribe` in
  batches of ≤ 500 comma-joined symbols (well under 1 MB). This gives a full batched resubscribe on every
  reconnect for free.
- **Liveness**:
  - App heartbeat `{"action":"heartbeat"}` every 10 s, as the docs recommend.
  - A protocol ping every 10 s with a 5 s pong deadline. A failure means a dead link.
  - No "no ticks" timeout: quiet markets are legitimate.
  - Detection takes ≤ 15 s and reconnect ≤ 10 s backoff, so ≤ 25 s inside the 30 s target. After a
    process restart, the first connect happens as soon as boot calls `Acquire`, typically 1–2 s.
- **Reconnect backoff**: 0.5 s, 1, 2, 4, 8, 10 s cap, ±20% jitter, reset after 60 s connected. We hold only
  one connection, so we never trip the 3-connection limit; a stale pre-crash connection is closed by TD
  when the new one opens.
- **Reader**: decodes each frame into `{event, symbol, price, timestamp, status, success, fails, message}`.
  - `price` → `Tick{Symbol, Price, At}`. `At` comes from the exchange `timestamp` (UNIX seconds; parsed
    from `json.Number`, so if TD ever sends fractional seconds or milliseconds, we keep them; a value
    > 1e12 is treated as ms), in UTC.
  - Ticks for symbols with refs == 0 are dropped (late ticks after an unsubscribe).
  - `subscribe-status` with `fails` → slog Warn per symbol. The symbol stays desired and is retried on the
    next reconnect. The rule was already accepted (see Conflicts #5).
  - Any other event is logged at Debug.
- **Overflow policy (tickQueue)**:
  - The reader calls `q.Push(t)`, which never blocks: append to a FIFO ring (cap 65,536).
  - If the ring is full, or conflation mode is on, store `latest[sym] = t` and count it.
  - A forwarder goroutine pops the FIFO first, then the `latest` entries, and does a blocking send on
    `out`.
  - While `latest` is non-empty, new pushes also go to `latest`. Every conflated tick is therefore newer
    than every FIFO tick of its symbol, which keeps per-symbol order (05 rejects nothing on live ticks,
    but candles assume order).
  - **Trade-off:** conflation can hide a `crosses_*` that goes up and back down between kept ticks. It
    starts only after ~74k ticks of backlog. At a realistic 300–2,000 ticks/s that means the engine has
    been stalled 35–250 s, at which point level 5's 1 s SLA is already lost. Memory is bounded:
    65,536 × 40 B + 1,500 entries ≈ 3 MB. Conflations are counted in `Stats()` and logged at most once
    per 10 s.
- `EVAL:` symbols never reach `Acquire` (05).

---

## 7. Credit budget (plausible load)

Effective: 600/min = 864k/day.

| Consumer | Calculation | Credits/day | Peak per minute |
|---|---|---|---|
| Daily candles | 3,000 symbols × 1 per trading day | 3,000 | burst at each close point, lane 3 ≤ 480/min (≈ 6 min for 3,000) |
| Fundamentals | 3,000 × 2 endpoints × 24 h / avg TTL 21 h | ≈ 6,900 | spread over 6 h by the stagger: ≈ 20/min |
| Daily indicators (L11) | say 1,000 (symbol, spec) pairs | 1,000 | inside the daily burst |
| Stream warm-up | 500 symbols × ~2 intervals, ~2 cold starts/day | ≈ 2,000 | ≤ 560/min on cold start |
| Backtests | 1,000 runs × ~1 cold credit | ≈ 1,000 | lane 1, bursts |
| **Subtotal** | | **≈ 14k (1.6%)** | **avg ≈ 10/min** |
| News, 300 symbols | what remains | — | lane 3 ceiling 480 − ~30 = **450/min** |

Maximum news rate: 300 symbols every **40 s** (450/min) if news is the only background load. **Recommended:
every 60 s** (300/min), which leaves ~180/min of lane-3 headroom so the daily burst finishes in a few
minutes instead of crawling. During a daily burst, news and candles share lane 3 FIFO, so news latency
rises by ≤ the burst length. If 04 needs news to be prompt during bursts, move news to lane 2. That is a
04 call.

---

## 8. Data structures and complexity

| Structure | Time | Space |
|---|---|---|
| scheduler lanes (`container/list`) | enqueue/grant/cancel/move O(1) | O(waiting) ≤ 26k tickets |
| flights map | O(1) per call | O(in flight) |
| daily cache `map[sym]*dailyEntry` | O(1) lookup; O(n) slice on serve | 500 candles × 48 B ≈ 24 KB/symbol → 72 MB at 3,000 (+ raw body for persistence only on write) |
| fundamentals `map[ep|sym]*docEntry` | O(1) + Lookup O(path) | decoded docs ≈ 20–100 KB each → ~300 MB at 6,000 worst case (statistics is small; income statements large) |
| WS refs | O(1) | O(1,500) |
| tick queue | O(1) push/pop | ≤ 3 MB |

Credits: one per cache miss, one per warm-up series, one per retry attempt. Singleflight makes concurrent
identical requests cost 1.

---

## 9. Failure and restart behaviour

| Failure | Behaviour |
|---|---|
| `429` | All lanes pause until the next minute + 250 ms; the request is requeued at its lane front. No immediate retry (level 7). |
| 5xx / network | 2 retries (1 s, 3 s) through the queue, then the error goes to the caller. Backtest → 503; warm-up → 05 retries after 30 s; Field → Unknown. |
| `401`/`403` | Error to the caller, slog Error (no key in the message). |
| Caller gives up | Queued → removed, 0 credits. Sent → finishes, result cached. |
| Queue full | `ErrQueueFull` at once. |
| WS dead / closed | Ping failure or read error → close, backoff, reconnect, resubscribe the whole desired set in batches. Ticks during the gap are lost (05: prices fresh on the next tick, `prev` unknown → no false cross). |
| Engine stalled | FIFO, then conflation; never blocks the socket reader. |
| `kill -9` | Boot: `ScanCache` → `LoadCache` (daily/fundamentals/indicators: 0 credits); 05 replays candles and calls `Acquire` for live symbols → one connection, batched subscribe in ≤ 2 s; warm-up only for non-contiguous series. |
| Credits left by a previous process | The first response's headers raise `used`; a 429 is handled as above. |

---

## 10. Levels and tests

Levels enabled:

- **2**: WS ticks.
- **3**: restart: cache restore at 0 credits, fast resubscribe, reconnect.
- **4**: warm-up from `/time_series` with UTC alignment and the in-progress bar.
- **6/7**: fields and freshness, the credit limit, `429`.
- **1**: daily candles for backtest.

Tests (`testing` + `httptest` + a fake clock, no testify):

- `scheduler_test`: priority order; lane ceilings (Background stops at 480, Interactive still served); a
  minute rollover refills; header `api-credits-used` raises the count; `429` blocks until the boundary
  and the request is served once after it (exactly 2 HTTP hits); queue full → `ErrQueueFull`;
  cancelling a queued ticket spends nothing.
- `service_test` (fake TD server):
  - `time_series` parsing: daily dates in `America/New_York` and `UTC`, intraday in UTC, ascending
    order, in-progress bar kept.
  - singleflight: 20 concurrent identical calls → 1 hit.
  - Lane upgrade of a queued flight.
  - Daily cache freshness across a close point (fake clock); lagging bar → refetch after 15 min.
  - Fundamentals: 404 body → `ErrNoData` cached; 500 → not cached; TTL stagger ≤ 24 h.
  - `Field` ready/ok matrix; `LoadCache` round-trip from saved entries with 0 HTTP hits.
  - Indicator parsing and cache.
  - `RefreshDaily` result buckets.
  - The API key never appears in errors.
- `assetclass_test`: detection table; `DailyBarClosed` at the edges; `LastDailyClose`/`NextDailyClose`
  across weekends, DST, midnight.
- `stream_test` (httptest WS server via `coder/websocket.Accept`):
  - Batched subscribe after Acquire.
  - Refcount: no unsubscribe until the last Release.
  - Capacity error at the cap.
  - Price event → Tick with the exchange timestamp.
  - Server drop → reconnect and full resubscribe.
  - `tickQueue` FIFO → conflation, order kept, counter.
- Manual: `TWELVEDATA_API_KEY=… go test -run Live ./app/marketdata` is not shipped. The first real run
  should check the open items of §3.1 within ≤ 20 credits.

---

## 11. Conflicts with contracts / decisions needing the lead

1. **`FieldEndpoints` lives in `app/condition`** (02 already shipped `condition.FieldEndpoints`), not in
   `app/marketdata` as 02's doc asked. To avoid two lists, 03 does not export one: `Endpoint` serves any
   endpoint, and every endpoint not in `marketdata.UncachedEndpoints` (news, price, api_usage) gets the
   ≤ 24 h fundamentals policy. Lead: confirm the list stays in `condition`.
2. **`FieldSource` is implemented by `*marketdata.Service` with an injected lookup**
   (`Config.Lookup = condition.Lookup`), so `marketdata` does not import `condition` (which imports
   `marketdata`; that would be a cycle). `Field(symbol, path)` splits at the first `.` (same as
   `condition.SplitField`) and passes the inner path.
3. **Daily-bar closing has one source (resolved with the lead):** `marketdata.DailyBarClosed` and
   `AssetClassOf` (stocks closed at 16:00 ET + 15 min grace, crypto/forex at the next 00:00 UTC).
   02's doc said "stock closed at next 00:00 NY", and `app/backtest` has its own `MarketOf` with 17:00
   ET. Both should switch to `DailyBarClosed` at integration, and `app/daily` should schedule from
   `NextDailyClose`.
4. **US stock `1h` bars are session-aligned on TD (09:30, 10:30 … ET)**, while 05 builds hour-aligned UTC
   buckets. Stream `1h` indicators on stocks will not match the API. Forex/crypto (the tested case) are
   fine. A fix would be 05 aligning stock hour buckets to 09:30 ET. Not worth it today.
5. **Invalid symbols are accepted by `Acquire`** (it cannot block for the server's `subscribe-status`). TD
   reports them in `fails[]`. We log them and retry on reconnect, but the rule exists with no data. If the
   lead wants a `400`, rule creation (01) must validate the symbol, e.g. with one Interactive
   `Endpoint(…, "quote", sym)` credit, or 03 can expose `Stream.Failed(sym) bool` for a later check.
6. **Warm-up candles are persisted by 05, not 03** (05 §9 queues the merged ring). 01 #11 asked 03 to do
   it. Doing both would double-write, so 03 does not.
7. **Effective limit 600, not 610**: 10 credits of slack for clock skew and calls straddling the minute.
   The headers keep us honest; the lead may raise it to 610 via `Config.CreditsPerMinute`.
8. **New dependency `github.com/coder/websocket`** (added via `go get`; go.mod marks it `// indirect`
   until the lead's next `go mod tidy`). The stdlib has no WS client.
9. **Crypto vs forex detection is a spelling heuristic** (ISO fiat + metals list). Exotic fiat codes not in
   the list would be classed as crypto. Both classes have the same close point (00:00 UTC), so the only
   effect is the label. Non-US stocks (`RY:TSX`) get the US close; that is acceptable for the hackathon.
10. **Field paths vs the TD response shape (02):** `condition.Lookup` alone resolves the README's
    `statistics.valuations_metrics.trailing_pe` to *missing*, because TD nests it under a `statistics`
    key. 03's `Field` adds the endpoint-wrapper fallback (§4.2). Any other code that calls
    `condition.Lookup` on endpoint documents directly, if 02's backtest has its own `FieldSource`,
    needs the same fallback or should use `marketdata.Service` as the `FieldSource`.
11. **400 → `ErrNoData` everywhere** (lead request). The flip side: a 400 caused by our own bad parameter
    is also cached as "no data" for fundamentals (≤ 24 h). The endpoint names come from a fixed list, so
    the risk is low.

---

## 12. Wiring (in `serve`)

```go
md := marketdata.NewService(marketdata.Config{
    APIKey: os.Getenv("TWELVEDATA_API_KEY"),
    Logger: log.With("mod", "marketdata"),
    Cache:  cacheAdapter{w: writer},            // SaveCache → writer.Submit(ctx, store.WriteOp{Cache: []store.CacheRow{…}})
    Lookup: condition.Lookup,
})
_ = st.ScanCache(ctx, func(r store.CacheRow) error { // boot step 8 (01)
    return md.LoadCache(marketdata.CacheEntry{Endpoint: r.Endpoint, Symbol: r.Symbol,
        Params: r.Params, FetchedAt: r.FetchedAt, Body: r.Body})
})
go md.Run(ctx)

ws := marketdata.NewStream(marketdata.StreamConfig{
    APIKey: os.Getenv("TWELVEDATA_API_KEY"), Logger: log.With("mod", "ws"),
})
go ws.Run(ctx)

eng := engine.New(engine.Deps{Client: md, Stream: ws, Fields: md, /* … */})
bt  := &backtest.Service{Data: md, Fields: md /* … */}
dw  := daily.New(daily.Deps{Data: md, Fields: md /* … uses md.RefreshDaily, marketdata.AssetClassOf, NextDailyClose, DailyBarClosed */})

type cacheAdapter struct{ w *store.Writer }
func (a cacheAdapter) SaveCache(ctx context.Context, e marketdata.CacheEntry) error {
    return a.w.Submit(ctx, store.WriteOp{Cache: []store.CacheRow{{Endpoint: e.Endpoint,
        Symbol: e.Symbol, Params: e.Params, FetchedAt: e.FetchedAt, Body: e.Body}}})
}
```

---

## Summary for the lead

- **Decisions:**
  - One scheduler at 600/min, minute-aligned and synced up from `api-credits-used/left`.
  - Strict lanes with ceilings (Warmup ≤ 560, Background ≤ 480) so backtests always get credits.
  - `429` → pause to the next minute and requeue at the front.
  - Own singleflight: it cancels queued calls at 0 credits and upgrades lanes.
  - Daily/fundamental/indicator bodies are persisted raw in `api_cache` (restart = 0 credits). Daily
    freshness = fetched after the asset class's close point (00:00 UTC; 16:00 ET weekdays), with
    lagging-bar refetch.
  - `RefreshDaily` serves `app/daily`.
  - `5min` is fetched directly (no aggregation).
  - WS: one connection, refcounted, batched diff-sync, heartbeat + ping liveness ≤ 25 s.
  - Ticks go FIFO 65k → channel 8,192, and conflate only beyond that.
- **Docs vs assumptions:**
  - The credit headers are documented only in a support article.
  - `timezone` does not apply to `1day`.
  - `order` defaults to desc.
  - Stock `1h` bars are session-aligned.
  - The heartbeat reply and the `fails[]` shape are undocumented.
  - No live calls were made (no key in the environment).
- **Conflicts:** (1) `FieldEndpoints` stays in `condition`; (2) `FieldSource` via injected
  `condition.Lookup`; (3) `DailyBarClosed`/`AssetClassOf` are the single source for closing (16:15 ET /
  00:00 UTC), so backtest's `MarketOf` should switch; (4) stock `1h` alignment; (5) invalid WS symbols
  are not rejected at create; (6) 05, not 03, persists warm-up candles; (7) limit 600 not 610;
  (8) `coder/websocket` dependency; (9) the crypto/forex heuristic; (10) `statistics.…` needs the
  endpoint-wrapper fallback; (11) 400 → `ErrNoData` everywhere.
