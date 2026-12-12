package marketdata

import (
	"testing"
	"time"
)

func TestAssetClassOf(t *testing.T) {
	cases := map[string]AssetClass{
		"AAPL": Stock, "SPY": Stock, "BRK.B": Stock, "RY:TSX": Stock,
		"EUR/USD": Forex, "USD/JPY": Forex, "XAU/USD": Forex,
		"BTC/USD": Crypto, "ETH/BTC": Crypto, "SOL/EUR": Crypto,
	}
	for sym, want := range cases {
		if got := AssetClassOf(sym); got != want {
			t.Errorf("AssetClassOf(%q) = %v, want %v", sym, got, want)
		}
	}
}

func TestDailyBarClosed(t *testing.T) {
	bar := func(d string, loc *time.Location) time.Time {
		x, _ := time.ParseInLocation(time.DateOnly, d, loc)
		return x
	}
	utc := func(s string) time.Time { x, _ := time.Parse(time.RFC3339, s); return x }
	cases := []struct {
		sym  string
		bar  time.Time
		now  string
		want bool
	}{
		{"BTC/USD", bar("2026-12-12", time.UTC), "2026-12-12T23:59:59Z", false},
		{"BTC/USD", bar("2026-12-12", time.UTC), "2026-12-13T00:00:00Z", true},
		{"EUR/USD", bar("2026-12-11", time.UTC), "2026-12-12T10:00:00Z", true},
		// 16:00 ET = 21:00 UTC in December; grace 15 min.
		{"AAPL", bar("2026-12-11", newYork), "2026-12-11T21:10:00Z", false},
		{"AAPL", bar("2026-12-11", newYork), "2026-12-11T21:15:00Z", true},
		{"AAPL", bar("2026-12-11", newYork), "2026-12-12T12:00:00Z", true},
		{"AAPL", bar("2026-12-12", newYork), "2026-12-12T12:00:00Z", false},
	}
	for _, c := range cases {
		if got := DailyBarClosed(c.sym, c.bar, utc(c.now)); got != c.want {
			t.Errorf("DailyBarClosed(%s, %s, %s) = %v, want %v", c.sym, c.bar.Format(time.DateOnly), c.now, got, c.want)
		}
	}
}

func TestDailyClosePoints(t *testing.T) {
	utc := func(s string) time.Time { x, _ := time.Parse(time.RFC3339, s); return x }
	cases := []struct {
		c          AssetClass
		now        string
		last, next string
	}{
		{Crypto, "2026-12-12T15:00:00Z", "2026-12-12T00:00:00Z", "2026-12-13T00:00:00Z"},
		// Saturday: last stock close is Friday 16:15 ET, next is Monday.
		{Stock, "2026-12-12T15:00:00Z", "2026-12-11T21:15:00Z", "2026-12-14T21:15:00Z"},
		// Monday morning ET.
		{Stock, "2026-12-14T14:00:00Z", "2026-12-11T21:15:00Z", "2026-12-14T21:15:00Z"},
		// Summer (EDT): 16:15 ET = 20:15 UTC.
		{Stock, "2026-07-01T20:20:00Z", "2026-07-01T20:15:00Z", "2026-07-02T20:15:00Z"},
	}
	for _, c := range cases {
		now := utc(c.now)
		if got := LastDailyClose(c.c, now); !got.Equal(utc(c.last)) {
			t.Errorf("LastDailyClose(%v, %s) = %s, want %s", c.c, c.now, got.UTC(), c.last)
		}
		if got := NextDailyClose(c.c, now); !got.Equal(utc(c.next)) {
			t.Errorf("NextDailyClose(%v, %s) = %s, want %s", c.c, c.now, got.UTC(), c.next)
		}
	}
}
