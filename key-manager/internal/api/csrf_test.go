package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSameOriginWrites(t *testing.T) {
	tests := []struct {
		name    string
		method  string
		headers map[string]string
		want    int
	}{
		{name: "read from another site", method: "GET", headers: map[string]string{"Sec-Fetch-Site": "cross-site"}, want: http.StatusOK},
		{name: "write from this origin", method: "POST", headers: map[string]string{"Sec-Fetch-Site": "same-origin"}, want: http.StatusOK},
		{name: "write typed by the user", method: "DELETE", headers: map[string]string{"Sec-Fetch-Site": "none"}, want: http.StatusOK},
		{name: "write from another site", method: "POST", headers: map[string]string{"Sec-Fetch-Site": "cross-site"}, want: http.StatusForbidden},
		{name: "write from a sibling subdomain", method: "DELETE", headers: map[string]string{"Sec-Fetch-Site": "same-site"}, want: http.StatusForbidden},
		{name: "fetch metadata wins over a matching origin", method: "PUT", headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://keys.example.com"}, want: http.StatusForbidden},
		{name: "older browser, same origin", method: "POST", headers: map[string]string{"Origin": "https://keys.example.com"}, want: http.StatusOK},
		{name: "older browser, other origin", method: "POST", headers: map[string]string{"Origin": "https://evil.example.org"}, want: http.StatusForbidden},
		{name: "opaque origin", method: "POST", headers: map[string]string{"Origin": "null"}, want: http.StatusForbidden},
		{name: "service with no browser headers", method: "PUT", want: http.StatusOK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := SameOriginWrites(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			r := httptest.NewRequest(tc.method, "https://keys.example.com/api/keys", nil)
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != tc.want {
				t.Errorf("status %d, want %d", rec.Code, tc.want)
			}
		})
	}
}
