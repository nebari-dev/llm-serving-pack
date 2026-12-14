package api

import (
	"net/http"
	"net/url"
)

// SameOriginWrites refuses a write (any method but GET, HEAD and OPTIONS)
// that a browser says came from another site, with 403.
//
// Behind the gateway's sign-in the browser holds the session in a cookie and
// sends it with every request to the key manager's hostname, so another site
// could otherwise make a signed-in person's browser create or revoke keys.
// Browsers mark where a request came from: Sec-Fetch-Site, and Origin on a
// write. A write is allowed when Sec-Fetch-Site is same-origin or none (typed
// or bookmarked), or, without Sec-Fetch-Site, when Origin names this host. A
// caller that sends neither, such as a service calling the in-cluster Service
// with its own bearer token, is not a browser and goes on to the token check.
func SameOriginWrites(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if !sameOrigin(r) {
			http.Error(w, "forbidden: cross-site request", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// sameOrigin reports whether r's browser headers, if any, place it on this
// host.
func sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin" || site == "none"
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Host == r.Host
}
