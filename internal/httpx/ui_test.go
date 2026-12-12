package httpx

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestServeUI(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"index.html": "<html>app</html>", "assets/app.js": "js"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := NewRouter(quiet)
	r.GET("/users/:user_id/rules", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"rules": []any{}}) })
	if !ServeUI(r, dir) {
		t.Fatal("ServeUI refused a built dir")
	}
	cases := []struct {
		method, path string
		status       int
		contains     string
	}{
		{"GET", "/", 200, "app"},
		{"GET", "/assets/app.js", 200, "js"},
		{"GET", "/desk/u1", 200, "app"},                       // client-side route → index.html
		{"GET", "/../../etc/passwd", 400, "invalid URL path"}, // rejected, never escapes dir
		{"GET", "/users/u1/rules", 200, "rules"},              // API route untouched
		{"GET", "/users/u1/nope", 404, `"error"`},             // unknown API path stays JSON
		{"GET", "/openapi.json/x", 404, `"error"`},
		{"POST", "/somewhere", 404, `"error"`}, // only GET/HEAD reach the UI
	}
	for _, c := range cases {
		w := do(r, c.method, c.path, "", nil)
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.contains) {
			t.Errorf("%s %s = %d %q, want %d containing %q", c.method, c.path, w.Code, w.Body.String(), c.status, c.contains)
		}
	}
}

func TestServeUIWithoutBuild(t *testing.T) {
	r := NewRouter(quiet)
	if ServeUI(r, t.TempDir()) {
		t.Fatal("ServeUI accepted a dir without index.html")
	}
	if w := do(r, "GET", "/", "", nil); w.Code != 404 {
		t.Fatalf("GET / without UI = %d, want JSON 404", w.Code)
	}
}
