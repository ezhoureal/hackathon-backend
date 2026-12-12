package condition

import (
	"encoding/json"
	"reflect"
	"testing"
)

type fakeFields map[string]float64 // path → value; "!path" = not ready

func (f fakeFields) Field(_, path string) (float64, bool, bool) {
	if _, ok := f["!"+path]; ok {
		return 0, false, false
	}
	v, ok := f[path]
	return v, ok, true
}

func mustParse(t *testing.T, s string) Condition {
	t.Helper()
	c, _, err := Parse(json.RawMessage(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func snap(price *float64) *Snapshot {
	if price == nil {
		return &Snapshot{}
	}
	return &Snapshot{Price: *price, HasPrice: true}
}

func p(x float64) *float64 { return &x }

func TestPlainComparisonTable(t *testing.T) {
	// left = price (OK or Unknown), right = field (OK, Unknown or Missing).
	c := mustParse(t, `{"left": {"price": {}}, "op": "gt", "right": {"field": "statistics.x.y"}}`)
	ok := fakeFields{"statistics.x.y": 1}
	unk := fakeFields{"!statistics.x.y": 0}
	miss := fakeFields{}
	cases := []struct {
		price *float64
		f     fakeFields
		want  Tri
	}{
		{p(2), ok, True}, {p(0), ok, False}, {p(1), ok, False},
		{p(2), unk, Unknown}, {nil, ok, Unknown}, {nil, unk, Unknown},
		{p(2), miss, False}, {nil, miss, False}, // Missing beats Unknown
	}
	for i, tc := range cases {
		if got := c.Eval(nil, snap(tc.price), tc.f, "X"); got != tc.want {
			t.Errorf("case %d: %v, want %v", i, got, tc.want)
		}
	}
	gte := mustParse(t, `{"left": {"price": {}}, "op": "gte", "right": {"value": 1}}`)
	lte := mustParse(t, `{"left": {"price": {}}, "op": "lte", "right": {"value": 1}}`)
	lt := mustParse(t, `{"left": {"price": {}}, "op": "lt", "right": {"value": 1}}`)
	if gte.Eval(nil, snap(p(1)), nil, "") != True || lte.Eval(nil, snap(p(1)), nil, "") != True || lt.Eval(nil, snap(p(1)), nil, "") != False {
		t.Error("equality edges")
	}
}

func TestCrossingTable(t *testing.T) {
	up := mustParse(t, `{"left": {"price": {}}, "op": "crosses_above", "right": {"value": 1.085}}`)
	down := mustParse(t, `{"left": {"price": {}}, "op": "crosses_below", "right": {"value": 1.085}}`)
	cases := []struct {
		name      string
		prev, cur *Snapshot
		up, down  Tri
	}{
		{"no prev, above", nil, snap(p(1.09)), Unknown, False},
		{"no prev, below", nil, snap(p(1.08)), False, Unknown},
		{"prev unknown", snap(nil), snap(p(1.09)), Unknown, False},
		{"cur unknown", snap(p(1.08)), snap(nil), Unknown, Unknown},
		{"crossed up", snap(p(1.08)), snap(p(1.09)), True, False},
		{"from equal up", snap(p(1.085)), snap(p(1.09)), True, False},
		{"to equal is not a cross", snap(p(1.08)), snap(p(1.085)), False, False},
		{"stays above", snap(p(1.09)), snap(p(1.10)), False, False},
		{"crossed down", snap(p(1.09)), snap(p(1.08)), False, True},
		{"from equal down", snap(p(1.085)), snap(p(1.08)), False, True},
	}
	for _, c := range cases {
		if got := up.Eval(c.prev, c.cur, nil, ""); got != c.up {
			t.Errorf("%s: crosses_above %v, want %v", c.name, got, c.up)
		}
		if got := down.Eval(c.prev, c.cur, nil, ""); got != c.down {
			t.Errorf("%s: crosses_below %v, want %v", c.name, got, c.down)
		}
	}
	// A missing field makes a crossing False even when price moved across.
	fc := mustParse(t, `{"left": {"price": {}}, "op": "crosses_above", "right": {"field": "statistics.a.b"}}`)
	if got := fc.Eval(snap(p(0)), snap(p(5)), fakeFields{}, ""); got != False {
		t.Errorf("missing field crossing: %v", got)
	}
	if got := fc.Eval(snap(p(0)), snap(p(5)), fakeFields{"statistics.a.b": 1}, ""); got != True {
		t.Errorf("field crossing: %v", got)
	}
}

func TestCrossingFiresOnceOnSequence(t *testing.T) {
	c := mustParse(t, `{"left": {"price": {}}, "op": "crosses_above", "right": {"value": 1.085}}`)
	prices := []float64{1.084, 1.085, 1.086, 1.087, 1.084, 1.086}
	var fired []int
	was := false
	var prev *Snapshot
	for i, x := range prices {
		cur := snap(p(x))
		fire, next := Edge(was, c.Eval(prev, cur, nil, ""))
		if fire {
			fired = append(fired, i)
		}
		was, prev = next, cur
	}
	if !reflect.DeepEqual(fired, []int{2, 5}) {
		t.Fatalf("fired at %v", fired)
	}
}

func TestKleene(t *testing.T) {
	// Leaves: price>0 is T on price 1, price<0 is F, indicator x is U (absent).
	leaf := map[Tri]string{
		True:    `{"left": {"price": {}}, "op": "gt", "right": {"value": 0}}`,
		False:   `{"left": {"price": {}}, "op": "lt", "right": {"value": 0}}`,
		Unknown: `{"left": {"indicator": {"name": "sma", "interval": "1min"}}, "op": "gt", "right": {"value": 0}}`,
	}
	vals := []Tri{False, True, Unknown}
	cur := snap(p(1))
	for _, a := range vals {
		for _, b := range vals {
			for _, c := range vals {
				in := leaf[a] + "," + leaf[b] + "," + leaf[c]
				all := mustParse(t, `{"all": [`+in+`]}`).Eval(nil, cur, nil, "")
				anyT := mustParse(t, `{"any": [`+in+`]}`).Eval(nil, cur, nil, "")
				wantAll, wantAny := True, False
				for _, x := range []Tri{a, b, c} {
					if x == False {
						wantAll = False
					} else if x == Unknown && wantAll != False {
						wantAll = Unknown
					}
					if x == True {
						wantAny = True
					} else if x == Unknown && wantAny != True {
						wantAny = Unknown
					}
				}
				if all != wantAll || anyT != wantAny {
					t.Errorf("%v %v %v: all=%v any=%v", a, b, c, all, anyT)
				}
			}
		}
	}
}

func TestEdge(t *testing.T) {
	cases := []struct {
		was        bool
		t          Tri
		fire, next bool
	}{
		{false, True, true, true}, {true, True, false, true},
		{false, False, false, false}, {true, False, false, false},
		{false, Unknown, false, false}, {true, Unknown, false, true},
	}
	for _, c := range cases {
		if f, n := Edge(c.was, c.t); f != c.fire || n != c.next {
			t.Errorf("Edge(%v,%v) = %v,%v", c.was, c.t, f, n)
		}
	}
}

func TestValues(t *testing.T) {
	c := mustParse(t, `{"any": [
		{"left": {"price": {}}, "op": "gt", "right": {"value": 0}},
		{"left": {"indicator": {"name": "rsi", "interval": "1day"}}, "op": "lt", "right": {"field": "earnings.earnings.0.eps"}},
		{"left": {"indicator": {"name": "sma", "interval": "1day"}}, "op": "lt", "right": {"field": "statistics.missing.x"}}]}`)
	cur := &Snapshot{Price: 10, HasPrice: true, Indicators: map[string]float64{"rsi(time_period=14)@1day": 25}}
	got := c.Values(cur, fakeFields{"earnings.earnings.0.eps": 1.5}, "AAPL")
	want := map[string]float64{"price": 10, "rsi(time_period=14)@1day": 25, "earnings.earnings.0.eps": 1.5}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("values %v", got)
	}
}

func TestEvalAllocFree(t *testing.T) {
	c := mustParse(t, `{"all": [{"left": {"price": {}}, "op": "crosses_above", "right": {"value": 1}},
		{"left": {"indicator": {"name": "rsi", "interval": "5min"}}, "op": "lt", "right": {"value": 40}}]}`)
	prev := &Snapshot{Price: 0.5, HasPrice: true, Indicators: map[string]float64{"rsi(time_period=14)@5min": 30}}
	cur := &Snapshot{Price: 1.5, HasPrice: true, Indicators: map[string]float64{"rsi(time_period=14)@5min": 30}}
	if n := testing.AllocsPerRun(100, func() { c.Eval(prev, cur, nil, "X") }); n != 0 {
		t.Fatalf("allocs per Eval: %v", n)
	}
}
