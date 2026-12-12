package engine

import (
	"context"
	"testing"
	"time"

	"hackathon-backend/app/marketdata"
	"hackathon-backend/app/marketdata/marketdatatest"
)

// Review hypothesis R1: onWarm rolls indicators twice (rollIndicators, then step), so
// series.before ends up holding bar N instead of bar N-1. A correction of bar N right after
// a warm-up then compares uncorrected N with corrected N, the false crossing that
// cfd6d4e fixed for the timer path.
func TestReviewCorrectionAfterWarmupDoesNotFakeACrossing(t *testing.T) {
	h := newHarness(t)
	fake := marketdatatest.NewClient()
	bars := warmBars(t0.Add(-30*mnt), 31, time.Minute) // 14:30..14:59 closed, 15:00 open
	bars[28].Close = 1.2                               // 14:58 = bar N-1, above 1.1
	bars[29].Close = 1.0                               // 14:59 = bar N, below 1.1 (uncorrected)
	fake.Series["BTC/USD|1min"] = bars
	h.client = fake
	h.clock.Set(t0.Add(10 * sec))
	h.start()
	h.mustAddRule("up", []string{"BTC/USD"}, `{"left": {"indicator": {"name": "sma", "interval": "1min", "time_period": 1}}, "op": "crosses_above", "right": {"value": 1.1}}`)
	key := "sma(time_period=1)@1min"
	waitFor(t, h, func() bool {
		ok := false
		h.do(func() { _, ok = h.eng.symbols["BTC/USD"].cur.Indicators[key] })
		return ok
	})
	send := func(price float64, minute, at time.Duration) {
		h.stream.Send(marketdata.Tick{Symbol: "BTC/USD", Price: price, Minute: t0.Add(minute), At: t0.Add(at)})
		h.sync()
	}
	send(1.0, 0, 11*sec)     // 15:00 tick: lastMinute = 15:00
	send(1.15, -mnt, 12*sec) // late final close of 14:59: 1.15. N-1 = 1.2 > 1.1, so no crossing
	var before float64
	h.do(func() { before = h.eng.symbols["BTC/USD"].series[marketdata.Min1].before[key] })
	if got := h.alertsFor("up"); len(got) != 0 {
		t.Fatalf("correction after warm-up faked a crosses_above (series.before = %v, want 1.2): %+v", before, got)
	}
}

// Review hypothesis R2: removing one output of a multi-output indicator deletes its value from
// cur while the shared calculator lives on; re-adding that output before the next close sees
// Unknown although the bank has the value.
func TestReviewReaddedMACDOutputKnownAtOnce(t *testing.T) {
	h := newHarness(t)
	h.start()
	const sig = `{"left": {"indicator": {"name": "macd", "interval": "1min", "fast_period": 2, "slow_period": 3, "signal_period": 2, "output": "macd_signal"}}, "op": "gt", "right": {"value": -1000}}`
	const line = `{"left": {"indicator": {"name": "macd", "interval": "1min", "fast_period": 2, "slow_period": 3, "signal_period": 2}}, "op": "gt", "right": {"value": -1000}}`
	h.mustAddRule("sig", []string{"EVAL:M"}, sig)
	h.mustAddRule("a", []string{"EVAL:M"}, line)
	for i := range 6 {
		h.eval(tk{"EVAL:M", 1 + float64(i)*0.01, time.Duration(i) * mnt})
	}
	if len(h.alertsFor("a")) != 1 || len(h.alertsFor("sig")) != 1 {
		t.Fatalf("warm-up: a=%d sig=%d", len(h.alertsFor("a")), len(h.alertsFor("sig")))
	}
	if err := h.eng.RemoveRule(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	h.mustAddRule("a2", []string{"EVAL:M"}, line)
	h.eval(tk{"EVAL:M", 1.2, 5*mnt + 30*sec}) // same minute: no close
	if n := len(h.alertsFor("a2")); n != 1 {
		t.Fatalf("re-added macd line is Unknown until the next close: %d alerts, want 1", n)
	}
}

// Review hypothesis R4 (found by the stress test): an indicator-only rule is evaluated only on
// candle closes, so a crossing that fired is never reset on the next tick ("true only at the
// moment of crossing"). If another branch of an any becomes true at the next close, the second
// firing is lost.
func TestReviewCrossingResetsOnTheNextTick(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustAddRule("x", []string{"EVAL:C"}, `{"any": [
		{"left": {"indicator": {"name": "sma", "interval": "1min", "time_period": 1}}, "op": "crosses_above", "right": {"value": 1.5}},
		{"left": {"indicator": {"name": "sma", "interval": "1min", "time_period": 1}}, "op": "gt", "right": {"value": 2.5}}]}`)
	h.eval(tk{"EVAL:C", 1.0, 0}, tk{"EVAL:C", 2.0, mnt}, // close 0: sma 1.0
		tk{"EVAL:C", 3.0, 2 * mnt},        // close 1: sma 2.0, crosses 1.5 → fire
		tk{"EVAL:C", 3.0, 2*mnt + 10*sec}, // crossing over: rule false
		tk{"EVAL:C", 3.0, 3 * mnt})        // close 2: sma 3.0 > 2.5 → fires again
	wantTimes(t, h.alertsFor("x"), 2*mnt, 3*mnt)
}

// Review hypothesis R5 (semantics; found by the stress test): Unknown never resets was_true. A
// reference written in Python, where any comparison with NaN (no data yet) is false, re-arms
// any[price gt X, rsi lt 30] each time price drops while rsi is still warming up. The engine
// keeps the rule "true" through any[False, Unknown] and drops the second and third firings.
func TestReviewAnyWithColdIndicatorReArms(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustAddRule("any", []string{"EVAL:K"}, `{"any": [
		{"left": {"price": {}}, "op": "gt", "right": {"value": 1.0}},
		{"left": {"indicator": {"name": "rsi", "interval": "1min", "time_period": 14}}, "op": "lt", "right": {"value": 30}}]}`)
	h.eval(tk{"EVAL:K", 1.1, 0}, tk{"EVAL:K", 0.9, sec}, tk{"EVAL:K", 1.1, 2 * sec}, tk{"EVAL:K", 0.9, 3 * sec}, tk{"EVAL:K", 1.1, 4 * sec})
	wantTimes(t, h.alertsFor("any"), 0, 2*sec, 4*sec)
}
