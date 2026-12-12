package spend_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/openmeterapi"
	"github.com/nebari-dev/llm-serving-pack/shared/spend"
)

func amt(t *testing.T, s string) limits.Amount {
	t.Helper()
	a, err := limits.ParseAmount(s)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

type fake struct {
	features []spend.Feature
	costs    map[string]map[string]string
	err      error
	t        *testing.T
}

func (f fake) Features(context.Context) ([]spend.Feature, error) { return f.features, f.err }
func (f fake) BySubject(_ context.Context, id string, _, _ time.Time) (map[string]limits.Amount, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := map[string]limits.Amount{}
	for k, v := range f.costs[id] {
		out[k] = amt(f.t, v)
	}
	return out, nil
}

var (
	from = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	to   = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
)

func TestAllAndTotal(t *testing.T) {
	f := fake{
		t:        t,
		features: []spend.Feature{{ID: "a", Priced: true}, {ID: "b", Priced: true}, {ID: "unpriced", Priced: false}},
		costs: map[string]map[string]string{
			"a":        {"alice": "0.10", "bob": "1"},
			"b":        {"alice": "0.2"},
			"unpriced": {"alice": "100"},
		},
	}
	tests := []struct {
		name    string
		subject string
		want    string
	}{
		{"sums priced features", "alice", "0.3"},
		{"one feature only", "bob", "1"},
		{"absent subject is zero", "carol", "0"},
	}
	all, err := spend.All(context.Background(), f, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("All = %v, want alice and bob only", all)
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := spend.Total(context.Background(), f, tc.subject, from, to)
			if err != nil {
				t.Fatal(err)
			}
			if got.Cmp(amt(t, tc.want)) != 0 {
				t.Fatalf("Total = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestAllError(t *testing.T) {
	boom := errors.New("boom")
	if _, err := spend.All(context.Background(), fake{t: t, err: boom}, from, to); !errors.Is(err, boom) {
		t.Fatalf("All err = %v", err)
	}
	if _, err := spend.Total(context.Background(), fake{t: t, err: boom}, "x", from, to); !errors.Is(err, boom) {
		t.Fatalf("Total err = %v", err)
	}
}

func TestOpenMeter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/openmeter/features":
			_, _ = w.Write([]byte(`{"data":[
				{"id":"f1","unit_cost":{"type":"llm","provider":"openai"}},
				{"id":"f2","unit_cost":null},
				{"id":"f3","unit_cost":{"type":"manual"}}],"meta":{"page":{"total":3}}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/openmeter/features/f1/cost/query":
			b, _ := io.ReadAll(r.Body)
			body := string(b)
			if !strings.Contains(body, `"group_by_dimensions":["subject"]`) ||
				!strings.Contains(body, `"from":"2026-12-01T00:00:00Z"`) ||
				!strings.Contains(body, `"to":"2027-01-01T00:00:00Z"`) {
				http.Error(w, "bad body "+body, 400)
				return
			}
			_, _ = w.Write([]byte(`{"data":[
				{"cost":"0.15","dimensions":{"subject":"alice"},"from":"2026-12-01T00:00:00Z"},
				{"cost":"0.0655","dimensions":{"subject":null},"from":"2026-12-01T00:00:00Z"},
				{"cost":null,"dimensions":{"subject":"bob"},"from":"2026-12-01T00:00:00Z"},
				{"cost":"0.007","dimensions":{"subject":"alice"},"from":"2026-12-01T00:00:00Z"}]}`))
		case r.URL.Path == "/api/v3/openmeter/features/bad/cost/query":
			http.Error(w, "secret-internal-detail", 500)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	om := spend.NewOpenMeter(openmeterapi.New(srv.URL, "", nil))

	fs, err := om.Features(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"f1": true, "f2": false, "f3": false}
	if len(fs) != 3 {
		t.Fatalf("features = %v", fs)
	}
	for _, f := range fs {
		if f.Priced != want[f.ID] {
			t.Errorf("feature %s Priced = %v", f.ID, f.Priced)
		}
	}

	got, err := om.BySubject(context.Background(), "f1", from, to)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"alice": "0.157", "": "0.0655"} {
		if g, ok := got[k]; !ok || g.Cmp(amt(t, v)) != 0 {
			t.Errorf("subject %q = %v, want %s", k, g, v)
		}
	}
	if _, ok := got["bob"]; ok {
		t.Errorf("null cost should not make an entry: %v", got)
	}

	for _, tc := range []struct{ name, id string }{{"server error", "bad"}, {"not found", "missing"}} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := om.BySubject(context.Background(), tc.id, from, to)
			if err == nil {
				t.Fatal("want error")
			}
			if !strings.Contains(err.Error(), tc.id) {
				t.Errorf("error %q does not name the feature", err)
			}
			if strings.Contains(err.Error(), "secret-internal-detail") {
				t.Errorf("error leaks the body: %q", err)
			}
		})
	}
}

type errAfter struct {
	fake
	failID string
}

func (e errAfter) BySubject(ctx context.Context, id string, f, t time.Time) (map[string]limits.Amount, error) {
	if id == e.failID {
		return nil, errors.New("by subject failed")
	}
	return e.fake.BySubject(ctx, id, f, t)
}

func TestAllBySubjectFails(t *testing.T) {
	f := errAfter{
		fake: fake{t: t, features: []spend.Feature{{ID: "a", Priced: true}, {ID: "b", Priced: true}},
			costs: map[string]map[string]string{"a": {"alice": "1"}}},
		failID: "b",
	}
	if _, err := spend.All(context.Background(), f, from, to); err == nil {
		t.Fatal("All: want error")
	}
	if _, err := spend.Total(context.Background(), f, "alice", from, to); err == nil {
		t.Fatal("Total: want error, not a partial sum")
	}
}

func TestUnattributedSpendLeftOut(t *testing.T) {
	f := fake{t: t, features: []spend.Feature{{ID: "a", Priced: true}},
		costs: map[string]map[string]string{"a": {"": "5", "alice": "1"}}}
	all, err := spend.All(context.Background(), f, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := all[""]; ok || len(all) != 1 {
		t.Fatalf("All = %v, want only alice", all)
	}
	got, err := spend.Total(context.Background(), f, "", from, to)
	if err != nil {
		t.Fatal(err)
	}
	if got.Cmp(amt(t, "0")) != 0 {
		t.Fatalf("Total of empty subject = %s, want 0", got)
	}
}

func TestBySubjectAnswers(t *testing.T) {
	tests := []struct {
		name    string
		answer  string
		wantErr bool
		want    map[string]string
	}{
		{"bad amount", `{"data":[{"cost":"abc","dimensions":{"subject":"alice"}}]}`, true, nil},
		{"negative amount", `{"data":[{"cost":"-1","dimensions":{"subject":"alice"}}]}`, true, nil},
		{"empty subject row", `{"data":[{"cost":"2","dimensions":{"subject":""}},{"cost":"1","dimensions":{"subject":"alice"}}]}`, false, map[string]string{"": "2", "alice": "1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tc.answer)) }))
			defer srv.Close()
			got, err := spend.NewOpenMeter(openmeterapi.New(srv.URL, "", nil)).BySubject(context.Background(), "f", from, to)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), `"f"`) {
					t.Fatalf("err = %v, want one naming the feature", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range tc.want {
				if g, ok := got[k]; !ok || g.Cmp(amt(t, v)) != 0 {
					t.Errorf("subject %q = %v, want %s", k, g, v)
				}
			}
		})
	}
}
