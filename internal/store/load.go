package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

// Read queries used at boot and by the engine's per-symbol restore (05 C5) and the daily worker.
// All run on the read pool.

// LoadRuleStates returns every rule_state row.
func (s *Store) LoadRuleStates(ctx context.Context) ([]RuleState, error) {
	return s.ruleStates(ctx, `SELECT rule_id, symbol, was_true, fire_seq, updated_at FROM rule_state`)
}

// RuleStatesBySymbol returns the rule_state rows of one symbol.
func (s *Store) RuleStatesBySymbol(ctx context.Context, symbol string) ([]RuleState, error) {
	return s.ruleStates(ctx, `SELECT rule_id, symbol, was_true, fire_seq, updated_at FROM rule_state
		WHERE symbol = ?`, symbol)
}

func (s *Store) ruleStates(ctx context.Context, query string, args ...any) ([]RuleState, error) {
	rows, err := s.Read.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RuleState
	for rows.Next() {
		var r RuleState
		var updated int64
		if err := rows.Scan(&r.RuleID, &r.Symbol, &r.WasTrue, &r.FireSeq, &updated); err != nil {
			return nil, err
		}
		r.UpdatedAt = fromNanos(updated)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Candles returns up to limit newest closed candles of (symbol, interval), oldest first.
func (s *Store) Candles(ctx context.Context, symbol, interval string, limit int) ([]CandleRow, error) {
	rows, err := s.Read.QueryContext(ctx, `SELECT symbol, interval, start, open, high, low, close, volume
		FROM candles WHERE symbol = ? AND interval = ? ORDER BY start DESC LIMIT ?`, symbol, interval, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CandleRow
	for rows.Next() {
		c, err := scanCandle(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(out)
	return out, nil
}

// ScanCandles streams every candle ordered by (symbol, interval, start) without materializing them.
func (s *Store) ScanCandles(ctx context.Context, fn func(CandleRow) error) error {
	rows, err := s.Read.QueryContext(ctx, `SELECT symbol, interval, start, open, high, low, close, volume
		FROM candles ORDER BY symbol, interval, start`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		c, err := scanCandle(rows)
		if err != nil {
			return err
		}
		if err := fn(c); err != nil {
			return err
		}
	}
	return rows.Err()
}

func scanCandle(rows *sql.Rows) (CandleRow, error) {
	var c CandleRow
	var start int64
	err := rows.Scan(&c.Symbol, &c.Interval, &start, &c.Open, &c.High, &c.Low, &c.Close, &c.Volume)
	c.Start = fromNanos(start)
	return c, err
}

// LoadEvalStates returns the state of every EVAL: symbol.
func (s *Store) LoadEvalStates(ctx context.Context) ([]EvalSymbolState, error) {
	rows, err := s.Read.QueryContext(ctx, `SELECT symbol, last_tick_at, last_price, open_candles FROM eval_symbol_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EvalSymbolState
	for rows.Next() {
		e, err := scanEval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// EvalState returns the state of one EVAL: symbol; ok is false if it has none.
func (s *Store) EvalState(ctx context.Context, symbol string) (e EvalSymbolState, ok bool, err error) {
	var tick int64
	var open string
	err = s.Read.QueryRowContext(ctx, `SELECT symbol, last_tick_at, last_price, open_candles
		FROM eval_symbol_state WHERE symbol = ?`, symbol).Scan(&e.Symbol, &tick, &e.LastPrice, &open)
	if errors.Is(err, sql.ErrNoRows) {
		return EvalSymbolState{}, false, nil
	}
	if err != nil {
		return EvalSymbolState{}, false, err
	}
	e.LastTickAt, e.OpenCandles = fromNanos(tick), json.RawMessage(open)
	return e, true, nil
}

func scanEval(rows *sql.Rows) (EvalSymbolState, error) {
	var e EvalSymbolState
	var tick int64
	var open string
	err := rows.Scan(&e.Symbol, &tick, &e.LastPrice, &open)
	e.LastTickAt, e.OpenCandles = fromNanos(tick), json.RawMessage(open)
	return e, err
}

// ScanNewsSeen streams every news_seen row.
func (s *Store) ScanNewsSeen(ctx context.Context, fn func(NewsSeen) error) error {
	rows, err := s.Read.QueryContext(ctx, `SELECT rule_id, symbol, item_id FROM news_seen`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var n NewsSeen
		if err := rows.Scan(&n.RuleID, &n.Symbol, &n.ItemID); err != nil {
			return err
		}
		if err := fn(n); err != nil {
			return err
		}
	}
	return rows.Err()
}

// CacheGet returns one api_cache row; ok is false if absent.
func (s *Store) CacheGet(ctx context.Context, endpoint, symbol, params string) (c CacheRow, ok bool, err error) {
	var fetched int64
	err = s.Read.QueryRowContext(ctx, `SELECT endpoint, symbol, params, fetched_at, body FROM api_cache
		WHERE endpoint = ? AND symbol = ? AND params = ?`, endpoint, symbol, params).
		Scan(&c.Endpoint, &c.Symbol, &c.Params, &fetched, &c.Body)
	if errors.Is(err, sql.ErrNoRows) {
		return CacheRow{}, false, nil
	}
	if err != nil {
		return CacheRow{}, false, err
	}
	c.FetchedAt = fromNanos(fetched)
	return c, true, nil
}

// ScanCache streams every api_cache row.
func (s *Store) ScanCache(ctx context.Context, fn func(CacheRow) error) error {
	rows, err := s.Read.QueryContext(ctx, `SELECT endpoint, symbol, params, fetched_at, body FROM api_cache`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var c CacheRow
		var fetched int64
		if err := rows.Scan(&c.Endpoint, &c.Symbol, &c.Params, &fetched, &c.Body); err != nil {
			return err
		}
		c.FetchedAt = fromNanos(fetched)
		if err := fn(c); err != nil {
			return err
		}
	}
	return rows.Err()
}
