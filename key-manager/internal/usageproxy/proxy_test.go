package usageproxy

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func newProxy(t *testing.T, upstream http.Handler) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)
	target, err := url.Parse(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(target, slog.New(slog.NewTextHandler(io.Discard, nil))))
	t.Cleanup(srv.Close)
	return srv
}

// The path, the query and the caller's token reach the usage API as sent;
// cookies stay behind; the answer comes back as the usage API gave it.
func TestPassesRequestOn(t *testing.T) {
	var got *http.Request
	srv := newProxy(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(r.Context())
		w.Header().Set("X-Receipts-Continue-Before", "42")
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, `{"error":"no"}`)
	}))

	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/demo/spend?range=24h&by=team", nil)
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Cookie", "session=secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)

	if got == nil {
		t.Fatal("the usage API saw no request")
	}
	if got.URL.Path != "/api/v1/demo/spend" || got.URL.RawQuery != "range=24h&by=team" {
		t.Errorf("usage API saw %s?%s", got.URL.Path, got.URL.RawQuery)
	}
	if h := got.Header.Get("Authorization"); h != "Bearer tok" {
		t.Errorf("Authorization = %q, want the caller's", h)
	}
	if h := got.Header.Get("Cookie"); h != "" {
		t.Errorf("Cookie = %q, want none", h)
	}
	if resp.StatusCode != http.StatusForbidden || string(body) != `{"error":"no"}` {
		t.Errorf("answer = %d %s, want the usage API's own", resp.StatusCode, body)
	}
	if h := resp.Header.Get("X-Receipts-Continue-Before"); h != "42" {
		t.Errorf("X-Receipts-Continue-Before = %q, want 42", h)
	}
}

// An event reaches the browser while the stream is still open.
func TestStreamsEventsAsTheyArrive(t *testing.T) {
	release := make(chan struct{})
	srv := newProxy(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: receipt\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		<-release
	}))
	defer close(release)

	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/demo/stream/traffic", nil)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	line := make(chan string, 1)
	go func() {
		l, _ := bufio.NewReader(resp.Body).ReadString('\n')
		line <- l
	}()
	select {
	case l := <-line:
		if strings.TrimSpace(l) != "event: receipt" {
			t.Errorf("first line = %q", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event arrived while the stream was open")
	}
}

// A usage API that is down is a 502, not a hang or a 500.
func TestUnreachableIsBadGateway(t *testing.T) {
	up := httptest.NewServer(http.NotFoundHandler())
	target, _ := url.Parse(up.URL)
	up.Close()
	srv := httptest.NewServer(New(target, slog.New(slog.NewTextHandler(io.Discard, nil))))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/demo/session")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "usage_api_unreachable") {
		t.Errorf("answer = %d %s, want 502 usage_api_unreachable", resp.StatusCode, body)
	}
}
