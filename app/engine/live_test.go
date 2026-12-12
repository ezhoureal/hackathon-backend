package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"hackathon-backend/app/marketdata"
	"hackathon-backend/app/marketdata/marketdatatest"
	"hackathon-backend/app/rule"
)

func TestLiveRestartNoRepeatAndUnknownPrev(t *testing.T) {
	h := newHarness(t)
	h.clock.Set(t0.Add(10 * sec))
	h.start()
	h.mustAddRule("gt", []string{"BTC/USD"}, `{"left": {"price": {}}, "op": "gt", "right": {"value": 0}}`)
	h.mustAddRule("x", []string{"BTC/USD"}, `{"left": {"price": {}}, "op": "crosses_above", "right": {"value": 1.0}}`)
	if h.stream.Refs["BTC/USD"] != 1 {
		t.Fatalf("refs = %v", h.stream.Refs)
	}
	h.live(tk{"BTC/USD", 0.9, sec}, tk{"BTC/USD", 1.1, 2 * sec}, tk{"BTC/USD", 0.9, 3 * sec})
	h.live(tk{"BTC/USD", 0.95, 2 * sec}) // stale: dropped
	wantTimes(t, h.alertsFor("gt"), sec)
	wantTimes(t, h.alertsFor("x"), 2*sec)

	h.restart()
	if h.stream.Refs["BTC/USD"] != 1 {
		t.Fatalf("not resubscribed after restart: %v", h.stream.Refs)
	}
	// Live prices are not persisted: 0.9 (before the crash) → 1.2 is not a known crossing (D5).
	h.live(tk{"BTC/USD", 1.2, 5 * sec})
	h.live(tk{"BTC/USD", 0.8, 6 * sec}, tk{"BTC/USD", 1.3, 7 * sec})
	wantTimes(t, h.alertsFor("gt"), sec) // no repeat
	wantTimes(t, h.alertsFor("x"), 2*sec, 7*sec)
}

func warmBars(start time.Time, n int, iv time.Duration) []marketdata.Candle {
	bars := make([]marketdata.Candle, n)
	for i := range bars {
		p := 1.0 + float64(i)*0.001
		bars[i] = marketdata.Candle{Start: start.Add(time.Duration(i) * iv), Open: p, High: p, Low: p, Close: p}
	}
	return bars
}

// Indicator rules are Unknown while their series is cold, fire once when the warm-up lands,
// never again while true — including after a restart and its backfill.
func TestLiveIndicatorWarmupNoDuplicate(t *testing.T) {
	h := newHarness(t)
	fake := marketdatatest.NewClient()
	// 30 closed 1min bars 14:30..14:59 plus the in-progress 15:00 bar (L8: included).
	fake.Series["EUR/USD|1min"] = warmBars(t0.Add(-30*mnt), 31, time.Minute)
	gate := &gatedClient{Client: fake, gate: make(chan struct{})}
	h.client = gate
	h.clock.Set(t0.Add(30 * sec))
	h.start()
	h.mustAddRule("sma", []string{"EUR/USD"}, `{"left": {"indicator": {"name": "sma", "interval": "1min", "time_period": 5}}, "op": "gt", "right": {"value": 0}}`)
	h.mustAddRule("smax", []string{"EUR/USD"}, `{"left": {"indicator": {"name": "sma", "interval": "1min", "time_period": 5}}, "op": "crosses_above", "right": {"value": 0}}`)
	h.live(tk{"EUR/USD", 1.05, 31 * sec})
	if n := len(h.alerts()); n != 0 {
		t.Fatalf("cold indicator fired: %d", n)
	}
	close(gate.gate)
	waitFor(t, h, func() bool { return len(h.alertsFor("sma")) == 1 })
	wantTimes(t, h.alertsFor("sma"), 0) // end of the newest closed bar (14:59 + 1min)
	if got := h.alertsFor("sma")[0].values["sma(time_period=5)@1min"]; got < 1.026 || got > 1.028 {
		t.Errorf("sma value %v, want ≈1.027 (mean of the last 5 API closes)", got)
	}

	// Timer close of the 15:00 bar (merged API open bar + local tick): still true, no new alert.
	h.clock.Set(t0.Add(mnt + Grace))
	h.do(func() { h.eng.onTimer() })
	h.sync()
	if got := h.candles("EUR/USD", marketdata.Min1); len(got) == 0 || got[len(got)-1].start != 0 || got[len(got)-1].cls != 1.05 {
		t.Fatalf("15:00 bar not closed by the timer with the local close: %v", got[len(got)-1:])
	}
	// Late event for the bucket the timer just closed: it is that candle's final close.
	h.live(tk{"EUR/USD", 1.07, 59 * sec})
	if got := h.candles("EUR/USD", marketdata.Min1); got[len(got)-1].cls != 1.07 {
		t.Fatalf("late event did not correct the closed candle: %v", got[len(got)-1])
	}

	h.restart() // contiguous restore: warm at once; backfill (gate already open) merges again
	h.live(tk{"EUR/USD", 1.06, mnt + 10*sec})
	h.clock.Set(t0.Add(2*mnt + Grace))
	h.do(func() { h.eng.onTimer() })
	h.sync()
	time.Sleep(20 * time.Millisecond)
	h.sync()
	wantTimes(t, h.alertsFor("sma"), 0)
	if n := len(h.alertsFor("smax")); n != 0 {
		t.Fatalf("crosses fired on warm-up/merge: %d", n)
	}
}

func waitFor(t testing.TB, h *harness, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(5 * time.Millisecond)
		h.sync()
	}
}

func TestRefcountedSpecsAndSymbols(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.stream.Cap = 1
	sma := `{"left": {"indicator": {"name": "sma", "interval": "5min", "time_period": 3}}, "op": "gt", "right": {"value": 0}}`
	h.mustAddRule("a", []string{"BTC/USD"}, sma)
	h.mustAddRule("b", []string{"BTC/USD"}, sma)
	err := h.addRule("c", []string{"ETH/USD"}, sma)
	var rej *rule.RejectedError
	if !errors.As(err, &rej) {
		t.Fatalf("over the WS cap: err = %v, want rule.Reject", err)
	}
	inspect := func() (refs int, series bool, sym bool) {
		h.do(func() {
			s := h.eng.symbols["BTC/USD"]
			if s == nil {
				return
			}
			sym = true
			if ser := s.series[marketdata.Min5]; ser != nil {
				series = true
				for _, r := range ser.specs {
					refs += r.refs
				}
			}
		})
		return
	}
	if refs, _, _ := inspect(); refs != 2 || h.stream.Refs["BTC/USD"] != 1 || len(h.stream.Refs) != 1 {
		t.Fatalf("refs = %d, stream = %v", refs, h.stream.Refs)
	}
	_ = h.eng.RemoveRule(context.Background(), "a")
	_ = h.eng.RemoveRule(context.Background(), "a") // idempotent
	if refs, series, _ := inspect(); refs != 1 || !series {
		t.Fatalf("after one remove: refs = %d series = %v", refs, series)
	}
	_ = h.eng.RemoveRule(context.Background(), "b")
	if _, _, sym := inspect(); sym || len(h.stream.Refs) != 0 {
		t.Fatalf("symbol kept after last rule: %v %v", sym, h.stream.Refs)
	}
}

func TestDailyRulesAreIgnored(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustAddRule("d", []string{"AAPL"}, `{"left": {"indicator": {"name": "rsi", "interval": "1day", "time_period": 14}}, "op": "lt", "right": {"value": 30}}`)
	h.do(func() {
		if len(h.eng.symbols) != 0 || len(h.eng.rules) != 0 {
			t.Errorf("daily rule registered in the stream engine")
		}
	})
	if len(h.stream.Refs) != 0 {
		t.Fatalf("daily rule subscribed: %v", h.stream.Refs)
	}
}

// An event stamped with an older feed minute corrects that closed candle's close and
// replays its indicators; it is not a new latest price (organisers' Q&A).
func TestLiveOlderMinuteCorrectsClosedCandle(t *testing.T) {
	h := newHarness(t)
	fake := marketdatatest.NewClient()
	fake.Series["BTC/USD|1min"] = warmBars(t0.Add(-30*mnt), 31, time.Minute)
	h.client = fake
	h.clock.Set(t0.Add(10 * sec))
	h.start()
	h.mustAddRule("sma", []string{"BTC/USD"}, `{"left": {"indicator": {"name": "sma", "interval": "1min", "time_period": 2}}, "op": "gt", "right": {"value": 0}}`)
	send := func(price float64, minute, at time.Duration) {
		h.stream.Send(marketdata.Tick{Symbol: "BTC/USD", Price: price, Minute: t0.Add(minute), At: t0.Add(at)})
		h.sync()
	}
	key := "sma(time_period=2)@1min"
	waitFor(t, h, func() bool {
		ok := false
		h.do(func() { _, ok = h.eng.symbols["BTC/USD"].cur.Indicators[key] })
		return ok
	})
	send(2.0, 0, 10*sec)      // 15:00 bucket
	send(3.0, mnt, mnt+5*sec) // 15:01: closes 15:00 with close 2.0
	waitFor(t, h, func() bool {
		got := h.candles("BTC/USD", marketdata.Min1)
		return len(got) > 0 && got[len(got)-1].start == 0
	})
	send(2.5, 0, mnt+6*sec) // correction for 15:00, arriving during 15:01
	got := h.candles("BTC/USD", marketdata.Min1)
	if last := got[len(got)-1]; last.start != 0 || last.cls != 2.5 {
		t.Fatalf("15:00 candle not corrected: %+v", last)
	}
	var price, sma float64
	h.do(func() {
		s := h.eng.symbols["BTC/USD"]
		price, sma = s.cur.Price, s.cur.Indicators[key]
	})
	if price != 3.0 {
		t.Errorf("correction changed the latest price to %v, want 3.0", price)
	}
	// 14:59 close from the warm-up bars is 1.029; the corrected 15:00 close is 2.5.
	if want := (1.029 + 2.5) / 2; sma < want-1e-9 || sma > want+1e-9 {
		t.Errorf("sma after correction = %v, want %v", sma, want)
	}
}

// A correction re-judges crossings against the bar before the corrected one: a corrected
// close that stays on the same side of the threshold as bar N-1 is no crossing, even if it
// moved the value back across the threshold relative to the uncorrected bar N.
func TestCorrectionDoesNotFakeACrossing(t *testing.T) {
	h := newHarness(t)
	fake := marketdatatest.NewClient()
	fake.Series["BTC/USD|1min"] = warmBars(t0.Add(-30*mnt), 31, time.Minute)
	h.client = fake
	h.clock.Set(t0.Add(10 * sec))
	h.start()
	h.mustAddRule("below", []string{"BTC/USD"}, `{"left": {"indicator": {"name": "sma", "interval": "1min", "time_period": 2}}, "op": "crosses_below", "right": {"value": 1.5}}`)
	key := "sma(time_period=2)@1min"
	waitFor(t, h, func() bool {
		ok := false
		h.do(func() { _, ok = h.eng.symbols["BTC/USD"].cur.Indicators[key] })
		return ok
	})
	send := func(price float64, minute, at time.Duration) {
		h.stream.Send(marketdata.Tick{Symbol: "BTC/USD", Price: price, Minute: t0.Add(minute), At: t0.Add(at)})
		h.sync()
	}
	send(2.0, 0, 10*sec)      // 15:00
	send(3.0, mnt, mnt+5*sec) // closes 15:00: sma ≈ 1.51 (above 1.5; bar N-1 sma ≈ 1.03)
	waitFor(t, h, func() bool {
		got := h.candles("BTC/USD", marketdata.Min1)
		return len(got) > 0 && got[len(got)-1].start == 0
	})
	send(1.9, 0, mnt+6*sec) // corrected 15:00: sma ≈ 1.46, below 1.5 like bar N-1 → no crossing
	h.sync()
	if got := h.alertsFor("below"); len(got) != 0 {
		t.Fatalf("correction produced a fake crosses_below: %+v", got)
	}
}

// A late live tick for the bucket the timer just closed corrects that candle; crossings are
// then re-judged against bar N-1, exactly like an older-minute correction (series.before).
func TestLateTickAfterTimerCloseDoesNotFakeACrossing(t *testing.T) {
	h := newHarness(t)
	fake := marketdatatest.NewClient()
	fake.Series["BTC/USD|1min"] = warmBars(t0.Add(-30*mnt), 31, time.Minute) // closes ≈1.00..1.03
	h.client = fake
	h.clock.Set(t0.Add(10 * sec))
	h.start()
	h.mustAddRule("up", []string{"BTC/USD"}, `{"left": {"indicator": {"name": "sma", "interval": "1min", "time_period": 2}}, "op": "crosses_above", "right": {"value": 1.5}}`)
	key := "sma(time_period=2)@1min"
	waitFor(t, h, func() bool {
		ok := false
		h.do(func() { _, ok = h.eng.symbols["BTC/USD"].cur.Indicators[key] })
		return ok
	})
	closeBar := func(end time.Duration) {
		h.clock.Set(t0.Add(end + Grace))
		h.do(func() { h.eng.onTimer() })
		h.sync()
	}
	h.live(tk{"BTC/USD", 2.0, 20 * sec}) // 15:00 bar
	closeBar(mnt)                        // sma ≈ 1.51: a real crossing above 1.5
	if n := len(h.alertsFor("up")); n != 1 {
		t.Fatalf("real crossing: %d alerts, want 1", n)
	}
	h.live(tk{"BTC/USD", 0.9, mnt + 10*sec}) // 15:01 bar
	closeBar(2 * mnt)                        // sma = 1.45: below
	h.live(tk{"BTC/USD", 2.2, mnt + 59*sec}) // late event for 15:01: sma = 2.1 (bar N-1 was 1.51 → no crossing)
	if got := h.candles("BTC/USD", marketdata.Min1); got[len(got)-1].cls != 2.2 {
		t.Fatalf("late tick did not correct the closed 15:01 candle: %v", got[len(got)-1])
	}
	if n := len(h.alertsFor("up")); n != 1 {
		t.Fatalf("late tick produced a fake crosses_above: %d alerts, want 1", n)
	}
}
