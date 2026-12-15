package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/api"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/limits"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/myusage"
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
				mux := newMux(api.NewHandler(nil, nil, discardLogger()), lh, nil, nil)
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
	mux := newMux(api.NewHandler(nil, nil, discardLogger()), nil, nil, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("/healthz: %d", rec.Code)
	}
}

// TestUsageRoutesOnlyWithUsageAPI: without a usage API every path under
// /api/v1/ is 404 and nothing is passed on; with one, GETs reach it with
// their path and nothing else does (the usage API is read-only).
func TestUsageRoutesOnlyWithUsageAPI(t *testing.T) {
	var seen []string
	usage := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusOK)
	})
	do := func(mux *http.ServeMux, method, target string) int {
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(method, target, nil))
		return rr.Code
	}

	off := newMux(api.NewHandler(nil, nil, discardLogger()), nil, nil, nil)
	if code := do(off, "GET", "/api/v1/demo/session"); code != http.StatusNotFound {
		t.Errorf("no usage API: GET /api/v1/demo/session = %d, want 404", code)
	}

	on := newMux(api.NewHandler(nil, nil, discardLogger()), nil, nil, usage)
	if code := do(on, "GET", "/api/v1/demo/spend?range=24h"); code != http.StatusOK {
		t.Errorf("usage API: GET /api/v1/demo/spend = %d, want 200", code)
	}
	if code := do(on, "POST", "/api/v1/demo/spend"); code != http.StatusMethodNotAllowed {
		t.Errorf("usage API: POST /api/v1/demo/spend = %d, want 405", code)
	}
	if want := []string{"GET /api/v1/demo/spend"}; !slicesEqual(seen, want) {
		t.Errorf("usage API saw %v, want %v", seen, want)
	}
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestMyUsageRouteOnlyWhenEnabled: without the my-usage handler the route
// is 404, so the app hides the page; with it, it is served.
func TestMyUsageRouteOnlyWhenEnabled(t *testing.T) {
	user := api.UserInfo{Username: "ada"}
	do := func(mh *myusage.Handler) int {
		mux := newMux(api.NewHandler(nil, nil, discardLogger()), nil, mh, nil)
		srv := api.AuthMiddleware(api.AuthConfig{DevMode: true, DevIdentity: user})(mux)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest("GET", "/api/usage/me", nil))
		return rec.Code
	}
	if code := do(nil); code != http.StatusNotFound {
		t.Errorf("off: %d, want 404", code)
	}
	if code := do(myusage.NewHandler(nil, nil, false, time.Now)); code != http.StatusOK {
		t.Errorf("on: %d, want 200", code)
	}
}
