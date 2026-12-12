package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"hackathon-backend/app/marketdata"
)

const crossAbove = `{"left": {"price": {}}, "op": "crosses_above", "right": {"value": 1.085}}`

func TestPriceCrossFiresOncePerCrossing(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustAddRule("r1", []string{"EVAL:A"}, crossAbove)
	h.eval(tk{"EVAL:A", 1.0849, 120 * ms}, tk{"EVAL:A", 1.0852, 480 * ms}) // cross
	h.eval(tk{"EVAL:A", 1.0853, sec})                                      // still above: no cross
	h.eval(tk{"EVAL:A", 1.0850, 2 * sec}, tk{"EVAL:A", 1.0850, 2 * sec})   // equal timestamps allowed
	h.eval(tk{"EVAL:A", 1.0860, 3 * sec})                                  // cross again
	got := h.alertsFor("r1")
	wantTimes(t, got, 480*ms, 3*sec)
	if got[0].values["price"] != 1.0852 {
		t.Errorf("values = %v", got[0].values)
	}
}

func TestNoCrossWithoutPreviousTick(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustAddRule("r1", []string{"EVAL:A"}, crossAbove)
	h.eval(tk{"EVAL:A", 1.09, 0}, tk{"EVAL:A", 1.10, sec})
	wantTimes(t, h.alertsFor("r1"))
}

// A crossing branch skipped by short-circuit must not keep stale state: crosses are pure
// functions of the symbol's (prev, cur) snapshots (D5).
func TestShortCircuitDoesNotLeaveStalePrev(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustAddRule("all", []string{"EVAL:A"}, `{"all": [
		{"left": {"price": {}}, "op": "lt", "right": {"value": 1.5}},
		{"left": {"price": {}}, "op": "crosses_above", "right": {"value": 1.0}}]}`)
	h.mustAddRule("any", []string{"EVAL:A"}, `{"any": [
		{"left": {"price": {}}, "op": "gt", "right": {"value": 1.5}},
		{"left": {"price": {}}, "op": "crosses_above", "right": {"value": 1.0}}]}`)
	h.eval(tk{"EVAL:A", 0.9, 0}) // all: lt true, cross Unknown → Unknown
	h.eval(tk{"EVAL:A", 2.0, sec})
	// all: lt false → cross skipped. any: gt true → fires, cross skipped.
	h.eval(tk{"EVAL:A", 1.2, 2 * sec})
	// prev snapshot is 2.0, so 2.0 → 1.2 is no crossing. A per-node "last value" would have
	// remembered 0.9 and fired "all" here.
	wantTimes(t, h.alertsFor("all"))
	wantTimes(t, h.alertsFor("any"), sec)
	h.eval(tk{"EVAL:A", 0.9, 3 * sec}, tk{"EVAL:A", 1.1, 4 * sec}) // real crossing
	wantTimes(t, h.alertsFor("all"), 4*sec)
	wantTimes(t, h.alertsFor("any"), sec, 4*sec)
}

func TestEvalBatchIsAllOrNothing(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustAddRule("r1", []string{"EVAL:A", "EVAL:B"}, `{"left": {"price": {}}, "op": "gt", "right": {"value": 0}}`)
	cases := []struct {
		name  string
		ticks []tk
		want  string
	}{
		{"out of order in batch", []tk{{"EVAL:A", 1, sec}, {"EVAL:B", 1, sec}, {"EVAL:A", 1, 500 * ms}},
			"ticks[2]: EVAL:A timestamp 2026-12-12T15:00:00.500Z is before the previous tick 2026-12-12T15:00:01.000Z"},
		{"non-EVAL symbol", []tk{{"EVAL:A", 1, sec}, {"EUR/USD", 1, sec}},
			`ticks[1]: symbol "EUR/USD" is not an EVAL: symbol`},
	}
	for _, c := range cases {
		_, err := h.eng.ApplyEvalTicks(context.Background(), ticks(c.ticks...))
		var inv *InvalidTicksError
		if !errors.As(err, &inv) || !strings.HasPrefix(inv.Msg, c.want) {
			t.Fatalf("%s: err = %v, want prefix %q", c.name, err, c.want)
		}
	}
	if n := len(h.alerts()); n != 0 {
		t.Fatalf("rejected batches wrote %d alerts", n)
	}
	if n := h.count(`SELECT COUNT(*) FROM eval_symbol_state`); n != 0 {
		t.Fatalf("rejected batches wrote eval state")
	}
	// Nothing advanced the symbols' clocks: a tick earlier than the rejected ones is accepted.
	h.eval(tk{"EVAL:A", 1, 100 * ms})
	wantTimes(t, h.alertsFor("r1"), 100*ms)
}

func TestEvalOutOfOrderAgainstEngineState(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.eval(tk{"EVAL:A", 1, 480 * ms})
	_, err := h.eng.ApplyEvalTicks(context.Background(), ticks(tk{"EVAL:A", 1, 100 * ms}))
	want := "ticks[0]: EVAL:A timestamp 2026-12-12T15:00:00.100Z is before the previous tick 2026-12-12T15:00:00.480Z"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	h.eval(tk{"EVAL:A", 1, 480 * ms}) // equal is fine
	h.restart()                       // and the check survives a restart
	if _, err := h.eng.ApplyEvalTicks(context.Background(), ticks(tk{"EVAL:A", 1, 100 * ms})); err == nil || err.Error() != want {
		t.Fatalf("after restart err = %v, want %q", err, want)
	}
}

type candle struct {
	start          time.Duration
	o, hi, lo, cls float64
}

func (h *harness) candles(sym string, iv marketdata.Interval) []candle {
	h.t.Helper()
	rows, err := h.st.Candles(context.Background(), sym, string(iv), 1000)
	if err != nil {
		h.t.Fatal(err)
	}
	out := make([]candle, len(rows))
	for i, r := range rows {
		out[i] = candle{r.Start.Sub(t0), r.Open, r.High, r.Low, r.Close}
	}
	return out
}

func TestEvalCandleCloseSemantics(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.eval(tk{"EVAL:C", 1, 10 * sec}, tk{"EVAL:C", 3, 40 * sec}, tk{"EVAL:C", 2, 50 * sec})
	if got := h.candles("EVAL:C", marketdata.Min1); len(got) != 0 {
		t.Fatalf("no candle may close before a tick of the next bucket: %v", got)
	}
	h.eval(tk{"EVAL:C", 5, 3*mnt + 5*sec}) // gap 15:01–15:02: no synthetic bars
	want1 := []candle{{0, 1, 3, 1, 2}}
	if got := h.candles("EVAL:C", marketdata.Min1); !equalCandles(got, want1) {
		t.Fatalf("1min = %v, want %v", got, want1)
	}
	if got := h.candles("EVAL:C", marketdata.Min5); len(got) != 0 {
		t.Fatalf("5min closed early: %v", got)
	}
	h.eval(tk{"EVAL:C", 4, 5 * mnt}) // closes 1min 15:03 and 5min 15:00
	want1 = append(want1, candle{3 * mnt, 5, 5, 5, 5})
	if got := h.candles("EVAL:C", marketdata.Min1); !equalCandles(got, want1) {
		t.Fatalf("1min = %v, want %v", got, want1)
	}
	if got, want := h.candles("EVAL:C", marketdata.Min5), []candle{{0, 1, 5, 1, 5}}; !equalCandles(got, want) {
		t.Fatalf("5min = %v, want %v", got, want)
	}
	if got := h.candles("EVAL:C", marketdata.Hour1); len(got) != 0 {
		t.Fatalf("1h closed early: %v", got)
	}
}

func equalCandles(a, b []candle) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// An indicator rule is Unknown until its candles exist, fires on the tick that closes the bar
// (with that tick's timestamp), and does not fire again while it stays true.
func TestEvalIndicatorRuleUnknownThenFiresOnce(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustAddRule("sma", []string{"EVAL:B"}, `{"left": {"indicator": {"name": "sma", "interval": "1min", "time_period": 2}}, "op": "gt", "right": {"value": 2.5}}`)
	for i, p := range []float64{1, 2, 3, 4, 5, 6, 7} {
		h.eval(tk{"EVAL:B", p, time.Duration(i) * mnt}, tk{"EVAL:B", p, time.Duration(i)*mnt + 30*sec})
	}
	// closes: 1, 2 → sma 1.5; 3 → 2.5 (not gt); 4 → 3.5 fires at the tick opening 15:04.
	got := h.alertsFor("sma")
	wantTimes(t, got, 4*mnt)
	if v := got[0].values["sma(time_period=2)@1min"]; v != 3.5 {
		t.Errorf("values = %v", got[0].values)
	}
}

// price crosses_above sma: crossings from either side (price moving over a flat SMA, or the
// SMA moving under a flat price on a close).
func TestPriceVersusIndicatorCross(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustAddRule("x", []string{"EVAL:X"}, `{"left": {"price": {}}, "op": "crosses_above", "right": {"indicator": {"name": "sma", "interval": "1min", "time_period": 1}}}`)
	h.eval(tk{"EVAL:X", 10, 0}, tk{"EVAL:X", 5, mnt}) // sma = 10 after 15:00 closes; price 5 below
	h.eval(tk{"EVAL:X", 11, mnt + sec})               // price crosses the flat SMA
	wantTimes(t, h.alertsFor("x"), mnt+sec)
	h.eval(tk{"EVAL:X", 4, mnt + 2*sec}) // below again (resets)
	// One tick closes 15:01 (sma → 4) and moves price to 4.5: prev (4 vs 10), cur (4.5 vs 4).
	h.eval(tk{"EVAL:X", 4.5, 2 * mnt})
	wantTimes(t, h.alertsFor("x"), mnt+sec, 2*mnt)
}

func TestEvalRestartContinuesExactly(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustAddRule("gt", []string{"EVAL:R"}, `{"left": {"price": {}}, "op": "gt", "right": {"value": 1}}`)
	h.mustAddRule("x", []string{"EVAL:R"}, `{"left": {"price": {}}, "op": "crosses_above", "right": {"value": 1}}`)
	h.mustAddRule("sma", []string{"EVAL:R"}, `{"left": {"indicator": {"name": "sma", "interval": "1min", "time_period": 2}}, "op": "crosses_above", "right": {"value": 1.5}}`)
	h.eval(tk{"EVAL:R", 0.5, 0}, tk{"EVAL:R", 1.5, 10 * sec}, tk{"EVAL:R", 0.9, 20 * sec}, tk{"EVAL:R", 1.0, mnt})
	wantTimes(t, h.alertsFor("gt"), 10*sec)
	wantTimes(t, h.alertsFor("x"), 10*sec)

	h.restart()
	// EVAL keeps its snapshot: 1.0 → 1.2 is a crossing, and gt (was false since 0.9) fires once.
	h.eval(tk{"EVAL:R", 1.2, mnt + sec}, tk{"EVAL:R", 1.3, mnt + 2*sec})
	wantTimes(t, h.alertsFor("gt"), 10*sec, mnt+sec)
	wantTimes(t, h.alertsFor("x"), 10*sec, mnt+sec)
	// The 15:01 bar opened before the restart (O=1.0) continues; closing it gives sma(0.9, 1.3) = 1.1,
	// then 15:02 (close 2.0) gives 1.65: a crossing of 1.5 computed across the restart.
	h.eval(tk{"EVAL:R", 2.0, 2 * mnt}, tk{"EVAL:R", 2.0, 3 * mnt})
	wantTimes(t, h.alertsFor("sma"), 3*mnt)
	if got, want := h.candles("EVAL:R", marketdata.Min1)[1], (candle{mnt, 1.0, 1.3, 1.0, 1.3}); got != want {
		t.Fatalf("15:01 bar = %v, want %v", got, want)
	}
	h.restart()
	h.eval(tk{"EVAL:R", 2.0, 3*mnt + sec})
	if n := len(h.alerts()); n != 5 {
		t.Fatalf("restart repeated alerts: %d", n)
	}
}

// The public stream cases S01–S05, run on EVAL: symbols through the same tick path.
func TestPublicStreamCasesViaEvalTicks(t *testing.T) {
	raw, err := os.ReadFile("../../evals/public_cases.json")
	if err != nil {
		t.Skip("public cases not found:", err)
	}
	var doc struct {
		Stream []struct {
			ID   string `json:"id"`
			Rule struct {
				Condition json.RawMessage `json:"condition"`
			} `json:"rule"`
			Expected int `json:"expected_count"`
		} `json:"stream"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	h.start()
	// Half the symbols already have ticks when the rule is created (like a live symbol shared
	// with earlier rules), half are new.
	h.eval(tk{"EVAL:S01", 100, 0}, tk{"EVAL:S03", 100, 0}, tk{"EVAL:S05", 1.08, 0})
	for _, c := range doc.Stream {
		h.mustAddRule(c.ID, []string{"EVAL:" + c.ID}, string(c.Rule.Condition))
	}
	for i := 1; i <= 30; i++ {
		var batch []tk
		for _, c := range doc.Stream {
			batch = append(batch, tk{"EVAL:" + c.ID, 100 + float64(i%7), time.Duration(i) * 7 * sec})
		}
		h.eval(batch...)
	}
	h.restart()
	h.eval(tk{"EVAL:S01", 101, time.Hour}, tk{"EVAL:S04", 101, time.Hour}, tk{"EVAL:S05", 101, time.Hour})
	for _, c := range doc.Stream {
		if got := len(h.alertsFor(c.ID)); got != c.Expected {
			t.Errorf("%s: %d alerts, want %d", c.ID, got, c.Expected)
		}
	}
}
