package backtest

import (
	"context"
	"reflect"
	"sort"
	"testing"
	"time"

	"hackathon-backend/app/condition"
)

func alertSet(as []Alert) []string {
	out := []string{}
	for _, a := range as {
		out = append(out, a.Symbol+" "+a.TriggeredAt)
	}
	sort.Strings(out)
	return out
}

func expectedSet(c pubCase) []string {
	out := []string{}
	for _, e := range c.Expected {
		out = append(out, e.Symbol+" "+e.Date)
	}
	sort.Strings(out)
	return out
}

// TestPublicCasesThroughService runs every public daily and fundamentals case through the
// real backtest path (fake client → ClosedBars → local indicators → fields → Walk).
func TestPublicCasesThroughService(t *testing.T) {
	pc, cases := loadPublic(t)
	svc := NewService(nil, publicClient(t, pc), func() time.Time { return publicNow }, nil)
	pass := 0
	for _, c := range cases {
		cond, deps, err := condition.Parse(c.Rule.Condition)
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		got, err := svc.RunRule(context.Background(), Rule{Symbols: c.Rule.Symbols, Cond: cond, Deps: deps}, c.Days)
		if err != nil {
			t.Errorf("%s: %v", c.ID, err)
			continue
		}
		if g, w := alertSet(got), expectedSet(c); !reflect.DeepEqual(g, w) {
			t.Errorf("%s: got %v, want %v", c.ID, g, w)
			continue
		}
		for _, a := range got {
			if _, ok := a.Values["price"]; !ok && deps.Price {
				t.Errorf("%s: alert without price value: %v", c.ID, a.Values)
			}
		}
		pass++
	}
	t.Logf("service path: %d/%d public daily+fundamentals cases pass", pass, len(cases))
}

// TestPublicCasesWithAPIValues evaluates every case on snapshots built directly from the
// API's published close/rsi_14/sma_20 — isolating condition semantics and the edge walk
// from indicator math.
func TestPublicCasesWithAPIValues(t *testing.T) {
	pc, cases := loadPublic(t)
	pass := 0
	for _, c := range cases {
		cond, _, err := condition.Parse(c.Rule.Condition)
		if err != nil {
			t.Fatal(err)
		}
		var got []Alert
		for _, sym := range c.Rule.Symbols {
			rows := pc.Candles[sym]
			bars := make([]Bar, len(rows))
			from := -1
			for i, r := range rows {
				bars[i] = Bar{Date: r.Date, Snap: condition.Snapshot{Price: r.Close, HasPrice: true, Indicators: map[string]float64{
					"rsi(time_period=14)@1day": r.RSI, "sma(time_period=20)@1day": r.SMA}}}
				if r.Date == pc.Windows[sym].From {
					from = i
				}
			}
			if from < 0 || len(rows)-from != c.Days {
				t.Fatalf("%s %s: window start %d of %d", c.ID, sym, from, len(rows))
			}
			docs := docFields{"earnings": {ready: true}}
			if raw, ok := pc.Earnings[sym]; ok {
				v, _ := condition.DecodeDoc(raw)
				docs["earnings"] = doc{ready: true, v: v}
			}
			got = append(got, Walk(cond, bars, from, docs, sym)...)
		}
		if g, w := alertSet(got), expectedSet(c); !reflect.DeepEqual(g, w) {
			t.Errorf("%s: got %v, want %v", c.ID, g, w)
			continue
		}
		pass++
	}
	t.Logf("API-values path: %d/%d public daily+fundamentals cases pass", pass, len(cases))
}
