# 01 — Persistence, rule registration, alerts

Packages: `internal/store`, `app/rule`, `app/alert` (+ proposed `internal/httpx`, see Conflicts).
Binding inputs: `docs/task.md`, `evals/`, `00-contracts.md` (D1–D13).

> **Implemented (round 1).** Lead rulings L1, L4–L7, L9, L10 changed this design; section 0 lists the
> deltas and wins over the sections below where they differ. Wiring is at the end (section 14).

## 0. Deltas after the lead's rulings (as built)

- **L1 / no `app/condition` import yet.** `app/rule` declares consumer-side interfaces:
  `Validator.Validate(raw, symbols) (RuleMeta, error)` (any error → 400, `err.Error()` verbatim, so
  `condition.ValidationError` flows through unchanged) and `Engine{AddRule(ctx, Rule); RemoveRule(ctx, id)}`.
  Client-fixable engine rejections are `rule.Reject(reason)` (`*rule.RejectedError`) → 400; any other
  `AddRule` error → 500. On any `AddRule` error the service calls `RemoveRule` and deletes the row.
  `rule.Rule` holds the raw condition and `Kind` (from `RuleMeta`); there is no `Parsed`/`Deps` field —
  consumers parse the JSON themselves. The service calls `AddRule` for every kind; the engine adapter
  ignores kinds it does not host (daily rules belong to `app/daily`, L3).
- **L4.** `rule_state` gained `fire_seq`; the backstop is `UNIQUE(alerts.rule_id, symbol, fire_seq)`.
  The **writer** assigns it: each `store.Alert` bumps `rule_state.fire_seq` (upsert, `RETURNING`) in the
  same tx and the alert takes the new value. Callers never set it. Exactly-once still rests on
  `was_true` committing with the alert (D3); `(rule_id, symbol, triggered_at)` is not unique.
- **L5.** New table `news_seen(rule_id, symbol, item_id)` PK. `store.Alert.NewsItemID`, when set, makes
  the writer `INSERT OR IGNORE` into `news_seen` in the same tx and **drop the alert if the item was
  already seen**. `WriteOp.NewsSeen` marks items without alerting (baseline). `DeleteRules` also
  clears `news_seen`. `Store.ScanNewsSeen` loads the set at boot.
- **L6.** As designed: retry after 50 ms / 200 ms / 1 s, then every `Done` gets the error and
  `OnFatal` (default `os.Exit(1)`). No in-process rollback.
- **L7.** `store.Alert` has no `DetectedAt`: the writer stamps one `detected_at` per transaction just
  before applying it, forced strictly increasing across commits, so a `since=` poller cannot miss a
  committed row. Section 7's "set by 05" paragraph is superseded.
- **L9/L10.** One FIFO writer, no FKs, create DB→engine, delete engine→DB, `DELETE` → `200
  {"rule_id","deleted":true}` — as designed.
- **`app/alert`** has a thin `service.go` (limit default/cap) to keep the controller/service/repository
  layout. `alert_id` is `"a_<alert_seq>"`, assigned by the DB (the engine does not mint alert ids).
- **`internal/httpx`** also provides `NewRouter(log)` (gin.New + Recovery + RequestLog + JSON 404/405)
  and `DecodeJSON(c, dst, hint)` (unknown fields rejected, actionable 400 reasons) for every controller.
- **OpenAPI** is hand-written for all routes; `components.schemas.Condition` is a placeholder marked
  `x-placeholder`, replaced at startup by `httpx.OpenAPI(conditionSchema)`. A generated schema may
  refer to its own `$defs` as `#/components/schemas/Condition/$defs/...`.
- **Daily candles** stored in `candles` should use `Start` = 00:00 UTC of the date (times are stored
  as UTC nanos; the exchange zone is not kept).

---

## 1. Responsibilities

**Owns**

- The SQLite file: open, pragmas, migrations, schema.
- The **single writer goroutine** (D2): group commit, `FlushNow`, `Done`, batch caps, failure policy.
- The **exactly-once storage guarantee** (D3): an alert and its `was_true` flip commit atomically; a
  unique key is the backstop.
- Boot loaders for everything persisted (rules, rule state, candle rings, `EVAL:` symbol state, API cache).
- Rule HTTP API: `POST/GET/DELETE /users/{user_id}/rules[...]`, request validation (shape, symbols),
  calling `condition.Parse` (02) and `Engine.AddRule/RemoveRule` (05) in the right order.
- Alert HTTP API: `GET /users/{user_id}/alerts?since=`.
- Bearer-token middleware for `/eval/*`, the shared JSON error format, the shared time format, and
  serving the OpenAPI document.

**Does not own**

- Condition grammar, operand/operator/indicator registries, evaluation, backtest (02).
- Twelve Data REST/WS, credits, what goes into the API cache and when (03).
- News/earnings semantics (04).
- The engine loop: edge detection, candle building, deciding *what* to write and *when* (05). The
  engine builds `WriteOp`s; this module guarantees how they hit disk.
- `POST /eval/ticks` handler logic (05). I provide only the auth middleware in front of it.

---

## 2. Package layout and public API

```
internal/store/
  store.go          Open(path) (*Store, error); Store{Read *sql.DB}; Close()
  migrate.go        embed migrations/*.sql, PRAGMA user_version
  migrations/0001_init.sql
  rows.go           WriteOp and row types (primitive fields only; imports nothing from app/)
  writer.go         Writer: Submit, run loop, group commit, failure policy
  apply.go          SQL that applies one WriteOp inside a tx
  load.go           boot loaders: LoadRuleStates, ScanCandles, LoadEvalStates, ScanCache
  *_test.go
app/rule/
  model.go          Rule, ValidationError
  controller.go     gin handlers, request/response DTOs
  service.go        Create / List / Delete orchestration (parse -> DB -> engine)
  repository.go     reads via Store.Read, writes via Writer.Submit; LoadAll for boot
  *_test.go
app/alert/
  controller.go     GET /users/{id}/alerts
  repository.go     Since(ctx, userID, since, ruleID, limit)
  *_test.go
internal/httpx/     (proposed, see Conflicts)
  errors.go         WriteError(c, status, msg); NoRoute/NoMethod/Recovery returning JSON
  auth.go           BearerAuth(token string) gin.HandlerFunc
  time.go           FormatTime(t) string; ParseSince(s) (time.Time, error)
  openapi.go        //go:embed openapi.json; handler GET /openapi.json
  openapi.json
```

### `internal/store` public API

```go
// Store holds two handles on the same file: a 1-connection write handle owned by Writer,
// and a read pool (WAL lets readers run concurrently with the writer).
type Store struct {
    Read   *sql.DB // MaxOpenConns 8, PRAGMA query_only=1
    Writer *Writer
}
func Open(ctx context.Context, path string, opts WriterOptions) (*Store, error) // migrates, starts writer
func (s *Store) Close() error // stops accepting ops, drains and commits, closes handles

type WriterOptions struct {
    Linger    time.Duration // default 5ms: max wait after the first op of a batch
    MaxOps    int           // default 512 ops per tx
    MaxRows   int           // default 20_000 rows per tx
    QueueSize int           // default 4096 ops in the channel
    OnFatal   func(error)   // default: slog.Error + os.Exit(1); tests override
}

// Submit enqueues op. Blocks while the queue is full (never drops). Returns ctx.Err() only if
// ctx ends before the op is enqueued; once enqueued, op.Done (if set) always receives exactly once.
func (w *Writer) Submit(ctx context.Context, op WriteOp) error
// SubmitWait = Submit with FlushNow=true and a fresh Done, then waits for Done. No timeout on the
// wait: Done is guaranteed (commit, or error just before OnFatal).
func (w *Writer) SubmitWait(ctx context.Context, op WriteOp) error

// WriteOp is applied atomically: never split across transactions. Ops apply in Submit order.
type WriteOp struct {
    Rules       []RuleRow         // insert (extension, see Conflicts)
    DeleteRules []string          // delete rule + its rule_state rows (extension)
    Transitions []StateTransition
    Alerts      []Alert
    Candles     []CandleRow
    EvalState   []EvalSymbolState
    Cache       []CacheRow        // extension, offered to 03
    FlushNow    bool
    Done        chan error        // buffered(1), may be nil
}

type RuleRow struct {
    RuleID, UserID, Name, Kind string
    Symbols   []string
    Condition json.RawMessage // compacted, as submitted
    CreatedAt time.Time
}
type StateTransition struct { RuleID, Symbol string; WasTrue bool; At time.Time }
type Alert struct {
    RuleID, UserID, Symbol string
    TriggeredAt, DetectedAt time.Time
    Values json.RawMessage
}
type CandleRow struct { Symbol, Interval string; Start time.Time; Open, High, Low, Close, Volume float64 }
type EvalSymbolState struct {
    Symbol      string
    LastTickAt  time.Time
    LastPrice   float64
    OpenCandles json.RawMessage // {"1min":{candle},"5min":{...}} — encoding owned by 05
}
type CacheRow struct { Endpoint, Symbol, Params string; FetchedAt time.Time; Body []byte }

// Boot loaders (read handle, streaming where large).
func (s *Store) LoadRuleStates(ctx context.Context) (map[RuleSymbol]bool, error) // only was_true=1 rows
func (s *Store) ScanCandles(ctx context.Context, fn func(CandleRow) error) error // ordered by symbol, interval, start
func (s *Store) LoadEvalStates(ctx context.Context) ([]EvalSymbolState, error)
func (s *Store) ScanCache(ctx context.Context, fn func(CacheRow) error) error
type RuleSymbol struct{ RuleID, Symbol string }
```

`store` row types use primitives/`time.Time`/`json.RawMessage` only, so `store` imports nothing from
`app/` and every `app/*` package may import `store` without cycles. Domain packages convert.

### `app/rule` public API

```go
type Rule struct {
    ID, UserID, Name string
    Symbols   []string
    Condition json.RawMessage     // canonical text echoed by GET
    Parsed    condition.Condition // from condition.Parse; engine does not re-parse
    Deps      condition.Deps
    CreatedAt time.Time
}

// ValidationError is the one error type that maps to 400. Engine returns it for client-fixable
// rejections (e.g. WS cap, D11). Field is a JSON path into the request ("symbols[2]", "condition.all[0].left").
type ValidationError struct{ Field, Reason string }
func (e *ValidationError) Error() string // "symbols[2]: ..." or just Reason when Field == ""

type Engine interface { // consumer-side; app/engine implements it
    AddRule(ctx context.Context, r Rule) error
    RemoveRule(ctx context.Context, ruleID string) error
}

func NewService(repo *Repository, eng Engine, parse ParseFunc) *Service
type ParseFunc func(json.RawMessage) (condition.Condition, condition.Deps, error) // = condition.Parse
func (s *Service) Create(ctx context.Context, userID string, req CreateRequest) (Rule, error)
func (s *Service) List(ctx context.Context, userID string) ([]Rule, error)
func (s *Service) Delete(ctx context.Context, userID, ruleID string) error // ErrNotFound
func (r *Repository) LoadAll(ctx context.Context) ([]Rule, []error, error) // boot; per-rule parse errors returned, not fatal
func RegisterRoutes(g *gin.RouterGroup, s *Service)
```

### `app/alert` public API

```go
func NewRepository(read *sql.DB) *Repository
func (r *Repository) Since(ctx context.Context, userID string, since time.Time, ruleID string, limit int) ([]Alert, error)
func RegisterRoutes(g *gin.RouterGroup, r *Repository)
```

No `alert/service.go`: there is no logic between the controller and the query. Alerts are *written* only
by the engine through `store.WriteOp.Alerts`.

---

## 3. SQLite

### Driver: `modernc.org/sqlite` (pure Go)

| | modernc (chosen) | mattn/go-sqlite3 (cgo) |
|---|---|---|
| Build/deploy | `CGO_ENABLED=0`, static binary, scratch/distroless image, trivial cross-compile | needs a C toolchain in the build image; glibc/musl linking issues |
| `-race` | works; the transpiled SQLite is instrumented so race tests on big data are slow → big seeds behind `testing.Short()` | C code not instrumented, faster under race, but `-race` + cgo needs the toolchain everywhere |
| Speed | ~1.5–2× slower on writes | faster |

Our write volume is edges + candle closes, not ticks: well under 10k rows/s at peak. Speed does not
matter; deployment simplicity does. Driver name `"sqlite"`.

DSN (pragmas applied to **every** connection, since `synchronous` and `busy_timeout` are per-connection):

```
file:<path>?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)
           &_pragma=foreign_keys(OFF)&_txlock=immediate
```

Writer handle: `SetMaxOpenConns(1)`, all tx `BEGIN IMMEDIATE`. Read handle: `MaxOpenConns(8)` plus
`_pragma=query_only(1)`. WAL + `synchronous=NORMAL` survives `kill -9` (D2); only OS crash/power loss can lose
the last commits. Default WAL autocheckpoint (1000 pages) is fine.

No foreign keys: ordering (section 5) guarantees integrity, and an FK violation inside a group-commit batch
would abort unrelated ops.

### Migrations

`internal/store/migrations/NNNN_name.sql`, embedded with `embed.FS`. At `Open`, read `PRAGMA user_version`;
apply each file with a higher number in its own tx, ending with `PRAGMA user_version = N`. Forward-only, no
down migrations. Stdlib only.

### Schema (`0001_init.sql`)

Times are `INTEGER` unix **nanoseconds** UTC (exact for ms tick timestamps, cheap comparisons, sortable).

```sql
-- Users are implicit: any {user_id} in a path is a user. No users table; nothing to join.
CREATE TABLE rules (
  rule_id     TEXT PRIMARY KEY,
  user_id     TEXT NOT NULL,
  name        TEXT NOT NULL,
  kind        TEXT NOT NULL,          -- "stream" | "daily" (from 02's Deps; informational)
  symbols     TEXT NOT NULL,          -- JSON array of strings
  condition   TEXT NOT NULL,          -- JSON as submitted (compacted)
  created_at  INTEGER NOT NULL
);
CREATE INDEX rules_by_user ON rules(user_id, created_at, rule_id);

-- D3 state. One row per (rule, symbol) that has ever had a known value.
CREATE TABLE rule_state (
  rule_id     TEXT NOT NULL,
  symbol      TEXT NOT NULL,
  was_true    INTEGER NOT NULL,       -- 0/1
  updated_at  INTEGER NOT NULL,       -- tick/candle time of the transition
  PRIMARY KEY (rule_id, symbol)
) WITHOUT ROWID;

CREATE TABLE alerts (
  alert_seq    INTEGER PRIMARY KEY AUTOINCREMENT, -- alert_id = "a_" || alert_seq; never reused
  user_id      TEXT NOT NULL,
  rule_id      TEXT NOT NULL,
  symbol       TEXT NOT NULL,
  triggered_at INTEGER NOT NULL,
  detected_at  INTEGER NOT NULL,
  "values"     TEXT NOT NULL          -- JSON
);
CREATE UNIQUE INDEX alerts_once     ON alerts(rule_id, symbol, fire_seq); -- L4 backstop (see section 0)
CREATE INDEX        alerts_by_user  ON alerts(user_id, detected_at, alert_seq);  -- ?since=, oldest first

-- Closed candle ring per (symbol, interval), 500..550 rows each (D6/D7).
CREATE TABLE candles (
  symbol   TEXT NOT NULL,
  interval TEXT NOT NULL,
  start    INTEGER NOT NULL,
  open REAL NOT NULL, high REAL NOT NULL, low REAL NOT NULL, close REAL NOT NULL, volume REAL NOT NULL,
  PRIMARY KEY (symbol, interval, start)
) WITHOUT ROWID;

-- EVAL: symbols only (D5: their snapshot survives restart; live symbols' does not).
CREATE TABLE eval_symbol_state (
  symbol        TEXT PRIMARY KEY,
  last_tick_at  INTEGER NOT NULL,
  last_price    REAL NOT NULL,
  open_candles  TEXT NOT NULL         -- JSON {interval: candle}, encoding owned by 05
) WITHOUT ROWID;

-- Offered to 03 (their call): persisted REST responses so restart costs 0 credits (D12).
CREATE TABLE api_cache (
  endpoint   TEXT NOT NULL,           -- "time_series:1day", "statistics", "earnings", "news", ...
  symbol     TEXT NOT NULL,
  params     TEXT NOT NULL DEFAULT '',-- canonical query string, '' if none
  fetched_at INTEGER NOT NULL,
  body       BLOB NOT NULL,           -- raw JSON response
  PRIMARY KEY (endpoint, symbol, params)
) WITHOUT ROWID;
```

**Why `eval_symbol_state` has no `prev_snapshot` column.** For an `EVAL:` symbol the snapshot after the
last tick is fully determined by: indicator values = replay of persisted closed candles (indicators use
closed candles only), and price = `last_price`. Closed candles and `eval_symbol_state` are written in the
**same `WriteOp`** as the tick's transitions/alerts, so after a restart the replayed snapshot equals the
pre-crash `prev`. Persisting it separately would be a second source of truth. (05 must confirm; see
Conflicts.)

**Candle ring trimming.** Count-based, not time-based (weekends and quiet `EVAL:` symbols would otherwise
lose history). The writer keeps an in-memory insert counter per `(symbol, interval)`; every 50th insert for
a key it runs, in the same tx:

```sql
DELETE FROM candles WHERE symbol=?1 AND interval=?2 AND start <
  (SELECT start FROM candles WHERE symbol=?1 AND interval=?2 ORDER BY start DESC LIMIT 1 OFFSET 499);
```

(NULL subquery when < 500 rows → deletes nothing.) Ring size stays in [500, 550). Index-only, O(log n).
Candle insert is `INSERT OR REPLACE` (warm-up rows and live closes may overlap). Candles of `(symbol,
interval)` keys no longer referenced by any rule are deleted by a boot-time background `WriteOp` after the
engine reports its referenced keys (one `DELETE ... WHERE (symbol, interval) NOT IN (...)` via a temp
table); cheap and keeps boot reads bounded.

**Sizes.** Worst case 1,500 WS symbols × 3 intervals × 550 ≈ 2.5M candle rows ≈ 150 MB. Alerts ~300 B/row,
100k/day ≈ 30 MB/day; no retention job (not needed for the event).

---

## 4. Writer goroutine

```
             Submit (blocks if full)            one goroutine
engine loop ─┐                                ┌────────────────────────────────────────┐
rule service ┼──► chan WriteOp (cap 4096) ──► │ wait for 1st op                        │
03 cache     ┘                                │ collect more until:                    │
                                              │   Linger (5ms) since 1st op, or        │
                                              │   an op with FlushNow (then drain the  │
                                              │   queue non-blocking and stop), or     │
                                              │   MaxOps / MaxRows reached             │
                                              │ BEGIN IMMEDIATE; apply ops in order;   │
                                              │ COMMIT; Done<-nil for each op          │
                                              └────────────────────────────────────────┘
```

- **Group commit.** Live edges and candle closes share one fsync per ≤5 ms. At a 1min boundary the
  engine emits one `WriteOp` with ~4,500 candles + trims; that is one tx of a few tens of ms.
- **FlushNow.** The writer commits as soon as it sees it, after draining whatever is *already* queued
  (non-blocking), so the flush also covers earlier live ops. `/eval/ticks` and rule CRUD use it; latency
  ≈ one commit (~1–3 ms on SSD).
- **Done.** Buffered(1), receives exactly once: `nil` after the op's tx commits, or the error just before
  `OnFatal`. Callers wait **without** a timeout (a timeout would leave the client unsure whether the op
  applied, and for `/eval/ticks` a resend would then hit 400 out-of-order).
- **Caps.** Checked *before* adding the next op; a `WriteOp` is never split across transactions (D3
  depends on it). A single op larger than `MaxRows` goes alone in its own tx.
- **Statements.** Prepared once per tx (`tx.PrepareContext`) per statement kind, reused for all rows.
- **Ordering.** One channel, one consumer → ops commit in `Submit` order. Section 5 relies on this.

### Backpressure

The writer **never drops** a `WriteOp`: dropping one is a lost alert or a broken D3 pair. When the queue is
full, `Submit` blocks. The main producer is the engine loop, so a stalled disk stalls the engine loop, which
stops reading its input channel. What happens to live ticks then is 03/05's policy at *their* channel; my
recommendation: the WS reader never blocks on the socket, it **conflates** to the latest tick per symbol
while the engine input is full (log a counter). `/eval/ticks` requests simply wait. In practice the queue
does not fill: we write edges and closes, not ticks; 4,096 ops of headroom at ≤5 ms commits is seconds of
disk stall. `Submit` logs `slog.Warn` if it blocked > 100 ms.

### Commit failure ("memory is already ahead of disk")

The engine mutated memory (`was_true`, candles, last tick) before the commit. There is no reliable in-process
undo, so the writer is **crash-only**:

1. Roll back, retry the same batch 3 times (50 ms, 200 ms, 1 s) — covers transient `SQLITE_BUSY`
   (someone holding the file with the CLI) and IO hiccups.
2. Still failing: send the error to every `Done` in the batch, then call `OnFatal` → `slog.Error` +
   `os.Exit(1)`. The supervisor restarts the process; boot reloads the last committed state, which is
   consistent by construction (D3 pairs are atomic).

Consequence: alerts in the failed batch were never visible (never committed), `was_true` on disk is still
false, so if the condition is still true on the next tick the alert is produced then — still exactly one.
Unique/upsert conflicts cannot fail a batch (`INSERT OR IGNORE`, upserts), so the only failures are IO/disk
full, where restarting is the honest answer. Requires `Restart=always` (systemd) or a Docker restart policy,
which level 3 needs anyway.

Graceful shutdown (SIGTERM): `Store.Close` stops intake, drains, commits, closes. `kill -9` needs nothing.

---

## 5. Exactly-once (D3) in detail

Apply order inside one tx for one `WriteOp`:

```sql
-- Transitions (false->true and true->false); D4: Unknown produces no transition
INSERT INTO rule_state(rule_id, symbol, was_true, updated_at) VALUES (?,?,?,?)
  ON CONFLICT(rule_id, symbol) DO UPDATE SET was_true=excluded.was_true, updated_at=excluded.updated_at;
-- Alerts
INSERT OR IGNORE INTO alerts(user_id, rule_id, symbol, triggered_at, detected_at, "values") VALUES (...);
```

The engine puts a fire's `Alert` and its `StateTransition{WasTrue:true}` in the **same `WriteOp`**; the
writer never splits an op → they commit together or not at all.

| Crash point | On disk after restart | Next evaluation | Alerts total |
|---|---|---|---|
| before commit | no alert, `was_true` false/absent | if still true → fires (new tick's `triggered_at`) | 1 |
| after commit | alert + `was_true=1` | true → no edge; must go false first | 1 |
| live symbol after restart | — | D5: `prev` Unknown until a fresh tick, so `crosses_*` is Unknown → no change | 1 |

Backstop `UNIQUE(rule_id, symbol, triggered_at)` + `OR IGNORE` covers anything that replays the same
trigger (e.g. a gap backfill re-closing a candle that already fired, or a news item seen twice by 04).
The state upsert in the same op still applies.

Boot loads `rule_state WHERE was_true=1` into the engine; absent = false.

### Ordering invariant for rule lifecycle

> **The rule row exists on disk during a superset of the time the engine has the rule in memory.**
> Create: DB commit → `engine.AddRule`. Delete: `engine.RemoveRule` → DB commit.

Requirement on 05 (Conflicts #2): the engine `Submit`s each loop iteration's `WriteOp` **synchronously
inside that iteration**, and `RemoveRule` acknowledges only after the loop has processed the removal.

**Delete racing an in-flight alert.** Tick T fires rule R; the engine enqueues op A (alert + `was_true=1`).
Concurrently `DELETE R`:

1. Service calls `engine.RemoveRule(R)`. The loop handles it after T's iteration, which has already
   enqueued A. From now on no op mentions R.
2. Service submits op D = `DeleteRules: [R]` with FlushNow. FIFO ⇒ D commits after A.
3. D runs `DELETE FROM rules WHERE rule_id=?; DELETE FROM rule_state WHERE rule_id=?`.

Result: the alert (a true firing that happened before the delete) is kept and visible in `/alerts`; no
orphan `rule_state` row survives; the rule cannot fire again. Alerts of deleted rules are retained as user
history.

If the order were reversed (DB first), A could commit after D and resurrect a `rule_state` row for a dead
rule — that is why delete is engine-first. Symmetrically, create is DB-first so an alert can never commit
before its rule row.

---

## 6. Rule API

### `POST /users/{user_id}/rules`

Request:

```json
{"name": "EUR/USD above 1.085", "symbols": ["EUR/USD"], "condition": { ... }}
```

Service flow:

1. **Decode** with `MaxBytesReader(1 MiB)` and `DisallowUnknownFields`. Errors → 400.
2. **Validate shape** (mine):
   - `user_id`: 1–128 bytes, no `/` (gin guarantees), else 400.
   - `name`: optional, ≤ 200 chars; empty → `"<first symbol> rule"`.
   - `symbols`: required, 1–5,000 strings, each trimmed, non-empty, ≤ 64 chars; duplicates removed
     preserving order. No case folding (alerts echo the symbol exactly as the rule has it). Non-`EVAL:`
     symbols containing lowercase letters → 400 (`"BTC/USD"` would never match `"btc/usd"` from WS).
   - `condition`: required.
3. **Parse** with `condition.Parse(raw)` (02). Its error is a `*rule.ValidationError` or wraps one; field
   paths are prefixed with `condition`.
4. **Cross-check** with `Deps` (needs 02's Deps API, Conflicts #6): `EVAL:` symbol + daily interval or
   `field` → 400 (`EVAL:` symbols have no daily data or fundamentals).
5. **ID**: `"r_" + base32(lowercase, no padding)(crypto/rand 10 bytes)` → 16 chars, 80 bits; collision
   ignored (PK would fail the op → crash-only; probability negligible).
6. **Persist**: `SubmitWait(WriteOp{Rules: [row]})` (FlushNow).
7. **Activate**: `engine.AddRule(ctx, rule)`.
   - `*rule.ValidationError` (e.g. WS cap 1,500, D11): **compensate** with
     `SubmitWait(WriteOp{DeleteRules: [id]})`, return 400 with the engine's reason. The rule was never
     in the engine, so no alert can reference it.
   - other error / ctx canceled: compensate the same way, return 500/503.
8. **Respond** `201` with the full rule (`rule_id` first; extra fields are allowed by the evals):

```json
{"rule_id": "r_k3j9x2m4p8q7w1za", "name": "...", "symbols": ["EUR/USD"], "kind": "stream",
 "condition": {...}, "created_at": "2026-12-12T15:00:00.123Z"}
```

Crash between 6 and 8: the client got no 201; on boot the rule is loaded and added. If the engine rejects
it at boot (only possible if caps changed), it is logged at ERROR and left inactive in the DB; I do not
delete user data at boot. Between 6 and 7 a concurrent `GET /rules` can see a rule that is about to be
rejected; acceptable.

Concurrent creates racing for the last WS slot are serialized by the engine loop; the loser gets 400.

### `GET /users/{user_id}/rules`

Reads from the DB (not the engine), so it works the instant the HTTP server is up after a restart.
`SELECT ... WHERE user_id=? ORDER BY created_at, rule_id`. Unknown user → `{"rules": []}` (never `null`).

```json
{"rules": [{"rule_id": "r_...", "name": "...", "symbols": ["EVAL:A"], "kind": "stream",
            "condition": {...}, "created_at": "2026-12-12T15:00:00.123Z"}]}
```

`condition` is the submitted JSON (compacted), so an agent can round-trip it.

### `DELETE /users/{user_id}/rules/{rule_id}`

1. `SELECT user_id FROM rules WHERE rule_id=?` (read handle). Missing **or owned by another user** →
   `404 {"error": "rule r_... not found for user u1"}` (same answer, no existence leak).
2. `engine.RemoveRule(ctx, id)` (idempotent in the engine: unknown id → nil).
3. `SubmitWait(WriteOp{DeleteRules: [id]})`.
4. `200 {"rule_id": "r_...", "deleted": true}` (JSON for consistency; evals accept any 2xx).

Double delete racing: both pass step 1, both remove (idempotent), second delete affects 0 rows; both 200.
A later delete → 404.

### User isolation

Every query has `user_id = ?` from the path; alerts carry a denormalized `user_id` (set by the engine from
the in-memory rule) so the alerts query never joins `rules` (and works for deleted rules). Rule ids are
global but every by-id operation checks ownership.

### 400 format

Always `{"error": "<field path>: <what is wrong>; <how to fix>"}`, one error (the first), sentence-case,
no stack traces. Examples:

| Case | `error` |
|---|---|
| broken JSON | `invalid JSON at byte 9: unexpected end of input; send a JSON object {"name","symbols","condition"}` |
| unknown field | `unknown field "conditon"; allowed fields: name, symbols, condition` |
| empty symbols | `symbols: must contain at least one symbol, e.g. ["EUR/USD"]` |
| lowercase | `symbols[0]: "btc/usd" must be uppercase, e.g. "BTC/USD"` |
| bad interval (02) | `condition.all[1].left.indicator.interval: unsupported interval "13min"; use one of 1min, 5min, 1h, 1day` |
| unknown op (02) | `condition.op: unknown operator "between"; use one of gt, gte, lt, lte, crosses_above, crosses_below` |
| missing side (02) | `condition.right: missing; a comparison needs left, op and right` |
| WS cap (05) | `symbols: subscribing 3 new stream symbols would exceed the 1500-symbol stream limit (1499 in use); use fewer symbols or delete rules` |
| EVAL + daily | `symbols[0]: EVAL: symbols only support stream intervals (1min, 5min, 1h) and price` |

401: `{"error": "missing or invalid bearer token"}`. 404/405/500 from gin's NoRoute/NoMethod/Recovery go
through the same `httpx.WriteError`.

---

## 7. Alert API

`GET /users/{user_id}/alerts?since=<time>[&rule_id=<id>][&limit=<n>]`

```sql
SELECT alert_seq, rule_id, symbol, triggered_at, detected_at, "values"
FROM alerts WHERE user_id=? AND detected_at >= ? [AND rule_id=?]
ORDER BY detected_at, alert_seq LIMIT ?;
```

Served by `alerts_by_user`. Response exactly per README:

```json
{"alerts": [
  {"alert_id": "a_1042", "rule_id": "r_k3j9x2m4p8q7w1za", "symbol": "EVAL:A",
   "triggered_at": "2026-12-12T15:00:00.480Z", "detected_at": "2026-12-12T15:04:10.012Z",
   "values": {"price": 1.0852}}
]}
```

- `since`: RFC 3339 (with or without fraction/offset) or unix seconds / milliseconds (> 1e11 ⇒ ms), same
  heuristic as the eval script. A space in the value is turned back into `+` (an unescaped `+00:00`
  arrives as a space). Missing → from the beginning. Invalid → 400 with an example.
- **Inclusive** (`>=`), oldest first.
- `limit`: default 1,000, max 10,000 (memory bound). To page: pass the last `detected_at` as `since` and
  skip already-seen `alert_id`s.
- `rule_id`: optional filter, for the UI's per-rule history.
- Unknown user → `{"alerts": []}`.
- Times: `httpx.FormatTime` → UTC, `2006-01-02T15:04:05.000Z` (always 3 fraction digits, as in the README
  examples); full nanoseconds only if the stored time has sub-ms precision.

**`detected_at` semantics.** *(Superseded by L7: the writer stamps it just before commit; see section 0.)* Wall-clock time (`time.Now()` in the engine loop) at the moment the engine
evaluated the tick/candle and saw the edge — set by 05 when building the `store.Alert`. Not commit time,
not tick time. Consequences: for live ticks `detected_at − triggered_at` is the detection latency the
graders measure; for `/eval/ticks` with past timestamps `detected_at` is "now", which is what makes
`?since=<time before the POST>` find them. The alert becomes readable ≤ one group commit (~5 ms) after
`detected_at`; `/eval/ticks` returns only after its commit, so the eval script never sees the gap.

---

## 8. Restart: pieces I own

Order in the `serve` command (05 orchestrates the engine side):

| Step | What | Budget (5,000 rules, 2.5M candles, SSD) |
|---|---|---|
| 1 | `store.Open`: WAL recovery (automatic), pragmas, migrations | < 100 ms |
| 2 | start writer | ~0 |
| 3 | **start HTTP listener** — `GET /rules`, `GET /alerts` work from the DB now; engine-backed calls block until the engine is ready (Conflicts #7) | ~0 |
| 4 | `rule.Repository.LoadAll`: all rules + `condition.Parse` each; a rule that no longer parses is logged and skipped (kept in DB) | ~50 ms |
| 5 | `LoadRuleStates` (`was_true=1` rows only) | ~10 ms |
| 6 | `LoadEvalStates` | ~1 ms |
| 7 | `ScanCandles` streamed in PK order into 05's replay callback (no full materialization) | ~1.5–2.5 s read (modernc ≈ 1–2M rows/s) + replay cost (02/05) |
| 8 | `ScanCache` for 03 (if they take the table) | < 1 s |
| 9 | engine starts its loop, 03 resubscribes WS in batches; background candle-key cleanup op | — |

Target: store-side ≤ 3 s, leaving > 25 s of the 30 s budget for WS reconnect and gap backfill. Steps 4–8 are
read-only on the read pool and could run in parallel; not needed at these numbers.

---

## 9. Auth middleware for `/eval/*`

```go
func BearerAuth(token string) gin.HandlerFunc
```

- Token from config: flag `--eval-token` / env `EVAL_TOKEN` (cobra/viper-free: `os.Getenv` default for the
  flag).
- Header must be exactly `Authorization: Bearer <token>`; compare with `subtle.ConstantTimeCompare`.
- Missing/wrong → `401 {"error": "missing or invalid bearer token"}` + `WWW-Authenticate: Bearer`.
- Token unset at boot → fail closed: every `/eval/*` request gets 401, boot logs `slog.Warn`.
- Mounted only on the `/eval` group, before 05's handler. Other routes are open (spec has no auth for them).

---

## 10. OpenAPI

- Lives at `internal/httpx/openapi.json` (OpenAPI 3.1, JSON so stdlib can read and patch it), embedded with
  `go:embed`, served at `GET /openapi.json`. Paths, request/response bodies, error shape and examples are
  hand-maintained by whoever adds a route (route owner edits the file in the same change).
- The rule-condition schema is **not** hand-written: at startup `openapi.go` sets
  `components.schemas.Condition` from `condition.JSONSchema()` (02), generated from the operand/operator/
  indicator/interval registries. A new operand or indicator therefore shows up in the API description with
  no edit here — keeps the "add it in one place" rule.
- Test: every route in `router.Routes()` exists in `paths` (method + path), and vice versa; every
  registered operator and interval appears in the served schema.

---

## 11. Complexity

| Operation | Cost |
|---|---|
| alert insert / state upsert | O(log n) each, batched per commit |
| candle insert | O(log n); trim every 50th insert per key, O(log n) |
| `GET /alerts` | O(log n + k), k ≤ limit |
| `GET /rules` | O(log n + k) |
| create / delete rule | 1 read + 1–2 FlushNow commits (~1–3 ms each) + one engine round-trip |
| boot | O(rules + true states + candles), streamed |
| memory (this module) | writer batch ≤ 20k rows; query results ≤ 10k rows; no caches |
| credits | 0 (persistence is what makes restart cost 0 credits) |

---

## 12. Levels enabled and tests

| Level | What this module provides |
|---|---|
| 1, 2 | rule CRUD, validation 400s (V01–V08, C01–C05), alerts API with all fields, isolation (S-ISOLATION) |
| 3 | durable rules, D3 atomic pairs, `EVAL:` state, candle rings, fast boot (R01–R03) |
| 4, 5 | candle rings (no re-warm-up after restart), bounded memory/queries, group commit keeps latency low |
| 7, 8 | `api_cache` (if 03 takes it); unique key dedupes repeated news items / backfills |
| 9 | `kind`, `created_at`, `rule_id` filter on alerts for the UI; OpenAPI for agents |

Tests (`testing` only, table tests, fakes; temp-file DBs via `t.TempDir()`):

- **writer_test**: several ops within Linger land in one tx (count commits through a test hook); FlushNow
  returns after commit and covers earlier ops; op never split across txs at caps; Submit blocks when full
  and unblocks; failing tx (closed handle) → retries → `Done` gets error → `OnFatal` called (overridden).
- **apply_test**: transitions upsert; `INSERT OR IGNORE` dedupe on `(rule_id, symbol, triggered_at)`;
  `DeleteRules` removes rule + state, keeps alerts; ring trim keeps 500..549.
- **crash_test** (real `kill -9`): test re-execs itself as a helper process (`os.Args[0]` + env var) that
  loops submitting alert+state pairs; parent `SIGKILL`s it at a random moment, reopens the DB, asserts
  every alert has `was_true=1` for its pair and vice versa, and `PRAGMA integrity_check` = ok. Repeat 20×.
- **service_test** with a fake engine (records calls, can reject): create order DB→engine; reject →
  row gone and 400 with engine's reason; delete order engine→DB; delete-vs-alert race: fake engine enqueues
  an alert op inside `RemoveRule` before returning, assert alert kept and no `rule_state` row.
- **controller_test** (httptest + gin): V01–V08 bodies with the real `condition.Parse`; every 400 body is
  `{"error": non-empty}`; C01–C05; 404 for another user's rule; 401 cases for `BearerAuth`.
- **alert controller_test**: `since` inclusive, ordering by `(detected_at, seq)`, RFC 3339 / unix s / ms /
  space-for-plus parsing, `[]` not `null`, time format `.000Z`.
- **boot benchmark** (skipped with `-short`, so `-race` CI stays fast): seed 5,000 rules + 2.5M candles,
  assert load < 3 s.
- `go test -race ./...`, `gofmt`, `golangci-lint` clean.

---

## 13. Conflicts with contracts / decisions needing the lead

> Items 1–13 below were resolved by L1–L10 (see section 0). **Open after implementation:**
> (a) 05's sketch builds `store.Alert{AlertID, DetectedAt}` — both fields are gone (DB id, writer stamp).
> (b) The rule service calls `Engine.AddRule` for daily rules too; the engine adapter must skip them.
> (c) L2 checks needing symbols (daily rule on `EVAL:` → 400) belong in the `Validator` adapter, which
>     receives the normalized symbols.
> (d) `go.mod` lists gin and modernc.org/sqlite as `// indirect` until someone runs `go mod tidy`
>     (not run, to avoid racing other builders' imports).

1. **`WriteOp` extended (additive):** `Rules []RuleRow`, `DeleteRules []string`, `Cache []CacheRow`; rule
   CRUD writes go through the single writer too. `store` defines its own primitive row types and imports
   nothing from `app/` (avoids `store`↔`app/rule` cycles); the contract's field names are kept.
2. **Ordering requirements on 05:** the engine must `Submit` each loop iteration's `WriteOp` synchronously
   inside that iteration (no separate batching goroutine); `RemoveRule` acks only after the loop processed
   it and is idempotent; `AddRule(ctx, rule.Rule)` receives `Parsed`+`Deps` and returns
   `*rule.ValidationError` for client-fixable rejections (WS cap). Create = DB→engine, delete = engine→DB.
3. **`EVAL:` state is minimal:** `(last_tick_at, last_price, open_candles JSON)`; the prev snapshot is
   rebuilt from replayed closed candles + `last_price`, relying on closed candles and eval state being in
   the same `WriteOp` as the tick's transitions/alerts. 05 must confirm the snapshot has no other inputs
   for `EVAL:` symbols; otherwise add a `snapshot` JSON column.
4. **Crash-only commit failure:** after 3 retries the writer exits the process; deployment must restart it
   (`Restart=always` / Docker restart policy). Lead to confirm this is acceptable.
5. **New package `internal/httpx`** (JSON error helper, `BearerAuth`, time format/`since` parsing, OpenAPI
   serving), owned by 01, used by all controllers. Not in the ownership table.
6. **Requests to 02:** `Parse` errors as `*rule.ValidationError` (or with a JSON path + fix hint) —
   alternatively 02 defines the error type and I map it; `Deps` must expose `Kind()` (`"stream"|"daily"`)
   and whether it needs daily data/fields (for the `EVAL:` + daily 400); `condition.JSONSchema()` for
   OpenAPI. Note the import direction this implies: `app/condition` must not import `app/rule` if the
   error type lives in `rule` — so better: **02 owns `condition.ValidationError`, and `rule` re-uses it**.
   Lead to pick one home.
7. **HTTP listens before the engine finishes boot;** engine-backed calls (`POST /rules`, `DELETE`,
   `/eval/ticks`) block until the loop runs. 05 to confirm its API queues rather than errors during boot.
8. **Symbols are not case-folded;** non-`EVAL:` symbols must be uppercase (400 otherwise). 03/05 must not
   fold case either, or the alert's `symbol` will differ from the rule's.
9. **`api_cache` table is offered, 03 decides** (and whether daily candles live there as raw
   `time_series:1day` bodies or in `candles` with interval `1day`). If 04 needs a per-news-item seen set,
   the alerts unique key with `triggered_at` = news publish time already dedupes; a separate table is 04's
   call.
10. **Tick backpressure:** the writer never drops and `Submit` blocks the engine loop; 03 should conflate
    live ticks per symbol when the engine input is full rather than block the WS read.
11. **Warm-up candles must be persisted** (03/05 put fetched `/time_series` bars into `WriteOp.Candles`),
    otherwise restart re-spends credits and breaks the 30 s budget at scale.
12. **`detected_at` is set by 05** (engine wall clock at evaluation) and `user_id` is denormalized into
    `store.Alert` by 05 from its in-memory rule.
13. **`DELETE` returns `200 {"rule_id", "deleted": true}`** rather than 204, for JSON consistency (evals
    accept any 2xx). Trivial; lead may veto.

---

## 14. Wiring (for the lead)

```go
st, err := store.Open(ctx, cfg.DBPath, store.WriterOptions{})   // migrates, starts the writer
defer st.Close()

log := slog.Default()
r := httpx.NewRouter(log)                                        // gin.New + recovery + log + JSON 404/405

ruleRepo := rule.NewRepository(st)
ruleSvc := rule.NewService(ruleRepo, engineAdapter, validatorAdapter)
rule.NewController(ruleSvc, log).Register(r)                     // POST/GET /users/:user_id/rules, DELETE .../:rule_id
alert.NewController(alert.NewService(alert.NewRepository(st)), log).Register(r)

doc, err := httpx.OpenAPI(conditionSchemaJSON)                   // nil keeps the placeholder
r.GET("/openapi.json", httpx.OpenAPIHandler(doc))
r.POST("/eval/ticks", httpx.BearerAuth(os.Getenv("EVAL_TOKEN")), evalHandler)
// backtest controller: GET /users/:user_id/rules/:rule_id/backtest (same param names)
```

`validatorAdapter` wraps `condition.Parse` and returns `rule.RuleMeta{Kind: ...}`; `engineAdapter`
returns `rule.Reject(msg)` on `marketdata.ErrCapacity`.

Engine boot: `ruleRepo.All(ctx)`, `st.LoadRuleStates(ctx)`, `st.LoadEvalStates(ctx)`,
`st.Candles(ctx, sym, iv, 500)` or `st.ScanCandles(ctx, fn)`; per-symbol restore:
`st.RuleStatesBySymbol`, `st.EvalState`, `st.Candles`. Writes: `st.Writer.Submit(ctx, op)` (live) and
`st.Writer.SubmitWait(ctx, op)` (eval batches). Daily worker: `ruleRepo.All` (filter by `Kind`),
`st.LoadRuleStates`, then `SubmitWait(WriteOp{Transitions, Alerts})`. News: `Alert.NewsItemID`.
03: `st.CacheGet` / `st.ScanCache` and `WriteOp.Cache`.
