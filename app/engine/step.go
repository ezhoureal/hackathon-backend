package engine

import (
	"encoding/json"
	"math"
	"time"

	"hackathon-backend/app/condition"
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
	e.onTick(s, at, t.Price)
}

// onTick is THE tick path, shared by live and EVAL ticks: close candles whose bucket ended
// ("first tick of a later bucket"), fold the tick, set the price, evaluate, roll prev ← cur.
func (e *Engine) onTick(s *symState, at time.Time, price float64) {
	var buf [4]marketdata.Interval
	closed := buf[:0]
	for _, iv := range streamIntervals {
		if ser := s.series[iv]; ser != nil && e.advance(s, ser, at, price) {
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

func (s *symState) rollIndicators(ser *series) {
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
func (e *Engine) advance(s *symState, ser *series, at time.Time, price float64) (closed bool) {
	b := at.Truncate(ser.d) // absolute truncation: UTC-aligned for every divisor of 24 h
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
		// Late live tick for a bucket the timer already closed: closed candles are immutable.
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
