package condition

import (
	"sort"

	"hackathon-backend/app/indicator"
	"hackathon-backend/app/marketdata"
)

// Mode says how a rule runs (ruling L2).
type Mode int8

// Modes. A rule is daily iff it references a 1day indicator or a field; news if {"news": {}}; otherwise stream.
const (
	ModeStream Mode = iota + 1
	ModeDaily
	ModeNews
)

func (m Mode) String() string {
	switch m {
	case ModeDaily:
		return "daily"
	case ModeNews:
		return "news"
	default:
		return "stream"
	}
}

// IndicatorSpec is the contract name for indicator.Spec.
type IndicatorSpec = indicator.Spec

// Deps is everything a parsed condition needs. All slices are deduplicated and sorted.
type Deps struct {
	Price      bool                  // uses {"price": {}}
	Indicators []IndicatorSpec       // by Key(); local and API (see Spec.Local)
	Fields     []string              // full field paths, e.g. "earnings.earnings.0.surprise_prc"
	Endpoints  []string              // first segments of Fields, e.g. "earnings"
	Intervals  []marketdata.Interval // of Indicators
	Mode       Mode
	// Cross: some comparison is crosses_above/crosses_below. A crossing is true only at one
	// tick, so the rule must be re-judged on the next tick even if no input changed.
	Cross bool
}

// Daily reports whether the rule is evaluated by the daily scheduler (L2, L3).
// Rules on EVAL: symbols must not be daily (the rule service returns 400).
func (d Deps) Daily() bool { return d.Mode == ModeDaily }

// News reports whether the rule is a press-releases event rule (L5).
func (d Deps) News() bool { return d.Mode == ModeNews }

// Kind is "daily", "news", or "stream", for storage and API output.
func (d Deps) Kind() string { return d.Mode.String() }

// Backtestable reports whether the rule can be replayed on daily candles: anything
// without intraday indicators (price-only stream rules included), excluding news rules.
func (d Deps) Backtestable() bool {
	if d.Mode == ModeNews {
		return false
	}
	for _, iv := range d.Intervals {
		if iv != marketdata.Day1 {
			return false
		}
	}
	return true
}

// Remote returns the indicator specs fetched from the Twelve Data indicator endpoint (L11).
func (d Deps) Remote() []IndicatorSpec {
	var out []IndicatorSpec
	for _, s := range d.Indicators {
		if !s.Local() {
			out = append(out, s)
		}
	}
	return out
}

type depsBuilder struct {
	news   bool
	price  bool
	cross  bool
	specs  map[string]IndicatorSpec
	fields map[string]bool
}

func newDepsBuilder() *depsBuilder {
	return &depsBuilder{specs: map[string]IndicatorSpec{}, fields: map[string]bool{}}
}

func (b *depsBuilder) build() Deps {
	if b.news {
		return Deps{Mode: ModeNews, Endpoints: []string{"press_releases"}}
	}
	d := Deps{Price: b.price, Cross: b.cross, Mode: ModeStream}
	ivs := map[marketdata.Interval]bool{}
	for _, s := range b.specs {
		d.Indicators = append(d.Indicators, s)
		ivs[s.Interval] = true
		if s.Interval == marketdata.Day1 {
			d.Mode = ModeDaily
		}
	}
	sort.Slice(d.Indicators, func(i, j int) bool { return d.Indicators[i].Key() < d.Indicators[j].Key() })
	for iv := range ivs {
		d.Intervals = append(d.Intervals, iv)
	}
	sort.Slice(d.Intervals, func(i, j int) bool { return rank(d.Intervals[i]) < rank(d.Intervals[j]) })
	eps := map[string]bool{}
	for f := range b.fields {
		d.Fields = append(d.Fields, f)
		ep, _ := SplitField(f)
		eps[ep] = true
		d.Mode = ModeDaily
	}
	sort.Strings(d.Fields)
	for ep := range eps {
		d.Endpoints = append(d.Endpoints, ep)
	}
	sort.Strings(d.Endpoints)
	return d
}
