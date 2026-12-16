// Package usageproxy passes the web app's usage API calls on to the usage
// API (usage-console/server), so the app reaches both APIs at one address.
package usageproxy

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"
)

// Prefix is the path the usage API is served under, here and at the usage
// API itself: requests are passed on with their path unchanged. The
// key-manager's own routes are under /api/ but never under this.
const Prefix = "/api/v1/"

// New returns a handler that passes each request on to the usage API at
// target (its base URL, such as http://<release>-openmeter-console) and
// streams the answer back.
//
// The caller's Authorization header goes with it: the usage API checks the
// token itself and decides who may read. Cookies do not, since they are for
// this service and its gateway. A usage API that cannot be reached is a 502.
func New(target *url.URL, logger *slog.Logger) http.Handler {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// The time to the answer's first byte, not its last: the live traffic
	// stream stays open.
	transport.ResponseHeaderTimeout = 30 * time.Second

	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.SetXForwarded()
			pr.Out.Header.Del("Cookie")
		},
		Transport: transport,
		// Send each write on at once: the live traffic stream is one long
		// answer of small events.
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// The browser went away, such as on leaving the page.
			if errors.Is(err, context.Canceled) {
				return
			}
			logger.Error("usage API request failed", "path", r.URL.Path, "error", err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"code":"usage_api_unreachable","message":"the usage API cannot be reached right now"}}`))
		},
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The server's write timeout would cut the live traffic stream off;
		// the stream ends when the browser leaves or either server stops.
		if r.Header.Get("Accept") == "text/event-stream" {
			if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil {
				logger.Warn("usage API stream keeps the server's write timeout", "error", err)
			}
		}
		proxy.ServeHTTP(w, r)
	})
}
