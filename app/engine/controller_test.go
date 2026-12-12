package engine

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"hackathon-backend/internal/httpx"
)

func TestEvalTicksController(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newHarness(t)
	h.start()
	h.mustAddRule("r1", []string{"EVAL:A"}, crossAbove)
	r := httpx.NewRouter(slog.New(slog.DiscardHandler))
	NewController(h.eng, "secret", slog.New(slog.DiscardHandler)).Register(r)

	post := func(auth, body string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "/eval/ticks", strings.NewReader(body))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	ok := `{"ticks": [
		{"symbol": "EVAL:A", "price": 1.0849, "timestamp": "2026-12-12T15:00:00.120Z"},
		{"symbol": "EVAL:A", "price": 1.0852, "timestamp": "2026-12-12T15:00:00.480Z"}]}`
	cases := []struct {
		name, auth, body string
		code             int
		want             string
	}{
		{"no token", "", ok, 401, ""},
		{"wrong token", "Bearer nope", ok, 401, ""},
		{"bad json", "Bearer secret", `{"ticks": [`, 400, ""},
		{"missing price", "Bearer secret", `{"ticks": [{"symbol": "EVAL:A", "timestamp": "2026-12-12T15:00:00Z"}]}`, 400, `{"error":"ticks[0].price: missing; give a number, e.g. 1.0849"}`},
		{"bad timestamp", "Bearer secret", `{"ticks": [{"symbol": "EVAL:A", "price": 1, "timestamp": "yesterday"}]}`, 400, ""},
		{"ok", "Bearer secret", ok, 200, `{"accepted":2}`},
		{"out of order", "Bearer secret", `{"ticks": [{"symbol": "EVAL:A", "price": 1, "timestamp": "2026-12-12T15:00:00.100Z"}]}`, 400,
			`{"error":"ticks[0]: EVAL:A timestamp 2026-12-12T15:00:00.100Z is before the previous tick 2026-12-12T15:00:00.480Z"}`},
		{"empty", "Bearer secret", `{"ticks": []}`, 200, `{"accepted":0}`},
	}
	for _, c := range cases {
		code, body := post(c.auth, c.body)
		if code != c.code || (c.want != "" && body != c.want) || (code >= 400 && !strings.HasPrefix(body, `{"error":`)) {
			t.Errorf("%s: %d %s, want %d %s", c.name, code, body, c.code, c.want)
		}
	}
	// Alerts are readable as soon as the 200 arrives.
	wantTimes(t, h.alertsFor("r1"), 480*ms)
}
