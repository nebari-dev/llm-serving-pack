package ui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func site(t *testing.T) (dir, config string) {
	t.Helper()
	dir = t.TempDir()
	write := func(name, body string) {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("index.html", "<html>app</html>")
	write("assets/app-1234.js", "console.log(1)")
	write("config.json", `{"title":"baked"}`)
	config = filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(config, []byte(`{"title":"chart"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, config
}

func get(h http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestHandler(t *testing.T) {
	dir, config := site(t)
	h := Handler(dir, config)

	tests := []struct {
		name, method, path string
		code               int
		body, cache        string
	}{
		{name: "root", method: "GET", path: "/", code: 200, body: "app", cache: "no-cache"},
		{name: "app route loads on refresh", method: "GET", path: "/models/llm/qwen", code: 200, body: "app", cache: "no-cache"},
		{name: "folder is not listed", method: "GET", path: "/assets/", code: 200, body: "app", cache: "no-cache"},
		{name: "hashed asset is cached", method: "GET", path: "/assets/app-1234.js", code: 200, body: "console.log", cache: "immutable"},
		{name: "chart config wins over the baked one", method: "GET", path: "/config.json", code: 200, body: "chart", cache: "no-store"},
		{name: "dot segments are refused", method: "GET", path: "/../../etc/passwd", code: 400},
		{name: "writes are refused", method: "POST", path: "/", code: 405},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := get(h, tc.method, tc.path)
			if rec.Code != tc.code {
				t.Fatalf("status %d, want %d", rec.Code, tc.code)
			}
			if !strings.Contains(rec.Body.String(), tc.body) {
				t.Errorf("body %q, want it to hold %q", rec.Body, tc.body)
			}
			if !strings.Contains(rec.Header().Get("Cache-Control"), tc.cache) {
				t.Errorf("Cache-Control %q, want %q", rec.Header().Get("Cache-Control"), tc.cache)
			}
			if rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("security headers missing: %v", rec.Header())
			}
		})
	}
}

func TestHandlerWithoutConfigFile(t *testing.T) {
	dir, _ := site(t)
	rec := get(Handler(dir, ""), "GET", "/config.json")
	if !strings.Contains(rec.Body.String(), "baked") {
		t.Errorf("body %q, want the config.json built into the app", rec.Body)
	}
}
