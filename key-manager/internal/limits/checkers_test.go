package limits

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/shared/checkerstatus"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

// checkerPod serves one pod's /status, or the given code.
func checkerPod(t *testing.T, st checkerstatus.Status, code int) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != checkerstatus.Path {
			http.NotFound(w, r)
			return
		}
		if code != http.StatusOK {
			w.WriteHeader(code)
			return
		}
		_ = json.NewEncoder(w).Encode(st)
	}))
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

func TestDNSCheckersAddsUpThePods(t *testing.T) {
	early := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	age := 12.0
	a := checkerPod(t, checkerstatus.Status{Pod: "a", StartedAt: early.Add(time.Hour), Checks: 10, Refusals: 2, FailOpen: map[string]int64{"owner_lookup": 1}, SpendAgeSeconds: &age}, http.StatusOK)
	b := checkerPod(t, checkerstatus.Status{Pod: "b", StartedAt: early, Checks: 5, Refusals: 1, FailOpen: map[string]int64{"owner_lookup": 2, "limits": 1}}, http.StatusOK)
	broken := checkerPod(t, checkerstatus.Status{}, http.StatusInternalServerError)

	// Every pod listens on its own port here; in a cluster they share one.
	byIP := map[string]string{}
	var ips []string
	for i, addr := range []string{a, b, broken} {
		ip := net.IPv4(10, 0, 0, byte(i+1)).String()
		byIP[ip] = addr
		ips = append(ips, ip)
	}
	d := &DNSCheckers{
		Host:    "checker-pods.ns.svc",
		Port:    "8081",
		Resolve: func(_ context.Context, host string) ([]string, error) { return ips, nil },
		HTTP: &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			ip, _, _ := net.SplitHostPort(addr)
			return (&net.Dialer{}).DialContext(ctx, network, byIP[ip])
		}}},
	}
	rep, err := d.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Pods) != 3 || rep.Pods[0].Status == nil || rep.Pods[0].Status.Pod != "a" || rep.Pods[1].Status.Pod != "b" {
		t.Fatalf("pods = %+v", rep.Pods)
	}
	if rep.Pods[2].Status != nil || rep.Pods[2].Error != "answered 500" {
		t.Errorf("broken pod = %+v, want answered 500", rep.Pods[2])
	}
	want := CheckerTotals{Checks: 15, Refusals: 3, FailOpen: map[string]int64{"owner_lookup": 3, "limits": 1}, Since: &early}
	if !reflect.DeepEqual(rep.Totals, want) {
		t.Errorf("totals = %+v, want %+v", rep.Totals, want)
	}
}

func TestDNSCheckersLookup(t *testing.T) {
	t.Run("no ready pod is an empty report", func(t *testing.T) {
		d := &DNSCheckers{Host: "x", Port: "1", Resolve: func(context.Context, string) ([]string, error) {
			return nil, &net.DNSError{Err: "no such host", Name: "x", IsNotFound: true}
		}}
		rep, err := d.Read(context.Background())
		if err != nil || len(rep.Pods) != 0 || rep.Totals.Checks != 0 || rep.Totals.Since != nil {
			t.Errorf("report = %+v, %v; want empty", rep, err)
		}
	})
	t.Run("a failed lookup fails the read", func(t *testing.T) {
		d := &DNSCheckers{Host: "x", Port: "1", Resolve: func(context.Context, string) ([]string, error) {
			return nil, &net.DNSError{Err: "server misbehaving", Name: "x", IsTemporary: true}
		}}
		if _, err := d.Read(context.Background()); err == nil {
			t.Error("want an error")
		}
	})
}

func TestNewDNSCheckers(t *testing.T) {
	d, err := NewDNSCheckers("x-limit-checker-pods.ns.svc:8081")
	if err != nil || d.Host != "x-limit-checker-pods.ns.svc" || d.Port != "8081" {
		t.Errorf("got %+v, %v", d, err)
	}
	for _, bad := range []string{"", "host", ":8081", "host:"} {
		if _, err := NewDNSCheckers(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

type fakeCheckers struct {
	rep CheckerReport
	err error
}

func (f fakeCheckers) Read(context.Context) (CheckerReport, error) { return f.rep, f.err }

func TestCheckerStatusRoute(t *testing.T) {
	base := func() *Handler {
		return NewHandler(&memStore{}, &fakeCosts{}, nil, []string{"llm-usage-admins"}, oidc.GroupFormPath, time.Now)
	}
	if rec := serve(t, base(), limitsAdmin, "GET", "/api/limits/checkers", ""); rec.Code != http.StatusNotFound {
		t.Errorf("not configured: status %d, want 404", rec.Code)
	}
	if rec := serve(t, base().WithCheckers(fakeCheckers{err: errors.New("dns")}), limitsAdmin, "GET", "/api/limits/checkers", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("lookup failed: status %d, want 503", rec.Code)
	}
	rec := serve(t, base().WithCheckers(fakeCheckers{rep: report(nil)}), limitsAdmin, "GET", "/api/limits/checkers", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	want := map[string]any{"pods": []any{}, "totals": map[string]any{"checks": float64(0), "refusals": float64(0), "failOpen": map[string]any{}, "since": nil}}
	if got := decodeJSON(t, rec); !reflect.DeepEqual(got, want) {
		t.Errorf("answer = %v, want %v", got, want)
	}
}
