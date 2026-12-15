package limits

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/api"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/identity"
	sharedlimits "github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

var limitsAdmin = api.UserInfo{Subject: "root", Groups: []string{"/llm-usage-admins"}}

// fakeRefusals answers fixed counts, or err.
type fakeRefusals struct {
	by       map[string]int64
	err      error
	from, to time.Time
}

func (f *fakeRefusals) BySubject(_ context.Context, from, to time.Time) (map[string]int64, error) {
	f.from, f.to = from, to
	return f.by, f.err
}

// peopleSet: a $5 default, $20 for /team-g, and $1 for bob personally.
func peopleSet(t *testing.T) sharedlimits.Set {
	return sharedlimits.Set{
		Default: &sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: amount(t, "5")},
		Groups: map[string]sharedlimits.Entry{
			"/team-g": {Kind: sharedlimits.KindGroup, Key: "/team-g", Limit: amount(t, "20")},
			"/team-h": {Kind: sharedlimits.KindGroup, Key: "/team-h", Limit: amount(t, "10")},
		},
		People: map[string]sharedlimits.Entry{
			"sub-b": {Kind: sharedlimits.KindPerson, Key: "sub-b", Name: "bob-stored", Limit: amount(t, "1")},
			"sub-d": {Kind: sharedlimits.KindPerson, Key: "sub-d", Name: "dana-stored", Limit: amount(t, "3")},
		},
	}
}

var recordedAt = time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)

func peopleNames() *fakeNames {
	return &fakeNames{seen: map[string]identity.Seen{
		"sub-a": {Subject: "sub-a", Username: "alice", Groups: []string{"/team-g", "/team-h"}, RecordedAt: recordedAt},
		"sub-b": {Subject: "sub-b", Username: "bob", Groups: []string{"/team-g"}, RecordedAt: recordedAt},
	}}
}

func TestPeopleSpend(t *testing.T) {
	costs := &fakeCosts{spent: map[string]string{"sub-a": "19.5", "sub-b": "2", "sub-c": "1"}}
	h := NewHandler(&memStore{set: peopleSet(t)}, costs, peopleNames(), []string{"llm-usage-admins"}, oidc.GroupFormPath, func() time.Time { return testNow }).
		WithRefusals(&fakeRefusals{by: map[string]int64{"sub-b": 7}})
	rec := serve(t, h, limitsAdmin, "GET", "/api/limits/spend", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var got struct {
		PeriodStart time.Time
		ResetsAt    time.Time
		Currency    string
		People      []map[string]any
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.PeriodStart.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || got.Currency != "USD" {
		t.Errorf("period %v currency %q", got.PeriodStart, got.Currency)
	}
	want := []map[string]any{
		// The higher of her two groups' limits applies.
		{"subject": "sub-a", "username": "alice", "spent": "19.5", "limit": "20", "source": "group", "group": "/team-g", "over": false, "recorded": true, "refusals": float64(0)},
		{"subject": "sub-b", "username": "bob", "spent": "2", "limit": "1", "source": "person", "group": "", "over": true, "recorded": true, "refusals": float64(7)},
		// No record of carol's groups: the default applies as far as is known.
		{"subject": "sub-c", "username": "", "spent": "1", "limit": "5", "source": "default", "group": "", "over": false, "recorded": false, "refusals": float64(0)},
		// Dana has no spend but a personal limit, so she is listed.
		{"subject": "sub-d", "username": "dana-stored", "spent": "0", "limit": "3", "source": "person", "group": "", "over": false, "recorded": false, "refusals": float64(0)},
	}
	if !reflect.DeepEqual(got.People, want) {
		t.Errorf("people =\n%v\nwant\n%v", got.People, want)
	}
}

func TestPeopleSpendRefusalsUnknown(t *testing.T) {
	for name, h := range map[string]*Handler{
		"not tracked": NewHandler(&memStore{}, &fakeCosts{spent: map[string]string{"sub-a": "1"}}, nil, []string{"llm-usage-admins"}, oidc.GroupFormPath, time.Now),
		"read fails": NewHandler(&memStore{}, &fakeCosts{spent: map[string]string{"sub-a": "1"}}, nil, []string{"llm-usage-admins"}, oidc.GroupFormPath, time.Now).
			WithRefusals(&fakeRefusals{err: errors.New("no limit key")}),
	} {
		t.Run(name, func(t *testing.T) {
			rec := serve(t, h, limitsAdmin, "GET", "/api/limits/spend", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			people := decodeJSON(t, rec)["people"].([]any)
			if r := people[0].(map[string]any)["refusals"]; r != nil {
				t.Errorf("refusals = %v, want null", r)
			}
		})
	}
}

func TestPeopleSpendFailures(t *testing.T) {
	tests := []struct {
		name  string
		store *memStore
		costs *fakeCosts
		want  int
	}{
		{"limits unreadable", &memStore{loadErr: errors.New("boom")}, &fakeCosts{}, http.StatusInternalServerError},
		{"spend unreadable", &memStore{}, &fakeCosts{err: errors.New("boom")}, http.StatusServiceUnavailable},
	}
	for _, tc := range tests {
		for _, target := range []string{"/api/limits/spend", "/api/limits/spend/sub-a"} {
			t.Run(tc.name+" "+target, func(t *testing.T) {
				h := NewHandler(tc.store, tc.costs, nil, []string{"llm-usage-admins"}, oidc.GroupFormPath, time.Now)
				if rec := serve(t, h, limitsAdmin, "GET", target, ""); rec.Code != tc.want {
					t.Errorf("status %d, want %d: %s", rec.Code, tc.want, rec.Body)
				}
			})
		}
	}
	t.Run("no OpenMeter", func(t *testing.T) {
		h := NewHandler(&memStore{}, nil, nil, []string{"llm-usage-admins"}, oidc.GroupFormPath, time.Now)
		if rec := serve(t, h, limitsAdmin, "GET", "/api/limits/spend", ""); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("status %d, want 503", rec.Code)
		}
	})
}

func TestPersonDetail(t *testing.T) {
	costs := &fakeCosts{spent: map[string]string{"sub-a": "19.5", "sub-b": "2"}}
	refusals := &fakeRefusals{by: map[string]int64{"sub-a": 3}}
	h := NewHandler(&memStore{set: peopleSet(t)}, costs, peopleNames(), []string{"llm-usage-admins"}, oidc.GroupFormPath, func() time.Time { return testNow }).
		WithRefusals(refusals)

	rec := serve(t, h, limitsAdmin, "GET", "/api/limits/spend/sub-a", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	got := decodeJSON(t, rec)
	want := map[string]any{
		"subject": "sub-a", "username": "alice", "spent": "19.5", "limit": "20", "source": "group", "group": "/team-g",
		"over": false, "recorded": true, "refusals": float64(3),
		"periodStart": "2026-12-01T00:00:00Z", "resetsAt": "2027-01-01T00:00:00Z", "currency": "USD",
		"groups":           []any{"/team-g", "/team-h"},
		"groupsRecordedAt": "2026-12-09T08:00:00Z",
		"personalLimit":    nil,
		"groupLimits": []any{
			map[string]any{"group": "/team-g", "limit": "20"},
			map[string]any{"group": "/team-h", "limit": "10"},
		},
		"defaultLimit": map[string]any{"limit": "5"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("detail =\n%v\nwant\n%v", got, want)
	}
	if !refusals.from.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || !refusals.to.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("refusals read over [%v, %v), want this month", refusals.from, refusals.to)
	}

	t.Run("a person with no record or spend", func(t *testing.T) {
		got := decodeJSON(t, serve(t, h, limitsAdmin, "GET", "/api/limits/spend/"+url.PathEscape("sub/x"), ""))
		if got["spent"] != "0" || got["source"] != "default" || got["recorded"] != false || got["groupsRecordedAt"] != nil ||
			!reflect.DeepEqual(got["groups"], []any{}) || !reflect.DeepEqual(got["groupLimits"], []any{}) || got["subject"] != "sub/x" {
			t.Errorf("detail = %v", got)
		}
	})
	t.Run("a personal limit wins and its stored name shows", func(t *testing.T) {
		h := NewHandler(&memStore{set: peopleSet(t)}, costs, nil, []string{"llm-usage-admins"}, oidc.GroupFormPath, func() time.Time { return testNow })
		got := decodeJSON(t, serve(t, h, limitsAdmin, "GET", "/api/limits/spend/sub-d", ""))
		if got["username"] != "dana-stored" || got["source"] != "person" || !reflect.DeepEqual(got["personalLimit"], map[string]any{"limit": "3"}) || got["refusals"] != nil {
			t.Errorf("detail = %v", got)
		}
	})
}

// fakeOM answers one meter query and keeps what it was asked.
type fakeOM struct {
	path string
	q    url.Values
	body string
	err  error
}

func (f *fakeOM) Get(_ context.Context, path string, q url.Values, out any) error {
	f.path, f.q = path, q
	if f.err != nil {
		return f.err
	}
	return json.Unmarshal([]byte(f.body), out)
}

func TestOpenMeterRefusals(t *testing.T) {
	om := &fakeOM{body: `{"data":[
		{"groupBy":{"subject":"sub-a"},"value":3},
		{"groupBy":{"subject":"sub-b"},"value":2},
		{"groupBy":{"subject":"sub-b"},"value":1},
		{"groupBy":{"subject":""},"value":4},
		{"groupBy":{"subject":null},"value":4},
		{"groupBy":{"subject":"sub-c"},"value":0}
	]}`}
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	got, err := OpenMeterRefusals{OM: om}.BySubject(context.Background(), from, from.AddDate(0, 1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int64{"sub-a": 3, "sub-b": 3}; !reflect.DeepEqual(got, want) {
		t.Errorf("refusals = %v, want %v", got, want)
	}
	if om.path != "/api/v1/meters/llm_requests/query" {
		t.Errorf("path = %q", om.path)
	}
	want := url.Values{
		"from": {"2026-12-01T00:00:00Z"}, "to": {"2027-01-01T00:00:00Z"},
		"groupBy": {"subject"}, "filterGroupBy[limit]": {"exceeded"},
	}
	if !reflect.DeepEqual(om.q, want) {
		t.Errorf("query = %v, want %v", om.q, want)
	}
}
