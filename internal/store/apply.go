package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

const (
	ringSize  = 500 // candles kept per (symbol, interval), D6
	trimEvery = 50  // trim after this many inserts per key, so the ring stays in [500, 550)
)

const (
	sqlInsertRule = `INSERT INTO rules(rule_id, user_id, name, kind, symbols, condition, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`
	sqlDeleteRule      = `DELETE FROM rules WHERE rule_id = ?`
	sqlDeleteRuleState = `DELETE FROM rule_state WHERE rule_id = ?`
	sqlDeleteNewsSeen  = `DELETE FROM news_seen WHERE rule_id = ?`
	sqlTransition      = `INSERT INTO rule_state(rule_id, symbol, was_true, fire_seq, updated_at) VALUES (?, ?, ?, 0, ?)
		ON CONFLICT(rule_id, symbol) DO UPDATE SET was_true = excluded.was_true, updated_at = excluded.updated_at`
	sqlBumpFireSeq = `INSERT INTO rule_state(rule_id, symbol, was_true, fire_seq, updated_at) VALUES (?, ?, 0, 1, ?)
		ON CONFLICT(rule_id, symbol) DO UPDATE SET fire_seq = fire_seq + 1
		RETURNING fire_seq`
	sqlInsertAlert = `INSERT OR IGNORE INTO alerts(user_id, rule_id, symbol, fire_seq, triggered_at, detected_at, "values")
		VALUES (?, ?, ?, ?, ?, ?, ?)`
	sqlNewsSeen     = `INSERT OR IGNORE INTO news_seen(rule_id, symbol, item_id, seen_at) VALUES (?, ?, ?, ?)`
	sqlUpsertCandle = `INSERT OR REPLACE INTO candles(symbol, interval, start, open, high, low, close, volume)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	sqlTrimCandles = `DELETE FROM candles WHERE symbol = ?1 AND interval = ?2 AND start <
		(SELECT start FROM candles WHERE symbol = ?1 AND interval = ?2 ORDER BY start DESC LIMIT 1 OFFSET ?3)`
	sqlUpsertEval = `INSERT OR REPLACE INTO eval_symbol_state(symbol, last_tick_at, last_price, open_candles)
		VALUES (?, ?, ?, ?)`
	sqlUpsertCache = `INSERT OR REPLACE INTO api_cache(endpoint, symbol, params, fetched_at, body)
		VALUES (?, ?, ?, ?, ?)`
)

// applier executes WriteOps inside one transaction, preparing each statement once.
type applier struct {
	tx       *sql.Tx
	stmts    map[string]*sql.Stmt
	detected int64
	touched  map[candleKey]int
}

func (a *applier) stmt(ctx context.Context, query string) (*sql.Stmt, error) {
	if s, ok := a.stmts[query]; ok {
		return s, nil
	}
	s, err := a.tx.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	a.stmts[query] = s
	return s, nil
}

func (a *applier) exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	s, err := a.stmt(ctx, query)
	if err != nil {
		return nil, err
	}
	return s.ExecContext(ctx, args...)
}

func (a *applier) apply(ctx context.Context, op *WriteOp) error {
	for _, r := range op.Rules {
		symbols, err := json.Marshal(r.Symbols)
		if err != nil {
			return err
		}
		if _, err := a.exec(ctx, sqlInsertRule, r.RuleID, r.UserID, r.Name, r.Kind, string(symbols),
			string(r.Condition), toNanos(r.CreatedAt)); err != nil {
			return fmt.Errorf("insert rule %s: %w", r.RuleID, err)
		}
	}
	for _, id := range op.DeleteRules {
		for _, q := range []string{sqlDeleteRule, sqlDeleteRuleState, sqlDeleteNewsSeen} {
			if _, err := a.exec(ctx, q, id); err != nil {
				return fmt.Errorf("delete rule %s: %w", id, err)
			}
		}
	}
	for _, t := range op.Transitions {
		if _, err := a.exec(ctx, sqlTransition, t.RuleID, t.Symbol, t.WasTrue, toNanos(t.At)); err != nil {
			return fmt.Errorf("rule_state %s/%s: %w", t.RuleID, t.Symbol, err)
		}
	}
	for i := range op.Alerts {
		if err := a.alert(ctx, &op.Alerts[i]); err != nil {
			return err
		}
	}
	for _, n := range op.NewsSeen {
		if _, err := a.exec(ctx, sqlNewsSeen, n.RuleID, n.Symbol, n.ItemID, a.detected); err != nil {
			return fmt.Errorf("news_seen %s/%s: %w", n.RuleID, n.Symbol, err)
		}
	}
	for _, c := range op.Candles {
		if _, err := a.exec(ctx, sqlUpsertCandle, c.Symbol, c.Interval, toNanos(c.Start),
			c.Open, c.High, c.Low, c.Close, c.Volume); err != nil {
			return fmt.Errorf("candle %s/%s: %w", c.Symbol, c.Interval, err)
		}
		a.touched[candleKey{c.Symbol, c.Interval}]++
	}
	for _, e := range op.EvalState {
		open := e.OpenCandles
		if len(open) == 0 {
			open = json.RawMessage("{}")
		}
		if _, err := a.exec(ctx, sqlUpsertEval, e.Symbol, toNanos(e.LastTickAt), e.LastPrice, string(open)); err != nil {
			return fmt.Errorf("eval state %s: %w", e.Symbol, err)
		}
	}
	for _, c := range op.Cache {
		if _, err := a.exec(ctx, sqlUpsertCache, c.Endpoint, c.Symbol, c.Params, toNanos(c.FetchedAt), c.Body); err != nil {
			return fmt.Errorf("api_cache %s/%s: %w", c.Endpoint, c.Symbol, err)
		}
	}
	return nil
}

// alert writes one alert: news dedupe (L5), fire_seq bump (L4), insert with detected_at (L7).
func (a *applier) alert(ctx context.Context, al *Alert) error {
	if al.NewsItemID != "" {
		res, err := a.exec(ctx, sqlNewsSeen, al.RuleID, al.Symbol, al.NewsItemID, a.detected)
		if err != nil {
			return fmt.Errorf("news_seen %s/%s: %w", al.RuleID, al.Symbol, err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return nil // item already alerted for this binding
		}
	}
	s, err := a.stmt(ctx, sqlBumpFireSeq)
	if err != nil {
		return err
	}
	var seq int64
	if err := s.QueryRowContext(ctx, al.RuleID, al.Symbol, toNanos(al.TriggeredAt)).Scan(&seq); err != nil {
		return fmt.Errorf("fire_seq %s/%s: %w", al.RuleID, al.Symbol, err)
	}
	values := al.Values
	if len(values) == 0 {
		values = json.RawMessage("{}")
	}
	if _, err := a.exec(ctx, sqlInsertAlert, al.UserID, al.RuleID, al.Symbol, seq,
		toNanos(al.TriggeredAt), a.detected, string(values)); err != nil {
		return fmt.Errorf("insert alert %s/%s: %w", al.RuleID, al.Symbol, err)
	}
	return nil
}

func (a *applier) trimCandles(ctx context.Context, key candleKey) error {
	if _, err := a.exec(ctx, sqlTrimCandles, key.symbol, key.interval, ringSize-1); err != nil {
		return fmt.Errorf("trim candles %s/%s: %w", key.symbol, key.interval, err)
	}
	return nil
}
