package sources

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/limit-checker/internal/check"
)

// The key-owners source is what main gives the checker as its Owners.
var _ check.Owners = (*Owners)(nil)

// clock is a settable Now.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

var t0 = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// ownerJSON is a P13 answer for subject alice with mint-time groups
// "minted" and the given extra fields.
func ownerJSON(subject, extra string) string {
	s := fmt.Sprintf(`{"clientId":"key-1","subject":%q,"username":"alice","groups":["minted"]`, subject)
	if extra != "" {
		s += "," + extra
	}
	return s + "}"
}

func recordedAt(age time.Duration) string {
	return fmt.Sprintf(`"currentGroups":["team-a"],"groupsRecorded":true,"groupsRecordedAt":%q`, t0.Add(-age).Format(time.RFC3339))
}

func TestOwnersOwner(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        string
		wantSubject string
		wantGroups  []string
		wantFound   bool
		wantErr     bool
	}{
		{name: "mapped subject, groups recorded 6 days ago", status: 200, body: ownerJSON("sub-alice", recordedAt(6*24*time.Hour)),
			wantSubject: "sub-alice", wantGroups: []string{"team-a"}, wantFound: true},
		{name: "groups recorded 8 days ago are not used", status: 200, body: ownerJSON("sub-alice", recordedAt(8*24*time.Hour)),
			wantSubject: "sub-alice", wantFound: true},
		{name: "groupsRecorded false: no groups, never the minted ones", status: 200,
			body:        ownerJSON("sub-alice", `"currentGroups":["team-a"],"groupsRecorded":false,"groupsRecordedAt":"`+t0.Format(time.RFC3339)+`"`),
			wantSubject: "sub-alice", wantFound: true},
		{name: "groupsRecorded absent: no groups", status: 200, body: ownerJSON("sub-alice", ""),
			wantSubject: "sub-alice", wantFound: true},
		{name: "recorded with no groups", status: 200,
			body:        ownerJSON("sub-alice", `"groupsRecorded":true,"groupsRecordedAt":"`+t0.Format(time.RFC3339)+`"`),
			wantSubject: "sub-alice", wantFound: true},
		{name: "recorded without a time: no groups", status: 200, body: ownerJSON("sub-alice", `"currentGroups":["team-a"],"groupsRecorded":true`),
			wantSubject: "sub-alice", wantFound: true},
		{name: "found with an empty subject", status: 200, body: ownerJSON("", ""), wantFound: true},
		{name: "unknown key", status: 404, body: "unknown API key\n"},
		{name: "503", status: 503, body: "reading API keys\n", wantErr: true},
		{name: "500", status: 500, body: "boom\n", wantErr: true},
		{name: "unexpected status", status: 302, body: "", wantErr: true},
		{name: "malformed body", status: 200, body: `{"subject":`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotPath string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.EscapedPath()
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			clk := &clock{t: t0}
			o := &Owners{BaseURL: srv.URL, TTL: time.Minute, Now: clk.Now}

			subject, groups, found, err := o.Owner(context.Background(), "key-1")
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), tt.body) && tt.body != "" {
				t.Errorf("error %q carries the answer body", err)
			}
			if subject != tt.wantSubject || found != tt.wantFound || !slices.Equal(groups, tt.wantGroups) {
				t.Errorf("Owner = (%q, %v, %v), want (%q, %v, %v)", subject, groups, found, tt.wantSubject, tt.wantGroups, tt.wantFound)
			}
			if gotPath != "/internal/v1/key-owners/key-1" {
				t.Errorf("path = %q", gotPath)
			}
		})
	}
}

// The age of recorded groups is judged at the time of each call, also for
// an answer served from the cache.
func TestOwnersGroupsAgeFromCache(t *testing.T) {
	tests := []struct {
		name       string
		age        time.Duration // of the record when first fetched
		advance    time.Duration // before the second, cached, call
		wantFirst  []string
		wantSecond []string
	}{
		{name: "fresh, still fresh", age: 6 * 24 * time.Hour, advance: time.Minute,
			wantFirst: []string{"team-a"}, wantSecond: []string{"team-a"}},
		{name: "fresh, ages out while cached", age: check.GroupsMaxAge - time.Minute, advance: 2 * time.Minute,
			wantFirst: []string{"team-a"}, wantSecond: nil},
		{name: "old stays old", age: 8 * 24 * time.Hour, advance: time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = w.Write([]byte(ownerJSON("sub-alice", recordedAt(tt.age))))
			}))
			defer srv.Close()
			clk := &clock{t: t0}
			o := &Owners{BaseURL: srv.URL, TTL: time.Hour, Now: clk.Now}

			_, g1, _, err := o.Owner(context.Background(), "key-1")
			if err != nil {
				t.Fatal(err)
			}
			clk.Add(tt.advance)
			_, g2, _, err := o.Owner(context.Background(), "key-1")
			if err != nil {
				t.Fatal(err)
			}
			if n := calls.Load(); n != 1 {
				t.Errorf("key manager called %d times, want 1 (second answer from the cache)", n)
			}
			if !slices.Equal(g1, tt.wantFirst) || !slices.Equal(g2, tt.wantSecond) {
				t.Errorf("groups = %v then %v, want %v then %v", g1, g2, tt.wantFirst, tt.wantSecond)
			}
		})
	}
}

func TestOwnersCache(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		advance   time.Duration
		wantCalls int32
	}{
		{name: "answer reused within TTL", status: 200, advance: 59 * time.Second, wantCalls: 1},
		{name: "answer fetched again after TTL", status: 200, advance: time.Minute, wantCalls: 2},
		{name: "unknown key reused within TTL", status: 404, advance: 59 * time.Second, wantCalls: 1},
		{name: "error is not cached", status: 503, advance: 0, wantCalls: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(ownerJSON("sub-alice", "")))
			}))
			defer srv.Close()
			clk := &clock{t: t0}
			o := &Owners{BaseURL: srv.URL, TTL: time.Minute, Now: clk.Now}

			_, _, _, err1 := o.Owner(context.Background(), "key-1")
			clk.Add(tt.advance)
			_, _, _, err2 := o.Owner(context.Background(), "key-1")
			if (err1 != nil) != (tt.status >= 500) || (err2 != nil) != (tt.status >= 500) {
				t.Errorf("errors = %v, %v for status %d", err1, err2, tt.status)
			}
			if n := calls.Load(); n != tt.wantCalls {
				t.Errorf("key manager called %d times, want %d", n, tt.wantCalls)
			}
		})
	}
}

func TestOwnersTimeout(t *testing.T) {
	tests := []struct {
		name string
		http *http.Client
	}{
		{name: "the given client's timeout", http: &http.Client{Timeout: 20 * time.Millisecond}},
		{name: "the default client's timeout", http: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-release:
				case <-r.Context().Done():
				}
			}))
			defer srv.Close()
			defer close(release)
			o := &Owners{BaseURL: srv.URL, HTTP: tt.http, TTL: time.Minute, Now: (&clock{t: t0}).Now}

			start := time.Now()
			_, _, found, err := o.Owner(context.Background(), "key-1")
			if err == nil || found {
				t.Fatalf("Owner = found %v, err %v; want a timeout error", found, err)
			}
			if d := time.Since(start); d >= 2*DefaultLookupTimeout {
				t.Errorf("lookup took %v", d)
			}
		})
	}
}

// A client ID is one path segment.
func TestOwnersEscapesClientID(t *testing.T) {
	tests := []struct {
		name     string
		baseURL  string // after the server's address
		clientID string
		wantPath string
	}{
		{name: "plain", clientID: "llm-key-1", wantPath: "/internal/v1/key-owners/llm-key-1"},
		{name: "base URL with a trailing slash", baseURL: "/", clientID: "k", wantPath: "/internal/v1/key-owners/k"},
		{name: "slash and query", clientID: "a/b?c", wantPath: "/internal/v1/key-owners/a%2Fb%3Fc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotPath string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.EscapedPath()
				w.WriteHeader(404)
			}))
			defer srv.Close()
			o := &Owners{BaseURL: srv.URL + tt.baseURL, TTL: time.Minute, Now: (&clock{t: t0}).Now}
			if _, _, _, err := o.Owner(context.Background(), tt.clientID); err != nil {
				t.Fatal(err)
			}
			if gotPath != tt.wantPath {
				t.Errorf("path = %q, want %q", gotPath, tt.wantPath)
			}
		})
	}
}

// A negative answer (unknown key, or a key found with no subject) is reused
// for NegativeTTL only, so a key minted moments ago is soon seen; a positive
// answer keeps TTL. A zero NegativeTTL uses TTL.
func TestOwnersNegativeCache(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		subject     string
		negativeTTL time.Duration
		advance     time.Duration
		wantCalls   int32
	}{
		{name: "unknown key reused within the negative TTL", status: 404, negativeTTL: 10 * time.Second, advance: 9 * time.Second, wantCalls: 1},
		{name: "unknown key fetched again after the negative TTL", status: 404, negativeTTL: 10 * time.Second, advance: 10 * time.Second, wantCalls: 2},
		{name: "empty subject fetched again after the negative TTL", status: 200, subject: "", negativeTTL: 10 * time.Second, advance: 10 * time.Second, wantCalls: 2},
		{name: "empty subject reused within the negative TTL", status: 200, subject: "", negativeTTL: 10 * time.Second, advance: 9 * time.Second, wantCalls: 1},
		{name: "known owner keeps the TTL", status: 200, subject: "sub-alice", negativeTTL: 10 * time.Second, advance: 59 * time.Second, wantCalls: 1},
		{name: "zero negative TTL uses the TTL", status: 404, advance: 59 * time.Second, wantCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(ownerJSON(tt.subject, "")))
			}))
			defer srv.Close()
			clk := &clock{t: t0}
			o := &Owners{BaseURL: srv.URL, TTL: time.Minute, NegativeTTL: tt.negativeTTL, Now: clk.Now}

			for i := range 2 {
				if _, _, _, err := o.Owner(context.Background(), "key-1"); err != nil {
					t.Fatalf("call %d: %v", i, err)
				}
				clk.Add(tt.advance)
			}
			if n := calls.Load(); n != tt.wantCalls {
				t.Errorf("key manager called %d times, want %d", n, tt.wantCalls)
			}
		})
	}
}
