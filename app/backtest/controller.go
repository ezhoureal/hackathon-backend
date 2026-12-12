package backtest

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"hackathon-backend/app/condition"
)

// RequestTimeout bounds one backtest (the public eval script gives up at 30 s).
const RequestTimeout = 25 * time.Second

// RegisterRoutes mounts GET /users/:user_id/rules/:rule_id/backtest?days=N.
func RegisterRoutes(r gin.IRoutes, s *Service) {
	r.GET("/users/:user_id/rules/:rule_id/backtest", s.handle)
}

func (s *Service) handle(c *gin.Context) {
	days := DefaultDays
	if q, ok := c.GetQuery("days"); ok {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 || n > MaxDays {
			c.JSON(http.StatusBadRequest, gin.H{"error": "days: must be an integer between 1 and " + strconv.Itoa(MaxDays) + ", got " + strconv.Quote(q)})
			return
		}
		days = n
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), RequestTimeout)
	defer cancel()
	alerts, err := s.Run(ctx, c.Param("user_id"), c.Param("rule_id"), days)
	var ve *condition.ValidationError
	var ue *UnavailableError
	switch {
	case err == nil:
		c.JSON(http.StatusOK, gin.H{"alerts": alerts})
	case errors.Is(err, ErrRuleNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "rule " + c.Param("rule_id") + " not found for user " + c.Param("user_id")})
	case errors.As(err, &ve):
		c.JSON(http.StatusBadRequest, gin.H{"error": ve.Error()})
	case errors.As(err, &ue):
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": ue.Error()})
	default:
		s.log.Error("backtest failed", "rule_id", c.Param("rule_id"), "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
	}
}
