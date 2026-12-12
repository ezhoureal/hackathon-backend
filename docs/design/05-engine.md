# 05 — Stream engine core (`app/engine`)

Status: **implemented (round 1)** in `app/engine`. Binding inputs: `docs/task.md` (Eval ticks, levels 2–5),
`evals/`, `00-contracts.md` (D1–D13, rulings L1–L12). Everything here assumes **D1: one engine goroutine,
no sharding**. The "As built" section below wins over later sections where they differ; Wiring is at the end.

## As built (deltas after the rulings and the built APIs)

- **Files**: `engine.go` (Deps, New, Run, loop, AddRule/RemoveRule, pending→WriteOp), `symbol.go` (state,
  rule add/remove, refcounts), `step.go` (onTick/onTimer/step/edges/candles), `evalticks.go`,
  `warmup.go`, `restore.go`, `controller.go`. Loop messages are closures on one `ctrl` channel.
- **API**: `New(Deps{Writer, State, Rules, Client, Stream, Now, Log})`; `Run(ctx)` runs the restart
  loader *then* the loop (calls made earlier queue, L9); `ApplyEvalTicks`, `AddRule`, `RemoveRule`
  (`*Engine` satisfies `rule.Engine` directly — no adapter). `*InvalidTicksError` → 400.
  `NewController(eng, token, log).Register(r)` mounts `POST /eval/ticks` behind `httpx.BearerAuth`.
- **L3**: `AddRule` ignores `Deps.Daily()` rules (returns nil). Stream rules may only use the six local
  indicators on intraday intervals.
- **Rejections** are `rule.Reject(...)`: `marketdata.ErrCapacity` (WS cap) and the EVAL symbol cap (1,000)
  are mapped inside the engine. A condition that fails `condition.Parse` is also a Reject.
- **Indicators**: one `indicator.Bank` per `(symbol, interval)`; the series refcounts `Spec.Key()` and calls
  `Bank.Acquire/Release` once per key. A cold live series pushes into the bank with `out=nil`, so no
  value reaches the snapshot until warm (D4). Warm-up/backfill and boot rebuild a fresh bank by replay
  (`Load` + `Acquire`); a new spec on a warm series sets `prev[key]=cur[key]`.
- **Firing**: `condition.Edge` is the only edge rule; `Values()` only on fire. Alerts carry no id or
  `detected_at` (writer stamps both, L7; `fire_seq` by writer, L4).
- **New bindings are evaluated on the symbol's next tick** whatever their deps ("fresh" list), so an
  indicator-only rule that is already true fires on the next tick as a "check every rule on every tick"
  reference would, not at the next close. Boot bindings are fresh too (harmless: `was_true` restored).
- **EVAL commit (L6)**: one `SubmitWait` per batch with alerts, transitions, closed candles and
  `EvalState` for every touched symbol; failure exits the process, so §8 step 5 (rollback) is gone.
  `OpenCandles` JSON = `{"1min": {"open": {start,o,h,l,c,last_tick}, "closed_through": ...}, ...}`.
- **Restart**: every symbol (live too) gets `prev.Indicators = cur.Indicators` after replay; only EVAL
  restores price, so live crosses on price are Unknown until a fresh tick (D5).
- **Warm-up retry**: 30 s doubling to 10 min (a symbol the API does not know would otherwise burn credits).
- **Controller** decodes itself with an 8 MiB cap (`httpx.DecodeJSON` caps at 1 MiB ≈ 12k ticks).
- **Measured** (Apple M4, `go test -bench`): 5,000 rules on one symbol 107 µs/tick (every tick evaluates all,
  heavy edge churn); 5,000 rules over 1,500 symbols 0.2 µs/tick, 0 allocs; one `/eval/ticks` tick with 2,000
  rules on the symbol, end to end through the loop and a real SQLite commit, 0.82 ms.

## 0. Key decisions (one screen)

1. **One loop, two inputs.** The loop `select`s on the WS tick channel (owned by 03), one control channel
   (eval batches, rule add/remove, warm-up results) and one `time.Timer` for wall-clock candle closes.
   The loop never does network I/O. Its only blocking calls are sending to the writer channel and, for
   `/eval/ticks` only, waiting for that batch's commit.
2. **One code path for live and EVAL ticks: `onTick`.** It advances candles ("first tick of a later bucket
   closes the open candle"), sets the price, evaluates, and rolls `prev ← cur`. Live adds one thing: a timer
   that closes candles of quiet symbols at `boundary + 250 ms`. EVAL adds two: a monotonic check and a
   synchronous commit.
3. **A "step" is the unit of evaluation.** A step is one change to a symbol's `cur` snapshot: a tick, a timer
   close, or a warm-up completion. After each step the engine evaluates the bindings the step can affect,
   then rolls `prev ← cur` for only what changed. `crosses_*` therefore compare the state before the step
   with the state after it (D5). This holds for price vs value, indicator vs value and price vs indicator.
4. **Dependency dispatch per symbol.** A binding goes into `onPrice` if its rule reads `price`, and into
   `onClose[iv]` for every interval `iv` it reads an indicator on. Rules that mix price and indicators are in
   both lists. Each binding is evaluated at most once per step (step stamp).
5. **Edges with Tri (D4).** True with `!was_true` fires. False with `was_true` resets. Unknown does nothing.
   Only transitions produce writes. Steady state writes nothing.
6. **`/eval/ticks`.** The engine validates the whole batch first, without touching state. Then it applies
   every tick through `onTick`, sends one `WriteOp{FlushNow}` and waits for the commit, all inside the loop.
   If the commit fails, the engine **reloads the touched EVAL symbols from the DB** with the restart loader.
   No clone or undo code is needed, because the DB still holds the pre-batch truth.
7. **Warm-up = fetch 500 bars + merge + replay.** One operation covers cold-symbol warm-up and post-restart
   gap backfill. The API's current, still-open bar seeds the open candle, so the first local close is right.
8. **Restart.** Load rules, `rule_state`, candles and EVAL state, then replay indicators. After that the loop
   starts, WS symbols are acquired and backfills are queued (lane 2). Price rules are live as soon as the
   first fresh tick arrives (seconds). Indicator rules stay Unknown until their series is warm.

---

## 1. Responsibilities

**Owns**
- The single engine goroutine and its message protocol.
- Per-symbol state: open and closed candles per interval in use, indicator instances (deduplicated and
  refcounted), `prev`/`cur` snapshots, and rule bindings with `was_true`.
- Candle building for live (wall-clock close, D9) and EVAL (close on the next bucket's first tick).
- Dependency dispatch, three-valued edge detection and building alerts and `rule_state` transitions as
  `WriteOp`s.
- `POST /eval/ticks`: controller, bearer auth, validation, apply and reply after commit.
- Restart sequence for stream state, cold-symbol warm-up and gap backfill orchestration, and WS
  `Acquire`/`Release` refcounting.

**Does not own**
- Condition parsing and evaluation and the indicator math (02). The engine calls `Condition.Eval` and
  indicator calculators.
- The SQLite schema, the writer goroutine and group commit (01). The engine only builds `WriteOp`s and reads
  through 01's repository at boot.
- The REST client, credit scheduler, WS connection and subscribe batching (03). The engine calls
  `Client.TimeSeries(Warmup, ...)` from goroutines and `Stream.Acquire/Release` from the loop.
- Rule CRUD HTTP and persistence (01). The rule service calls `Engine.AddRule/RemoveRule`.
- Daily rules, backtest and news rules (02/04). See conflict C1 about who evaluates daily rules live.

## 2. Package layout and public API

```
app/engine/
  controller.go      // POST /eval/ticks: bearer middleware, DTO parse, 400/401 bodies, calls service
  service.go         // Engine: New, Load (restart), Run (the loop), ApplyEvalTicks, AddRule, RemoveRule
  messages.go        // loop message types
  symbol.go          // symState, series, indInst, binding; add/remove/refcount
  candles.go         // bucket math, advance/close/fold, warm-up merge
  step.go            // step(), evalBinding(), snapshot roll
  evalticks.go       // validation pre-pass, apply, commit/rollback
  warmup.go          // warm-up job goroutines, retry, generation guard
  restore.go         // restart loader (also used for EVAL rollback)
  *_test.go
```

Public API (contract shape; the signatures match `00-contracts.md`):

```go
type Engine struct{ /* unexported */ }

func New(deps Deps) *Engine // Deps: store writer chan, repo, marketdata.Client, marketdata.Stream, condition.FieldSource, now func() time.Time, logger
func (e *Engine) Load(ctx context.Context) error // restart: called once before Run, single-threaded
func (e *Engine) Run(ctx context.Context) error  // the loop; returns when ctx is done

func (e *Engine) ApplyEvalTicks(ctx context.Context, ticks []marketdata.Tick) (accepted int, err error)
func (e *Engine) AddRule(ctx context.Context, r rule.Rule) error    // ErrCapacity (WS cap, D11) → caller returns 400
func (e *Engine) RemoveRule(ctx context.Context, ruleID string) error

var ErrCapacity = errors.New("engine: websocket symbol limit reached")
type ValidationError struct{ Index int; Msg string } // "ticks[3]: EVAL:A timestamp ... is before the previous tick ..."
```

The three public methods do the parsing they can outside the loop (for example `condition.Parse` for
`AddRule`). They then send one message and wait on a reply channel with capacity 1, so a caller that gives up
on `ctx` never blocks the loop.

What the engine needs from 02 (names indicative):

```go
// app/indicator
type Calculator interface {
    Push(c marketdata.Candle)      // one closed candle; O(1) recursive or O(P) recompute (D8)
    Value() (v float64, ready bool) // !ready → key absent from Snapshot → Unknown
}
func New(spec condition.IndicatorSpec) (Calculator, error)
type Series // bounded ring of closed candles, cap 500 (D6), Append / All() []Candle
// app/condition
type Deps struct { Price bool; Indicators []IndicatorSpec; Fields []string }
// Multi-output indicators (macd signal, bbands upper...) are distinct spec keys, one Snapshot entry each.
```

## 3. The loop

### 3.1 Messages and channels

```go
// inputs of Run's select
ticks   <-chan marketdata.Tick // Stream.Ticks(), owned by 03; requested buffer 8192
ctrl    chan msg               // owned by engine; buffer 256
closeT  *time.Timer            // next live boundary + grace, re-armed after each fire

type evalBatchMsg  struct{ ticks []marketdata.Tick; reply chan evalResult }        // evalResult{accepted int; err error}
type addRuleMsg    struct{ r ruleEntry; reply chan error }                          // condition already parsed
type removeRuleMsg struct{ ruleID string; reply chan error }
type warmupDoneMsg struct{ symbol string; iv Interval; gen uint64; startedAt time.Time; bars []marketdata.Candle; err error }
type warmupRetryMsg struct{ symbol string; iv Interval; gen uint64 }               // posted by time.AfterFunc
// shutdown = ctx.Done(): send a final WriteOp{FlushNow}, wait, return
```

`Run` uses one `select` over `ctx.Done()`, `ticks`, `ctrl` and `closeT.C`. Go's random choice among ready
cases is the fairness policy. Neither a tick flood nor an eval batch can starve the other.

### 3.2 What blocks what

| In the loop | Blocks? | Bound |
|---|---|---|
| live tick: `onTick` + eval of `onPrice` bindings | CPU only | ~1 µs per binding, 10–100 µs per tick for a hot symbol |
| timer close: all live series of the due intervals | CPU only | 1,500 symbols × 3 intervals at the top of the hour ≈ a few ms |
| sending a `WriteOp` to the writer channel (01, buffer ≥ 4096) | only if the writer is stalled | backpressure is intended: the loop stops, WS buffer fills, 03 drops or blocks |
| `/eval/ticks` apply + **wait for its commit** | yes, by design | batch cap 20,000 ticks → ≤ ~20 ms apply + ~2–5 ms commit |
| `Stream.Acquire/Release` | must not block (03: refcount + enqueue subscribe) | O(1) |
| `FieldSource.Field` | must not block (03: in-memory cache) | O(1) |
| warm-up HTTP | **never in the loop**: one goroutine per job; result comes back as `warmupDoneMsg` | — |
| DB reads | only in `Load` (before `Run`) and in EVAL rollback after a failed commit (rare) | — |

Warm-up goroutines send their result with `select { case ctrl <- m: case <-ctx.Done(): }`, so they never leak.

### 3.3 Latency budget for a live tick under load (target < 1 s, measured `detected_at − triggered_at`)

| Stage | Typical | Worst (designed) |
|---|---|---|
| WS frame → `Tick` on channel (03) | < 1 ms | 5 ms |
| queue wait in `ticks` (backlog × per-tick cost; or an eval batch in progress) | < 1 ms | 25 ms (one max eval batch) + 8192 × 20 µs ≈ 190 ms |
| `onTick` + evaluation (`detected_at` stamped here) | 50 µs | 1 ms (hot symbol, ~1,000 bindings) |
| writer: group-commit window + commit (WAL, `synchronous=NORMAL`) | 5–10 ms + 1–3 ms | 30 ms |
| **alert visible in `/alerts`** | **~15 ms** | **~250 ms** |

Twelve Data WS timestamps have 1 s resolution. Because `triggered_at` is the tick's own timestamp, the
measured latency includes up to ~1 s of truncation that the engine cannot remove. 03 should keep sub-second
precision if the feed ever provides it (conflict C9). Close-step alerts have
`triggered_at = boundary` and `detected_at ≈ boundary + 250 ms grace + a few ms`.

## 4. Per-symbol state

```go
type Engine struct {
    symbols map[string]*symState
    rules   map[string]*ruleEntry
    seq     uint64 // step counter, for per-step evaluation stamps
    // + deps, ctrl, timer, now
}

type symState struct {
    name       string
    eval       bool                 // "EVAL:" prefix
    lastTickAt time.Time            // monotonic gate (EVAL: 400; live: drop older)
    series     map[Interval]*series // only intervals in use (EVAL: always 1min,5min,1h + any in use)
    inds       map[string]*indInst  // spec key → instance, deduped per symbol
    prev, cur  condition.Snapshot   // Indicators maps preallocated; prev updated by key, no per-tick allocation
    onPrice    []*binding
    onClose    map[Interval][]*binding
    bindings   map[string]*binding  // ruleID → binding
}

type series struct {
    iv            Interval
    open          *marketdata.Candle // nil between a close and the next tick
    openLastTick  time.Time          // for warm-up merge of the open bar
    closedThrough time.Time          // start of the newest closed bucket; late ticks ≤ this don't fold
    hist          *indicator.Series  // ring of ≤ 500 closed candles (D6/D7)
    insts         []*indInst
    warm          bool   // live: a warm-up/backfill merge completed (or contiguous restore, §10); EVAL: always
    partialOpen   bool   // live after restart: open bar lacks pre-crash ticks; fixed by the backfill merge
    warmGen       uint64 // guards stale warm-up results after remove/re-add
}

type indInst struct {
    spec condition.IndicatorSpec
    key  string
    calc indicator.Calculator
    refs int     // number of bindings on this symbol that reference key
    ser  *series
}

type ruleEntry struct {
    id, userID string
    cond       condition.Condition
    deps       condition.Deps
    bindings   []*binding // one per symbol of the rule
}

type binding struct {
    rule    *ruleEntry
    sym     *symState
    wasTrue bool
    stamp   uint64 // == Engine.seq when already evaluated in the current step
}
```

**Dependency index.** Each rule's dependencies are fixed when it is parsed. For each symbol:

- `Deps.Price` → the binding goes into `sym.onPrice`.
- For each distinct `iv` among `Deps.Indicators` → the binding goes into `sym.onClose[iv]`.
- A rule with indicators only is evaluated only on closes of its intervals, and on warm-up completion.
- A mixed rule is in both lists. On a tick it sees the new price with the current indicators. On a close it
  sees the new indicators with the last price, so `price > sma` can become true when the SMA moves under a
  price that stays flat.
- A rule with only `field` and `value` on a stream symbol goes into `onPrice`, so it is checked on ticks.
  Fields never trigger evaluation themselves.

A tick checks only `symbols[tick.Symbol].onPrice`: O(bindings of that symbol), with no global scan. This is
level 5 "a tick checks only the rules for its own symbol".

**Snapshot contents.** `cur.Price/HasPrice` holds the last tick. `cur.Indicators[key]` is present only if the
series is warm **and** `calc.Value()` is ready. An absent key means Unknown (D4).

## 5. Candle building

Bucket: `b := t.UTC().Truncate(iv.Duration())`. Truncate is anchored at year 1, so for every duration that
divides 24 h the buckets are UTC-aligned. `Candle.Start = b`, which is how Twelve Data labels bars. 03 must
request `timezone=UTC` (C9).

`advance(ser, t, price) (closed bool)`. It is shared by live and EVAL and called for every series of the
symbol before the price is set:

```
b := bucket(t)
if ser.open != nil && b > ser.open.Start { closeOpen(ser); closed = true }   // first tick of a later bucket
switch {
case ser.open == nil && b > ser.closedThrough: ser.open = &Candle{Start: b, O,H,L,C: price}
case ser.open != nil && b == ser.open.Start:   fold(ser.open, price)        // H=max, L=min, C=price
default: /* b ≤ closedThrough: late tick, bucket already closed → not folded (price still updates) */
}
closeOpen: hist.Append(*open); for inst in insts: inst.calc.Push(*open); refresh cur.Indicators[inst.key]
           closedThrough = open.Start; open = nil; queue CandleRow for persistence
```

- **EVAL.** This is the only close mechanism, as the spec requires.
- **Live.** Ticks close candles the same way. A tick stamped `12:05:00` closes the `12:04` bar as soon as it
  arrives, even before the timer and even with slight clock skew. The **timer** handles quiet symbols. It fires
  at `B + 250 ms` for the earliest upcoming boundary `B` of any live interval in use. It closes every live
  series of each interval that `B` is a multiple of, wherever `open.Start < B`.
- **Late live tick** (bucket already closed by the timer, timestamp still ≥ `lastTickAt`): the closed candle is
  immutable, so the tick is **not folded into it** and the indicators already pushed stay unchanged. The tick
  still updates `cur.Price` and is evaluated against `onPrice`, because it is the newest price. The engine
  counts it in a metric and logs it at debug level. The 250 ms grace exists so that this case is rare with 1 s
  WS timestamps.
- **Live tick older than `lastTickAt`**: dropped completely (stale price). Equal timestamps are accepted.
- **Live tick more than 60 s in the future of `now()`**: dropped and logged. Otherwise one bad timestamp would
  close the open candle early.
- **Empty intervals produce no candle.** For EVAL, if ticks jump from 15:00:10 to 15:07:30, the 15:00 1min bar
  closes and 15:07 opens. There are no synthetic flat bars for 15:01–15:06. The reference computes on the
  candles the ticks produce, and synthetic bars would change SMA/RSI. The same applies to live; the API also
  omits bars with no trades. (C6: confirm with the lead.)
- **Intervals built.** Live symbols build only the intervals that their indicator instances use; price-only
  rules build no candles. EVAL symbols always build `1min`, `5min` and `1h`, plus any other interval in use.
  A rule added later therefore sees the full history of ticks already sent, as a reference that computes
  candles from all ticks would. This costs three 500-bar rings per EVAL symbol.

## 6. Steps, snapshots and `crosses_*` (D5)

```go
func (e *Engine) step(s *symState, at time.Time, priceChanged bool, closed []Interval, out *pending) {
    e.seq++
    if priceChanged { for _, b := range s.onPrice { e.evalBinding(b, at, out) } }
    for _, iv := range closed { for _, b := range s.onClose[iv] { if b.stamp != e.seq { e.evalBinding(b, at, out) } } }
    // roll prev ← cur, only what this step changed
    if priceChanged { s.prev.Price, s.prev.HasPrice = s.cur.Price, s.cur.HasPrice }
    for _, iv := range closed { for _, in := range s.series[iv].insts { copyKey(&s.prev, &s.cur, in.key) } } // copy or delete
}
```

| Step | Built by | What changes in `cur` | Evaluated | `triggered_at` |
|---|---|---|---|---|
| live tick, same bucket | `onTick` | price | `onPrice` | tick timestamp |
| live or EVAL tick that closes ≥ 1 bucket | `onTick` (closes run first, then price) | indicators of closed ivs **and** price, in **one** step | `onPrice` ∪ `onClose[closed…]` | tick timestamp |
| live timer close | `onTimer` | indicators of closed ivs | `onClose[closed…]` | boundary `B` (= candle end) |
| warm-up/backfill merge done | `onWarm` | indicators of that iv (replayed); **prev for those keys is set = cur first** | `onClose[iv]` | end of the newest closed bar |

Consequences:
- `price crosses_above 1.085`: prev is the price at the previous step that changed price (the previous tick),
  and cur is this tick.
- `rsi crosses_above 30` (indicator only): evaluated only when its interval closes. Prev is the RSI before the
  close and cur is the RSI after it. That is "the previous candle versus this one". At EVAL it fires on the
  tick that closes the bar, with that tick's timestamp, as the spec says.
- `price crosses_above sma(5min)`: evaluated on ticks (price moves, SMA unchanged) and on closes (SMA moves,
  price unchanged). Both are real crossings of the two lines. When one tick closes the bar and moves the price
  in the same step, prev is (old price, old SMA) and cur is (new price, new SMA).
- Evaluating only the affected bindings gives the same results as evaluating every rule on every step. A
  binding that is skipped would see `prev == cur` on its inputs, so its `crosses_*` would be False and its
  `gt/lt` would be unchanged. Firing an indicator cross a second time needs another close below the line,
  and that close is evaluated and resets `was_true`.
- **Unknown prev.** A live symbol without a previous tick (new symbol, or after a restart, since live prices
  are not persisted) has `prev.HasPrice = false`. `crosses_*` on price is then Unknown, so it neither fires
  nor resets (S03, D5). `cur.HasPrice = false` too until the first tick. Indicator prev values are never
  carried across a warm-up: `onWarm` sets prev = cur for the replayed keys, so a merge never looks like a
  crossing.

## 7. Edge detection and alert emission

```go
func (e *Engine) evalBinding(b *binding, at time.Time, out *pending) {
    b.stamp = e.seq
    res, vals := b.rule.cond.Eval(&b.sym.prev, &b.sym.cur, e.fields, b.sym.name)
    switch {
    case res == condition.True && !b.wasTrue:
        b.wasTrue = true
        out.alerts = append(out.alerts, store.Alert{AlertID: newID(), UserID: b.rule.userID, RuleID: b.rule.id,
            Symbol: b.sym.name, TriggeredAt: at, DetectedAt: e.now(), Values: vals})
        out.transitions = append(out.transitions, store.StateTransition{RuleID: b.rule.id, Symbol: b.sym.name, WasTrue: true})
    case res == condition.False && b.wasTrue:
        b.wasTrue = false
        out.transitions = append(out.transitions, store.StateTransition{RuleID: b.rule.id, Symbol: b.sym.name, WasTrue: false})
    } // Unknown: nothing (D4)
}
```

- Each loop message builds one `pending`, which holds alerts, transitions, closed candle rows and EVAL state.
  If the `pending` is non-empty it becomes **one `WriteOp`**: `FlushNow=false, Done=nil` for live and timer,
  `FlushNow=true` with `Done` for eval batches. An alert and its `was_true=true` row are always in the same
  `WriteOp`, so they land in the same transaction (D3).
- The writer is a single FIFO. If a `true→false` transition is lost in a crash, every later fire is lost with
  it, so state can never move ahead of the alerts. A crash within the ~10 ms group-commit window can lose at
  most one alert, or one reset. It can never duplicate an alert.
- `values` is whatever `Eval` returns (operand values). The engine adds nothing.
- `detected_at = now()` at evaluation, before the commit. The alert becomes readable ≤ ~30 ms later.
  (`since` filters on `detected_at`, so a poller with `since` exactly in that window could miss a row. This is
  a standard trade-off; the alternative is for the writer to stamp at commit, see C8.)
- `alert_id`: a time-ordered random ID (`crypto/rand` + unix ms, hex). If 01 defines `store.NewID()`, the
  engine uses that instead.

## 8. `POST /eval/ticks`

Controller (`gin`): bearer middleware compares `Authorization: Bearer <token>` (from config) with
`subtle.ConstantTimeCompare`. A missing or wrong token gives `401 {"error":"missing or invalid bearer token"}`.
The DTO uses `*float64` for price and a string timestamp parsed with `time.RFC3339Nano`. Failures in this
DTO stage give `400 {"error":"ticks[i]: ..."}`. An empty `ticks` array gives `200 {"accepted":0}`.

In the loop, `handleEvalBatch`:

1. **Validate, pure pass, no mutation.** `last := map[string]time.Time{}` is seeded lazily from
   `symbols[s].lastTickAt`, which survives restarts through EVAL state. For each `i`:
   - the symbol must start with `EVAL:`, otherwise `ticks[i]: symbol "EUR/USD" is not an EVAL: symbol; /eval/ticks accepts only symbols starting with EVAL:`
   - the price must be finite
   - `t.At` must be ≥ `last[sym]` (**equal is allowed**), otherwise
     `ticks[i]: EVAL:A timestamp 2026-12-12T15:00:00.100Z is before the previous tick 2026-12-12T15:00:00.480Z`.
     This checks against earlier ticks in the same batch **and** against the engine's own last tick for the
     symbol.
   - the batch may have at most 20,000 ticks, and the number of distinct EVAL symbols may be at most 10,000
     including existing ones.

   The first error returns `400` and **nothing is applied**.
2. **Apply.** Create a `symState` for each new EVAL symbol. EVAL symbols may have no rules yet; they still
   build candles. For each tick, in order, run `onTick(s, tick, &pending)`, the same function live ticks use.
   Collect the set of touched symbols.
3. **Persist.** Add `EvalSymbolState` for each touched symbol to `pending`: `lastTickAt`, last price, and the
   open candle of every interval (a small JSON blob). Closed candle rows are already in `pending`. Send
   `WriteOp{..., FlushNow: true, Done: ch}` and **wait on `ch` inside the loop**. Blocking is deliberate: no
   other message can see or build on uncommitted EVAL state, so rollback stays trivial.
4. **Reply.** On commit OK, reply `{accepted: len(ticks)}`. Every tick has been evaluated and every alert is
   committed, so `/alerts` sees them at once.
5. **Commit failed.** Memory is ahead of the DB for the touched symbols. For each touched symbol, drop the
   `symState` and rebuild it with `restore.loadSymbol(sym)`, the same code as boot. This reads closed candles
   (replay), EVAL state and `rule_state` for its bindings. Then reply `500 {"error":"commit failed, no tick applied"}`.
   This is correct only if a failed `FlushNow` transaction committed nothing of this op (C5).

**State persistence (D5/D7).** EVAL keeps:
- closed candles (ring ≤ 500 per series, replayed at boot)
- last price and timestamp; after a step, `prev == cur`, so this is the next step's `prev.Price`
- the open candle of each interval
- `rule_state`

Indicator values are rebuilt by replay; they are never stored. After a restart the next EVAL tick continues
exactly: its crosses compare with the persisted last price and the replayed indicators, and its candles continue
the persisted open bars.

## 9. Rule add / remove; cold-symbol warm-up

**AddRule** (`addRuleMsg`, handled in the loop):

1. For each symbol: get or create its `symState`. For a new live symbol, call `Stream.Acquire(sym)`. On
   error, undo the symbols acquired in this message and reply `ErrCapacity`. EVAL symbols never call Acquire
   (D11).
2. For each `IndicatorSpec`, get or create the series for `(sym, iv)`, then get or create the `indInst` by spec
   key, and increment `refs`.
   - New instance on a **warm** series: replay `hist.All()` into the new calculator. It is warm at once,
     because the ring holds 500 bars, and adding this indicator costs no credit.
   - New **live** series: `warm=false`, then `startWarmup(sym, iv)`.
3. Create the binding with `wasTrue=false` and insert it into `onPrice`/`onClose`. It is first evaluated at the
   symbol's next step. With `prev` from the symbol's last tick, a real crossing between that tick and the next
   one fires. Without a previous tick, crosses are Unknown (S03).

**Warm-up / gap backfill (one op).** `startWarmup` bumps `warmGen` and spawns a goroutine:
`bars, err := client.TimeSeries(ctx, marketdata.Warmup, sym, iv, 500)`. That is one credit, on lane 2, and
singleflight is 03's concern. The result comes back as a `warmupDoneMsg` carrying `startedAt` and `gen`.
In the loop:

- `gen` doesn't match, or the series is gone → discard.
- `err` → `time.AfterFunc(30s, post warmupRetryMsg)`. The series stays cold, so its indicator rules stay
  Unknown and nothing is reset.
- **Merge.**
  - Split `bars` (oldest first) into closed bars, where `Start + iv ≤ now`, and the API's open bar, whose
    `Start` is the current bucket. The latter only exists if 03 returns the in-progress bar (C9).
  - Ring = the API's closed bars, then the local closed bars with `Start` > the newest API closed bar. Those
    were closed locally after the fetch started.
  - If a bucket exists both in the API as open and locally as closed or open, take `O` from the API, `H` and
    `L` from max/min of both, and `C` from the local bar if `openLastTick > startedAt`, otherwise from the API.
  - The open candle = the merged bar for the current bucket, if any.
  - Rebuild every `indInst` of the series by replaying the ring. Set `warm=true`, `partialOpen=false`.
  - Queue the ring as `CandleRows` (upsert; 01 trims to 500).
  - Run `onWarm`: prev := cur for those keys, then evaluate `onClose[iv]`. A `gt/lt` rule that is already true
    fires now. Crosses cannot fire.

**RemoveRule** (`removeRuleMsg`):

1. Remove the binding from `onPrice`/`onClose` (swap-delete; order doesn't matter) and from `bindings`.
2. Decrement `refs` of each `indInst` it used. At 0, delete the instance and its keys from `prev`/`cur`.
3. A live series with no instances left is deleted and `warmGen` is bumped, so an in-flight warm-up is
   ignored. Its persisted candles stay; 01 may delete them.
4. A live symbol with no bindings left: `Stream.Release(sym)`, then delete the `symState`.
5. **EVAL symbols are kept**, with their candles, last tick and open bars, because the spec requires their
   state to survive. They are bounded by the 10,000-symbol cap.

**Ordering with 01** (FIFO writer, see C4):
- create: rule service persists the rule (`FlushNow`), then calls `AddRule`. On `ErrCapacity` it deletes the
  row and returns `400 {"error":"symbols: websocket limit of 1500 symbols reached; remove rules on other symbols first"}`.
- delete: `RemoveRule` first, then the service writes the delete. Any alert `WriteOp` the loop queued earlier
  is ahead of the delete in the FIFO.

## 10. Restart sequence (level 3, target < 30 s; designed ~5–10 s)

`Load` runs single-threaded, before `Run`:

1. **Rules**: `repo.AllRules()`, then `condition.Parse` each one. A rule that fails to parse is logged and
   skipped; it never crashes boot. Build `ruleEntry`, bindings and the dependency index as in `AddRule`, but
   without calling `Acquire` yet.
2. **rule_state**: `repo.AllRuleState()` sets `binding.wasTrue`. A binding with no row gets false.
3. **EVAL state**: `repo.AllEvalState()` restores `lastTickAt`, `cur.Price/HasPrice` and the open bars.
4. **Candles**: `repo.Candles(sym, iv, 500)` for every series in use, plus the EVAL default intervals. Push
   them into `hist` and replay them into every calculator.
   - EVAL series: `warm=true`. Set `prev = cur` (price + indicators), so the next EVAL tick's crosses compare
     with the pre-crash state (D5).
   - Live series: `warm=true` **only if the restore is contiguous**, meaning the newest persisted closed bar
     is the bucket just before the current one. Then only the open bar is partial: `partialOpen=true`, with
     no open candle until the next tick.
   - Otherwise the live series is `warm=false`. Its indicator keys are absent, so its rules are Unknown.
   - Live `prev.HasPrice = cur.HasPrice = false` (D5).
5. `Run` starts the loop. Ticks are accepted and price rules evaluate on the first fresh tick of each symbol.
6. `Stream.Acquire` for every live symbol. 03 batches the subscribe messages.
7. Run `startWarmup` for every live series: cold series first, ordered by binding count descending, then
   `partialOpen` series. The latter correct the partial bar through the merge.

Timing: parsing thousands of rules takes ms. Reading ≤ 4,500 × 500 candle rows takes ~2–4 s on SQLite, and
replay takes < 1 s. WS reconnect and subscribe takes 1–3 s, so R03 (a price rule fires within 30 s) has
margin. Backfill throughput is bounded by credits: 610/min, shared with lanes 1 and 3.
- In the demo case (tens of series) it takes seconds.
- In the worst case (4,500 series) it takes ~8 min. That is why the contiguous-restore rule exists: after a
  short `kill -9`, 5min and 1h series are usually contiguous and stay warm.

Exactly-once across restart:
- `was_true` is restored, so a condition that was true before the crash does not fire again (R02).
- Unknown neither fires nor resets, so cold indicators cannot cause a duplicate after warm-up (D4).
- Live prev is Unknown, so no crossing is invented across the downtime (D5).

## 11. Memory and complexity

| Item | Size | Bound |
|---|---|---|
| closed-candle ring | 500 × 64 B (`Candle` with `time.Time`) = 32 KB per series | live series ≤ 1,500 symbols (D11) × intervals in use (3 tested) → **≤ 144 MB worst**; EVAL: 3 series × ≤ 10,000 symbols cap |
| indicator state | O(1) recursive; windowed calculators read the ring | ≤ distinct specs per series |
| snapshots | 2 maps per symbol, one entry per indicator key | ∝ instances |
| bindings | ~150 B each | ∝ Σ(rule × symbols) — thousands of rules → < 10 MB |
| channels | ticks 8192, ctrl 256, writer (01) | fixed |

Nothing grows with time. Rings are fixed size, no per-tick history is kept, and alerts are not kept in
memory. If 144 MB is too much for the VM, the ring can store a 40 B `{startUnix int64; o,h,l,c float64}`
internally, which brings the worst case to ~90 MB.

The EVAL symbol cap counts against the same budget: 10,000 × 3 × 32 KB is 960 MB in theory. **Set the cap at
1,000 EVAL symbols** (~96 MB); a test harness uses tens.

Per tick: O(intervals) candle work + O(|onPrice of symbol|) evaluations. Per close: O(P) for windowed
indicators (D8) + O(|onClose[iv]|). No global scans happen on the tick path. The timer path scans live symbols
once per boundary.

Credits:
- one per new live `(symbol, interval)` series on rule create, lane 2
- one per live series per restart
- zero for new indicators on a warm series, for EVAL, and for rule removal

## 12. Failure behaviour (summary)

| Failure | Behaviour |
|---|---|
| `kill -9` | §10. At most one alert or reset is lost in the ~10 ms commit window. No duplicates. |
| live `WriteOp` commit fails | 01 logs and retries or crashes (its policy). Memory has moved ahead, so a reload could fire once more: at-least-once on disk failure only. |
| eval batch commit fails | touched EVAL symbols reloaded from DB, `500`, nothing applied |
| warm-up error or 429 | 03 waits for the next minute on 429. On error the engine retries every 30 s. Indicator rules stay Unknown. |
| WS down | no ticks, so no live evaluation. Timer closes still happen (series with ticks). 03 reconnects and resubscribes. Prices are fresh on the first tick. |
| loop panic | not recovered: crash and restart is the supported recovery path (level 3) |
| writer stalled | the loop blocks on send (backpressure), then the WS buffer fills; 03's drop policy applies |

## 13. Levels enabled and tests

Enables **level 2** (price rules on WS ticks, one alert per crossing), **level 3** (restart), **level 4**
(candles from ticks, incremental indicators, warm-up) and **level 5** (per-symbol dispatch, bounded memory,
< 1 s), and makes `/eval/ticks` exact.

Tests use `testing` only, table-driven, with fakes (no mocks). They drive the loop handlers directly with an
injected `now` (no real timers), plus one `-race` test through `Run`.

- **candles_test**:
  - bucket alignment for 1min/5min/1h
  - close on the first tick of a later bucket
  - gap (no synthetic bars)
  - equal timestamps
  - late live tick after timer close (price updates, candle untouched)
  - future-tick guard
- **step_test**:
  - price cross, indicator cross on close, price-vs-SMA cross from either side
  - one tick that closes a bar and crosses in the same step
  - no cross from Unknown prev
  - mixed rule evaluated on a timer close
- **edge_test**: True→fire once, True again → nothing, False → reset, Unknown → no fire and no reset;
  alert and transition in the same `WriteOp`.
- **evalticks_test**:
  - out-of-order within the batch, against the engine's last tick, and against the last tick after a reload
  - non-EVAL symbol
  - a `400` leaves state byte-identical
  - fake writer fails the commit → state equals the pre-batch state and a replayed batch gives the same alerts
  - reply only after `Done`
- **restart_test**: run ticks against `fakeStore`, build a new engine from the store contents (the "crash"),
  continue the ticks. Check: same alerts as an uninterrupted run, no duplicates, EVAL crosses across the
  restart, live cross Unknown until a fresh tick.
- **warmup_test**:
  - `fakeClient` returns 500 bars plus an open bar
  - merge with locally closed bars, and stale `gen` ignored
  - indicator rule Unknown → warm → `gt` fires once, crosses don't
  - indicator values equal 02's reference over the same candles
- **refcount_test**: `fakeStream` counts Acquire/Release. Two rules share an indicator; removing one keeps it,
  removing both drops the series and releases the symbol. Capacity error rolls back.
- **public evals**: S01–S05 and R01–R03 via `run_evals.py`, plus our own EVAL scripts against a Python
  reference.

## 14. Conflicts with contracts / decisions needing the lead

1. **C1 — Who evaluates daily rules live?** The contracts give `app/backtest` to 02 and the daily caches to
   03, but nobody owns *live* alerts for daily, fundamental or earnings rules (levels 6–8 need alerts, not
   only backtest).
   - Proposal: the engine hosts daily bindings too. 03 posts `dailyUpdateMsg{symbol}` when a new daily candle
     or a fundamentals refresh lands. The engine evaluates with `prev/cur` from the last two closed daily
     candles (built by 02's backtest helper) through the same `evalBinding`, so exactly-once is shared.
   - News "once per item" (04) is an event, not an edge: 04 writes those alerts itself with key
     `(rule_id, news_id)`.
2. **C2 — Stream vs daily classification.** `condition.Deps` must say which one a rule is. Proposal: a rule is
   daily iff it references a `1day` indicator or a `field`; otherwise it is a stream rule. That makes a
   `price`-only rule a stream rule, which S01 needs. 02 owns `Deps`.
3. **C3 — D3 backstop key `(rule_id, symbol, triggered_at)` drops legitimate alerts.** Twelve Data WS
   timestamps have 1 s resolution, so true→false→true within one second gives two real alerts with the same
   key. EVAL ticks with equal timestamps can do the same.
   - Proposal: the key is `(rule_id, symbol, fire_seq)`, where `fire_seq` is a per-binding counter stored in
     `rule_state` and incremented in the same transaction.
   - Or drop the backstop: the same-transaction `was_true` already prevents duplicates.
4. **C4 — Rule CRUD ordering and capacity (01/03).** `Stream.Acquire` is called **from the loop** and must be
   non-blocking. The cap error reaches the caller through `AddRule`'s `ErrCapacity`. The rule service must
   persist then `AddRule`, and delete the row on `ErrCapacity`. For deletion it must `RemoveRule` then delete.
   The writer must be **one FIFO channel**, and alerts and `rule_state` must have no FK on `rules`, because an
   alert queued just before a delete commits after the delete.
5. **C5 — `FlushNow` failure semantics (01).** The EVAL rollback assumes that a failed `Done` means *nothing*
   of that `WriteOp` is committed. If 01 group-commits it in one transaction with live ops, a failure must
   roll back all of them and report it, and 01 decides whether to retry the live part. 01 must also expose
   `loadSymbol`-grade reads: candles by `(symbol, iv)`, EVAL state by symbol, `rule_state` by symbol.
6. **C6 — Empty intervals produce no candle** (EVAL and live). If the reference fills gaps with flat bars,
   our SMA/RSI differ after quiet periods. The lead should confirm against the organisers' reference if
   possible.
7. **C7 — D7 for live series.**
   - Proposal: keep persisting live closed candles, but use them only for the contiguous-restore fast path.
     A live series is warm right after boot only if no closed bucket is missing, and a backfill always
     follows to fix the partial open bar.
   - This is a refinement of D4's "Unknown until warmed". An alternative is to never persist live candles
     and always cold-start (simpler, but at scale indicator rules stay Unknown for minutes after restart).
8. **C8 — `detected_at` stamped in the loop, not at commit.** It is honest for latency, but an alert can
   become visible up to ~30 ms after its `detected_at`, so a `since=` poller can skip it. The alternative is
   for the writer (01) to stamp at commit.
9. **C9 — Requirements on 03:**
   - `TimeSeries` returns bars oldest first with `timezone=UTC`, **including the current in-progress bar**,
     which the engine uses to seed the open candle.
   - `Ticks()` buffer is 8192 and keeps the timestamp at the best precision the feed gives.
   - `Acquire`/`Release` and `FieldSource` never block.
   - The open 1min→5min aggregation question stays with 03. The engine only asks for `(symbol, iv, 500)`
     bars at interval `iv`.
10. **C10 — EVAL limits not in the spec:**
    - batch ≤ 20,000 ticks (`400` otherwise)
    - ≤ 1,000 distinct EVAL symbols (`400` otherwise)
    - non-`EVAL:` symbols rejected on `/eval/ticks` with `400`
    - empty batch → `200 {"accepted":0}`
    - EVAL symbols always build 1min/5min/1h candles, even with no rules

    All of these are engine decisions, flagged in case the hidden evals assume otherwise.
11. **C11 — Live timer grace of 250 ms after the boundary** (D9 says "on the boundary"). Without it, a tick
    stamped `:59` that arrives at `:00.1` misses its candle. It adds ≤ 250 ms to close-step alert latency.

## Wiring (for the lead)

```go
st, _ := store.Open(ctx, cfg.DBPath, store.WriterOptions{})
ruleRepo := rule.NewRepository(st)
eng := engine.New(engine.Deps{
    Writer: st.Writer, State: st, Rules: ruleRepo,
    Client: mdClient,  // marketdata.Client (warm-up: lane Warmup, outputsize 500)
    Stream: mdStream,  // marketdata.Stream (Acquire/Release from the loop, Ticks())
    Log:    log,
})
ruleSvc := rule.NewService(ruleRepo, eng, validatorAdapter) // *engine.Engine is the rule.Engine
engine.NewController(eng, os.Getenv("EVAL_TOKEN"), log).Register(r) // POST /eval/ticks + bearer auth
go func() { if err := eng.Run(ctx); err != nil { log.Error("engine", "err", err); os.Exit(1) } }()
// start the HTTP server before or alongside Run: engine-backed calls queue until boot is done (L9).
```

Run modes: the cobra `serve` command owns this; the engine has no flags. `validatorAdapter` must still
reject daily rules on `EVAL:` symbols (L2); the engine silently ignores daily rules.
