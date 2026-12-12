package chart

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"hackathon-backend/app/marketdata"
	"hackathon-backend/app/marketdata/marketdatatest"
	"hackathon-backend/internal/store"
)

func init() { gin.SetMode(gin.TestMode) }

type fakeLocal map[string][]store.CandleRow

func (f fakeLocal) Candles(_ context.Context, sym, iv string, limit int) ([]store.CandleRow, error) {
	rows := f[sym+"|"+iv]
	if len(rows) > limit {
		rows = rows[len(rows)-limit:]
	}
	return rows, nil
}

var t0 = time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)

func setup(t *testing.T) (*gin.Engine, *marketdatatest.Client, *time.Time) {
	t.Helper()
	md := marketdatatest.NewClient()
	md.Series["BTC/USD|1min"] = []marketdata.Candle{
		{Start: t0, Open: 1, High: 2, Low: 0.5, Close: 1.5},
		{Start: t0.Add(time.Minute), Open: 1.5, High: 3, Low: 1, Close: 2.5},
	}
	local := fakeLocal{"EVAL:A|1min": {{Symbol: "EVAL:A", Interval: "1min", Start: t0, Open: 1, High: 1, Low: 1, Close: 1}}}
	now := t0
	svc := NewService(md, local, func() time.Time { return now })
	r := gin.New()
	NewController(svc, slog.New(slog.NewTextHandler(io.Discard, nil))).Register(r)
	return r, md, &now
}

func get(r http.Handler, url string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", url, nil))
	return w
}

func TestCandles(t *testing.T) {
	r, md, now := setup(t)
	w := get(r, "/candles?symbol=BTC/USD&interval=1min&outputsize=2")
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var body struct {
		Symbol  string
		Candles []struct {
			Time  string
			Close float64
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Symbol != "BTC/USD" || len(body.Candles) != 2 || body.Candles[1].Close != 2.5 || body.Candles[0].Time != "2026-12-12T15:00:00.000Z" {
		t.Fatalf("body %+v", body)
	}
	get(r, "/candles?symbol=BTC/USD&interval=1min&outputsize=2")
	if n := md.Calls["time_series"]; n != 1 {
		t.Fatalf("second load within TTL called the API: %d calls", n)
	}
	*now = now.Add(TTL)
	get(r, "/candles?symbol=BTC/USD&interval=1min&outputsize=2")
	if n := md.Calls["time_series"]; n != 2 {
		t.Fatalf("load after TTL did not refresh: %d calls", n)
	}
}

func TestCandlesErrors(t *testing.T) {
	r, md, _ := setup(t)
	cases := []struct {
		url  string
		code int
	}{
		{"/candles", 400},
		{"/candles?symbol=BTC/USD&interval=13min", 400},
		{"/candles?symbol=BTC/USD&outputsize=0", 400},
		{"/candles?symbol=BTC/USD&outputsize=x", 400},
		{"/candles?symbol=NOPE&interval=1min", 404},
		{"/candles?symbol=EVAL:A&interval=1min", 200},
		{"/candles?symbol=EVAL:B&interval=1min", 404},
		{"/candles?symbol=EVAL:A&interval=1day", 400},
	}
	for _, c := range cases {
		if w := get(r, c.url); w.Code != c.code {
			t.Errorf("%s = %d %s, want %d", c.url, w.Code, w.Body, c.code)
		}
	}
	md.Err = context.DeadlineExceeded
	if w := get(r, "/candles?symbol=ETH/USD"); w.Code != 503 {
		t.Errorf("API failure = %d, want 503", w.Code)
	}
}
