-- Times are INTEGER unix nanoseconds, UTC.

-- Users are implicit: any {user_id} in a path is a user.
CREATE TABLE rules (
  rule_id    TEXT PRIMARY KEY,
  user_id    TEXT NOT NULL,
  name       TEXT NOT NULL,
  kind       TEXT NOT NULL,          -- from the validator ("stream", "daily", "news"); informational
  symbols    TEXT NOT NULL,          -- JSON array of strings
  condition  TEXT NOT NULL,          -- JSON as submitted, compacted
  created_at INTEGER NOT NULL
);
CREATE INDEX rules_by_user ON rules(user_id, created_at, rule_id);

-- D3 edge state and the L4 fire counter, one row per (rule, symbol).
CREATE TABLE rule_state (
  rule_id    TEXT NOT NULL,
  symbol     TEXT NOT NULL,
  was_true   INTEGER NOT NULL DEFAULT 0,
  fire_seq   INTEGER NOT NULL DEFAULT 0, -- number of alerts written for this binding
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (rule_id, symbol)
) WITHOUT ROWID;
CREATE INDEX rule_state_by_symbol ON rule_state(symbol);

CREATE TABLE alerts (
  alert_seq    INTEGER PRIMARY KEY AUTOINCREMENT, -- alert_id = "a_" || alert_seq; never reused
  user_id      TEXT NOT NULL,
  rule_id      TEXT NOT NULL,
  symbol       TEXT NOT NULL,
  fire_seq     INTEGER NOT NULL,
  triggered_at INTEGER NOT NULL,
  detected_at  INTEGER NOT NULL,
  "values"     TEXT NOT NULL
);
CREATE UNIQUE INDEX alerts_once    ON alerts(rule_id, symbol, fire_seq); -- L4 backstop
CREATE INDEX        alerts_by_user ON alerts(user_id, detected_at, alert_seq);

-- L5: news items already alerted per binding; written in the same tx as the alert.
CREATE TABLE news_seen (
  rule_id TEXT NOT NULL,
  symbol  TEXT NOT NULL,
  item_id TEXT NOT NULL,
  seen_at INTEGER NOT NULL,
  PRIMARY KEY (rule_id, symbol, item_id)
) WITHOUT ROWID;

-- Closed candle ring per (symbol, interval), trimmed to 500..549 rows (D6/D7).
CREATE TABLE candles (
  symbol   TEXT NOT NULL,
  interval TEXT NOT NULL,
  start    INTEGER NOT NULL,
  open REAL NOT NULL, high REAL NOT NULL, low REAL NOT NULL, close REAL NOT NULL, volume REAL NOT NULL,
  PRIMARY KEY (symbol, interval, start)
) WITHOUT ROWID;

-- EVAL: symbols only (D5).
CREATE TABLE eval_symbol_state (
  symbol       TEXT PRIMARY KEY,
  last_tick_at INTEGER NOT NULL,
  last_price   REAL NOT NULL,
  open_candles TEXT NOT NULL          -- JSON, encoding owned by the engine
) WITHOUT ROWID;

-- Persisted REST responses so a restart costs 0 credits (D12). Content owned by marketdata.
CREATE TABLE api_cache (
  endpoint   TEXT NOT NULL,
  symbol     TEXT NOT NULL,
  params     TEXT NOT NULL DEFAULT '',
  fetched_at INTEGER NOT NULL,
  body       BLOB NOT NULL,
  PRIMARY KEY (endpoint, symbol, params)
) WITHOUT ROWID;
