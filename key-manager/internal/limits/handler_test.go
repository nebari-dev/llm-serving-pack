package limits

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/api"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/identity"
	sharedlimits "github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
	"github.com/nebari-dev/llm-serving-pack/shared/spend"
)

// memStore is an in-memory Store that keeps every write it is given.
type memStore struct {
	mu      sync.Mutex
	set     sharedlimits.Set
	loadErr error
	putErr  error
	puts    []sharedlimits.Entry
	deletes []string // "kind:key"
}

func (s *memStore) Load(context.Context) (sharedlimits.Set, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.set, s.loadErr
}

func (s *memStore) Put(_ context.Context, e sharedlimits.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.putErr != nil {
		return s.putErr
	}
	s.puts = append(s.puts, e)
	return nil
}

func (s *memStore) Delete(_ context.Context, kind sharedlimits.Kind, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.putErr != nil {
		return s.putErr
	}
	s.deletes = append(s.deletes, string(kind)+":"+key)
	return nil
}

// DeleteGroup records "group:<group>"; the matching across forms is the
// ConfigMapStore's (TestDeleteGroupAcrossForms).
func (s *memStore) DeleteGroup(_ context.Context, group string, _ oidc.GroupForm) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.putErr != nil {
		return s.putErr
	}
	s.deletes = append(s.deletes, "group:"+group)
	return nil
}

// fakeCosts prices one feature with the given spend per subject.
type fakeCosts struct {
	spent map[string]string
	err   error
	from  time.Time
	to    time.Time
}

func (c *fakeCosts) Features(context.Context) ([]spend.Feature, error) {
	if c.err != nil {
		return nil, c.err
	}
	return []spend.Feature{{ID: "f", Priced: true}}, nil
}

func (c *fakeCosts) BySubject(_ context.Context, _ string, from, to time.Time) (map[string]sharedlimits.Amount, error) {
	c.from, c.to = from, to
	out := map[string]sharedlimits.Amount{}
	for s, v := range c.spent {
		a, err := sharedlimits.ParseAmount(v)
		if err != nil {
			return nil, err
		}
		out[s] = a
	}
	return out, nil
}

// fakeNames is an identity.Recorder holding records by subject.
type fakeNames struct {
	seen map[string]identity.Seen
	err  error
}

func (n *fakeNames) Record(context.Context, identity.Seen) error { return nil }
func (n *fakeNames) Lookup(_ context.Context, subject string) (identity.Seen, bool, error) {
	if n.err != nil {
		return identity.Seen{}, false, n.err
	}
	s, ok := n.seen[subject]
	return s, ok, nil
}
func (n *fakeNames) ByUsername(context.Context, string) (identity.Seen, int, error) {
	return identity.Seen{}, 0, nil
}

var testNow = time.Date(2026, 12, 10, 15, 4, 5, 0, time.UTC)

// serve sends one request as user (through the dev-mode auth middleware,
// which injects the identity) to h's routes.
func serve(t *testing.T, h *Handler, user api.UserInfo, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	srv := api.AuthMiddleware(api.AuthConfig{DevMode: true, DevIdentity: user})(mux)
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, target, nil)
	} else {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("answer is not a JSON object: %v: %q", err, rec.Body.String())
	}
	return m
}

var (
	// admin's groups match the admin group in both path and name form.
	admin  = api.UserInfo{Username: "ada", Subject: "sub-ada", Groups: []string{"/llm-usage-admins", "llm-usage-admins"}}
	person = api.UserInfo{Username: "bob", Subject: "sub-bob", Groups: []string{"/llm"}}
)

func TestMyLimit(t *testing.T) {
	// Journey 5: default $5, group /team-g $20, /team-h $30, override for A.
	set := sharedlimits.Set{
		Default: &sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: amount(t, "5")},
		Groups: map[string]sharedlimits.Entry{
			"/team-g": {Kind: sharedlimits.KindGroup, Key: "/team-g", Limit: amount(t, "20")},
			"/team-h": {Kind: sharedlimits.KindGroup, Key: "/team-h", Limit: amount(t, "30")},
		},
		People: map[string]sharedlimits.Entry{
			"sub-a": {Kind: sharedlimits.KindPerson, Key: "sub-a", Limit: amount(t, "50")},
		},
	}
	tests := []struct {
		name   string
		set    sharedlimits.Set
		form   oidc.GroupForm
		user   api.UserInfo
		spent  map[string]string
		want   map[string]any
		status int
	}{
		{
			name: "override wins over the group", set: set,
			user:  api.UserInfo{Subject: "sub-a", Groups: []string{"/team-g"}},
			spent: map[string]string{"sub-a": "12.5", "sub-b": "1"},
			want:  map[string]any{"subject": "sub-a", "spent": "12.5", "limit": "50", "source": "person", "group": "", "over": false},
		},
		{
			name: "group member gets the group's limit", set: set,
			user:  api.UserInfo{Subject: "sub-b", Groups: []string{"/team-g"}},
			spent: map[string]string{"sub-b": "20"},
			want:  map[string]any{"subject": "sub-b", "spent": "20", "limit": "20", "source": "group", "group": "/team-g", "over": true},
		},
		{
			name: "group written without the leading slash in the token, path form", set: set, form: oidc.GroupFormPath,
			user: api.UserInfo{Subject: "sub-b", Groups: []string{"team-g"}},
			want: map[string]any{"subject": "sub-b", "spent": "0", "limit": "20", "source": "group", "group": "/team-g", "over": false},
		},
		{
			name: "no group gets the default", set: set,
			user:  api.UserInfo{Subject: "sub-c", Groups: []string{"/other"}},
			spent: map[string]string{"sub-c": "4.99"},
			want:  map[string]any{"subject": "sub-c", "spent": "4.99", "limit": "5", "source": "default", "group": "", "over": false},
		},
		{
			name: "two groups: the higher wins", set: set,
			user: api.UserInfo{Subject: "sub-d", Groups: []string{"/team-g", "/team-h"}},
			want: map[string]any{"subject": "sub-d", "spent": "0", "limit": "30", "source": "group", "group": "/team-h", "over": false},
		},
		{
			name: "nothing stored: no limit", set: sharedlimits.Set{},
			user:  api.UserInfo{Subject: "sub-e"},
			spent: map[string]string{"sub-e": "1000"},
			want:  map[string]any{"subject": "sub-e", "spent": "1000", "limit": nil, "source": "none", "group": "", "over": false},
		},
		{
			name: "a limit of 0 is over from the start",
			set:  sharedlimits.Set{Default: &sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: amount(t, "0")}},
			user: api.UserInfo{Subject: "sub-f"},
			want: map[string]any{"subject": "sub-f", "spent": "0", "limit": "0", "source": "default", "group": "", "over": true},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			form := tc.form
			if form == "" {
				form = oidc.GroupFormPath
			}
			costs := &fakeCosts{spent: tc.spent}
			h := NewHandler(&memStore{set: tc.set}, costs, nil, []string{"llm-usage-admins"}, form, func() time.Time { return testNow })
			rec := serve(t, h, tc.user, "GET", "/api/limits/me", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d, want 200: %s", rec.Code, rec.Body)
			}
			got := decodeJSON(t, rec)
			want := map[string]any{
				"periodStart": "2026-12-01T00:00:00Z",
				"resetsAt":    "2027-01-01T00:00:00Z",
				"currency":    "USD",
			}
			for k, v := range tc.want {
				want[k] = v
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("answer\n got %v\nwant %v", got, want)
			}
			if !costs.from.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || !costs.to.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
				t.Errorf("spend asked for %s to %s, want the calendar month", costs.from, costs.to)
			}
		})
	}
}

func TestMyLimitFailures(t *testing.T) {
	tests := []struct {
		name   string
		store  *memStore
		costs  spend.Costs
		status int
	}{
		{name: "store unreadable", store: &memStore{loadErr: errors.New("boom")}, costs: &fakeCosts{}, status: http.StatusInternalServerError},
		{name: "OpenMeter unreachable", store: &memStore{}, costs: &fakeCosts{err: errors.New("openmeter answered 502 Bad Gateway")}, status: http.StatusServiceUnavailable},
		{name: "no OpenMeter configured", store: &memStore{}, costs: nil, status: http.StatusServiceUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := NewHandler(tc.store, tc.costs, nil, nil, oidc.GroupFormPath, func() time.Time { return testNow })
			rec := serve(t, h, person, "GET", "/api/limits/me", "")
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "boom") || strings.Contains(rec.Body.String(), "502") {
				t.Errorf("answer carries the internal cause: %q", rec.Body)
			}
		})
	}
}

func TestAdminGroupCheck(t *testing.T) {
	routes := []struct{ method, target, body string }{
		{"GET", "/api/limits", ""},
		{"PUT", "/api/limits/default", `{"limit":"5"}`},
		{"DELETE", "/api/limits/default", ""},
		{"PUT", "/api/limits/groups", `{"group":"/g","limit":"5"}`},
		{"DELETE", "/api/limits/groups?group=/g", ""},
		{"PUT", "/api/limits/people", `{"subject":"s","limit":"5"}`},
		{"DELETE", "/api/limits/people?subject=s", ""},
		{"GET", "/api/limits/spend", ""},
		{"GET", "/api/limits/spend/s", ""},
		{"GET", "/api/limits/checkers", ""},
	}
	tests := []struct {
		name   string
		admins []string
		form   oidc.GroupForm
		groups []string
		ok     bool
	}{
		{name: "admin group, path form", admins: []string{"llm-usage-admins"}, form: oidc.GroupFormPath, groups: []string{"/llm-usage-admins"}, ok: true},
		{name: "admin group configured with a slash", admins: []string{"/llm-usage-admins"}, form: oidc.GroupFormPath, groups: []string{"/llm-usage-admins"}, ok: true},
		{name: "second admin group", admins: []string{"other", "llm-usage-admins"}, form: oidc.GroupFormPath, groups: []string{"/llm-usage-admins"}, ok: true},
		{name: "not in the admin group", admins: []string{"llm-usage-admins"}, form: oidc.GroupFormPath, groups: []string{"/llm"}, ok: false},
		{name: "a deeper group is not the admin group", admins: []string{"llm-usage-admins"}, form: oidc.GroupFormPath, groups: []string{"/llm-usage-admins/x"}, ok: false},
		{name: "name form compares as written", admins: []string{"llm-usage-admins"}, form: oidc.GroupFormName, groups: []string{"/llm-usage-admins"}, ok: false},
		{name: "name form match", admins: []string{"llm-usage-admins"}, form: oidc.GroupFormName, groups: []string{"llm-usage-admins"}, ok: true},
		{name: "no admin groups configured", admins: nil, form: oidc.GroupFormPath, groups: []string{"/llm-usage-admins"}, ok: false},
	}
	for _, tc := range tests {
		for _, rt := range routes {
			t.Run(tc.name+"/"+rt.method+" "+rt.target, func(t *testing.T) {
				h := NewHandler(&memStore{}, &fakeCosts{}, nil, tc.admins, tc.form, time.Now)
				rec := serve(t, h, api.UserInfo{Subject: "s1", Groups: tc.groups}, rt.method, rt.target, rt.body)
				if tc.ok && rec.Code == http.StatusForbidden {
					t.Fatalf("admin refused: %d %s", rec.Code, rec.Body)
				}
				if !tc.ok && rec.Code != http.StatusForbidden {
					t.Fatalf("status %d, want 403: %s", rec.Code, rec.Body)
				}
			})
		}
	}
}

func TestPutLimits(t *testing.T) {
	tests := []struct {
		name      string
		form      oidc.GroupForm
		target    string
		body      string
		status    int
		wantEntry *sharedlimits.Entry
		wantBody  map[string]any
	}{
		{
			name: "default", target: "/api/limits/default", body: `{"limit":"10.50"}`, status: 200,
			wantEntry: &sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: amount(t, "10.5")},
			wantBody:  map[string]any{"limit": "10.5"},
		},
		{
			name: "default of no limit", target: "/api/limits/default", body: `{"limit":null}`, status: 200,
			wantEntry: &sharedlimits.Entry{Kind: sharedlimits.KindDefault},
			wantBody:  map[string]any{"limit": nil},
		},
		{
			name: "default of 0", target: "/api/limits/default", body: `{"limit":"0"}`, status: 200,
			wantEntry: &sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: amount(t, "0")},
			wantBody:  map[string]any{"limit": "0"},
		},
		{
			name: "group stored in its normalised path form", form: oidc.GroupFormPath,
			target: "/api/limits/groups", body: `{"group":"org/team-a","limit":"20"}`, status: 200,
			wantEntry: &sharedlimits.Entry{Kind: sharedlimits.KindGroup, Key: "/org/team-a", Limit: amount(t, "20")},
			wantBody:  map[string]any{"group": "/org/team-a", "limit": "20"},
		},
		{
			name: "group with a path, as given", form: oidc.GroupFormPath,
			target: "/api/limits/groups", body: `{"group":"/org/team-a","limit":null}`, status: 200,
			wantEntry: &sharedlimits.Entry{Kind: sharedlimits.KindGroup, Key: "/org/team-a"},
			wantBody:  map[string]any{"group": "/org/team-a", "limit": nil},
		},
		{
			name: "group in name form kept as written", form: oidc.GroupFormName,
			target: "/api/limits/groups", body: `{"group":"team-a","limit":"1"}`, status: 200,
			wantEntry: &sharedlimits.Entry{Kind: sharedlimits.KindGroup, Key: "team-a", Limit: amount(t, "1")},
			wantBody:  map[string]any{"group": "team-a", "limit": "1"},
		},
		{
			name: "person with a name", target: "/api/limits/people", body: `{"subject":"sub-a","limit":"50","name":"alice"}`, status: 200,
			wantEntry: &sharedlimits.Entry{Kind: sharedlimits.KindPerson, Key: "sub-a", Name: "alice", Limit: amount(t, "50")},
			wantBody:  map[string]any{"subject": "sub-a", "name": "alice", "limit": "50"},
		},
		{
			name: "person without a name", target: "/api/limits/people", body: `{"subject":"sub-a","limit":"50"}`, status: 200,
			wantEntry: &sharedlimits.Entry{Kind: sharedlimits.KindPerson, Key: "sub-a", Limit: amount(t, "50")},
			wantBody:  map[string]any{"subject": "sub-a", "name": "", "limit": "50"},
		},
		{name: "limit as a JSON number", target: "/api/limits/default", body: `{"limit":10}`, status: 400},
		{name: "negative limit", target: "/api/limits/default", body: `{"limit":"-1"}`, status: 400},
		{name: "exponent", target: "/api/limits/default", body: `{"limit":"1e3"}`, status: 400},
		{name: "empty limit", target: "/api/limits/default", body: `{"limit":""}`, status: 400},
		{name: "unparseable limit", target: "/api/limits/groups", body: `{"group":"g","limit":"abc"}`, status: 400},
		{name: "limit missing", target: "/api/limits/default", body: `{}`, status: 400},
		{name: "not JSON", target: "/api/limits/default", body: `limit=5`, status: 400},
		{name: "no body", target: "/api/limits/default", body: ``, status: 400},
		{name: "group missing", target: "/api/limits/groups", body: `{"limit":"5"}`, status: 400},
		{name: "group of only slashes", form: oidc.GroupFormPath, target: "/api/limits/groups", body: `{"group":"//","limit":"5"}`, status: 400},
		{name: "subject missing", target: "/api/limits/people", body: `{"limit":"5","name":"alice"}`, status: 400},
		{name: "subject blank", target: "/api/limits/people", body: `{"subject":"  ","limit":"5"}`, status: 400},
		{
			name: "padded subject is trimmed", target: "/api/limits/people", body: `{"subject":"  sub-a\t","limit":"5","name":" alice "}`, status: 200,
			wantEntry: &sharedlimits.Entry{Kind: sharedlimits.KindPerson, Key: "sub-a", Name: "alice", Limit: amount(t, "5")},
			wantBody:  map[string]any{"subject": "sub-a", "name": "alice", "limit": "5"},
		},
		{name: "trailing JSON value", target: "/api/limits/default", body: `{"limit":"5"}{"limit":"500"}`, status: 400},
		{name: "trailing garbage", target: "/api/limits/default", body: `{"limit":"5"} x`, status: 400},
		{name: "trailing space is fine", target: "/api/limits/default", body: "{\"limit\":\"5\"}\n ", status: 200,
			wantEntry: &sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: amount(t, "5")},
			wantBody:  map[string]any{"limit": "5"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			form := tc.form
			if form == "" {
				form = oidc.GroupFormPath
			}
			store := &memStore{}
			h := NewHandler(store, &fakeCosts{}, nil, []string{"llm-usage-admins"}, form, time.Now)
			rec := serve(t, h, admin, "PUT", tc.target, tc.body)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}
			if tc.wantEntry == nil {
				if len(store.puts) != 0 {
					t.Errorf("stored %+v on a refused request", store.puts)
				}
				return
			}
			if len(store.puts) != 1 || !entriesEqual(store.puts[0], *tc.wantEntry) {
				t.Errorf("stored %+v, want one %+v", store.puts, *tc.wantEntry)
			}
			if got := decodeJSON(t, rec); !reflect.DeepEqual(got, tc.wantBody) {
				t.Errorf("answer %v, want %v", got, tc.wantBody)
			}
		})
	}
}

func entriesEqual(a, b sharedlimits.Entry) bool {
	if a.Kind != b.Kind || a.Key != b.Key || a.Name != b.Name {
		return false
	}
	if a.Limit == nil || b.Limit == nil {
		return a.Limit == nil && b.Limit == nil
	}
	return a.Limit.Cmp(*b.Limit) == 0
}

func TestDeleteLimits(t *testing.T) {
	tests := []struct {
		name   string
		form   oidc.GroupForm
		target string
		body   string
		status int
		want   string // "kind:key" deleted, "" for none
	}{
		{name: "default", target: "/api/limits/default", status: 204, want: "default:"},
		{name: "group by path in the query", target: "/api/limits/groups?group=/org/team-a", status: 204, want: "group:/org/team-a"},
		{name: "group by escaped path", target: "/api/limits/groups?group=%2Forg%2Fteam-a", status: 204, want: "group:/org/team-a"},
		{name: "group without the leading slash is normalised", target: "/api/limits/groups?group=org/team-a", status: 204, want: "group:/org/team-a"},
		{name: "group in name form as written", form: oidc.GroupFormName, target: "/api/limits/groups?group=team-a", status: 204, want: "group:team-a"},
		{name: "person", target: "/api/limits/people?subject=sub-a", status: 204, want: "person:sub-a"},
		{name: "group missing", target: "/api/limits/groups", status: 400},
		{name: "group empty", target: "/api/limits/groups?group=", status: 400},
		{name: "subject missing", target: "/api/limits/people", status: 400},
		{name: "subject in the body is not read", target: "/api/limits/people", body: `{"subject":"sub-a"}`, status: 400},
		{name: "padded subject is trimmed", target: "/api/limits/people?subject=%20sub-a%09", status: 204, want: "person:sub-a"},
		{name: "blank subject", target: "/api/limits/people?subject=%20%20", status: 400},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			form := tc.form
			if form == "" {
				form = oidc.GroupFormPath
			}
			store := &memStore{}
			h := NewHandler(store, &fakeCosts{}, nil, []string{"llm-usage-admins"}, form, time.Now)
			rec := serve(t, h, admin, "DELETE", tc.target, tc.body)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}
			var want []string
			if tc.want != "" {
				want = []string{tc.want}
			}
			if !reflect.DeepEqual(store.deletes, want) {
				t.Errorf("deleted %v, want %v", store.deletes, want)
			}
		})
	}
}

func TestWriteFailures(t *testing.T) {
	tests := []struct{ method, target, body string }{
		{"PUT", "/api/limits/default", `{"limit":"5"}`},
		{"DELETE", "/api/limits/people?subject=s", ""},
		{"DELETE", "/api/limits/groups?group=g", ""},
		{"GET", "/api/limits", ""},
	}
	for _, tc := range tests {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			store := &memStore{putErr: errors.New("configmaps \"x\" is forbidden"), loadErr: errors.New("configmaps \"x\" is forbidden")}
			h := NewHandler(store, &fakeCosts{}, nil, []string{"llm-usage-admins"}, oidc.GroupFormPath, time.Now)
			rec := serve(t, h, admin, tc.method, tc.target, tc.body)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status %d, want 500: %s", rec.Code, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "forbidden") {
				t.Errorf("answer carries the internal cause: %q", rec.Body)
			}
		})
	}
}

func TestListLimits(t *testing.T) {
	set := sharedlimits.Set{
		Default: &sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: amount(t, "5")},
		Groups: map[string]sharedlimits.Entry{
			"/team-h": {Kind: sharedlimits.KindGroup, Key: "/team-h"},
			"/team-g": {Kind: sharedlimits.KindGroup, Key: "/team-g", Limit: amount(t, "20")},
		},
		People: map[string]sharedlimits.Entry{
			"sub-b": {Kind: sharedlimits.KindPerson, Key: "sub-b", Name: "bob-stored", Limit: amount(t, "1")},
			"sub-a": {Kind: sharedlimits.KindPerson, Key: "sub-a", Name: "alice-stored", Limit: amount(t, "50")},
			"sub-c": {Kind: sharedlimits.KindPerson, Key: "sub-c"},
		},
	}
	tests := []struct {
		name  string
		set   sharedlimits.Set
		names identity.Recorder
		want  string
	}{
		{
			name: "username from the record, else the stored name",
			set:  set,
			names: &fakeNames{seen: map[string]identity.Seen{
				"sub-a": {Subject: "sub-a", Username: "alice"},
				"sub-c": {Subject: "sub-c", Username: ""},
			}},
			want: `{"default":{"limit":"5"},"groups":[{"group":"/team-g","limit":"20"},{"group":"/team-h","limit":null}],` +
				`"people":[{"subject":"sub-a","username":"alice","limit":"50"},{"subject":"sub-b","username":"bob-stored","limit":"1"},{"subject":"sub-c","username":"","limit":null}]}`,
		},
		{
			name: "no recorder: stored names",
			set:  set,
			want: `{"default":{"limit":"5"},"groups":[{"group":"/team-g","limit":"20"},{"group":"/team-h","limit":null}],` +
				`"people":[{"subject":"sub-a","username":"alice-stored","limit":"50"},{"subject":"sub-b","username":"bob-stored","limit":"1"},{"subject":"sub-c","username":"","limit":null}]}`,
		},
		{
			name:  "record unreadable: stored names",
			set:   set,
			names: &fakeNames{err: errors.New("boom")},
			want: `{"default":{"limit":"5"},"groups":[{"group":"/team-g","limit":"20"},{"group":"/team-h","limit":null}],` +
				`"people":[{"subject":"sub-a","username":"alice-stored","limit":"50"},{"subject":"sub-b","username":"bob-stored","limit":"1"},{"subject":"sub-c","username":"","limit":null}]}`,
		},
		{
			name: "nothing stored",
			set:  sharedlimits.Set{},
			want: `{"default":null,"groups":[],"people":[]}`,
		},
		{
			name: "a default of no limit",
			set:  sharedlimits.Set{Default: &sharedlimits.Entry{Kind: sharedlimits.KindDefault}},
			want: `{"default":{"limit":null},"groups":[],"people":[]}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := NewHandler(&memStore{set: tc.set}, &fakeCosts{}, tc.names, []string{"llm-usage-admins"}, oidc.GroupFormPath, time.Now)
			rec := serve(t, h, admin, "GET", "/api/limits", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if got := strings.TrimSpace(rec.Body.String()); got != tc.want {
				t.Errorf("answer\n got %s\nwant %s", got, tc.want)
			}
		})
	}
}

// trustedValidator accepts any token as the given claims, from a trusted
// client when trusted is set.
type trustedValidator struct {
	claims  map[string]any
	trusted bool
}

func (v trustedValidator) ValidateToken(context.Context, string) (map[string]any, error) {
	return v.claims, nil
}

func (v trustedValidator) AcceptedAsTrusted(map[string]any) (oidc.TrustedClient, bool) {
	return oidc.TrustedClient{ClientID: "javo-javo", Audience: "llm-models"}, v.trusted
}

func TestTrustedClientReachesLimits(t *testing.T) {
	tests := []struct {
		name   string
		groups []any
		method string
		target string
		body   string
		status int
	}{
		{name: "own limit", groups: []any{"/llm"}, method: "GET", target: "/api/limits/me", status: 200},
		{name: "list without the admin group", groups: []any{"/llm"}, method: "GET", target: "/api/limits", status: 403},
		{name: "put without the admin group", groups: []any{"/llm"}, method: "PUT", target: "/api/limits/default", body: `{"limit":"1"}`, status: 403},
		{name: "list as an admin", groups: []any{"/llm-usage-admins"}, method: "GET", target: "/api/limits", status: 200},
		{name: "put as an admin", groups: []any{"/llm-usage-admins"}, method: "PUT", target: "/api/limits/people", body: `{"subject":"s","limit":"1","name":"n"}`, status: 200},
		{name: "delete as an admin", groups: []any{"/llm-usage-admins"}, method: "DELETE", target: "/api/limits/groups?group=/org/team-a", status: 204},
		{name: "delete default as an admin", groups: []any{"/llm-usage-admins"}, method: "DELETE", target: "/api/limits/default", status: 204},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := NewHandler(&memStore{}, &fakeCosts{}, nil, []string{"llm-usage-admins"}, oidc.GroupFormPath, time.Now)
			mux := http.NewServeMux()
			h.RegisterRoutes(mux)
			v := trustedValidator{trusted: true, claims: map[string]any{"sub": "sub-x", "preferred_username": "x", "groups": tc.groups}}
			srv := api.AuthMiddleware(api.AuthConfig{Validator: v})(mux)
			var req *http.Request
			if tc.body == "" {
				req = httptest.NewRequest(tc.method, tc.target, nil)
			} else {
				req = httptest.NewRequest(tc.method, tc.target, strings.NewReader(tc.body))
			}
			req.Header.Set("Authorization", "Bearer t")
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}
		})
	}
}

func TestOneSpanPerLimitsRequest(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev); _ = tp.Shutdown(context.Background()) })

	tests := []struct {
		method, target, body string
		user                 api.UserInfo
		span                 string
		status               int
	}{
		{"GET", "/api/limits/me", "", person, "GET /api/limits/me", 200},
		{"GET", "/api/limits", "", admin, "GET /api/limits", 200},
		{"GET", "/api/limits", "", person, "GET /api/limits", 403},
		{"PUT", "/api/limits/default", `{"limit":"1"}`, admin, "PUT /api/limits/default", 200},
		{"DELETE", "/api/limits/default", "", admin, "DELETE /api/limits/default", 204},
		{"PUT", "/api/limits/groups", `{"group":"g","limit":"1"}`, admin, "PUT /api/limits/groups", 200},
		{"DELETE", "/api/limits/groups?group=g", "", admin, "DELETE /api/limits/groups", 204},
		{"PUT", "/api/limits/people", `{"subject":"s","limit":"1"}`, admin, "PUT /api/limits/people", 200},
		{"DELETE", "/api/limits/people?subject=s", "", admin, "DELETE /api/limits/people", 204},
	}
	for _, tc := range tests {
		t.Run(tc.span+" "+http.StatusText(tc.status), func(t *testing.T) {
			exp.Reset()
			h := NewHandler(&memStore{}, &fakeCosts{}, nil, []string{"llm-usage-admins"}, oidc.GroupFormPath, time.Now)
			rec := serve(t, h, tc.user, tc.method, tc.target, tc.body)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}
			spans := exp.GetSpans()
			if len(spans) != 1 {
				t.Fatalf("%d spans, want 1: %v", len(spans), spans)
			}
			s := spans[0]
			if s.Name != tc.span {
				t.Errorf("span %q, want %q", s.Name, tc.span)
			}
			attrs := map[string]any{}
			for _, kv := range s.Attributes {
				attrs[string(kv.Key)] = kv.Value.AsInterface()
			}
			if attrs["http.request.method"] != tc.method || attrs["http.response.status_code"] != int64(tc.status) {
				t.Errorf("span attributes %v", attrs)
			}
			for k, v := range attrs {
				if s, ok := v.(string); ok && (strings.Contains(s, "sub-") || strings.Contains(s, "Bearer")) {
					t.Errorf("span attribute %s carries an identity: %q", k, s)
				}
			}
		})
	}
}

// A group stored in another form (before a change of groupsClaimForm) is
// still removed by DELETE, through the real ConfigMapStore.
func TestDeleteGroupAcrossForms(t *testing.T) {
	g := func(key string) sharedlimits.Entry {
		return sharedlimits.Entry{Kind: sharedlimits.KindGroup, Key: key, Limit: amount(t, "1")}
	}
	tests := []struct {
		name   string
		stored []string
		form   oidc.GroupForm
		query  string
		want   []string // group keys left
	}{
		{name: "stored without the slash, path form", stored: []string{"team-a", "/team-a-b"}, form: oidc.GroupFormPath, query: "team-a", want: []string{"/team-a-b"}},
		{name: "stored both ways, path form", stored: []string{"team-a", "/team-a"}, form: oidc.GroupFormPath, query: "/team-a", want: []string{}},
		{name: "name form leaves the path spelling", stored: []string{"team-a", "/team-a"}, form: oidc.GroupFormName, query: "team-a", want: []string{"/team-a"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			set := sharedlimits.Set{Groups: map[string]sharedlimits.Entry{}}
			for _, k := range tc.stored {
				set.Groups[k] = g(k)
			}
			kube := newFakeKube(t, interceptor.Funcs{}, limitsCM(t, set))
			store := NewConfigMapStore(kube, storeNamespace, storeName)
			h := NewHandler(store, &fakeCosts{}, nil, []string{"llm-usage-admins"}, tc.form, time.Now)
			rec := serve(t, h, admin, "DELETE", "/api/limits/groups?group="+url.QueryEscape(tc.query), "")
			if rec.Code != http.StatusNoContent {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			left := []string{}
			for k := range storedSet(t, kube).Groups {
				left = append(left, k)
			}
			sort.Strings(left)
			if !reflect.DeepEqual(left, tc.want) {
				t.Errorf("groups left %v, want %v", left, tc.want)
			}
		})
	}
}

// blockingCosts answers only when its context ends.
type blockingCosts struct{}

func (blockingCosts) Features(ctx context.Context) ([]spend.Feature, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (blockingCosts) BySubject(ctx context.Context, _ string, _, _ time.Time) (map[string]sharedlimits.Amount, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// A slow OpenMeter is cut off by the spend deadline and answered 503, well
// inside the server's WriteTimeout.
func TestMyLimitSpendDeadline(t *testing.T) {
	if spendTimeout >= 30*time.Second {
		t.Fatalf("spendTimeout %s is not below the server's 30s WriteTimeout", spendTimeout)
	}
	tests := []struct {
		name     string
		deadline time.Duration
	}{
		{name: "short deadline", deadline: 50 * time.Millisecond},
		{name: "longer deadline", deadline: 200 * time.Millisecond},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := NewHandler(&memStore{}, blockingCosts{}, nil, nil, oidc.GroupFormPath, time.Now)
			if h.spendTimeout != spendTimeout {
				t.Fatalf("default spend deadline %s, want %s", h.spendTimeout, spendTimeout)
			}
			h.spendTimeout = tc.deadline
			start := time.Now()
			rec := serve(t, h, person, "GET", "/api/limits/me", "")
			took := time.Since(start)
			if rec.Code != http.StatusServiceUnavailable || strings.TrimSpace(rec.Body.String()) != "spend unavailable" {
				t.Fatalf("got %d %q, want 503 spend unavailable", rec.Code, rec.Body)
			}
			if took < tc.deadline || took > tc.deadline+time.Second {
				t.Errorf("answered after %s with a %s deadline", took, tc.deadline)
			}
		})
	}
}
