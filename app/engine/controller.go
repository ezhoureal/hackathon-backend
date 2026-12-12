package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"hackathon-backend/app/marketdata"
	"hackathon-backend/internal/httpx"
)

// maxTicksBody fits MaxBatchTicks ticks (httpx.DecodeJSON's 1 MiB cap would not).
const maxTicksBody = 8 << 20

const ticksHint = `{"ticks": [{"symbol": "EVAL:A", "price": 1.0849, "timestamp": "2026-12-12T15:00:00.120Z"}]}`

// Controller serves POST /eval/ticks.
type Controller struct {
	eng   *Engine
	token string
	log   *slog.Logger
}

// NewController returns the /eval/ticks controller; token is the bearer token (empty → every
// request gets 401).
func NewController(eng *Engine, token string, log *slog.Logger) *Controller {
	return &Controller{eng: eng, token: token, log: log}
}

// Register mounts POST /eval/ticks behind bearer auth.
func (ctl *Controller) Register(r gin.IRouter) {
	r.POST("/eval/ticks", httpx.BearerAuth(ctl.token), ctl.ticks)
}

type tickDTO struct {
	Symbol    string   `json:"symbol"`
	Price     *float64 `json:"price"`
	Timestamp string   `json:"timestamp"`
}

type ticksRequest struct {
	Ticks []tickDTO `json:"ticks"`
}

type ticksResponse struct {
	Accepted int `json:"accepted"`
}

func (ctl *Controller) ticks(c *gin.Context) {
	ticks, err := decodeTicks(c)
	if err != nil {
		httpx.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	n, err := ctl.eng.ApplyEvalTicks(c.Request.Context(), ticks)
	if err != nil {
		if inv, ok := errors.AsType[*InvalidTicksError](err); ok {
			httpx.Error(c, http.StatusBadRequest, inv.Msg)
			return
		}
		ctl.log.Error("eval ticks", "err", err)
		httpx.Error(c, http.StatusInternalServerError, "eval ticks not applied: "+err.Error())
		return
	}
	c.JSON(http.StatusOK, ticksResponse{Accepted: n})
}

func decodeTicks(c *gin.Context) ([]marketdata.Tick, error) {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, maxTicksBody))
	dec.DisallowUnknownFields()
	var req ticksRequest
	if err := dec.Decode(&req); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("empty body; send %s", ticksHint)
		}
		return nil, fmt.Errorf("invalid JSON body: %v; send %s", err, ticksHint)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("unexpected data after the JSON object; send exactly one object %s", ticksHint)
	}
	if req.Ticks == nil {
		return nil, fmt.Errorf("ticks: missing; send %s", ticksHint)
	}
	out := make([]marketdata.Tick, len(req.Ticks))
	for i, t := range req.Ticks {
		if t.Symbol == "" {
			return nil, fmt.Errorf("ticks[%d].symbol: missing; give an EVAL: symbol, e.g. \"EVAL:A\"", i)
		}
		if t.Price == nil {
			return nil, fmt.Errorf("ticks[%d].price: missing; give a number, e.g. 1.0849", i)
		}
		if t.Timestamp == "" {
			return nil, fmt.Errorf("ticks[%d].timestamp: missing; give RFC 3339 in UTC, e.g. \"2026-12-12T15:00:00.120Z\"", i)
		}
		at, err := time.Parse(time.RFC3339Nano, t.Timestamp)
		if err != nil {
			return nil, fmt.Errorf("ticks[%d].timestamp: %q is not RFC 3339; use e.g. \"2026-12-12T15:00:00.120Z\"", i, t.Timestamp)
		}
		out[i] = marketdata.Tick{Symbol: t.Symbol, Price: *t.Price, At: at.UTC()}
	}
	return out, nil
}
