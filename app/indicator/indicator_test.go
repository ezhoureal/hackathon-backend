package indicator

import (
	"encoding/json"
	"math"
	"os"
	"testing"

	"hackathon-backend/app/marketdata"
)

type publicRow struct {
	Date  string  `json:"date"`
	Close float64 `json:"close"`
	RSI   float64 `json:"rsi_14"`
	SMA   float64 `json:"sma_20"`
}

func loadPublic(t *testing.T) map[string][]publicRow {
	t.Helper()
	raw, err := os.ReadFile("../../evals/public_candles.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Candles map[string][]publicRow `json:"candles"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Candles) == 0 {
		t.Fatal("no candles")
	}
	return f.Candles
}

func relErr(a, b float64) float64 { return math.Abs(a-b) / math.Max(math.Abs(b), 1e-12) }

// TestSMAMatchesAPI: sma_20 from local closes equals Twelve Data's on every row that has
// 20 closes of history in the file.
func TestSMAMatchesAPI(t *testing.T) {
	for sym, rows := range loadPublic(t) {
		c := newSMA(20)
		checked := 0
		for i, r := range rows {
			v, ok := c.Push(r.Close)
			if ok != (i >= 19) {
				t.Fatalf("%s row %d: ok=%v", sym, i, ok)
			}
			if !ok {
				continue
			}
			if e := relErr(v[0], r.SMA); e > 5e-6 { // API values are rounded to 5 decimals (forex)
				t.Errorf("%s %s: sma %.6f, api %.6f (rel %.2g)", sym, r.Date, v[0], r.SMA, e)
			}
			checked++
		}
		if checked < 20 {
			t.Errorf("%s: only %d rows checked", sym, checked)
		}
	}
}

// TestRSIMatchesAPI verifies the Wilder recursion against Twelve Data's rsi_14. The file
// starts mid-history, so the averages before its first row are unknown: we fit them
// (avgGain, avgLoss at row 0) to the API values, build a 15-bar synthetic prefix whose
// Wilder seed is exactly that state, and push prefix + real closes through the real
// calculator. Every API value must then be reproduced to 0.01 RSI points. An EMA-style
// smoothing (α = 2/15) cannot fit this and is several points off.
func TestRSIMatchesAPI(t *testing.T) {
	for sym, rows := range loadPublic(t) {
		closes := make([]float64, len(rows))
		api := make([]float64, len(rows))
		for i, r := range rows {
			closes[i], api[i] = r.Close, r.RSI
		}
		g, l := FitWilder(closes, api, 14)
		seq := append(WilderPrefix(closes[0], g, l, 14), closes[1:]...)
		c := newRSI(14)
		var got []float64
		for _, x := range seq {
			if v, ok := c.Push(x); ok {
				got = append(got, v[0])
			}
		}
		// got[0] is the value at row 0, by construction of the prefix.
		if len(got) != len(rows) {
			t.Fatalf("%s: %d values for %d rows", sym, len(got), len(rows))
		}
		var maxErr float64
		for i := range rows {
			maxErr = math.Max(maxErr, math.Abs(got[i]-api[i]))
		}
		if maxErr > 0.01 {
			t.Errorf("%s: max |rsi - api| = %.4f", sym, maxErr)
		}
	}
}

// FitWilder finds avgGain/avgLoss at closes[0] that make Wilder's recursion over
// closes[1:] best reproduce api[0:] (pattern search in log space).
func FitWilder(closes, api []float64, p int) (g, l float64) {
	sse := func(g, l float64) float64 {
		var s float64
		for i := range closes {
			if i > 0 {
				d := closes[i] - closes[i-1]
				gain, loss := math.Max(d, 0), math.Max(-d, 0)
				g = (g*float64(p-1) + gain) / float64(p)
				l = (l*float64(p-1) + loss) / float64(p)
			}
			r := 100 * g / (g + l)
			s += (r - api[i]) * (r - api[i])
		}
		return s
	}
	var mean float64
	for i := 1; i < len(closes); i++ {
		mean += math.Abs(closes[i] - closes[i-1])
	}
	mean /= float64(len(closes) - 1)
	g, l = mean/2, mean/2
	best := sse(g, l)
	for step := 1.0; step > 1e-10; {
		improved := false
		for _, m := range [][2]float64{{1, 0}, {-1, 0}, {0, 1}, {0, -1}, {1, 1}, {-1, -1}} {
			ng, nl := g*math.Exp(m[0]*step), l*math.Exp(m[1]*step)
			if s := sse(ng, nl); s < best {
				g, l, best, improved = ng, nl, s, true
			}
		}
		if !improved {
			step /= 2
		}
	}
	return g, l
}

// WilderPrefix returns p+1 closes ending at last whose p changes average exactly g gain
// and l loss, so a Wilder RSI seeded on them holds (g, l) at the last close.
func WilderPrefix(last, g, l float64, p int) []float64 {
	changes := make([]float64, p)
	for i := range changes {
		if i < p/2 {
			changes[i] = g * float64(p) / float64(p/2)
		} else {
			changes[i] = -l * float64(p) / float64(p-p/2)
		}
	}
	out := make([]float64, p+1)
	out[p] = last
	for i := p - 1; i >= 0; i-- {
		out[i] = out[i+1] - changes[i]
	}
	return out
}

func push(c Calculator, xs ...float64) ([]float64, bool) {
	var v []float64
	var ok bool
	for _, x := range xs {
		v, ok = c.Push(x)
	}
	return append([]float64(nil), v...), ok
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestCalculatorsHandComputed(t *testing.T) {
	// EMA(3): seed = mean(1,2,3) = 2; k = 0.5; next 4 → 3; next 5 → 4.
	if _, ok := push(newEMACalc(3), 1, 2); ok {
		t.Error("ema warm too early")
	}
	if v, ok := push(newEMACalc(3), 1, 2, 3, 4, 5); !ok || !near(v[0], 4) {
		t.Errorf("ema %v", v)
	}
	// RSI(2) on 1,2,1,3: changes +1,-1,+2. seed g=0.5 l=0.5; then g=(0.5+2)/2=1.25 l=0.25 → 83.33.
	if v, ok := push(newRSI(2), 1, 2, 1, 3); !ok || !near(v[0], 100*1.25/1.5) {
		t.Errorf("rsi %v", v)
	}
	if _, ok := push(newRSI(2), 1, 2); ok {
		t.Error("rsi needs P+1 closes")
	}
	if v, _ := push(newRSI(2), 5, 5, 5); v[0] != 0 {
		t.Errorf("flat rsi %v", v)
	}
	// ROC(2): 100*(12-10)/10 = 20.
	if v, ok := push(newROC(2), 10, 11, 12); !ok || !near(v[0], 20) {
		t.Errorf("roc %v", v)
	}
	if _, ok := push(newROC(2), 0, 11, 12); ok {
		t.Error("roc with zero base must not be ready")
	}
	// BBands(4, sd 2) on 1..4: mean 2.5, population σ = sqrt(1.25).
	s := math.Sqrt(1.25)
	if v, ok := push(newBBands(4, 2), 1, 2, 3, 4); !ok || !near(v[0], 2.5+2*s) || !near(v[1], 2.5) || !near(v[2], 2.5-2*s) {
		t.Errorf("bbands %v", v)
	}
	// MACD(2,3,2): reference by composing the EMA definition directly.
	xs := []float64{1, 3, 2, 5, 4, 6, 8}
	f, sl, sg := newEMA(2), newEMA(3), newEMA(2)
	var want []float64
	for _, x := range xs {
		a, okA := f.push(x)
		b, okB := sl.push(x)
		if okA && okB {
			if sig, ok := sg.push(a - b); ok {
				want = []float64{a - b, sig, a - b - sig}
			}
		}
	}
	got, ok := push(newMACD(2, 3, 2), xs...)
	if !ok || len(want) != 3 || !near(got[0], want[0]) || !near(got[1], want[1]) || !near(got[2], want[2]) {
		t.Errorf("macd %v want %v", got, want)
	}
	// MACD needs slow+signal-1 closes.
	if _, ok := push(newMACD(2, 3, 2), 1, 2, 3); ok {
		t.Error("macd warm too early")
	}
	if _, ok := push(newMACD(2, 3, 2), 1, 2, 3, 4); !ok {
		t.Error("macd not warm after slow+signal-1")
	}
}

func TestSpecKeys(t *testing.T) {
	s := Spec{Name: "macd", Interval: marketdata.Min5, Params: map[string]float64{"slow_period": 26, "fast_period": 12, "signal_period": 9}, Output: "macd_signal"}
	if got := s.CalcKey(); got != "macd(fast_period=12,signal_period=9,slow_period=26)@5min" {
		t.Error(got)
	}
	if got := s.Key(); got != "macd(fast_period=12,signal_period=9,slow_period=26)@5min.macd_signal" {
		t.Error(got)
	}
	if !s.Local() || (Spec{Name: "adx"}).Local() {
		t.Error("Local")
	}
	if _, err := New(Spec{Name: "adx"}); err == nil {
		t.Error("New(adx)")
	}
}

func TestBank(t *testing.T) {
	rsi := Spec{Name: "rsi", Interval: marketdata.Min1, Params: map[string]float64{"time_period": 14}}
	bb := Spec{Name: "bbands", Interval: marketdata.Min1, Params: map[string]float64{"time_period": 20, "sd": 2}, Output: "lower_band"}
	b := NewBank()
	out := map[string]float64{}
	if err := b.Acquire(rsi, out); err != nil {
		t.Fatal(err)
	}
	var closes []float64
	for i := range Depth + 50 { // wraps the ring
		closes = append(closes, 100+10*math.Sin(float64(i)/7))
	}
	b.Load(closes[:10], out)
	if _, ok := out[rsi.Key()]; ok {
		t.Fatal("rsi present before warm")
	}
	b.Load(closes[10:], out)
	if b.Len() != Depth {
		t.Fatalf("len %d", b.Len())
	}
	ref, _ := push(newRSI(14), closes...)
	if !near(out[rsi.Key()], ref[0]) {
		t.Fatalf("rsi %v want %v", out[rsi.Key()], ref[0])
	}
	// Acquire on a warm bank replays the held history (last Depth closes).
	if err := b.Acquire(bb, out); err != nil {
		t.Fatal(err)
	}
	refBB, _ := push(newBBands(20, 2), closes[len(closes)-Depth:]...)
	for i, o := range []string{"upper_band", "middle_band", "lower_band"} {
		if !near(out[bb.CalcKey()+"."+o], refBB[i]) {
			t.Fatalf("%s %v want %v", o, out[bb.CalcKey()+"."+o], refBB[i])
		}
	}
	if err := b.Acquire(rsi, out); err != nil { // second reference
		t.Fatal(err)
	}
	b.Release(rsi, out)
	if _, ok := out[rsi.Key()]; !ok {
		t.Fatal("released too early")
	}
	b.Release(rsi, out)
	b.Release(bb, out)
	if len(out) != 0 {
		t.Fatalf("keys left: %v", out)
	}
	if err := b.Acquire(Spec{Name: "adx"}, out); err == nil {
		t.Fatal("remote spec in bank")
	}
}

func TestSeries(t *testing.T) {
	var s Series
	for i := range Depth + 3 {
		s.Append(float64(i))
	}
	if s.Len() != Depth || s.At(0) != Depth+2 || s.At(Depth-1) != 3 {
		t.Fatalf("len %d at0 %v last %v", s.Len(), s.At(0), s.At(Depth-1))
	}
	c := s.Closes()
	if c[0] != 3 || c[len(c)-1] != Depth+2 {
		t.Fatal("closes order")
	}
}
