package chart

import (
	"log/slog"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"hackathon-backend/app/marketdata"
	"hackathon-backend/internal/httpx"
)

// Controller serves GET /candles.
type Controller struct {
	svc *Service
	log *slog.Logger
}

// NewController returns a Controller.
func NewController(svc *Service, log *slog.Logger) *Controller {
	return &Controller{svc: svc, log: log}
}

// Register mounts GET /candles?symbol=&interval=&outputsize=. The symbol is a query
// parameter because Twelve Data symbols contain slashes (BTC/USD).
func (ctl *Controller) Register(r gin.IRouter) {
	r.GET("/candles", ctl.get)
}

type candleDTO struct {
	Time   string  `json:"time"`
	Open   float64 `json:"open"`
	High   float64 `json:"high"`
	Low    float64 `json:"low"`
	Close  float64 `json:"close"`
	Volume float64 `json:"volume"`
}

func (ctl *Controller) get(c *gin.Context) {
	symbol := c.Query("symbol")
	iv := marketdata.Interval(c.DefaultQuery("interval", string(marketdata.Min1)))
	bars := DefaultBars
	if s := c.Query("outputsize"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			httpx.Error(c, 400, "outputsize: not an integer; use 1.."+strconv.Itoa(MaxBars))
			return
		}
		bars = n
	}
	cs, err := ctl.svc.Candles(c.Request.Context(), symbol, iv, bars)
	if err != nil {
		code := status(err)
		if code == 503 {
			ctl.log.Warn("chart: candles unavailable", "symbol", symbol, "interval", iv, "err", err)
			httpx.Error(c, code, "candles for "+symbol+" unavailable right now: "+err.Error()+"; retry")
			return
		}
		httpx.Error(c, code, err.Error())
		return
	}
	out := make([]candleDTO, len(cs))
	for i, k := range cs {
		t := k.Time.UTC()
		if iv == marketdata.Day1 { // a daily bar is a date; keep it at 00:00 UTC of that date
			y, m, d := k.Time.Date()
			t = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		}
		out[i] = candleDTO{Time: httpx.FormatTime(t), Open: k.Open, High: k.High, Low: k.Low, Close: k.Close, Volume: k.Volume}
	}
	c.JSON(200, gin.H{"symbol": symbol, "interval": iv, "candles": out})
}
