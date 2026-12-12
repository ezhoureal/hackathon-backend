package backtest

import (
	"fmt"
	"maps"
	"sort"
	"strings"
	"time"

	"hackathon-backend/app/condition"
	"hackathon-backend/app/indicator"
	"hackathon-backend/app/marketdata"
)

// DateLayout is the format of a daily triggered_at.
const DateLayout = "2006-01-02"

// Bar is one closed daily candle as the evaluator sees it.
type Bar struct {
	Date string // DateLayout, the candle's own (exchange) date
	Snap condition.Snapshot
}

// Alert is one firing in a backtest.
type Alert struct {
	Symbol      string             `json:"symbol"`
	TriggeredAt string             `json:"triggered_at"`
	Values      map[string]float64 `json:"values"`
}

// ClosedBars keeps the candles that are closed at now in market m, oldest first, one per
// date (a later duplicate wins). The candle's date is taken from Start as returned (the
// exchange timezone, ruling L8).
func ClosedBars(cs []marketdata.Candle, m Market, now time.Time) []marketdata.Candle {
	byDate := map[string]marketdata.Candle{}
	for _, c := range cs {
		if !now.Before(m.ClosesAt(c.Start)) {
			byDate[c.Start.Format(DateLayout)] = c
		}
	}
	out := make([]marketdata.Candle, 0, len(byDate))
	for _, c := range byDate {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Format(DateLayout) < out[j].Start.Format(DateLayout) })
	return out
}

// Snapshots computes one snapshot per closed candle: price = close, and every local
// indicator in specs (others are skipped; see ApplyRemote). A value is absent until the
// indicator has its lookback (Unknown).
func Snapshots(cs []marketdata.Candle, specs []indicator.Spec) []Bar {
	bank := indicator.NewBank()
	cur := map[string]float64{}
	for _, s := range specs {
		if s.Local() {
			_ = bank.Acquire(s, cur) // cannot fail for a local spec
		}
	}
	bars := make([]Bar, len(cs))
	for i, c := range cs {
		bank.Push(c.Close, cur)
		bars[i] = Bar{
			Date: c.Start.Format(DateLayout),
			Snap: condition.Snapshot{Price: c.Close, HasPrice: true, Indicators: maps.Clone(cur)},
		}
	}
	return bars
}

// ApplyRemote writes an API indicator's values into bars by date (L11). Bars without a
// point stay Unknown. The output is spec.Output, or the only output, or the output named
// like the indicator; otherwise the rule must say which one (a *condition.ValidationError).
func ApplyRemote(bars []Bar, spec indicator.Spec, pts []marketdata.IndicatorPoint) error {
	if len(pts) == 0 {
		return nil
	}
	out := spec.Output
	if out == "" {
		names := outputNames(pts)
		switch {
		case len(names) == 1:
			out = names[0]
		case contains(names, spec.Name):
			out = spec.Name
		default:
			return &condition.ValidationError{Reason: fmt.Sprintf(
				"indicator %s returns several outputs (%s); add \"output\" to the indicator to pick one",
				spec.Name, strings.Join(names, ", "))}
		}
	} else if names := outputNames(pts); !contains(names, out) {
		return &condition.ValidationError{Reason: fmt.Sprintf(
			"indicator %s has no output %q; it returns %s", spec.Name, out, strings.Join(names, ", "))}
	}
	byDate := make(map[string]float64, len(pts))
	for _, p := range pts {
		if v, ok := p.Values[out]; ok {
			byDate[p.Start.Format(DateLayout)] = v
		}
	}
	key := spec.Key()
	for i := range bars {
		if v, ok := byDate[bars[i].Date]; ok {
			if bars[i].Snap.Indicators == nil {
				bars[i].Snap.Indicators = map[string]float64{}
			}
			bars[i].Snap.Indicators[key] = v
		}
	}
	return nil
}

func outputNames(pts []marketdata.IndicatorPoint) []string {
	seen := map[string]bool{}
	for _, p := range pts {
		for k := range p.Values {
			seen[k] = true
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// Walk replays c over all bars from the first one with the live edge rule
// (condition.Edge, starting not-true) and returns the firings at index ≥ from. Replaying
// the history before the window gives crossings their prev and the window its starting
// state, exactly as a rule that had been running.
func Walk(c condition.Condition, bars []Bar, from int, f condition.FieldSource, symbol string) []Alert {
	var out []Alert
	was := false
	for i := range bars {
		var prev *condition.Snapshot
		if i > 0 {
			prev = &bars[i-1].Snap
		}
		cur := &bars[i].Snap
		fire, next := condition.Edge(was, c.Eval(prev, cur, f, symbol))
		was = next
		if fire && i >= from {
			out = append(out, Alert{Symbol: symbol, TriggeredAt: bars[i].Date, Values: c.Values(cur, f, symbol)})
		}
	}
	return out
}
