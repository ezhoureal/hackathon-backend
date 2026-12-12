package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"hackathon-backend/app/marketdata"
	"hackathon-backend/internal/httpx"
	"hackathon-backend/internal/store"
)

// InvalidTicksError rejects a whole /eval/ticks batch (400); nothing from it was applied.
type InvalidTicksError struct{ Msg string }

func (e *InvalidTicksError) Error() string { return e.Msg }

func invalidTicks(format string, args ...any) error {
	return &InvalidTicksError{Msg: fmt.Sprintf(format, args...)}
}

// ApplyEvalTicks feeds a batch of EVAL: ticks through the same tick path as the WebSocket. It is
// all or nothing: the whole batch is validated (including against each symbol's last tick, equal
// timestamps allowed) before anything is applied. It returns after every tick is evaluated and its
// alerts, edge state, closed candles and EVAL state are committed in one transaction.
func (e *Engine) ApplyEvalTicks(ctx context.Context, ticks []marketdata.Tick) (int, error) {
	if len(ticks) > MaxBatchTicks {
		return 0, invalidTicks("ticks: %d ticks in one request; send at most %d per request", len(ticks), MaxBatchTicks)
	}
	for i, t := range ticks {
		switch {
		case !strings.HasPrefix(t.Symbol, EvalPrefix):
			return 0, invalidTicks("ticks[%d]: symbol %q is not an EVAL: symbol; /eval/ticks accepts only symbols starting with %s", i, t.Symbol, EvalPrefix)
		case len(t.Symbol) == len(EvalPrefix):
			return 0, invalidTicks("ticks[%d]: symbol %q needs a name after %s, e.g. EVAL:A", i, t.Symbol, EvalPrefix)
		case math.IsNaN(t.Price) || math.IsInf(t.Price, 0):
			return 0, invalidTicks("ticks[%d]: price must be a finite number", i)
		case t.At.IsZero():
			return 0, invalidTicks("ticks[%d]: timestamp is missing", i)
		}
	}
	if len(ticks) == 0 {
		return 0, nil
	}
	var n int
	var res error
	if err := e.do(ctx, func() { n, res = e.applyEval(ticks) }); err != nil {
		return 0, err
	}
	return n, res
}

// applyEval runs on the loop. It blocks the loop until the commit (deliberate: no other message
// can build on uncommitted EVAL state). A failed commit exits the process (L6).
func (e *Engine) applyEval(ticks []marketdata.Tick) (int, error) {
	last := make(map[string]time.Time)
	newSyms := 0
	for i, t := range ticks {
		at := t.At.UTC()
		prev, seen := last[t.Symbol]
		if !seen {
			s, err := e.evalSymbol(t.Symbol) // evicted or not yet loaded since boot
			if err != nil {
				return 0, err
			}
			if s != nil {
				prev = s.lastTick
			} else {
				newSyms++
			}
		}
		if at.Before(prev) {
			return 0, invalidTicks("ticks[%d]: %s timestamp %s is before the previous tick %s",
				i, t.Symbol, httpx.FormatTime(at), httpx.FormatTime(prev))
		}
		last[t.Symbol] = at
	}
	e.makeRoom(newSyms, func(name string) bool { _, ok := last[name]; return ok })
	if e.nEval+newSyms > MaxEvalSymbols {
		return 0, invalidTicks("ticks: at most %d EVAL: symbols with rules or in one request are supported; this request would make %d",
			MaxEvalSymbols, e.nEval+newSyms)
	}

	touched := make(map[string]*symState, len(last))
	for _, t := range ticks {
		s := e.symbol(t.Symbol)
		e.onTick(s, t.At.UTC(), t.At.UTC(), t.Price)
		touched[s.name] = s
	}
	now := e.now()
	for _, s := range touched {
		s.lastUsed = now
	}
	op, _ := e.out.take()
	for _, s := range touched {
		op.EvalState = append(op.EvalState, s.evalState())
	}
	if err := e.d.Writer.SubmitWait(e.ctx, op); err != nil {
		return 0, fmt.Errorf("commit eval ticks: %w", err)
	}
	return len(ticks), nil
}

// evalSeries is the persisted part of one EVAL series besides closed candles: the open candle
// and the newest closed bucket. Encoding owned by the engine (store keeps it opaque).
type evalSeries struct {
	Open          *evalCandle `json:"open,omitempty"`
	ClosedThrough time.Time   `json:"closed_through"`
}

type evalCandle struct {
	Start    time.Time `json:"start"`
	Open     float64   `json:"o"`
	High     float64   `json:"h"`
	Low      float64   `json:"l"`
	Close    float64   `json:"c"`
	LastTick time.Time `json:"last_tick"`
}

func (s *symState) evalState() store.EvalSymbolState {
	m := make(map[marketdata.Interval]evalSeries, len(s.series))
	for iv, ser := range s.series {
		es := evalSeries{ClosedThrough: ser.closedThrough}
		if o := ser.open; o != nil {
			es.Open = &evalCandle{Start: o.Start, Open: o.Open, High: o.High, Low: o.Low, Close: o.Close, LastTick: ser.openLast}
		}
		m[iv] = es
	}
	raw, _ := json.Marshal(m) // plain structs: cannot fail
	return store.EvalSymbolState{Symbol: s.name, LastTickAt: s.lastTick, LastPrice: s.cur.Price, OpenCandles: raw}
}
