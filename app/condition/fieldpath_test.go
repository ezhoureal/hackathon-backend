package condition

import "testing"

func TestLookup(t *testing.T) {
	doc, err := DecodeDoc([]byte(`{"earnings": [{"surprise_prc": 6.06, "eps": "2.10", "n": null, "o": {}, "b": true, "s": "n/a"}, {"surprise_prc": -1}],
		"statistics": {"valuations_metrics": {"trailing_pe": 31.5}, "0": {"x": 7}}, "status": "error"}`))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		path string
		v    float64
		ok   bool
	}{
		{"earnings.0.surprise_prc", 6.06, true},
		{"earnings.1.surprise_prc", -1, true},
		{"earnings.2.surprise_prc", 0, false},
		{"earnings.-1.surprise_prc", 0, false},
		{"earnings.01.surprise_prc", 0, false},
		{"earnings.x.surprise_prc", 0, false},
		{"earnings.0.eps", 2.10, true},
		{"earnings.0.n", 0, false},
		{"earnings.0.o", 0, false},
		{"earnings.0.b", 0, false},
		{"earnings.0.s", 0, false},
		{"earnings.0", 0, false},
		{"statistics.valuations_metrics.trailing_pe", 31.5, true},
		{"statistics.0.x", 7, true}, // numeric-looking key on an object is a key
		{"status.x", 0, false},
		{"meta.symbol", 0, false},
	}
	for _, c := range cases {
		v, ok := Lookup(doc, c.path)
		if ok != c.ok || v != c.v {
			t.Errorf("%s: %v %v", c.path, v, ok)
		}
	}
	// ETF error body: everything missing.
	etf, _ := DecodeDoc([]byte(`{"code": 404, "message": "not found", "status": "error"}`))
	if _, ok := Lookup(etf, "earnings.0.surprise_prc"); ok {
		t.Error("etf")
	}
	if ep, in := SplitField("earnings.earnings.0.eps"); ep != "earnings" || in != "earnings.0.eps" {
		t.Error("split")
	}
}
