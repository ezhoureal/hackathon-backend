package store

import (
	"encoding/json"
	"time"
)

// WriteOp is one unit of work for the Writer. It is applied atomically (never split across
// transactions), and ops commit in Submit order. Inside one op the parts apply in field order.
//
// D3: put a firing's Alert and its StateTransition{WasTrue: true} in the same op.
type WriteOp struct {
	Rules       []RuleRow         // insert
	DeleteRules []string          // delete the rule, its rule_state and news_seen rows; alerts are kept
	Transitions []StateTransition // upsert was_true
	Alerts      []Alert           // insert; also bumps rule_state.fire_seq (L4), see Alert
	NewsSeen    []NewsSeen        // mark items seen without alerting (e.g. a baseline)
	Candles     []CandleRow       // upsert; ring trimmed to 500..549 rows per (symbol, interval)
	EvalState   []EvalSymbolState // upsert
	Cache       []CacheRow        // upsert

	// FlushNow commits as soon as the writer sees this op, together with whatever is already queued.
	FlushNow bool
	// Done, if set, receives exactly once: nil after commit, or the error before the process exits
	// (L6). It must have a buffer of at least 1.
	Done chan error
}

func (op *WriteOp) rows() int {
	return len(op.Rules) + len(op.DeleteRules) + len(op.Transitions) + len(op.Alerts) +
		len(op.NewsSeen) + len(op.Candles) + len(op.EvalState) + len(op.Cache)
}

// RuleRow is a persisted rule. Condition is stored verbatim.
type RuleRow struct {
	RuleID    string
	UserID    string
	Name      string
	Kind      string
	Symbols   []string
	Condition json.RawMessage
	CreatedAt time.Time
}

// StateTransition sets was_true of one binding. At is the tick or candle time.
type StateTransition struct {
	RuleID  string
	Symbol  string
	WasTrue bool
	At      time.Time
}

// Alert is one firing. The writer assigns fire_seq (rule_state.fire_seq + 1, in the same tx)
// and stamps DetectedAt immediately before commit (L7); callers leave both unset.
//
// If NewsItemID is set (L5), the writer inserts (RuleID, Symbol, NewsItemID) into news_seen in
// the same tx and drops the alert if that item was already seen.
type Alert struct {
	RuleID      string
	UserID      string
	Symbol      string
	TriggeredAt time.Time
	Values      json.RawMessage // nil is stored as {}
	NewsItemID  string
}

// NewsSeen is one (binding, news item) pair.
type NewsSeen struct {
	RuleID string
	Symbol string
	ItemID string
}

// RuleState is one rule_state row.
type RuleState struct {
	RuleID    string
	Symbol    string
	WasTrue   bool
	FireSeq   int64
	UpdatedAt time.Time
}

// CandleRow is one closed candle. Start is read back in UTC; store daily candles with Start at
// 00:00 UTC of their date so the date survives the round trip.
type CandleRow struct {
	Symbol   string
	Interval string
	Start    time.Time
	Open     float64
	High     float64
	Low      float64
	Close    float64
	Volume   float64
}

// EvalSymbolState is the persisted state of one EVAL: symbol. OpenCandles is opaque to the store.
type EvalSymbolState struct {
	Symbol      string
	LastTickAt  time.Time
	LastPrice   float64
	OpenCandles json.RawMessage
}

// CacheRow is one persisted REST response.
type CacheRow struct {
	Endpoint  string
	Symbol    string
	Params    string
	FetchedAt time.Time
	Body      []byte
}

func toNanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func fromNanos(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}

// ToNanos and FromNanos expose the store's time encoding to repositories that query it directly.
func ToNanos(t time.Time) int64   { return toNanos(t) }
func FromNanos(n int64) time.Time { return fromNanos(n) }
