// Package backtest replays rules over daily candles: the backtest endpoint, and the pure
// daily helpers (closed bars, snapshots, edge walk, data loading) that app/daily reuses
// for the scheduled evaluation of live daily rules (D13, L3).
package backtest

import (
	"hackathon-backend/app/marketdata"
	"time"
	_ "time/tzdata" // America/New_York must resolve on minimal images
)

// Market says when a symbol's daily candle is closed. A candle dated D is closed from
// D 00:00 in Loc plus CloseAfter. The daily scheduler runs each market at that moment.
type Market struct {
	Name       string
	Loc        *time.Location
	CloseAfter time.Duration
}

var newYork = mustLoad("America/New_York")

// Markets the engine distinguishes. Crypto and forex: a candle per UTC calendar day,
// closed at the next 00:00 UTC. US stocks/ETFs: closed at the 16:00 ET bell plus
// marketdata.StockCloseGrace — the same rule as marketdata.DailyBarClosed, which the
// daily refresh uses, so closed-bar detection and scheduling never disagree.
var (
	CryptoFX = Market{Name: "crypto_fx", Loc: time.UTC, CloseAfter: 24 * time.Hour}
	USStocks = Market{Name: "us_stocks", Loc: newYork, CloseAfter: 16*time.Hour + marketdata.StockCloseGrace}
)

// Markets lists every market, for the scheduler.
func Markets() []Market { return []Market{CryptoFX, USStocks} }

// MarketOf classifies a Twelve Data symbol via marketdata.AssetClassOf (single source).
func MarketOf(symbol string) Market {
	if marketdata.AssetClassOf(symbol) == marketdata.Stock {
		return USStocks
	}
	return CryptoFX
}

// ClosesAt returns when the candle of the given date closes in market m.
func (m Market) ClosesAt(date time.Time) time.Time {
	y, mo, d := date.Date()
	return time.Date(y, mo, d, 0, 0, 0, 0, m.Loc).Add(m.CloseAfter)
}

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}
