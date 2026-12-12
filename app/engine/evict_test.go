package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"hackathon-backend/app/marketdata"
)

func (h *harness) inMemory(sym string) (ok bool) {
	h.do(func() { _, ok = h.eng.symbols[sym] })
	return ok
}

// An unbound EVAL symbol idle for EvalIdle leaves memory; the next use restores it from disk
// exactly: out-of-order checks, candles, indicators and prev all continue.
func TestEvalEvictionRestoresExactly(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.eval(tk{"EVAL:E", 1.0, 0}, tk{"EVAL:E", 1.2, mnt}, tk{"EVAL:E", 1.3, 2 * mnt}, tk{"EVAL:E", 1.4, 2*mnt + 30*sec})
	const smaKey = "sma(time_period=2)@1min"
	before := 1.4
	h.clock.Set(t0.Add(EvalIdle + mnt))
	h.do(func() { h.eng.evictIdle(h.clock.Now()) })
	if h.inMemory("EVAL:E") {
		t.Fatal("idle unbound EVAL symbol still in memory")
	}

	// Out of order against the evicted symbol's last tick is still rejected.
	if _, err := h.eng.ApplyEvalTicks(context.Background(), ticks(tk{"EVAL:E", 1, 0})); !errors.As(err, new(*InvalidTicksError)) {
		t.Fatalf("out-of-order tick after eviction: err = %v, want 400", err)
	}
	h.mustAddRule("x", []string{"EVAL:E"}, `{"left": {"price": {}}, "op": "crosses_above", "right": {"value": 1.5}}`)
	h.mustAddRule("sma", []string{"EVAL:E"}, `{"left": {"indicator": {"name": "sma", "interval": "1min", "time_period": 2}}, "op": "gt", "right": {"value": 0}}`)
	var price float64
	var sma bool
	h.do(func() {
		s := h.eng.symbols["EVAL:E"]
		price = s.cur.Price
		_, sma = s.cur.Indicators[smaKey]
	})
	if price != before || !sma {
		t.Fatalf("restored price %v (want %v), sma known %v", price, before, sma)
	}
	h.eval(tk{"EVAL:E", 1.6, 3 * mnt}) // 1.4 (before eviction) → 1.6 is a crossing
	wantTimes(t, h.alertsFor("x"), 3*mnt)
	wantTimes(t, h.alertsFor("sma"), 3*mnt)
}

// Symbols with rules stay in memory however long they are idle.
func TestEvalBoundSymbolsAreNotEvicted(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustAddRule("r", []string{"EVAL:B"}, `{"left": {"price": {}}, "op": "gt", "right": {"value": 0}}`)
	h.eval(tk{"EVAL:B", 1, 0})
	h.clock.Set(t0.Add(10 * EvalIdle))
	h.do(func() { h.eng.evictIdle(h.clock.Now()) })
	if !h.inMemory("EVAL:B") {
		t.Fatal("bound EVAL symbol evicted")
	}
	if err := h.eng.RemoveRule(context.Background(), "r"); err != nil {
		t.Fatal(err)
	}
	h.clock.Set(t0.Add(11*EvalIdle + mnt))
	h.do(func() { h.eng.evictIdle(h.clock.Now()) })
	if h.inMemory("EVAL:B") {
		t.Fatal("EVAL symbol kept after its last rule went and it sat idle")
	}
}

// The cap counts only what must be in memory: older unbound symbols make room (LRU).
func TestEvalCapEvictsLRU(t *testing.T) {
	h := newHarness(t)
	h.start()
	batch := func(prefix string, n int) []marketdata.Tick {
		out := make([]marketdata.Tick, n)
		for i := range out {
			out[i] = marketdata.Tick{Symbol: fmt.Sprintf("EVAL:%s%d", prefix, i), Price: 1, At: t0}
		}
		return out
	}
	if _, err := h.eng.ApplyEvalTicks(context.Background(), batch("one", MaxEvalSymbols+1)); err == nil {
		t.Fatal("one request over the cap accepted")
	}
	for _, p := range []string{"a", "b", "c"} {
		h.clock.Set(h.clock.Now().Add(sec))
		if n, err := h.eng.ApplyEvalTicks(context.Background(), batch(p, 600)); err != nil || n != 600 {
			t.Fatalf("batch %s: %d, %v", p, n, err)
		}
	}
	if h.inMemory("EVAL:a0") || !h.inMemory("EVAL:c0") {
		t.Fatal("LRU eviction kept the wrong symbols")
	}
	// An evicted symbol comes back from disk with its last tick.
	if _, err := h.eng.ApplyEvalTicks(context.Background(), ticks(tk{"EVAL:a0", 2, -sec})); err == nil {
		t.Fatal("out-of-order tick on a restored symbol accepted")
	}
}
