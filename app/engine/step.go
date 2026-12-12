package engine

import (
	"encoding/json"
	"math"
	"time"

	"hackathon-backend/app/condition"
	"hackathon-backend/app/indicator"
	"hackathon-backend/app/marketdata"
	"hackathon-backend/internal/store"
)

// noFields serves stream rules, which never contain field operands (L2): every lookup is Unknown.
type noFields struct{}

func (noFields) Field(string, string) (float64, bool, bool) { return 0, false, false }

// onLiveTick gates a WebSocket tick and hands it to onTick.
func (e *Engine) onLiveTick(t marketdata.Tick) {
	s := e.symbols[t.Symbol]
	if s == nil || s.eval || t.At.IsZero() || math.IsNaN(t.Price) || math.IsInf(t.Price, 0) {
		return
	}
	at := t.At.UTC()
	if at.Before(s.lastTick) {
		return // stale; equal timestamps are fine
	}
	if at.Sub(e.now()) > futureSkew {
		e.log.Warn("dropping live tick from the future", "symbol", t.Symbol, "at", at)
		return
	}
	minute := t.Minute.UTC()
	if minute.IsZero() {
		minute = at
	}
	if minute.Before(s.lastMinute) {
		e.onCorrection(s, at, minute, t.Price)
		return
	}
	s.lastMinute = minute
	e.onTick(s, at, minute, t.Price)
}

// onCorrection applies a late feed event: a price for a minute older than the newest one
// seen is the final close of that minute's (already closed) candle, not a new latest price
// (organisers' Q&A). The closed candle of every series whose newest closed bucket holds
// that minute gets the new close, its indicators are replayed, and close-driven rules are
// re-evaluated at the arrival time. Corrections to older candles are ignored.
func (e *Engine) onCorrection(s *symState, at, minute time.Time, price float64) {
	var buf [4]marketdata.Interval
	changed := buf[:0]
	for _, iv := range streamIntervals {
		ser := s.series[iv]
		if ser == nil || len(ser.hist) == 0 || !minute.Truncate(ser.d).Equal(ser.closedThrough) {
			continue
		}
		c := &ser.hist[len(ser.hist)-1]
		if !c.Start.Equal(ser.closedThrough) || c.Close == price {
			continue
		}
		c.Close, c.High, c.Low = price, max(c.High, price), min(c.Low, price)
		e.out.candles = append(e.out.candles, candleRow(s.name, ser.iv, *c))
		e.replay(s, ser)
		s.restoreBefore(ser)
		changed = append(changed, iv)
	}
	if len(changed) > 0 {
		e.step(s, at, false, changed)
	}
}

// replay rebuilds ser's indicator bank from its history after a correction, keeping its
// warm state (cold series stay hidden from cur, D4).
func (e *Engine) replay(s *symState, ser *series) {
	ser.bank = indicator.NewBank()
	ser.bank.Load(closes(ser.hist), nil)
	for _, r := range ser.specs {
		if err := ser.bank.Acquire(r.spec, s.out(ser)); err != nil {
			e.log.Error("acquire indicator", "symbol", s.name, "spec", r.spec.Key(), "err", err)
		}
	}
}

// onTick is THE tick path, shared by live and EVAL ticks: close candles whose bucket ended
// ("first tick of a later bucket"), fold the tick, set the price, evaluate, roll prev ← cur.
// minute picks the candle (the feed's minute for live ticks; at itself for EVAL ticks).
func (e *Engine) onTick(s *symState, at, minute time.Time, price float64) {
	var buf [4]marketdata.Interval
	closed := buf[:0]
	for _, iv := range streamIntervals {
		if ser := s.series[iv]; ser != nil && e.advance(s, ser, at, minute, price) {
			closed = append(closed, iv)
		}
	}
	s.cur.Price, s.cur.HasPrice = price, true
	s.lastTick = at
	e.step(s, at, true, closed)
}

// onTimer closes live candles whose bucket ended at least Grace ago (D9) and evaluates the
// close-driven bindings, with triggered_at = the candle's end.
func (e *Engine) onTimer() {
	cut := e.now().Add(-Grace)
	for _, s := range e.symbols {
		if s.eval {
			continue
		}
		var buf [4]marketdata.Interval
		closed := buf[:0]
		var at time.Time
		for _, iv := range streamIntervals {
			ser := s.series[iv]
			if ser == nil || ser.open == nil {
				continue
			}
			if end := ser.open.Start.Add(ser.d); !end.After(cut) {
				e.closeOpen(s, ser)
				closed = append(closed, iv)
				if end.After(at) {
					at = end
				}
			}
		}
		if len(closed) > 0 {
			e.step(s, at, false, closed)
		}
	}
}

// step evaluates the bindings one change to s.cur can affect, then rolls what changed into prev
// (05 §6). Skipped bindings would see prev == cur on their inputs, so skipping them changes nothing.
func (e *Engine) step(s *symState, at time.Time, priceChanged bool, closed []marketdata.Interval) {
	e.seq++
	if priceChanged {
		for _, b := range s.onPrice {
			e.evalBinding(b, at)
		}
		for _, b := range s.fresh {
			if !b.removed && b.stamp != e.seq {
				e.evalBinding(b, at)
			}
		}
		s.fresh = nil
	}
	for _, iv := range closed {
		for _, b := range s.onClose[iv] {
			if b.stamp != e.seq {
				e.evalBinding(b, at)
			}
		}
	}
	if priceChanged {
		s.prev.Price, s.prev.HasPrice = s.cur.Price, s.cur.HasPrice
	}
	for _, iv := range closed {
		if ser := s.series[iv]; ser != nil {
			s.rollIndicators(ser)
		}
	}
}

// restoreBefore puts bar N-1's indicator values back into prev after the newest closed bar N
// was corrected, so the re-evaluation judges crosses_* as N-1 → corrected N, never as
// uncorrected N → corrected N (see series.before). Every correction path must call it.
func (s *symState) restoreBefore(ser *series) {
	for k := range ser.specs {
		if v, ok := ser.before[k]; ok {
			s.prev.Indicators[k] = v
		} else {
			delete(s.prev.Indicators, k)
		}
	}
}

func (s *symState) rollIndicators(ser *series) {
	if ser.before == nil {
		ser.before = make(map[string]float64, len(ser.specs))
	}
	clear(ser.before)
	for k := range ser.specs {
		if v, ok := s.prev.Indicators[k]; ok {
			ser.before[k] = v
		}
	}
	for k := range ser.specs {
		if v, ok := s.cur.Indicators[k]; ok {
			s.prev.Indicators[k] = v
		} else {
			delete(s.prev.Indicators, k)
		}
	}
}

// evalBinding applies the one firing rule (condition.Edge, D4): only transitions write.
func (e *Engine) evalBinding(b *binding, at time.Time) {
	b.stamp = e.seq
	s := b.sym
	t := b.rule.cond.Eval(&s.prev, &s.cur, noFields{}, s.name)
	if t == condition.Unknown && s.eval {
		// EVAL symbols have no warm-up: an indicator without enough candles yet (or a crossing
		// with no previous tick) is "not computable", which a reference evaluates as false
		// (NaN comparisons). It resets the rule. Live symbols keep Unknown = no change, so a
		// cold series after a restart never re-fires a rule that is still true.
		t = condition.False
	}
	fire, next := condition.Edge(b.wasTrue, t)
	if !fire && next == b.wasTrue {
		return
	}
	b.wasTrue = next
	e.out.trans = append(e.out.trans, store.StateTransition{RuleID: b.rule.id, Symbol: s.name, WasTrue: next, At: at})
	if fire {
		vals, err := json.Marshal(b.rule.cond.Values(&s.cur, noFields{}, s.name))
		if err != nil {
			vals = nil
		}
		e.out.alerts = append(e.out.alerts, store.Alert{
			RuleID: b.rule.id, UserID: b.rule.userID, Symbol: s.name, TriggeredAt: at, Values: vals,
		})
	}
}

// advance folds one tick into ser, closing the open candle first if the tick is in a later
// bucket. Empty buckets produce no candle (L12). Returns whether a candle closed.
func (e *Engine) advance(s *symState, ser *series, at, minute time.Time, price float64) (closed bool) {
	b := minute.Truncate(ser.d) // absolute truncation: UTC-aligned for every divisor of 24 h
	if ser.open != nil && b.After(ser.open.Start) {
		e.closeOpen(s, ser)
		closed = true
	}
	switch {
	case ser.open == nil && b.After(ser.closedThrough):
		ser.open = &marketdata.Candle{Start: b, Open: price, High: price, Low: price, Close: price}
		ser.openLast = at
	case ser.open != nil && b.Equal(ser.open.Start):
		o := ser.open
		o.High, o.Low, o.Close = max(o.High, price), min(o.Low, price), price
		ser.openLast = at
	default:
		// Live tick of the newest minute whose candle the timer already closed (the bucket
		// ended while the event was in flight): treat it like a correction of that close.
		if len(ser.hist) > 0 && b.Equal(ser.closedThrough) {
			c := &ser.hist[len(ser.hist)-1]
			if c.Start.Equal(b) && c.Close != price {
				c.Close, c.High, c.Low = price, max(c.High, price), min(c.Low, price)
				e.out.candles = append(e.out.candles, candleRow(s.name, ser.iv, *c))
				e.replay(s, ser)
				s.restoreBefore(ser)
				closed = true
			}
		}
	}
	return closed
}

// closeOpen closes ser's open candle: history, indicator bank (values reach cur only when warm),
// and a persisted candle row (D7).
func (e *Engine) closeOpen(s *symState, ser *series) {
	c := *ser.open
	ser.open = nil
	ser.closedThrough = c.Start
	ser.hist = appendHist(ser.hist, c)
	ser.bank.Push(c.Close, s.out(ser))
	e.out.candles = append(e.out.candles, candleRow(s.name, ser.iv, c))
}

func appendHist(h []marketdata.Candle, c marketdata.Candle) []marketdata.Candle {
	h = append(h, c)
	if len(h) >= 2*histDepth {
		h = append(h[:0], h[len(h)-histDepth:]...)
	}
	return h
}

func candleRow(sym string, iv marketdata.Interval, c marketdata.Candle) store.CandleRow {
	return store.CandleRow{Symbol: sym, Interval: string(iv), Start: c.Start,
		Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume}
}

func closes(h []marketdata.Candle) []float64 {
	if len(h) > histDepth {
		h = h[len(h)-histDepth:]
	}
	out := make([]float64, len(h))
	for i, c := range h {
		out[i] = c.Close
	}
	return out
}
