// Package httpx holds HTTP plumbing shared by every controller: the JSON error shape, the router
// skeleton, bearer auth for /eval, JSON decoding with actionable 400 reasons, time formats and the
// OpenAPI document.
package httpx

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// ErrorBody is the body of every non-2xx response.
type ErrorBody struct {
	Error string `json:"error"`
}

// Error aborts the request with {"error": msg}.
func Error(c *gin.Context, status int, msg string) {
	c.AbortWithStatusJSON(status, ErrorBody{Error: msg})
}

// NewRouter returns gin.New() with the explicit middleware chain (recovery, request log) and JSON
// 404/405 handlers. Controllers register their routes on it.
func NewRouter(log *slog.Logger) *gin.Engine {
	r := gin.New()
	r.HandleMethodNotAllowed = true
	r.Use(Recovery(log), RequestLog(log))
	r.NoRoute(func(c *gin.Context) {
		Error(c, http.StatusNotFound, "no route "+c.Request.Method+" "+c.Request.URL.Path+"; see GET /openapi.json")
	})
	r.NoMethod(func(c *gin.Context) {
		Error(c, http.StatusMethodNotAllowed, "method "+c.Request.Method+" not allowed on "+c.Request.URL.Path+"; see GET /openapi.json")
	})
	return r
}

// Recovery turns a panic into a logged 500 {"error": "internal error"}.
func Recovery(log *slog.Logger) gin.HandlerFunc {
	return gin.CustomRecoveryWithWriter(nil, func(c *gin.Context, err any) {
		log.Error("http: panic", "method", c.Request.Method, "path", c.Request.URL.Path, "panic", err)
		Error(c, http.StatusInternalServerError, "internal error")
	})
}

// RequestLog logs one line per request: debug for 2xx/3xx, warn for 4xx, error for 5xx.
func RequestLog(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		status := c.Writer.Status()
		level := slog.LevelDebug
		switch {
		case status >= 500:
			level = slog.LevelError
		case status >= 400:
			level = slog.LevelWarn
		}
		log.Log(c.Request.Context(), level, "http",
			"method", c.Request.Method, "path", c.FullPath(), "status", status, "dur", time.Since(start))
	}
}
