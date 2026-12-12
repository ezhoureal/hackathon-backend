package httpx

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"
)

// apiPrefixes are paths that always answer JSON, never the UI.
var apiPrefixes = []string{"/users/", "/eval/", "/candles", "/openapi.json"}

func isAPIPath(p string) bool {
	for _, pre := range apiPrefixes {
		if strings.HasPrefix(p, pre) || p == strings.TrimSuffix(pre, "/") {
			return true
		}
	}
	return false
}

// ServeUI serves the built single-page app in dir (app/ui/dist) on every GET/HEAD that no API
// route matched: an existing file is served as is, anything else gets index.html so client-side
// routes survive a reload. API paths keep the JSON 404. It reports false, and changes nothing,
// when dir has no index.html (UI not built), so the API still runs alone.
func ServeUI(r *gin.Engine, dir string) bool {
	if dir == "" {
		return false
	}
	index := filepath.Join(dir, "index.html")
	if st, err := os.Stat(index); err != nil || st.IsDir() {
		return false
	}
	files := http.FileServer(http.Dir(dir))
	r.NoRoute(func(c *gin.Context) {
		p := c.Request.URL.Path
		if (c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead) || isAPIPath(p) {
			Error(c, http.StatusNotFound, "no route "+c.Request.Method+" "+p+"; see GET /openapi.json")
			return
		}
		clean := path.Clean("/" + p)
		if st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(clean))); err == nil && !st.IsDir() {
			if strings.HasPrefix(clean, "/assets/") {
				c.Header("Cache-Control", "public, max-age=31536000, immutable") // Vite hashes these names
			}
			files.ServeHTTP(c.Writer, c.Request)
			return
		}
		c.Header("Cache-Control", "no-cache")
		c.File(index)
	})
	return true
}
