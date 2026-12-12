package engine

import (
	"time"

	"hackathon-backend/app/indicator"
	"hackathon-backend/app/marketdata"
)

// histDepth is the warm-up depth and the closed-candle history kept per series (D6).
const histDepth = indicator.Depth

// startWarmup fetches 500 bars for a live series on lane Warmup (one credit) and merges them in
// the loop. The same operation is cold-symbol warm-up and post-restart gap backfill (05 §9).
func (e *Engine) startWarmup(s *symState, ser *series) {
	if e.d.Client == nil {
		e.rebuild(s, ser)
		return
	}
	ser.gen++
	gen, sym, iv, started, ctx := ser.gen, s.name, ser.iv, e.now(), e.ctx
	go func() {
		bars, err := e.d.Client.TimeSeries(ctx, marketdata.Warmup, sym, iv, histDepth)
		e.post(func() { e.onWarm(sym, iv, gen, started, bars, err) })
	}()
}

// current returns the series if it is still the one a warm-up of generation gen was started for.
func (e *Engine) current(sym string, iv marketdata.Interval, gen uint64) (*symState, *series) {
	s := e.symbols[sym]
	if s == nil {
		return nil, nil
	}
	ser := s.series[iv]
	if ser == nil || ser.gen != gen {
		return nil, nil
	}
	return s, ser
}

// onWarm merges a warm-up result: API closed bars, then bars closed locally after the newest
// API bar; the API's in-progress bar seeds or corrects the open candle. Indicators are rebuilt
// by replay, prev := cur for them (a merge is never a crossing), then the close-driven bindings
// are evaluated, so a gt/lt rule that is already true fires now.
func (e *Engine) onWarm(sym string, iv marketdata.Interval, gen uint64, started time.Time, bars []marketdata.Candle, err error) {
	s, ser := e.current(sym, iv, gen)
	if ser == nil {
		return
	}
	if err != nil {
		if e.ctx.Err() != nil {
			return
		}
		delay := min(warmRetryMin<<min(ser.attempts, 5), warmRetryMax)
		ser.attempts++
		e.log.Warn("warm-up failed; indicator rules stay unknown", "symbol", sym, "interval", iv, "retry_in", delay, "err", err)
		time.AfterFunc(delay, func() {
			e.post(func() {
				if s, ser := e.current(sym, iv, gen); ser != nil {
					e.startWarmup(s, ser)
				}
			})
		})
		return
	}
	ser.attempts = 0

	bucket := e.now().Truncate(ser.d)
	var apiClosed []marketdata.Candle
	var apiOpen *marketdata.Candle
	for _, b := range bars {
		b.Start = b.Start.UTC()
		switch {
		case b.Start.Before(bucket):
			if n := len(apiClosed); n == 0 || b.Start.After(apiClosed[n-1].Start) {
				apiClosed = append(apiClosed, b)
			}
		case b.Start.Equal(bucket):
			apiOpen = &b
		}
	}
	var newest time.Time
	if n := len(apiClosed); n > 0 {
		newest = apiClosed[n-1].Start
	}
	hist := make([]marketdata.Candle, 0, len(apiClosed)+len(ser.hist))
	hist = append(hist, apiClosed...)
	for _, c := range ser.hist {
		if c.Start.After(newest) {
			hist = append(hist, c)
		}
	}
	if len(hist) > histDepth {
		hist = hist[len(hist)-histDepth:]
	}
	ser.hist = hist
	if n := len(hist); n > 0 && hist[n-1].Start.After(ser.closedThrough) {
		ser.closedThrough = hist[n-1].Start
	}

	if ser.open != nil && !ser.open.Start.After(ser.closedThrough) {
		ser.open = nil // the API already closed this bucket
	}
	switch {
	case apiOpen == nil || !apiOpen.Start.After(ser.closedThrough):
	case ser.open == nil:
		o := *apiOpen
		ser.open, ser.openLast = &o, started
	case ser.open.Start.Equal(apiOpen.Start):
		o := ser.open
		o.Open, o.High, o.Low = apiOpen.Open, max(o.High, apiOpen.High), min(o.Low, apiOpen.Low)
		if !ser.openLast.After(started) {
			o.Close = apiOpen.Close
		}
	}

	ser.warm = true
	e.rebuild(s, ser)
	for _, c := range apiClosed {
		e.out.candles = append(e.out.candles, candleRow(sym, iv, c))
	}
	s.rollIndicators(ser)
	e.step(s, ser.closedThrough.Add(ser.d), false, []marketdata.Interval{iv})
	// The two rolls above leave bar N in before; a correction of bar N must be judged against
	// bar N-1 (series.before), so recompute it from the merged history.
	ser.before = valuesBefore(ser)
}

// valuesBefore returns ser's indicator values as of bar N-1 (the bar before the newest closed
// one), replayed from history. Keys absent from the result are not ready at N-1.
func valuesBefore(ser *series) map[string]float64 {
	out := make(map[string]float64, len(ser.specs))
	n := len(ser.hist)
	if n < 2 {
		return out
	}
	bank := indicator.NewBank()
	bank.Load(closes(ser.hist[:n-1]), nil)
	vals := map[string]float64{}
	for _, r := range ser.specs {
		_ = bank.Acquire(r.spec, vals) // local specs only reach the stream engine
	}
	for k := range ser.specs {
		if v, ok := vals[k]; ok {
			out[k] = v
		}
	}
	return out
}

// rebuild replaces ser's bank with one replayed from its history (D7: never checkpoint
// indicator internals) and marks it warm.
func (e *Engine) rebuild(s *symState, ser *series) {
	ser.warm = true
	ser.bank = indicator.NewBank()
	ser.bank.Load(closes(ser.hist), nil)
	for _, r := range ser.specs {
		if err := ser.bank.Acquire(r.spec, s.cur.Indicators); err != nil {
			e.log.Error("acquire indicator", "symbol", s.name, "spec", r.spec.Key(), "err", err)
		}
	}
}
