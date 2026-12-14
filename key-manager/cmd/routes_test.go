package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/api"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

// TestLimitsRoutesOnlyWhenEnabled: with limits off every limits route is 404
// (P8) and the key routes still answer; with limits on they are served.
func TestLimitsRoutesOnlyWhenEnabled(t *testing.T) {
	routes := []struct{ method, target, body string }{
		{"GET", "/api/limits/me", ""},
		{"GET", "/api/limits", ""},
		{"PUT", "/api/limits/default", `{"limit":"1"}`},
		{"DELETE", "/api/limits/default", ""},
		{"PUT", "/api/limits/groups", `{"group":"g","limit":"1"}`},
		{"DELETE", "/api/limits/groups?group=g", ""},
		{"PUT", "/api/limits/people", `{"subject":"s","limit":"1"}`},
		{"DELETE", "/api/limits/people?subject=s", ""},
	}
	admin := api.UserInfo{Subject: "s", Groups: []string{"/llm-usage-admins"}}
	tests := []struct {
		name    string
		enabled bool
	}{
		{name: "off", enabled: false},
		{name: "on", enabled: true},
	}
	for _, tc := range tests {
		for _, rt := range routes {
			t.Run(tc.name+"/"+rt.method+" "+rt.target, func(t *testing.T) {
				var lh *limits.Handler
				if tc.enabled {
					lh = limits.NewHandler(emptyStore{}, noCosts{}, nil, []string{"llm-usage-admins"}, oidc.GroupFormPath, time.Now)
				}
				mux := newMux(api.NewHandler(nil, nil, discardLogger()), lh)
				srv := api.AuthMiddleware(api.AuthConfig{DevMode: true, DevIdentity: admin})(mux)
				rec := httptest.NewRecorder()
				srv.ServeHTTP(rec, httptest.NewRequest(rt.method, rt.target, strings.NewReader(rt.body)))
				if !tc.enabled && rec.Code != http.StatusNotFound {
					t.Errorf("limits off: status %d, want 404", rec.Code)
				}
				if tc.enabled && rec.Code >= 400 {
					t.Errorf("limits on: status %d: %s", rec.Code, rec.Body)
				}
			})
		}
	}
	// The key routes are there either way.
	mux := newMux(api.NewHandler(nil, nil, discardLogger()), nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("/healthz: %d", rec.Code)
	}
}

// TestUnknownAPIPathIsNotTheApp: with the web app served at "/", an /api/
// path no route serves still answers 404, not the app's index.html.
func TestUnknownAPIPathIsNotTheApp(t *testing.T) {
	mux := newMux(api.NewHandler(nil, nil, discardLogger()), nil)
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("app"))
	}))
	for path, want := range map[string]int{"/api/nope": http.StatusNotFound, "/api/limits/me": http.StatusNotFound, "/models": http.StatusOK} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("%s: status %d, want %d", path, rec.Code, want)
		}
	}
}
