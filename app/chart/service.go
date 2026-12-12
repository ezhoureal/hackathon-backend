// Package chart serves OHLC candles for the UI's symbol chart. Real symbols come from
// Twelve Data through the credit-scheduled client (lane Interactive), cached briefly so
// a chart left open does not spend a credit per refresh; EVAL: symbols come from the
// candles the engine built from /eval/ticks and persisted.
package chart

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"hackathon-backend/app/marketdata"
	"hackathon-backend/internal/store"
)

// Intervals the chart accepts.
var Intervals = []marketdata.Interval{marketdata.Min1, marketdata.Min5, marketdata.Hour1, marketdata.Day1}

// Limits on outputsize.
const (
	DefaultBars = 300
	MaxBars     = 1000
)

// TTL of a cached intraday series: a chart refresh at most every TTL costs no credit.
const TTL = 30 * time.Second

// LocalCandles reads candles the engine persisted (implemented by *store.Store).
type LocalCandles interface {
	Candles(ctx context.Context, symbol, interval string, limit int) ([]store.CandleRow, error)
}

// Candle is one bar in API output.
type Candle struct {
	Time   time.Time `json:"time"`
	Open   float64   `json:"open"`
	High   float64   `json:"high"`
	Low    float64   `json:"low"`
	Close  float64   `json:"close"`
	Volume float64   `json:"volume"`
}

// InvalidError is a client error (400).
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

// Service loads candles for the chart.
type Service struct {
	data  marketdata.Client
	local LocalCandles
	now   func() time.Time

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	at   time.Time
	bars []Candle
}

// NewService returns a chart service. now defaults to time.Now.
func NewService(data marketdata.Client, local LocalCandles, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{data: data, local: local, now: now, cache: map[string]cached{}}
}

// Candles returns up to bars candles of symbol at interval, oldest first.
// Errors: *InvalidError (400), marketdata.ErrNoData (404), anything else (503).
func (s *Service) Candles(ctx context.Context, symbol string, iv marketdata.Interval, bars int) ([]Candle, error) {
	if symbol == "" {
		return nil, &InvalidError{`symbol: required, e.g. ?symbol=BTC/USD`}
	}
	if !supported(iv) {
		return nil, &InvalidError{fmt.Sprintf("interval: unsupported %q; use one of 1min, 5min, 1h, 1day", iv)}
	}
	if bars < 1 || bars > MaxBars {
		return nil, &InvalidError{fmt.Sprintf("outputsize: %d out of range; use 1..%d", bars, MaxBars)}
	}
	if strings.HasPrefix(symbol, "EVAL:") {
		return s.localCandles(ctx, symbol, iv, bars)
	}
	key := symbol + "|" + string(iv) + "|" + fmt.Sprint(bars)
	s.mu.Lock()
	c, ok := s.cache[key]
	s.mu.Unlock()
	if ok && s.now().Sub(c.at) < TTL {
		return c.bars, nil
	}
	cs, err := s.data.TimeSeries(ctx, marketdata.Interactive, symbol, iv, bars)
	if err != nil {
		return nil, err
	}
	out := make([]Candle, len(cs))
	for i, k := range cs {
		out[i] = Candle{Time: k.Start, Open: k.Open, High: k.High, Low: k.Low, Close: k.Close, Volume: k.Volume}
	}
	s.mu.Lock()
	for k, v := range s.cache { // keep the map small: drop expired entries
		if s.now().Sub(v.at) >= TTL {
			delete(s.cache, k)
		}
	}
	s.cache[key] = cached{at: s.now(), bars: out}
	s.mu.Unlock()
	return out, nil
}

func (s *Service) localCandles(ctx context.Context, symbol string, iv marketdata.Interval, bars int) ([]Candle, error) {
	if iv == marketdata.Day1 {
		return nil, &InvalidError{"interval: EVAL: symbols only have intraday candles (1min, 5min, 1h)"}
	}
	rows, err := s.local.Candles(ctx, symbol, string(iv), bars)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: no closed %s candles for %s yet", marketdata.ErrNoData, iv, symbol)
	}
	out := make([]Candle, len(rows))
	for i, r := range rows {
		out[i] = Candle{Time: r.Start, Open: r.Open, High: r.High, Low: r.Low, Close: r.Close, Volume: r.Volume}
	}
	return out, nil
}

func supported(iv marketdata.Interval) bool {
	for _, x := range Intervals {
		if x == iv {
			return true
		}
	}
	return false
}

// status maps a Candles error to an HTTP status.
func status(err error) int {
	var inv *InvalidError
	switch {
	case errors.As(err, &inv):
		return 400
	case errors.Is(err, marketdata.ErrNoData):
		return 404
	default:
		return 503
	}
}
