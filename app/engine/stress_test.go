package engine

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Differential stress test for /eval/ticks: random nested rules over random EVAL tick streams,
// fed in random batches with kill -9 style restarts, checked against a naive reference that
// implements the README literally (candles from ticks, indicators recomputed from scratch on
// closed candles, crossings against the previous tick, fire on false→true, no data = false).
//
// STRESS_SEEDS=n runs more seeds; STRESS_MACD=talib makes the reference seed MACD like TA-Lib.

// ---- random rule AST, shared by both sides only as data ----

type rOperand struct {
	kind   string // value | price | indicator
	value  float64
	name   string
	iv     time.Duration
	ivName string
	params map[string]float64
	output string
}

type rNode struct {
	op   string // all | any | gt ... crosses_below
	kids []*rNode
	l, r rOperand
}

func (o rOperand) json() any {
	switch o.kind {
	case "value":
		return map[string]any{"value": o.value}
	case "price":
		return map[string]any{"price": map[string]any{}}
	}
	m := map[string]any{"name": o.name, "interval": o.ivName}
	for k, v := range o.params {
		m[k] = v
	}
	if o.output != "" {
		m["output"] = o.output
	}
	return map[string]any{"indicator": m}
}

func (n *rNode) json() any {
	if n.op == "all" || n.op == "any" {
		kids := make([]any, len(n.kids))
		for i, k := range n.kids {
			kids[i] = k.json()
		}
		return map[string]any{n.op: kids}
	}
	return map[string]any{"left": n.l.json(), "op": n.op, "right": n.r.json()}
}

var stressOps = []string{"gt", "gte", "lt", "lte", "crosses_above", "crosses_below"}
var stressIvs = []struct {
	name string
	d    time.Duration
}{{"1min", time.Minute}, {"5min", 5 * time.Minute}, {"1h", time.Hour}}

func q3(x float64) float64 { return math.Round(x*1000) / 1000 }

func genIndicator(rng *rand.Rand) rOperand {
	iv := stressIvs[rng.IntN(len(stressIvs))]
	o := rOperand{kind: "indicator", iv: iv.d, ivName: iv.name, params: map[string]float64{}}
	switch rng.IntN(6) {
	case 0:
		o.name, o.params["time_period"] = "sma", float64(2+rng.IntN(4))
	case 1:
		o.name, o.params["time_period"] = "ema", float64(2+rng.IntN(4))
	case 2:
		o.name, o.params["time_period"] = "rsi", float64(2+rng.IntN(4))
	case 3:
		o.name, o.params["time_period"] = "roc", float64(1+rng.IntN(4))
	case 4:
		o.name = "macd"
		o.params["fast_period"] = float64(2 + rng.IntN(2))
		o.params["slow_period"] = float64(4 + rng.IntN(3))
		o.params["signal_period"] = float64(2 + rng.IntN(2))
		if rng.IntN(4) > 0 {
			o.output = []string{"macd", "macd_signal", "macd_hist"}[rng.IntN(3)]
		}
	default:
		o.name = "bbands"
		o.params["time_period"] = float64(2 + rng.IntN(4))
		o.params["sd"] = []float64{1, 1.5, 2, 2.5}[rng.IntN(4)]
		if rng.IntN(4) > 0 {
			o.output = []string{"upper_band", "middle_band", "lower_band"}[rng.IntN(3)]
		}
	}
	return o
}

// priceLike reports whether an operand lives on the price scale.
func priceLike(o rOperand) bool {
	return o.kind == "price" || o.name == "sma" || o.name == "ema" || o.name == "bbands"
}

func threshold(rng *rand.Rand, o rOperand) float64 {
	switch {
	case priceLike(o):
		return q3(1 + (rng.Float64()-0.5)*0.03)
	case o.name == "rsi":
		return float64(10+rng.IntN(80)) + 0.5
	case o.name == "roc":
		return (rng.Float64() - 0.5) * 0.6
	default: // macd
		return (rng.Float64() - 0.5) * 0.004
	}
}

func genNode(rng *rand.Rand, depth int) *rNode {
	if depth < 4 && rng.Float64() < 0.45 {
		n := &rNode{op: []string{"all", "any"}[rng.IntN(2)]}
		for range 1 + rng.IntN(3) {
			n.kids = append(n.kids, genNode(rng, depth+1))
		}
		return n
	}
	n := &rNode{op: stressOps[rng.IntN(len(stressOps))]}
	if rng.IntN(3) == 0 {
		n.l = rOperand{kind: "price"}
	} else {
		n.l = genIndicator(rng)
	}
	switch rng.IntN(5) {
	case 0: // operand vs operand on the same scale
		if priceLike(n.l) {
			if n.l.kind == "price" || rng.IntN(2) == 0 {
				for {
					if r := genIndicator(rng); priceLike(r) {
						n.r = r
						break
					}
				}
			} else {
				n.r = rOperand{kind: "price"}
			}
			return n
		}
		fallthrough
	default:
		n.r = rOperand{kind: "value", value: threshold(rng, n.l)}
	}
	if rng.IntN(5) == 0 { // constant on the left
		n.l, n.r = n.r, n.l
	}
	return n
}

// ---- reference ----

type refSym struct {
	closes map[time.Duration][]float64
	open   map[time.Duration]time.Time
	last   map[time.Duration]float64
	has    map[time.Duration]bool
	price  float64
	prev   *refSnap
	cur    *refSnap
}

type refSnap struct {
	price float64
	ind   map[string]*float64 // operand key → value (nil = not enough data)
}

func opKey(o rOperand) string {
	b, _ := json.Marshal(o.json())
	return string(b)
}

func smaRef(xs []float64, p int) []float64 {
	out := make([]float64, len(xs))
	for i := range xs {
		if i+1 < p {
			out[i] = math.NaN()
			continue
		}
		s := 0.0
		for _, x := range xs[i+1-p : i+1] {
			s += x
		}
		out[i] = s / float64(p)
	}
	return out
}

func emaRef(xs []float64, p int) []float64 {
	out := make([]float64, len(xs))
	k := 2 / float64(p+1)
	v := math.NaN()
	for i := range xs {
		switch {
		case i+1 < p:
			out[i] = math.NaN()
			continue
		case i+1 == p:
			s := 0.0
			for _, x := range xs[:p] {
				s += x
			}
			v = s / float64(p)
		default:
			v = v + k*(xs[i]-v)
		}
		out[i] = v
	}
	return out
}

func lastOf(xs []float64) *float64 {
	if len(xs) == 0 || math.IsNaN(xs[len(xs)-1]) {
		return nil
	}
	v := xs[len(xs)-1]
	return &v
}

func refIndicator(o rOperand, xs []float64, talib bool) *float64 {
	p := int(o.params["time_period"])
	switch o.name {
	case "sma":
		return lastOf(smaRef(xs, p))
	case "ema":
		return lastOf(emaRef(xs, p))
	case "roc":
		if len(xs) < p+1 || xs[len(xs)-1-p] == 0 {
			return nil
		}
		v := 100 * (xs[len(xs)-1] - xs[len(xs)-1-p]) / xs[len(xs)-1-p]
		return &v
	case "rsi":
		if len(xs) < p+1 {
			return nil
		}
		var g, l float64
		for i := 1; i <= p; i++ {
			d := xs[i] - xs[i-1]
			g += math.Max(d, 0)
			l += math.Max(-d, 0)
		}
		g, l = g/float64(p), l/float64(p)
		for i := p + 1; i < len(xs); i++ {
			d := xs[i] - xs[i-1]
			g = (g*float64(p-1) + math.Max(d, 0)) / float64(p)
			l = (l*float64(p-1) + math.Max(-d, 0)) / float64(p)
		}
		v := 0.0
		if g+l > 0 {
			v = 100 * g / (g + l)
		}
		return &v
	case "bbands":
		if len(xs) < p {
			return nil
		}
		w := xs[len(xs)-p:]
		m := 0.0
		for _, x := range w {
			m += x
		}
		m /= float64(p)
		ss := 0.0
		for _, x := range w {
			ss += (x - m) * (x - m)
		}
		sd := math.Sqrt(ss/float64(p)) * o.params["sd"]
		v := map[string]float64{"": m + sd, "upper_band": m + sd, "middle_band": m, "lower_band": m - sd}[o.output]
		return &v
	case "macd":
		f, s, g := int(o.params["fast_period"]), int(o.params["slow_period"]), int(o.params["signal_period"])
		var ef []float64
		if talib {
			if len(xs) < s {
				return nil
			}
			ef = append(make([]float64, s-f), emaRef(xs[s-f:], f)...)
		} else {
			ef = emaRef(xs, f)
		}
		es := emaRef(xs, s)
		var line []float64
		for i := range xs {
			if i+1 >= s {
				line = append(line, ef[i]-es[i])
			}
		}
		sig := emaRef(line, g)
		if len(line) == 0 || math.IsNaN(sig[len(sig)-1]) {
			return nil
		}
		L, S := line[len(line)-1], sig[len(sig)-1]
		v := map[string]float64{"": L, "macd": L, "macd_signal": S, "macd_hist": L - S}[o.output]
		return &v
	}
	panic(o.name)
}

type refRule struct {
	id   string
	syms []string
	root *rNode
	ops  []rOperand
}

func collectOps(n *rNode, out *[]rOperand) {
	if n.kids != nil {
		for _, k := range n.kids {
			collectOps(k, out)
		}
		return
	}
	for _, o := range []rOperand{n.l, n.r} {
		if o.kind == "indicator" {
			*out = append(*out, o)
		}
	}
}

const (
	tF = 0
	tT = 1
	tU = 2
)

func refVal(o rOperand, s *refSnap) (float64, bool) {
	switch o.kind {
	case "value":
		return o.value, true
	case "price":
		return s.price, true
	}
	v := s.ind[opKey(o)]
	if v == nil {
		return 0, false
	}
	return *v, true
}

func refCmp(op string, l, r float64) bool {
	switch op {
	case "gt", "crosses_above":
		return l > r
	case "gte":
		return l >= r
	case "lt", "crosses_below":
		return l < r
	default:
		return l <= r
	}
}

// refEval: unknownFalse=true treats every unknown as false (a simpler reference).
func refEval(n *rNode, prev, cur *refSnap, unknownFalse bool) int {
	tri := func(t int) int {
		if unknownFalse && t == tU {
			return tF
		}
		return t
	}
	switch n.op {
	case "all", "any":
		res := tT
		if n.op == "any" {
			res = tF
		}
		for _, k := range n.kids {
			v := refEval(k, prev, cur, unknownFalse)
			if n.op == "all" && v == tF || n.op == "any" && v == tT {
				return v
			}
			if v == tU {
				res = tU
			}
		}
		return res
	}
	at := func(s *refSnap) int {
		l, ok1 := refVal(n.l, s)
		r, ok2 := refVal(n.r, s)
		if !ok1 || !ok2 {
			return tU
		}
		if refCmp(n.op, l, r) {
			return tT
		}
		return tF
	}
	now := at(cur)
	if !strings.HasPrefix(n.op, "crosses") || now != tT {
		return tri(now)
	}
	if prev == nil {
		return tri(tU)
	}
	switch at(prev) {
	case tF:
		return tT
	case tT:
		return tF
	}
	return tri(tU)
}

type refAlert struct {
	rule, sym string
	at        time.Time
}

func (a refAlert) String() string {
	return a.rule + "|" + a.sym + "|" + a.at.Format("15:04:05.000")
}

func runReference(rules []refRule, ts []tk, talib, unknownFalse bool) []refAlert {
	syms := map[string]*refSym{}
	was := map[string]bool{}
	var out []refAlert
	for _, t := range ts {
		s := syms[t.sym]
		if s == nil {
			s = &refSym{closes: map[time.Duration][]float64{}, open: map[time.Duration]time.Time{},
				last: map[time.Duration]float64{}, has: map[time.Duration]bool{}}
			syms[t.sym] = s
		}
		at := t0.Add(t.at)
		for _, iv := range stressIvs {
			b := at.Truncate(iv.d)
			if s.has[iv.d] && b.After(s.open[iv.d]) {
				s.closes[iv.d] = append(s.closes[iv.d], s.last[iv.d])
			}
			s.open[iv.d], s.last[iv.d], s.has[iv.d] = b, t.price, true
		}
		snap := &refSnap{price: t.price, ind: map[string]*float64{}}
		for _, r := range rules {
			for _, o := range r.ops {
				k := opKey(o)
				if _, done := snap.ind[k]; !done {
					snap.ind[k] = refIndicator(o, s.closes[o.iv], talib)
				}
			}
		}
		s.prev, s.cur = s.cur, snap
		for _, r := range rules {
			if !contains(r.syms, t.sym) {
				continue
			}
			key := r.id + "|" + t.sym
			switch refEval(r.root, s.prev, s.cur, unknownFalse) {
			case tT:
				if !was[key] {
					out = append(out, refAlert{r.id, t.sym, at})
				}
				was[key] = true
			case tF:
				was[key] = false
			}
		}
	}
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

func genTicks(rng *rand.Rand, syms []string, n int) []tk {
	at := time.Duration(0)
	price := map[string]float64{}
	for _, s := range syms {
		price[s] = 1
	}
	var out []tk
	for range n {
		switch r := rng.Float64(); {
		case r < 0.04: // same timestamp
		case r < 0.70:
			at += time.Duration(rng.IntN(3000)) * time.Millisecond
		case r < 0.92:
			at += time.Duration(10+rng.IntN(80)) * time.Second
		case r < 0.985:
			at += time.Duration(3+rng.IntN(17)) * time.Minute
		default:
			at += time.Duration(60+rng.IntN(120)) * time.Minute
		}
		s := syms[rng.IntN(len(syms))]
		if os.Getenv("STRESS_NOQUANT") != "" {
			price[s] += (rng.Float64() - 0.5) * 0.006
		} else {
			price[s] = q3(price[s] + float64(rng.IntN(7)-3)*0.001)
		}
		price[s] = math.Min(math.Max(price[s], 0.97), 1.03)
		out = append(out, tk{s, price[s], at})
	}
	return out
}

func TestStressEvalTicksAgainstReference(t *testing.T) {
	seeds := 6
	if s, err := strconv.Atoi(os.Getenv("STRESS_SEEDS")); err == nil {
		seeds = s
	}
	talib := os.Getenv("STRESS_MACD") == "talib"
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(uint64(seed), 7))
			syms := []string{"EVAL:S1", "EVAL:S2", "EVAL:S3"}
			h := newHarness(t)
			h.start()
			var rules []refRule
			for i := range 150 {
				rs := []string{syms[rng.IntN(3)]}
				if rng.IntN(5) == 0 {
					rs = syms[:2]
				}
				root := genNode(rng, 1)
				r := refRule{id: fmt.Sprintf("r%03d", i), syms: rs, root: root}
				collectOps(root, &r.ops)
				b, _ := json.Marshal(root.json())
				if err := h.addRule(r.id, rs, string(b)); err != nil {
					t.Fatalf("rule %s %s: %v", r.id, b, err)
				}
				rules = append(rules, r)
			}
			ts := genTicks(rng, syms, 2500)
			restarts := map[int]bool{rng.IntN(len(ts)): true, rng.IntN(len(ts)): true}
			if os.Getenv("STRESS_NORESTART") != "" {
				restarts = nil
			}
			for i := 0; i < len(ts); {
				n := min(1+rng.IntN(150), len(ts)-i)
				h.eval(ts[i : i+n]...)
				for j := i; j < i+n; j++ {
					if restarts[j] {
						h.restart()
					}
				}
				i += n
			}
			var got []string
			for _, a := range h.alerts() {
				got = append(got, refAlert{a.rule, a.symbol, a.at}.String())
			}
			var want []string
			for _, a := range runReference(rules, ts, talib, true) {
				want = append(want, a.String())
			}
			diff(t, rules, got, want)
			// Informational: how much a Kleene reference (Unknown keeps the state) disagrees.
			var simple []string
			for _, a := range runReference(rules, ts, talib, false) {
				simple = append(simple, a.String())
			}
			if m, e := setDiff(simple, got); len(m)+len(e) > 0 {
				t.Logf("Kleene reference differs: %d missing, %d extra (e.g. %v %v)", len(m), len(e), head(m), head(e))
			}
		})
	}
}

func setDiff(want, got []string) (missing, extra []string) {
	cnt := map[string]int{}
	for _, w := range want {
		cnt[w]++
	}
	for _, g := range got {
		cnt[g]--
	}
	for k, v := range cnt {
		for ; v > 0; v-- {
			missing = append(missing, k)
		}
		for ; v < 0; v++ {
			extra = append(extra, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	return
}

func head(xs []string) []string { return xs[:min(len(xs), 3)] }

func diff(t *testing.T, rules []refRule, got, want []string) {
	t.Helper()
	missing, extra := setDiff(want, got)
	if len(missing)+len(extra) == 0 {
		t.Logf("%d alerts match the reference", len(want))
		return
	}
	byID := map[string]refRule{}
	for _, r := range rules {
		byID[r.id] = r
	}
	show := func(kind string, xs []string) {
		for _, x := range head(xs) {
			id := strings.SplitN(x, "|", 2)[0]
			b, _ := json.Marshal(byID[id].root.json())
			t.Errorf("%s %s rule=%s", kind, x, b)
		}
	}
	t.Errorf("%d alerts expected, %d got: %d missing, %d extra", len(want), len(got), len(missing), len(extra))
	show("missing", missing)
	show("extra", extra)
}
