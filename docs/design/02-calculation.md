# 02 — Calculation: conditions, indicators, fields, backtest

Packages: `app/condition`, `app/indicator`, `app/backtest`, `app/daily` (L3).

> **Implemented.** Lead rulings L1–L12 override this doc; where the build differs from the text
> below, the code and the "Implementation notes" section at the end win.
Binding inputs: `docs/task.md`, `evals/`, `00-contracts.md` (D1–D13). Where this doc refines a
contract type it says so; where it disagrees it is listed in the last section.

---

## 1. Responsibilities

**In scope**

- Rule `condition` JSON → validated AST, with `400` reasons that name the JSON path and the fix.
- Operand registry (`value`, `price`, `indicator`, `field`) and operator registry
  (`gt gte lt lte crosses_above crosses_below`). Adding one = one entry in one file.
- `Deps`: what a condition needs (price, indicator specs, field endpoints, intervals, mode).
  05 uses it for dispatch, 03 for fetching/subscribing, 01 for rule-level validation.
- Three-valued (Kleene) evaluation over `(prev, cur)` snapshots (D4, D5); `Values` at firing.
- Indicator registry and calculators for `sma ema rsi macd bbands roc`, the closes ring
  (`Series`) and a per-`(symbol, interval)` `Bank` that 05 owns instances of.
- Field path lookup into a decoded API JSON document.
- Backtest over the last N closed daily candles, and the shared daily helpers.
- `app/daily`: the scheduled evaluator of live daily rules (L3), see §7.

**Not in scope**

- Building candles from ticks, deciding when a candle closes, storing snapshots, edge detection
  and `was_true` persistence (05). The backtest has its own in-memory edge loop (pure, no
  persistence) — same rule as 05's: fire on `False→True`, Unknown leaves state.
- Fetching, caching, credits, `429` handling, timezone metadata (03).
- Rule CRUD, symbol validation, persisting rules/alerts (01).
- News rules (04) — they plug in as a new operand or a new rule kind through the registries here.

---

## 2. Package layout and public API

```
app/condition/
  tri.go        Tri + Kleene and/or
  ast.go        node types (All, Any, Compare), Eval
  operand.go    Operand interface + registry; value.go price.go indicator.go field.go (one file each)
  operator.go   operator registry
  parse.go      Parse, ValidationError, limits
  deps.go       Deps, Mode
  interval.go   supported interval table
  fieldpath.go  Lookup(doc any, path) (float64, bool)
  values.go     Values (operand capture at firing)
app/indicator/
  spec.go       Spec, Key(), CalcKey()
  registry.go   Def, ParamDef, defs map, Normalize()
  series.go     Series: ring of closes, Depth = 500 (D6)
  bank.go       Bank: one Series + calculators for one (symbol, interval)
  sma.go ema.go rsi.go macd.go bbands.go roc.go
app/backtest/
  controller.go GET /users/:user_id/rules/:rule_id/backtest
  service.go    Run(ctx, userID, ruleID, days)
  daily.go      ClosedBars, DailySnapshots, Walk (pure; shared with 05's live daily path)
```

### 2.1 condition

```go
type Tri int8
const ( False Tri = iota; True; Unknown )

type Mode int8
const ( ModeStream Mode = iota + 1; ModeDaily )

// IndicatorSpec is indicator.Spec (alias), so the contract name still works.
type IndicatorSpec = indicator.Spec

type Snapshot struct {             // contract type, unchanged semantics
    Price      float64
    HasPrice   bool
    Indicators map[string]float64  // by Spec.Key() (includes output); absent = Unknown
}

type FieldSource interface {       // contract type, unchanged
    Field(symbol, path string) (v float64, ok bool, ready bool) // !ok: path missing → False; !ready → Unknown
}

type Condition interface {
    Eval(prev, cur *Snapshot, fields FieldSource, symbol string) Tri          // hot path, no allocs
    Values(cur *Snapshot, fields FieldSource, symbol string) map[string]float64 // only on firing
}

type Deps struct {
    Price      bool
    Indicators []IndicatorSpec      // deduped by Key(), defaults filled in
    Fields     []string             // full paths, deduped
    Endpoints  []string             // first path segments, deduped ("earnings", "statistics")
    Intervals  []marketdata.Interval
    Mode       Mode                 // see §3.5
    Backtest   bool                 // true unless an intraday indicator is used
}

type ValidationError struct { Path, Msg string } // Error(): "condition.all[1].left.indicator.interval: ..."

func Parse(raw json.RawMessage) (Condition, Deps, error) // error is *ValidationError → 400
func Lookup(doc any, path string) (float64, bool)          // used by 03's FieldSource impl
```

Refinement vs contract: `Eval` returns only `Tri`; `Values` is a separate call made only when the
edge fires (keeps the per-tick path allocation-free at level 5). Listed in §9.

### 2.2 indicator

```go
const Depth = 500 // D6: warm-up bars and ring capacity

type Spec struct {
    Name     string
    Interval marketdata.Interval
    Params   map[string]float64 // normalized: every param present, defaults applied
    Output   string             // "" for single-output; "macd_signal", "lower_band", ...
}
func (s Spec) CalcKey() string // "macd@5min|fast_period=12|signal_period=9|slow_period=26" (sorted params)
func (s Spec) Key() string     // CalcKey() + "#" + Output (when Output != "")

type ParamDef struct { Name string; Default, Min, Max float64; Int bool }
type Def struct {
    Name    string
    Params  []ParamDef
    Outputs []string                 // nil = single output; Outputs[0] is the default
    Check   func(p map[string]float64) error // cross-param rules (fast < slow); may be nil
    New     func(p map[string]float64) Calculator
}
func Lookup(name string) (Def, bool)
func Names() []string

type Calculator interface {
    // Push is called after s gained one closed bar. It returns one value per output
    // (Outputs order) and ok=false while not warm.
    Push(s *Series) (vals []float64, ok bool)
}

type Series struct { /* ring [Depth]float64 of closes, n, head, lastStart time.Time */ }
func (s *Series) Append(start time.Time, close float64)
func (s *Series) Len() int
func (s *Series) At(i int) float64 // 0 = latest

type Bank struct { /* Series + map[CalcKey]*entry{calc, refs, last []float64, ok bool} */ }
func (b *Bank) Acquire(spec Spec)                    // new calc replays the whole Series (≤500 pushes)
func (b *Bank) Release(spec Spec)                    // refcount; drop calc at 0
func (b *Bank) Close(start time.Time, close float64, out map[string]float64) // append bar, push all calcs, write/delete keys in out
func (b *Bank) Load(starts []time.Time, closes []float64)                 // warm-up / boot replay (D7)
```

05 owns one `Bank` per `(symbol, interval)` in use, feeds it closed candles, and points the
symbol's `Snapshot.Indicators` at the `out` map. Replay at boot = `Load` with persisted candles.

### 2.3 backtest (as built — see also Implementation notes)

```go
type Alert struct { Symbol string; TriggeredAt string /* "2006-01-02" */; Values map[string]float64 }

type Service struct { Rules RuleGetter; Data marketdata.Client; Fields condition.FieldSource; Now func() time.Time }
func (s *Service) Run(ctx context.Context, userID, ruleID string, days int) ([]Alert, error)

// Pure helpers, shared with 05's live daily evaluation:
type Bar struct { Date string; Snap condition.Snapshot }
func ClosedBars(cs []marketdata.Candle, now time.Time) []marketdata.Candle
func DailySnapshots(cs []marketdata.Candle, specs []indicator.Spec) []Bar
func Walk(c condition.Condition, bars []Bar, from int, f condition.FieldSource, sym string) []Alert
```

`RuleGetter` is a one-method interface satisfied by 01's rule repository
(`Get(ctx, userID, ruleID) (rule.Rule, error)`), declared in `app/backtest` (consumer-side).

---

## 3. Conditions

### 3.1 Grammar (JSON)

```
node     := {"all": [node, ...]} | {"any": [node, ...]} | {"left": operand, "op": string, "right": operand}
operand  := {"value": number}
          | {"price": {}}
          | {"indicator": {"name": string, "interval": string, <params>..., "output"?: string}}
          | {"field": "endpoint.seg.seg..."}
```

Parsing uses `json.Decoder` with `UseNumber` and decodes each node into `map[string]json.RawMessage`
so unknown/extra keys are detectable. Rules:

| Check | 400 message (path prefix `condition` omitted) |
|---|---|
| node has none of `all`/`any`/`left`/`op`/`right` | `: expected "all", "any" or a comparison {"left","op","right"}` |
| node mixes `all`/`any` with a comparison, or both `all` and `any` | `: a node is either "all", "any" or a comparison, not both` |
| unknown key in node | `.lefft: unknown key; allowed: all, any, left, op, right` |
| `all`/`any` not an array, or empty | `.all: must be a non-empty array of conditions` |
| missing `left`/`right`/`op` (V04) | `.right: missing; a comparison needs left, op and right` |
| unknown operator (V02) | `.op: unknown operator "between"; supported: gt, gte, lt, lte, crosses_above, crosses_below` |
| operand not an object with exactly one key | `.left: operand must be an object with exactly one of: value, price, indicator, field` |
| unknown operand (V03) | `.left: unknown operand "vibes"; supported: value, price, indicator, field` |
| `value` not a finite number | `.right.value: must be a number` |
| `price` not `{}` | `.left.price: must be an empty object {}` |
| unknown indicator | `.left.indicator.name: unknown indicator "stoch"; supported: bbands, ema, macd, roc, rsi, sma` |
| missing interval / unsupported interval (V01) | `.left.indicator.interval: unsupported interval "13min"; supported: 1min, 5min, 1h, 1day` |
| unknown param | `.left.indicator.period: unknown parameter for rsi; allowed: time_period, series_type` |
| param out of range / not integer | `.left.indicator.time_period: must be an integer between 2 and 100, got 14.5` |
| bad output | `.left.indicator.output: macd has outputs macd, macd_signal, macd_hist` |
| `output` on single-output indicator | `.left.indicator.output: rsi has a single output; remove "output"` |
| cross-param | `.left.indicator: fast_period (26) must be less than slow_period (12)` |
| field syntax | `.left.field: expected "endpoint.path", e.g. "statistics.valuations_metrics.trailing_pe"` |
| unknown endpoint | `.left.field: unknown endpoint "statistcs"; supported: balance_sheet, cash_flow, earnings, ...` |
| both sides constant | `: comparison of two constants is always true or always false` |
| mixed modes (§3.5) | `: mixes intraday interval 5min with daily data (1day indicator or field); use one or the other` |
| depth > 16 or > 200 nodes | `: condition too deep/large (max depth 16, max 200 nodes)` |

Errors stop at the first problem (deterministic, one actionable reason). 01 wraps the message into
`{"error": "condition.right: missing; ..."}`. Symbol-level checks (`EVAL:` + daily mode, WS cap)
are 01's, using `Deps.Mode` (§3.5).

### 3.2 Operand registry

```go
type Val struct { X float64; St Status } // Status: OK, Unknown, Missing

type Operand interface {
    Value(s *Snapshot, f FieldSource, sym string) Val
    AddDeps(d *Deps)
    Label() string        // key used in Values; "" for constants
}

type operandKind struct {
    parse func(raw json.RawMessage, path string) (Operand, error)
}
var operands = map[string]operandKind{
    "value":     {parseValue},
    "price":     {parsePrice},
    "indicator": {parseIndicator},
    "field":     {parseField},
}
```

| Operand | `Value` | Deps | Label |
|---|---|---|---|
| `value` | `{X, OK}` | — | `""` (not captured) |
| `price` | `HasPrice ? {Price, OK} : Unknown` | `Price=true` | `price` |
| `indicator` | `Indicators[key]` present → OK, else Unknown | spec, interval | `rsi(time_period=14)@5min`, `macd(...)@1day.macd_signal` |
| `field` | `Field()` → `!ready` Unknown, `!ok` Missing, else OK | path, endpoint | the path |

A new operand = one file with `parseX` + type, plus one map line.

### 3.3 Operator registry

```go
type operator struct {
    cmp   func(l, r float64) bool
    cross bool // true: edge of cmp between prev and cur
}
var operators = map[string]operator{
    "gt": {cmp: gt}, "gte": {cmp: gte}, "lt": {cmp: lt}, "lte": {cmp: lte},
    "crosses_above": {cmp: gt, cross: true}, // prev !(l>r) i.e. l<=r, cur l>r
    "crosses_below": {cmp: lt, cross: true}, // prev !(l<r) i.e. l>=r, cur l<r
}
```

`crosses_*` is literally "the base comparison went from false to true between `prev` and `cur`".
That matches the spec (`prev left ≤ right, now left > right`, and the reverse). A new
crossing operator is one line.

### 3.4 Evaluation (D4, D5) — exact truth tables

Operand status precedence inside one comparison: **Missing beats Unknown beats OK**. A missing
field path makes every comparison that uses it False (spec), even if the other side is cold.

**Plain comparison** `l op r` on `cur`:

| l \ r | OK | Unknown | Missing |
|---|---|---|---|
| OK | `cmp(l,r)` → T/F | U | F |
| Unknown | U | U | F |
| Missing | F | F | F |

**Crossing** on `(prev, cur)`. Let `P = status of prev comparison`, `C = status of cur comparison`,
each computed with the table above, except `prev == nil` (no previous tick/candle, or restart
before the first fresh tick per D5) gives `P = Unknown`.

| P (prev cmp) \ C (cur cmp) | True | False | Unknown |
|---|---|---|---|
| False | **True** (crossed) | False | Unknown |
| True | False | False | Unknown* |
| Unknown | Unknown | False | Unknown |
| any, where a side is Missing in prev or cur | False | False | False |

\* `P=True, C=Unknown` → Unknown (we can't tell yet; harmless because Unknown never fires and
never resets). `P=Unknown, C=False` → False: whatever prev was, "now not past the line" is not a
crossing. `P=Unknown, C=True` → Unknown: S03 ("no previous tick is not a crossing") never fires,
and was_true is not reset, so it can't create a spurious later edge.

Fields have no history: `prev` field value = current value (same `FieldSource`). So
`price crosses_above field` works; `field crosses_above value` can only fire if the field changes
between evaluations (rare, correct).

**Kleene `all`**: any False → False; else any Unknown → Unknown; else True.
**Kleene `any`**: any True → True; else any Unknown → Unknown; else False.
Short-circuit on the deciding value (False for `all`, True for `any`) — safe because crossings
are pure functions of snapshots (D5); nothing on the AST is mutated during `Eval`.

Non-finite numbers: calculators never emit NaN/Inf (they report not-ready instead); `Lookup`
rejects NaN/Inf; `value` rejects them at parse. So `cmp` sees only finite floats.

**Values at firing** (`Values(cur, ...)`): walk the whole tree (no short-circuit), collect every
non-constant operand whose cur status is OK into `map[label]float64`, e.g.
`{"price": 1.0852, "rsi(time_period=14)@5min": 38.21, "earnings.earnings.0.surprise_prc": 3.6}`.
Unknown/Missing operands are omitted. Called only on a `False→True` edge.

### 3.5 Deps and mode

`Deps.Mode` decides how a rule runs:

| Condition contains | Mode | Live evaluation | Backtest |
|---|---|---|---|
| only `price`/`value` | Stream | every tick (WS / eval ticks) | yes (price = daily close) |
| any intraday indicator (`1min 5min 1h`), no daily data | Stream | ticks + candle closes | **no** → `400 backtest needs a daily rule; this rule uses 5min` |
| any `1day` indicator or any `field`, no intraday indicator | Daily | on each new closed daily candle (§7) | yes |
| intraday indicator + (`1day` indicator or `field`) | — | `400` at create (v1) | — |

`price` means "latest tick" in Stream mode and "close of the latest daily candle" in Daily mode,
exactly as the spec's operand table says. Price-only rules are both live-stream rules and
backtestable, which is what V08/S01 (stream) and D01/D02/D10/D12 (backtest) need.

What 05 does with Deps (for reference, owned by 05): Stream rule with `Price` → evaluate on every
tick of the symbol; Stream rule without `Price` → evaluate only when one of its `Intervals` closes;
`Bank.Acquire` each spec. What 03 does: Stream → `Stream.Acquire(symbol)`, warm-up per
`(symbol, interval)`; Daily → daily time_series per symbol, `Endpoints` per symbol.

### 3.6 Intervals

One table in `condition/interval.go`:

```go
var intervals = map[marketdata.Interval]Mode{"1min": ModeStream, "5min": ModeStream, "1h": ModeStream, "1day": ModeDaily}
```

Only the tested set. Adding `15min` means one line here plus 03/05 warm-up support for it.

---

## 4. Indicators

### 4.1 Registry, params, JSON spelling

Param names are Twelve Data's indicator API names so an agent can copy them from the TD docs.
Every param is optional with TD's default. `series_type` is accepted only as `"close"` (the
default; the Series stores closes only — see §4.4). `output` is our addition and its values are
the **field names of TD's response** for that indicator.

| name | params (default, range) | outputs (`output` value) | first value after |
|---|---|---|---|
| `sma` | `time_period` (9, 1–400) | — | P bars |
| `ema` | `time_period` (9, 1–200) | — | P bars |
| `rsi` | `time_period` (14, 2–100) | — | P+1 bars |
| `roc` | `time_period` (9, 1–400) | — | P+1 bars |
| `macd` | `fast_period` (12, 2–100), `slow_period` (26, 2–100), `signal_period` (9, 1–50); fast < slow | `macd` (default), `macd_signal`, `macd_hist` | slow+signal−1 bars |
| `bbands` | `time_period` (20, 2–400), `sd` (2, >0–10), `ma_type` (`"SMA"` only) | `upper_band` (default), `middle_band`, `lower_band` | P bars |

Examples:

```json
{"indicator": {"name": "macd", "interval": "5min", "output": "macd_signal"}}
{"indicator": {"name": "bbands", "interval": "1day", "time_period": 20, "sd": 2, "output": "lower_band"}}
{"indicator": {"name": "roc", "interval": "1h", "time_period": 12}}
```

Default output when omitted: `macd` → `macd`, `bbands` → `upper_band` (README: the first line). Integer
params accept `14` and `14.0`, reject `14.5`. Normalization fills defaults before computing
`Key()`, so `{"name":"rsi"}` and `{"name":"rsi","time_period":14}` share one calculator.
Period caps keep lookback well under the 500-bar ring and keep recursive seeds converged (§4.3).

### 4.2 Formulas (what we implement)

- **sma**: mean of last P closes, recomputed O(P) per close (D8). **Verified**: matches
  `public_candles.json` `sma_20` to 1e-8 relative on all 7 symbols.
- **ema**: k = 2/(P+1); seed = SMA of the first P closes (TA-Lib style); then
  `ema = ema_prev + k·(close − ema_prev)`. O(1) state.
- **rsi**: Wilder. Changes d = close − prev close; seed avgGain/avgLoss = mean of the first P
  gains/losses; then `avg = (avg·(P−1) + x)/P`. `rsi = 100·avgGain/(avgGain+avgLoss)`;
  if both are 0 (flat series) we return **0**, as TA-Lib does (flagged, unverified for TD). **Verified smoothing**:
  fitting the unknown initial state on the 40-bar `public_candles.json` series, Wilder
  (α = 1/14) reproduces TD's `rsi_14` within 0.01 RSI points on all 7 symbols; EMA-style
  α = 2/15 is 7–11 points off. Cold-starting Wilder on only those 40 bars is ~0.3–0.5 points
  off, which is why D6's 500 bars matter.
- **macd**: `macd = ema_fast − ema_slow`, `macd_signal = ema_signal(macd)` seeded with the SMA of the
  first `signal_period` macd values, `macd_hist = macd − macd_signal`. TA-Lib aligns the fast
  EMA's start to the slow one's; after 500 bars the seed is irrelevant (D6), so we don't replicate it.
- **bbands**: middle = SMA(P); σ = **population** std dev (÷P) over the same P closes, two-pass
  (mean, then squared deviations) for stability; upper/lower = middle ± sd·σ.
- **roc**: `100 · (close − close[P]) / close[P]`; close[P] == 0 → not ready.

**Must verify empirically against the API before relying on level 4** (one-off, ~10 credits, run
by hand via a `cobra` subcommand `verify-indicators SYMBOL INTERVAL` that fetches
`/time_series?outputsize=500` and `/ema /macd /bbands /roc /rsi /sma` and prints max relative error
over the last 100 bars): EMA seed, MACD seeding/alignment, bbands population vs sample σ, roc
definition (ratio×100 vs momentum), TD defaults (`sma`/`ema`/`roc` = 9), RSI on a flat series.
Target < 0.05% so the 0.5% grading margin absorbs candle-building differences.

### 4.3 Running state, warm-up, Unknown (D6, D7, D8)

- `Series` is a ring of `Depth = 500` closes. Windowed calcs (`sma`, `bbands`, `roc`) read the ring on
  every push — O(P), no running sums (D8). Recursive calcs (`ema`, `rsi`, `macd`) keep O(1) state
  (`ema`, `avgGain/avgLoss`, three EMAs + seed accumulators) and never read history except the
  previous close.
- Warm-up and boot are the same path: `Bank.Load` (from `/time_series` or persisted candles) pushes
  every bar through every calculator. A spec added later (`Acquire`) replays the current ring into
  the new calculator, so a new rule on a warm symbol is warm immediately.
- A calculator returns `ok=false` until it has its lookback (table above). The Bank then **deletes**
  the key from the snapshot map → the operand is Unknown → rule state untouched (D4).
- Convergence: recursive seeds decay as (1−α)^n. With 500 bars and the caps above the residual
  seed weight is ≤ (1−1/100)^400 ≈ 1.8% for RSI-100 and ≤ (1−2/201)^300 ≈ 5% for EMA-200 (applied
  to the seed error, not the value — fine for typical periods; at the caps it is the main accuracy
  risk). `EVAL:` symbols have no warm-up: indicators are Unknown until enough eval candles close.
- Cost per candle close per `(symbol, interval)`: Σ over its calcs of O(P) or O(1); ≤ 1 close/min
  per pair. Memory: 500 × 8 B = 4 KB per `(symbol, interval)` ring + ~100 B per calculator →
  1,500 symbols × 3 intervals ≈ 18 MB worst case.

### 4.4 Why closes only

Every supported indicator is close-based (spec: "price-based indicators only"). Storing closes only
makes the ring 6× smaller and removes `series_type` handling. 05 still persists full candles (D7);
the Bank only consumes `Close`. Adding a high/low indicator (atr, stoch) would change `Series` to
store OHLC — a contained change in `series.go` + the new calc.

### 4.5 Daily indicators: "any API indicator"

> **Superseded by L11:** non-local names on `1day` are fetched from the API (Implementation notes).

**Decision (v1): compute locally only for the six; any other name → `400` listing the supported
ones.** Reasons: deterministic, 0 extra credits, the same code for backtest and live, and D12 says
"all daily indicators computed locally".

Alternative (flag for lead): for `interval: "1day"` only, accept any TD indicator name and fetch
`/{name}?symbol=…&interval=1day&outputsize=500&<params>` (1 credit per `(symbol, spec)` per day,
lane 3, cached like time_series). It would need: an unknown-param passthrough, a per-indicator
output-field mapping guessed from the response, and validation by a live call at rule creation
(1 interactive credit, rejects typos). Cost at scale: rules × symbols × distinct specs per day —
e.g. 300 users × 10 symbols × 1 exotic spec ≈ 3k credits/day, fine for the budget but adds a second
data path. Recommendation: do it only if time remains after level 7; it fits as one more
`Def` kind (`Remote`) in the registry, with Deps reporting it so 03 fetches it.

---

## 5. Field paths

`"earnings.earnings.0.surprise_prc"` = `<endpoint>.<path in response>`: TD's `/earnings` response
is `{"meta":…, "earnings":[…]}`, so segment 0 (`earnings`) selects the cached document for
`(symbol, endpoint)` and segments 1… (`earnings.0.surprise_prc`) are walked inside it.

Parse-time validation: ≥ 2 segments, no empty segments, endpoint in `marketdata.FieldEndpoints`
(03 owns the list: `statistics, earnings, income_statement, balance_sheet, cash_flow, profile,
dividends, splits, quote, price_target, recommendations, earnings_estimate, revenue_estimate,
eps_trend, eps_revisions, analyst_ratings/light, …`). Data source added in one place (03).

`Lookup(doc any, path)` (doc decoded once by 03 with `UseNumber` and cached decoded):

| At a segment, current value is | Segment | Result |
|---|---|---|
| object | any string | key lookup (a numeric-looking key is a key here) |
| array | non-negative integer | index (`0` = first = latest report) |
| array | non-integer / out of range | **missing** |
| scalar/null | anything | **missing** |

Leaf: `json.Number` → `ParseFloat`; string → `TrimSpace` + `ParseFloat` (TD returns many numbers as
strings, e.g. `quote`); NaN/Inf, `null`, bool, object, array, non-numeric string → **missing**.
Missing → `ok=false` → the comparison is False (spec; F03 SPY earnings).

Required from 03's `FieldSource` (flagged): a TD error body (`{"status":"error","code":404,…}`) or
an empty list for a symbol is cached as a **document** (so the path is missing → False,
`ready=true`), while a transport error / 429 / 5xx before any successful fetch is `ready=false` →
Unknown. Fields are "current value": backtest uses the same value for every day (spec).

---

## 6. Backtest

`GET /users/{user_id}/rules/{rule_id}/backtest?days=30`

1. `days`: integer 1–400, default 30; else `400 days: must be an integer between 1 and 400`.
   Rule not found (or other user's) → `404`. `!Deps.Backtest` → `400` (§3.5).
2. Per symbol, concurrently (bounded, e.g. 8): `Data.TimeSeries(ctx, Interactive, sym, "1day", 500)`
   (03 serves today's cached copy per D12 → usually 0 credits), and for each `Deps.Endpoints`
   `Data.Endpoint(ctx, Interactive, ep, sym)` (cached ≤ 24 h → usually 0 credits). Request
   context timeout 25 s (the eval script times out at 30 s). A fetch error → `503` with
   `{"error":"daily data for AAPL unavailable: <reason>; retry"}` — never silently "no alerts".
   A symbol TD doesn't know → `400 symbols[i]: …` would be better at create time (01).
3. `ClosedBars(candles, now)`: drop candles that are not closed (below), sort ascending by date.
4. `DailySnapshots(bars, Deps.Indicators)`: one fresh `Bank` per symbol, push every close, after each
   push copy `{Price: close, HasPrice: true, Indicators: copy(out)}` → `[]Bar`. Bars before
   lookback have the key absent → Unknown.
5. `Walk(cond, bars, from = len(bars)−days, fields, sym)`: replay **all** bars from the first one,
   with `prev = bars[i−1]` (nil for i = 0) and in-memory `was` starting False:
   `t := Eval(prev, cur)`; `t==True && !was` → fire (record only if `i ≥ from`); then
   `if t != Unknown { was = (t == True) }`. Alert = `{symbol, triggered_at: bar.Date, values}`.
6. Merge symbols, sort by `(triggered_at, symbol index in rule)`, respond `{"alerts":[…]}`
   (`[]` not `null` when empty).

**Edge semantics.** Replaying from the start of history (not from the window start) means the
backtest answers "what this rule would have sent had it been running" — identical to the live
state machine, and the day before the window naturally provides `prev` for crossings and the
starting `was`. I checked all 16 public daily/fundamentals cases against `public_candles.json`
with three first-day policies (state from the day before / start False / start True) — all pass
under each, so the choice is ours; full replay is the most defensible.

**Trading days** = candles TD returns for that symbol (stocks: US sessions; crypto/forex: every
calendar day). No market calendar in our code.

**Closed candle detection** (as built: per `backtest.Market` — crypto/forex at the next 00:00 UTC, US stocks at 17:00 ET on the candle date, so the daily run sees the same bars; the text below is the original proposal). A daily candle dated D is closed iff
`now ≥ D + 1 day at 00:00 in the exchange's timezone`. TD's `meta.exchange_timezone` is `UTC` for
crypto/forex and `America/New_York` for US stocks. Effects: crypto/forex today's candle (Dec 12) is
excluded until 00:00 UTC; a stock's candle becomes "closed" at midnight New York (≈ 8 h after the
bell, after TD's post-close corrections). On Saturday the stock window ends Friday Dec 11, as in the
public cases. Requires 03 to return `Candle.Start` parsed with `time.ParseInLocation(date,
exchangeTZ)` (flagged). `Date` = `Start.Format("2006-01-02")` in that location.

**Same evaluator (D13).** Backtest calls the same `Condition.Eval` as the engine with the same
`Snapshot` type; only the snapshot source differs (daily bars vs ticks/candle closes).

**Complexity.** Per symbol: B ≤ 500 bars × (Σ calc cost + AST size) ≈ 500 × (I·P + N) — for typical
rules < 1 ms. Memory per request: B snapshots × I values. Credits: ≤ S time_series + S × E
endpoint calls on a cold cache, 0 on a warm one. Latency is dominated by a cold fetch (~0.5 s per
symbol, parallel).

---

## 7. Daily rules live — `app/daily` (ruling L3)

A background worker, not the engine loop. One pass per market after its daily candle closes
(`backtest.Market`: crypto/forex 00:00 UTC; US stocks 17:00 ET = 16:00 close + 1 h grace), plus
`Delay` (5 min). A catch-up pass for every market runs at start (passes are idempotent).

Pass for market *m*: `RuleSource.DailyRules` (rules + binding states) → union `Need` per symbol of
*m* → `backtest.LoadAll` on lane **Background** (time_series 1day ×500, API indicators, endpoints;
03 caches) → for each binding `(prev, cur)` = last two closed bars → `condition.Edge` → one
`Sink.Commit(transitions, alerts)` (one transaction). Fire: `fire_seq+1` travels in both the
transition and the alert (L4 backstop). `triggered_at` = candle date 00:00 UTC. Unknown (missing
fetch, cold indicator) leaves the binding untouched; a symbol whose candles fail is skipped.
Re-running on the same bar is a no-op (state already reflects it). No evaluate-on-create; a
fundamentals refresh alone triggers nothing. A missed day is not replayed: the next pass evaluates
the then-latest two bars.

## 8. Failure / restart, levels, tests

**Restart.** `condition` and `indicator` are stateless across restarts: rules are re-parsed from
their stored JSON (01) at boot; Banks are rebuilt by `Load` from persisted candles (D7) and then
topped up by 03's warm-up/backfill. Backtest is stateless. A rule stored by an older build that no
longer parses is logged with `slog.Error` and skipped (not crash the boot). Determinism: `Key()` and
`CalcKey()` sort params, so persisted snapshots/eval state keyed by them survive restarts.

**Failure.** Panics are impossible by construction in `Eval` (no nil maps: nil `Snapshot` only as
`prev`, handled). Calculators never emit NaN/Inf. Field documents that fail to decode → `ready=false`
(03), never a panic here.

**Levels enabled.** 1 (parse, Kleene, sma/rsi daily, backtest), 2 (price comparisons, crossings,
S03), 4 (stream indicators + warm-up), 6 (fields, F01–F03), 7 (live daily evaluation path), 8
(`earnings` fields; news via a new operand by 04).

**Tests** (`testing` only, table tests, fakes):

- `parse_test.go`: V01–V08 bodies + every row of §3.1's table, asserting the exact `Path` and a
  message substring; round-trip `Deps` (dedup, defaults, Mode, Backtest).
- `eval_test.go`: the plain and crossing truth tables cell by cell; Kleene `all`/`any` over
  {T,F,U}³; `prev == nil`; Missing-beats-Unknown; equality edges (`1.084 → 1.085 → 1.086` fires
  once on the third value).
- `fieldpath_test.go`: index 0/1/out of range, numeric strings, null, object leaf, ETF error body.
- Indicator golden tests: `sma` vs `public_candles.json` (`sma_20`, 1e-6); `rsi` Wilder vs a
  hand-computed 20-bar sequence + the "fit the seed" test against `rsi_14`; ema/macd/bbands/roc vs
  small hand-computed fixtures. Live-API agreement via the `verify-indicators` command (manual).
- `Bank` tests: `Acquire` on a warm series equals a calculator fed from scratch; `Release` drops;
  ring wrap-around beyond 500.
- `backtest` tests: a fake `marketdata.Client` + a test that builds `[]Bar` **directly from
  `public_candles.json`'s `close/rsi_14/sma_20`** (40 bars are too few to warm RSI locally) and runs
  `Walk` for all D01–D13 and F01–F03 cases with a fake `FieldSource` from its `earnings` section;
  `ClosedBars` with a crypto (UTC) and a stock (New York) candle around midnight.

---

## 9. Conflicts with contracts / decisions needing the lead

Round-1 items 1–12 are resolved by L1–L12 or accepted as written. Open after implementation:

1. **`Client.Indicator` params are `map[string]float64`**: string params (`series_type`, `ma_type`)
   cannot be passed to API indicators, so they are rejected with a 400. Widen to `map[string]string`
   if wanted.
2. **API rejection must be recognisable.** Backtest maps `marketdata.ErrNoData` (or any error with
   `StatusCode() int` in 4xx except 429) on an API indicator / time_series to **400** with the API's
   reason; everything else is **503 …; retry**. 03 should return `ErrNoData` (wrapped with TD's
   message) for TD 400/404 on indicator endpoints.
3. **Market classification is duplicated**: `backtest.MarketOf` (slash → crypto/forex UTC, else US
   17:00 ET) vs 03's `marketdata.DetectAssetClass` (16:00 ET). Converge on one once 03 lands;
   17:00 ET is deliberate (post-close corrections), and closed-bar detection and the daily run
   must use the same rule.
4. **`ValidationError` fields are `Field`/`Reason`** (01's spelling) so `app/rule` reuses it as is.
5. **05 asked for `Calculator{Push(Candle); Value()}`**; built API is `Bank` per
   `(symbol, interval)` writing into the snapshot map (§Implementation notes). The engine needs
   only `Bank`.

---

## Implementation notes (as built)

- `condition.Parse(raw) (Condition, Deps, error)`; `Condition.Eval(prev, cur *Snapshot, f, sym) Tri`
  (allocation-free) and `Values(cur, f, sym) map[string]float64`; `condition.Edge(was, t) (fire, next)`
  is the one edge rule. `Deps{Price, Indicators, Fields, Endpoints, Intervals, Mode}` with
  `Daily()`, `Kind()`, `Backtestable()`, `Remote()`. `condition.JSONSchema()` for OpenAPI.
  `condition.FieldEndpoints` is the endpoint allowlist; `SplitField`, `DecodeDoc`, `Lookup` serve 03.
- Indicator keys/labels: `rsi(time_period=14)@1day`, `macd(fast_period=12,signal_period=9,slow_period=26)@5min.macd_signal`.
- `indicator.Calculator.Push(close) ([]float64, bool)` — self-contained (windowed calcs keep a P-ring
  and recompute O(P)). `Bank`: `NewBank()`, `Acquire(spec, out) error`, `Release(spec, out)`,
  `Push(close, out)`, `Load(closes, out)`, `Len()`.
- L11: on `1day`, any name matching `^[a-z][a-z0-9_]{0,39}$` that is not local is an API indicator;
  numeric params pass through untouched; `output` picks a response field (default: the only one, or
  the one named like the indicator, else 400 listing outputs at backtest time). Stream intervals
  accept only the six.
- Verified: `sma_20` matches `public_candles.json` (≤5e-6 rel, API rounding); Wilder `rsi_14`
  reproduces the API to 0.01 points once pre-file state is fitted. Offline harness: all 16 public
  daily+fundamentals cases pass through the real backtest path and on API values.

## Wiring

```go
// backtest
bt := backtest.NewService(backtest.RuleGetterFunc(func(ctx context.Context, uid, rid string) (backtest.Rule, error) {
    r, err := ruleRepo.Get(ctx, uid, rid)            // map rule.ErrNotFound → backtest.ErrRuleNotFound
    return backtest.Rule{Symbols: r.Symbols, Cond: r.Parsed, Deps: r.Deps}, err
}), mdClient, time.Now, logger)
backtest.RegisterRoutes(router, bt)                  // GET /users/:user_id/rules/:rule_id/backtest

// daily scheduler (one goroutine)
w := daily.New(daily.Config{Rules: dailySource /* store: daily rules + rule_state(was_true, fire_seq) */,
    Sink: dailySink /* store: one WriteOp with transitions + alerts, FlushNow, wait Done */,
    Data: mdClient, Log: logger})
go w.Run(ctx)

// engine: one indicator.Bank per (symbol, interval); rule service: condition.Parse,
// reject Deps.Daily() on EVAL: symbols; OpenAPI: condition.JSONSchema().
```
