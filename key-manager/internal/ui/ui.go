// Package ui serves the key manager's built web app (frontend/dist) and its
// runtime /config.json. It replaces the nginx frontend image: the gateway
// signs people in and forwards their token, so the app and its API share one
// origin and one Service.
package ui

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Handler serves the files in dir, and index.html for any path that is not a
// file (folders included, so none is listed), so the app's own routes load
// on refresh. When configFile is set, /config.json is that file, never
// cached, so a chart change to branding shows on the next page load.
//
// Every response carries the headers nginx set before: no framing (the app
// revokes keys in one click), and no MIME sniffing.
func Handler(dir, configFile string) http.Handler {
	files := http.FileServer(http.Dir(dir))
	index := filepath.Join(dir, "index.html")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		if r.URL.Path == "/config.json" && configFile != "" {
			h.Set("Cache-Control", "no-store")
			http.ServeFile(w, r, configFile)
			return
		}

		p := filepath.Join(dir, filepath.Clean("/"+r.URL.Path))
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			// index.html names the hashed assets of the current build, so it
			// must not outlive a deploy in a browser cache.
			h.Set("Cache-Control", "no-cache")
			http.ServeFile(w, r, index)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			// Vite names these by content hash: a new build gets new names.
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		files.ServeHTTP(w, r)
	})
}
