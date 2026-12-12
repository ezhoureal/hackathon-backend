package httpx

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func init() { gin.SetMode(gin.TestMode) }

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func do(r http.Handler, method, path, body string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func errorOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var b ErrorBody
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil || b.Error == "" {
		t.Fatalf("body %q is not {\"error\": non-empty}", w.Body.String())
	}
	return b.Error
}

func TestRouterJSONErrors(t *testing.T) {
	r := NewRouter(quiet)
	r.GET("/x", func(c *gin.Context) { panic("boom") })
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/nope", 404},
		{"POST", "/x", 405},
		{"GET", "/x", 500},
	} {
		w := do(r, tc.method, tc.path, "", nil)
		if w.Code != tc.status {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, w.Code, tc.status)
		}
		errorOf(t, w)
	}
}

func TestBearerAuth(t *testing.T) {
	for _, tc := range []struct {
		name, token, header string
		status              int
	}{
		{"ok", "s3cret", "Bearer s3cret", 200},
		{"missing", "s3cret", "", 401},
		{"wrong", "s3cret", "Bearer nope", 401},
		{"no scheme", "s3cret", "s3cret", 401},
		{"unset token fails closed", "", "Bearer ", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRouter(quiet)
			r.POST("/eval/ticks", BearerAuth(tc.token), func(c *gin.Context) { c.JSON(200, gin.H{"accepted": 0}) })
			w := do(r, "POST", "/eval/ticks", "{}", map[string]string{"Authorization": tc.header})
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d", w.Code, tc.status)
			}
			if tc.status == 401 {
				errorOf(t, w)
				if w.Header().Get("WWW-Authenticate") != "Bearer" {
					t.Error("missing WWW-Authenticate")
				}
			}
		})
	}
}

func TestFormatTime(t *testing.T) {
	for in, want := range map[time.Time]string{
		time.Date(2026, 12, 12, 15, 0, 0, 480_000_000, time.UTC):          "2026-12-12T15:00:00.480Z",
		time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC):                    "2026-12-12T15:00:00.000Z",
		time.Date(2026, 12, 12, 16, 0, 0, 0, time.FixedZone("CET", 3600)): "2026-12-12T15:00:00.000Z",
		time.Date(2026, 12, 12, 15, 0, 0, 480_123_000, time.UTC):          "2026-12-12T15:00:00.480123Z",
	} {
		if got := FormatTime(in); got != want {
			t.Errorf("FormatTime(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestParseSince(t *testing.T) {
	want := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	for _, in := range []string{
		"2026-12-12T15:00:00Z",
		"2026-12-12T15:00:00.000Z",
		"2026-12-12T16:00:00+01:00",
		"2026-12-12T16:00:00 01:00", // unescaped '+' arrives as a space
		"1797087600",
		"1797087600000",
		"1797087600.0",
	} {
		got, err := ParseSince(in)
		if err != nil || !got.Equal(want) {
			t.Errorf("ParseSince(%q) = %v, %v", in, got, err)
		}
	}
	if got, err := ParseSince("2026-12-12"); err != nil || !got.Equal(time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("date = %v, %v", got, err)
	}
	if got, err := ParseSince("1797087600480"); err != nil || got.Nanosecond() != 480_000_000 {
		t.Errorf("ms = %v, %v", got, err)
	}
	for _, bad := range []string{"", "yesterday", "-5", "2026-13-01T00:00:00Z"} {
		if _, err := ParseSince(bad); err == nil || !strings.HasPrefix(err.Error(), "since:") {
			t.Errorf("ParseSince(%q) err = %v", bad, err)
		}
	}
}

func TestDecodeJSON(t *testing.T) {
	type req struct {
		Name    string   `json:"name"`
		Symbols []string `json:"symbols"`
	}
	const hint = `{"name","symbols"}`
	for _, tc := range []struct {
		body, wantPrefix string
	}{
		{`{"name":"x","symbols":["A"]}`, ""},
		{``, "empty body"},
		{`{"name":`, "invalid JSON"},
		{`{"name" 1}`, "invalid JSON at byte"},
		{`{"nmae":"x"}`, `unknown field "nmae"; allowed fields: "name","symbols"`},
		{`{"symbols":"A"}`, "symbols: must be an array of strings"},
		{`[1]`, "body must be a JSON object"},
		{`{} {}`, "unexpected data after the JSON object"},
	} {
		r := gin.New()
		var got error
		r.POST("/", func(c *gin.Context) { var v req; got = DecodeJSON(c, &v, hint) })
		do(r, "POST", "/", tc.body, nil)
		switch {
		case tc.wantPrefix == "" && got != nil:
			t.Errorf("%q: unexpected %v", tc.body, got)
		case tc.wantPrefix != "" && (got == nil || !strings.HasPrefix(got.Error(), tc.wantPrefix)):
			t.Errorf("%q: err = %v, want prefix %q", tc.body, got, tc.wantPrefix)
		}
	}
}

func TestOpenAPI(t *testing.T) {
	base, err := OpenAPI(nil)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(base, &doc); err != nil {
		t.Fatal(err)
	}
	for path, methods := range map[string][]string{
		"/users/{user_id}/rules":                    {"get", "post"},
		"/users/{user_id}/rules/{rule_id}":          {"delete"},
		"/users/{user_id}/rules/{rule_id}/backtest": {"get"},
		"/users/{user_id}/alerts":                   {"get"},
		"/eval/ticks":                               {"post"},
		"/openapi.json":                             {"get"},
	} {
		for _, m := range methods {
			if _, ok := doc.Paths[path][m]; !ok {
				t.Errorf("missing %s %s", m, path)
			}
		}
	}
	if doc.Components.Schemas["Condition"]["x-placeholder"] != true {
		t.Error("placeholder Condition schema missing")
	}

	patched, err := OpenAPI(json.RawMessage(`{"description":"generated","oneOf":[{"$ref":"#"},{"$ref":"#/$defs/operand"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(patched, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Components.Schemas["Condition"]["description"] != "generated" {
		t.Errorf("Condition not replaced: %v", doc.Components.Schemas["Condition"])
	}
	oneOf := doc.Components.Schemas["Condition"]["oneOf"].([]any)
	if oneOf[0].(map[string]any)["$ref"] != "#/components/schemas/Condition" {
		t.Errorf("root $ref not rewritten: %v", oneOf[0])
	}
	if oneOf[1].(map[string]any)["$ref"] != "#/components/schemas/Condition/$defs/operand" {
		t.Errorf("$defs $ref not rewritten: %v", oneOf[1])
	}

	r := NewRouter(quiet)
	r.GET("/openapi.json", OpenAPIHandler(patched))
	w := do(r, "GET", "/openapi.json", "", nil)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("serve = %d %q", w.Code, w.Header().Get("Content-Type"))
	}
}
