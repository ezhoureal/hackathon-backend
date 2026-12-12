package rule

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"hackathon-backend/internal/httpx"
)

// Controller serves the rules API.
type Controller struct {
	svc *Service
	log *slog.Logger
}

// NewController returns a Controller.
func NewController(svc *Service, log *slog.Logger) *Controller {
	return &Controller{svc: svc, log: log}
}

// Register mounts the routes. Path parameters are named user_id and rule_id; other controllers on
// the same paths (backtest) must use the same names.
func (ctl *Controller) Register(r gin.IRouter) {
	r.POST("/users/:user_id/rules", ctl.create)
	r.GET("/users/:user_id/rules", ctl.list)
	r.DELETE("/users/:user_id/rules/:rule_id", ctl.delete)
}

// ruleDTO is the JSON shape of a rule.
type ruleDTO struct {
	RuleID    string          `json:"rule_id"`
	Name      string          `json:"name"`
	Symbols   []string        `json:"symbols"`
	Kind      string          `json:"kind,omitempty"`
	Condition json.RawMessage `json:"condition"`
	CreatedAt string          `json:"created_at"`
}

func toDTO(r Rule) ruleDTO {
	return ruleDTO{
		RuleID: r.ID, Name: r.Name, Symbols: r.Symbols, Kind: r.Kind,
		Condition: r.Condition, CreatedAt: httpx.FormatTime(r.CreatedAt),
	}
}

const createHint = `{"name","symbols","condition"}`

func (ctl *Controller) create(c *gin.Context) {
	var req CreateRequest
	if err := httpx.DecodeJSON(c, &req, createHint); err != nil {
		httpx.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	r, err := ctl.svc.Create(c.Request.Context(), c.Param("user_id"), req)
	if err != nil {
		ctl.fail(c, err)
		return
	}
	c.JSON(http.StatusCreated, toDTO(r))
}

func (ctl *Controller) list(c *gin.Context) {
	rules, err := ctl.svc.List(c.Request.Context(), c.Param("user_id"))
	if err != nil {
		ctl.fail(c, err)
		return
	}
	out := make([]ruleDTO, len(rules))
	for i, r := range rules {
		out[i] = toDTO(r)
	}
	c.JSON(http.StatusOK, gin.H{"rules": out})
}

func (ctl *Controller) delete(c *gin.Context) {
	userID, ruleID := c.Param("user_id"), c.Param("rule_id")
	if err := ctl.svc.Delete(c.Request.Context(), userID, ruleID); err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.Error(c, http.StatusNotFound, "rule "+ruleID+" not found for user "+userID+"; list rules with GET /users/"+userID+"/rules")
			return
		}
		ctl.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"rule_id": ruleID, "deleted": true})
}

func (ctl *Controller) fail(c *gin.Context, err error) {
	if inv, ok := errors.AsType[*InvalidError](err); ok {
		httpx.Error(c, http.StatusBadRequest, inv.Msg)
		return
	}
	ctl.log.Error("rule: request failed", "method", c.Request.Method, "path", c.Request.URL.Path, "err", err)
	httpx.Error(c, http.StatusInternalServerError, "internal error")
}
