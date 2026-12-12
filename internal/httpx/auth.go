package httpx

import (
	"crypto/subtle"
	"log/slog"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// BearerAuth requires "Authorization: Bearer <token>". An empty token fails closed: every request
// gets 401.
func BearerAuth(token string) gin.HandlerFunc {
	if token == "" {
		slog.Warn("httpx: bearer token not configured; every protected request will get 401")
	}
	want := []byte(token)
	return func(c *gin.Context) {
		got, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
		if !ok || token == "" || subtle.ConstantTimeCompare([]byte(got), want) != 1 {
			c.Header("WWW-Authenticate", "Bearer")
			Error(c, http.StatusUnauthorized, "missing or invalid bearer token; send Authorization: Bearer <token>")
			return
		}
		c.Next()
	}
}
