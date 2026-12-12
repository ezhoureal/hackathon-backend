package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"hackathon-backend/app/marketdata"
)

// load is the restart sequence (05 §10), run by Run before the loop: rules + was_true, then
// persisted closed candles replayed into the banks. EVAL: symbols are restored from disk on
// demand (restoreEval): at boot only those a rule uses, the rest when a tick arrives. Live
// prices are not persisted, so a live symbol's prev is Unknown until a fresh tick (D5).
func (e *Engine) load(ctx context.Context) error {
	rules, err := e.d.Rules.All(ctx)
	if err != nil {
		return fmt.Errorf("load rules: %w", err)
	}
	states, err := e.d.State.LoadRuleStates(ctx)
	if err != nil {
		return fmt.Errorf("load rule state: %w", err)
	}
	was := make(map[bindKey]bool, len(states))
	for _, st := range states {
		was[bindKey{st.RuleID, st.Symbol}] = st.WasTrue
	}
	for _, r := range rules {
		entry, err := newRuleEntry(r)
		if err != nil {
			e.log.Error("skipping unparsable rule at boot", "rule_id", r.ID, "err", err)
			continue
		}
		if entry == nil {
			continue
		}
		if err := e.addRule(entry, was, true); err != nil {
			e.log.Error("skipping rule at boot", "rule_id", r.ID, "err", err)
		}
	}

	now := e.now()
	for _, s := range e.symbols {
		if s.eval {
			continue // restored with its candles by restoreEval
		}
		for _, ser := range s.series {
			if err := e.loadHist(ctx, s, ser, now); err != nil {
				return err
			}
		}
		s.prev.Price, s.prev.HasPrice = s.cur.Price, s.cur.HasPrice
		s.prev.Indicators = maps.Clone(s.cur.Indicators)
	}
	return nil
}

// loadHist replays ser's persisted closed candles into its history and bank.
func (e *Engine) loadHist(ctx context.Context, s *symState, ser *series, now time.Time) error {
	rows, err := e.d.State.Candles(ctx, s.name, string(ser.iv), histDepth)
	if err != nil {
		return fmt.Errorf("load candles %s %s: %w", s.name, ser.iv, err)
	}
	ser.hist = ser.hist[:0]
	for _, r := range rows {
		ser.hist = append(ser.hist, marketdata.Candle{Start: r.Start, Open: r.Open, High: r.High, Low: r.Low, Close: r.Close, Volume: r.Volume})
	}
	if n := len(ser.hist); n > 0 && ser.hist[n-1].Start.After(ser.closedThrough) {
		ser.closedThrough = ser.hist[n-1].Start
	}
	// Live: warm at once only on a contiguous restore (newest closed bar is the bucket just
	// before the current one); otherwise Unknown until the backfill merges (L10, 05 C7).
	if !s.eval {
		n := len(ser.hist)
		ser.warm = n > 0 && ser.hist[n-1].Start.Add(ser.d).Equal(now.Truncate(ser.d))
	}
	ser.bank.Load(closes(ser.hist), s.out(ser))
	return nil
}

// evalSymbol returns the EVAL: symbol name from memory, or restores it from disk (after a
// restart or an eviction). nil, nil: the symbol has never received a tick.
func (e *Engine) evalSymbol(name string) (*symState, error) {
	if s := e.symbols[name]; s != nil {
		return s, nil
	}
	es, ok, err := e.d.State.EvalState(e.ctx, name)
	if err != nil {
		return nil, fmt.Errorf("load eval state %s: %w", name, err)
	}
	if !ok {
		return nil, nil
	}
	var m map[marketdata.Interval]evalSeries
	if err := json.Unmarshal(es.OpenCandles, &m); err != nil {
		e.log.Error("bad eval state; open candles dropped", "symbol", name, "err", err)
	}
	s := e.newSymbol(name)
	s.lastTick = es.LastTickAt
	if !es.LastTickAt.IsZero() {
		s.cur.Price, s.cur.HasPrice = es.LastPrice, true
	}
	for iv, sj := range m {
		ser := s.series[iv]
		if ser == nil {
			continue
		}
		ser.closedThrough = sj.ClosedThrough
		if o := sj.Open; o != nil {
			ser.open = &marketdata.Candle{Start: o.Start, Open: o.Open, High: o.High, Low: o.Low, Close: o.Close}
			ser.openLast = o.LastTick
		}
	}
	now := e.now()
	for _, ser := range s.series {
		if err := e.loadHist(e.ctx, s, ser, now); err != nil {
			e.dropSymbol(s)
			return nil, err
		}
	}
	// Persisted after every step, so the state before the next tick has prev == cur (D5).
	s.prev.Price, s.prev.HasPrice = s.cur.Price, s.cur.HasPrice
	s.prev.Indicators = maps.Clone(s.cur.Indicators)
	return s, nil
}

// start runs once after load, before the loop: subscribe every live symbol, then queue warm-up /
// gap backfill for every live series, cold ones first, busiest symbols first.
func (e *Engine) start() {
	type job struct {
		s   *symState
		ser *series
	}
	var jobs []job
	for _, s := range e.symbols {
		if s.eval {
			continue
		}
		if e.d.Stream != nil {
			if err := e.d.Stream.Acquire(s.name); err != nil {
				e.log.Error("subscribe at boot", "symbol", s.name, "err", err)
			}
		}
		for _, ser := range s.series {
			jobs = append(jobs, job{s, ser})
		}
	}
	slices.SortFunc(jobs, func(a, b job) int {
		if a.ser.warm != b.ser.warm {
			if a.ser.warm {
				return 1
			}
			return -1
		}
		return cmp.Compare(b.s.nBind, a.s.nBind)
	})
	for _, j := range jobs {
		e.startWarmup(j.s, j.ser)
	}
}
