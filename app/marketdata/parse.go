package marketdata

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// seriesBody is the shared shape of /time_series and indicator responses.
type seriesBody struct {
	Meta struct {
		Symbol           string `json:"symbol"`
		Interval         string `json:"interval"`
		ExchangeTimezone string `json:"exchange_timezone"`
		Type             string `json:"type"`
	} `json:"meta"`
	Values []map[string]any `json:"values"`
}

func decodeSeries(body []byte) (*seriesBody, error) {
	var b seriesBody
	if err := json.Unmarshal(body, &b); err != nil {
		return nil, fmt.Errorf("decode twelve data series: %w", err)
	}
	return &b, nil
}

// location returns where bar datetimes live: UTC for intraday (we request timezone=UTC), the
// exchange timezone for daily bars (the API ignores timezone for 1day; ruling L8).
func (b *seriesBody) location(iv Interval) *time.Location {
	if iv != Day1 || b.Meta.ExchangeTimezone == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(b.Meta.ExchangeTimezone)
	if err != nil {
		return time.UTC
	}
	return loc
}

func parseBarTime(v any, loc *time.Location) (time.Time, error) {
	s, _ := v.(string)
	layout := time.DateTime
	if len(s) == len(time.DateOnly) {
		layout = time.DateOnly
	}
	t, err := time.ParseInLocation(layout, s, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("bad bar datetime %q", s)
	}
	return t, nil
}

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	case float64:
		return x, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	return 0, false
}

// candles converts a /time_series body to bars, oldest first, including the bar in progress.
func (b *seriesBody) candles(iv Interval) ([]Candle, error) {
	loc := b.location(iv)
	out := make([]Candle, 0, len(b.Values))
	for _, v := range b.Values {
		t, err := parseBarTime(v["datetime"], loc)
		if err != nil {
			return nil, err
		}
		c := Candle{Start: t}
		var ok [4]bool
		c.Open, ok[0] = num(v["open"])
		c.High, ok[1] = num(v["high"])
		c.Low, ok[2] = num(v["low"])
		c.Close, ok[3] = num(v["close"])
		if !ok[0] || !ok[1] || !ok[2] || !ok[3] {
			return nil, fmt.Errorf("bad OHLC at %s", t.Format(time.DateTime))
		}
		c.Volume, _ = num(v["volume"]) // forex has none
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(a, b Candle) int { return a.Start.Compare(b.Start) })
	return out, nil
}

var ohlcv = map[string]bool{"datetime": true, "open": true, "high": true, "low": true, "close": true, "volume": true}

// points converts an indicator body, oldest first. Values keep the API's output names.
func (b *seriesBody) points(iv Interval) ([]IndicatorPoint, error) {
	loc := b.location(iv)
	out := make([]IndicatorPoint, 0, len(b.Values))
	for _, v := range b.Values {
		t, err := parseBarTime(v["datetime"], loc)
		if err != nil {
			return nil, err
		}
		p := IndicatorPoint{Start: t, Values: make(map[string]float64, len(v))}
		for k, raw := range v {
			if ohlcv[k] {
				continue
			}
			if f, ok := num(raw); ok {
				p.Values[k] = f
			}
		}
		out = append(out, p)
	}
	slices.SortStableFunc(out, func(a, b IndicatorPoint) int { return a.Start.Compare(b.Start) })
	return out, nil
}

// decodeDoc decodes an endpoint body for field lookups, keeping numbers exact.
func decodeDoc(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	return doc, nil
}
