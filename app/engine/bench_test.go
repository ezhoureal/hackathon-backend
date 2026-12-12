package engine

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"hackathon-backend/app/marketdata"
)

var benchConds = []string{
	`{"left": {"price": {}}, "op": "gt", "right": {"value": %g}}`,
	`{"left": {"price": {}}, "op": "crosses_above", "right": {"value": %g}}`,
	`{"all": [{"left": {"price": {}}, "op": "crosses_below", "right": {"value": %g}},
	          {"left": {"indicator": {"name": "rsi", "interval": "1min", "time_period": 14}}, "op": "lt", "right": {"value": 70}}]}`,
	`{"left": {"price": {}}, "op": "crosses_above", "right": {"indicator": {"name": "ema", "interval": "5min", "time_period": 20}}}`,
}

// benchEngine registers nRules rules spread over nSyms live symbols, driven without the loop.
func benchEngine(b *testing.B, nRules, nSyms int) (*Engine, []string) {
	e := New(Deps{Now: func() time.Time { return t0.Add(1000 * time.Hour) }, Log: slog.New(slog.DiscardHandler)})
	syms := make([]string, nSyms)
	for i := range syms {
		syms[i] = fmt.Sprintf("SYM%d/USD", i)
	}
	for i := range nRules {
		cond := fmt.Sprintf(benchConds[i%len(benchConds)], 1+float64(i%50)*0.001)
		if i%len(benchConds) == 3 {
			cond = benchConds[3]
		}
		r, err := newRuleEntry(ruleFor(fmt.Sprintf("r%d", i), syms[i%nSyms], cond))
		if err != nil {
			b.Fatal(err)
		}
		if err := e.addRule(r, nil, false); err != nil {
			b.Fatal(err)
		}
	}
	return e, syms
}

func benchTicks(b *testing.B, nRules, nSyms int) {
	e, syms := benchEngine(b, nRules, nSyms)
	at := t0
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		at = at.Add(50 * time.Millisecond) // a candle closes every 1,200 ticks
		price := 1 + float64(i%60)*0.001   // sweeps through every threshold: many edges
		e.onLiveTick(marketdata.Tick{Symbol: syms[i%nSyms], Price: price, At: at})
		e.out = pending{}
	}
}

// Worst case: every rule on one symbol, so every tick evaluates all of them.
func BenchmarkTickHotSymbol5000Rules(b *testing.B) { benchTicks(b, 5000, 1) }

// Level 5 shape: thousands of rules over the whole market; a tick checks only its symbol's rules.
func BenchmarkTickSpread5000Rules1500Symbols(b *testing.B) { benchTicks(b, 5000, 1500) }

// End to end through the loop and a real SQLite commit: one /eval/ticks request of one tick on a
// symbol with 2,000 rules, measured until the reply (alerts committed).
func BenchmarkEvalTickEndToEnd2000Rules(b *testing.B) {
	h := newHarness(b)
	h.start()
	for i := range 2000 {
		cond := fmt.Sprintf(benchConds[i%2], 1+float64(i%50)*0.001)
		r := ruleFor(fmt.Sprintf("r%d", i), "EVAL:H", cond)
		if err := h.eng.AddRule(context.Background(), r); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		tick := marketdata.Tick{Symbol: "EVAL:H", Price: 1 + float64(i%60)*0.001, At: t0.Add(time.Duration(i) * 50 * time.Millisecond)}
		if _, err := h.eng.ApplyEvalTicks(context.Background(), []marketdata.Tick{tick}); err != nil {
			b.Fatal(err)
		}
	}
}
