package backtest

import (
	"encoding/json"
	"math"
	"os"
	"testing"
	"time"

	"hackathon-backend/app/marketdata"
	"hackathon-backend/app/marketdata/marketdatatest"
)

// The public fixtures: evals/public_cases.json and evals/public_candles.json.

type pubRow struct {
	Date  string  `json:"date"`
	Close float64 `json:"close"`
	RSI   float64 `json:"rsi_14"`
	SMA   float64 `json:"sma_20"`
}

type pubCandles struct {
	Windows map[string]struct {
		From string `json:"from"`
	} `json:"windows"`
	Candles  map[string][]pubRow        `json:"candles"`
	Earnings map[string]json.RawMessage `json:"earnings"`
}

type pubCase struct {
	ID   string `json:"id"`
	Rule struct {
		Symbols   []string        `json:"symbols"`
		Condition json.RawMessage `json:"condition"`
	} `json:"rule"`
	Days     int `json:"days"`
	Expected []struct {
		Symbol string `json:"symbol"`
		Date   string `json:"date"`
	} `json:"expected"`
}

func loadPublic(t *testing.T) (pubCandles, []pubCase) {
	t.Helper()
	var c pubCandles
	var cases struct {
		Daily        []pubCase `json:"daily"`
		Fundamentals []pubCase `json:"fundamentals"`
	}
	for path, v := range map[string]any{"../../evals/public_candles.json": &c, "../../evals/public_cases.json": &cases} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, v); err != nil {
			t.Fatal(err)
		}
	}
	return c, append(cases.Daily, cases.Fundamentals...)
}

// publicNow is when the public cases were generated: Saturday 2026-12-12, midday UTC.
var publicNow = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

// extendedCloses rebuilds history that public_candles.json omits so local sma_20 and
// rsi_14 have their lookback from the first published row:
//
//   - 19 earlier closes are exact consequences of the published SMA:
//     sma_i − sma_{i−1} = (c_i − c_{i−20})/20.
//   - Before those, a 15-bar synthetic prefix whose Wilder seed equals the RSI state
//     (avgGain, avgLoss) fitted to the published rsi_14 values.
//
// Only the state of history before the file is reconstructed; every published row is
// then computed by the production calculators from closes alone.
func extendedCloses(rows []pubRow) []float64 {
	back := make([]float64, 19)
	for i := 1; i <= 19; i++ {
		back[i-1] = rows[i].Close - 20*(rows[i].SMA-rows[i-1].SMA)
	}
	ext := append(back, closesOf(rows)...)
	api := make([]float64, len(ext))
	for i := range api {
		api[i] = math.NaN()
		if i >= 19 {
			api[i] = rows[i-19].RSI
		}
	}
	g, l := fitWilder(ext, api, 14)
	return append(wilderPrefix(ext[0], g, l, 14), ext[1:]...)
}

func closesOf(rows []pubRow) []float64 {
	out := make([]float64, len(rows))
	for i, r := range rows {
		out[i] = r.Close
	}
	return out
}

// fitWilder: avgGain/avgLoss at closes[0] that make Wilder's recursion best match api
// (NaN = no reference), by pattern search in log space.
func fitWilder(closes, api []float64, p int) (g, l float64) {
	sse := func(g, l float64) float64 {
		var s float64
		for i := range closes {
			if i > 0 {
				d := closes[i] - closes[i-1]
				g = (g*float64(p-1) + math.Max(d, 0)) / float64(p)
				l = (l*float64(p-1) + math.Max(-d, 0)) / float64(p)
			}
			if !math.IsNaN(api[i]) {
				r := 100 * g / (g + l)
				s += (r - api[i]) * (r - api[i])
			}
		}
		return s
	}
	var mean float64
	for i := 1; i < len(closes); i++ {
		mean += math.Abs(closes[i]-closes[i-1]) / float64(len(closes)-1)
	}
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

func wilderPrefix(last, g, l float64, p int) []float64 {
	out := make([]float64, p+1)
	out[p] = last
	for i := p - 1; i >= 0; i-- {
		d := -l * float64(p) / float64(p-p/2)
		if i < p/2 {
			d = g * float64(p) / float64(p/2)
		}
		out[i] = out[i+1] - d
	}
	return out
}

// publicClient is a fake marketdata.Client serving the public fixtures: daily candles
// (extended as above, dated in the exchange timezone, plus an open crypto/forex candle for
// today that must be ignored) and the /earnings documents. SPY has no earnings (ErrNoData).
func publicClient(t *testing.T, pc pubCandles) *marketdatatest.Client {
	t.Helper()
	fc := marketdatatest.NewClient()
	for sym, rows := range pc.Candles {
		loc := MarketOf(sym).Loc
		first, err := time.ParseInLocation(DateLayout, rows[0].Date, loc)
		if err != nil {
			t.Fatal(err)
		}
		closes := extendedCloses(rows)
		synthetic := len(closes) - len(rows)
		var cs []marketdata.Candle
		for i, c := range closes {
			start := first.AddDate(0, 0, i-synthetic)
			if i >= synthetic {
				start, _ = time.ParseInLocation(DateLayout, rows[i-synthetic].Date, loc)
			}
			cs = append(cs, marketdata.Candle{Start: start, Open: c, High: c, Low: c, Close: c})
		}
		if MarketOf(sym) == CryptoFX { // today's candle is still open
			cs = append(cs, marketdata.Candle{Start: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), Close: 1e-9})
		}
		fc.Series[sym+"|1day"] = cs
	}
	for sym, doc := range pc.Earnings {
		fc.Endpoints["earnings|"+sym] = doc
	}
	return fc
}
