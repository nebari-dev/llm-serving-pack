package openmeter_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/usage-console/server/internal/openmeter"
)

// newAPIWith is newAPI with the meters' tag dimensions on or off.
func newAPIWith(t *testing.T, f *fakeOpenMeter, tags bool) http.Handler {
	t.Helper()
	om := f.server(t)
	return (&openmeter.Server{Client: openmeter.NewClient(om.URL, ""), Tenant: "demo", Now: func() time.Time { return now }, Identity: openmeter.DevIdentity{}, TagDimensions: tags}).Handler()
}

// tagDimsFake is the golden fixture plus tagged usage, which the collector
// records whatever the meters group by.
func tagDimsFake() *fakeOpenMeter {
	f := &fakeOpenMeter{cost: map[string]float64{"mock/small": 0.001, "mock/large": 0.01}}
	f.request("a1", now.Add(-3*time.Hour), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 10, "output": 10})
	f.request("a2", now.Add(-2*time.Hour), alice("mock/small", "login", "jwt"), map[string]int{"input": 30})
	f.request("b1", now.Add(-time.Hour), bob("mock/large", "key-b1"), map[string]int{"input": 5, "output": 5})
	f.request("c1", now.Add(-90*time.Minute), tagged("mock/small", "key-a1", "chat", "session", "conv-1"), map[string]int{"input": 20})
	return f
}

// tagDimsRequests are what the console asks: untagged, and naming the tag
// groupings and filters, which a server with the tag dimensions off ignores.
func tagDimsRequests() []struct{ name, path string } {
	since := strconv.FormatInt(now.Add(-24*time.Hour).UnixMilli(), 10)
	return []struct{ name, path string }{
		{"spend_team", "/spend?range=24h&by=team"},
		{"spend_person_7d", "/spend?range=7d&by=person"},
		{"spend_surface", "/spend?range=24h&by=surface"},
		{"spend_agent_filtered", "/spend?range=24h&by=agent&surface=chat&user=alice"},
		{"receipts", "/receipts?limit=50"},
		{"receipts_filtered", "/receipts?surface=chat&agent=session&instance=conv-1&user=alice"},
		{"receipts_count", "/receipts/count?since=" + since},
		{"receipts_count_filtered", "/receipts/count?since=" + since + "&surface=chat&user=alice"},
		{"summary", "/summary?range=24h"},
	}
}

// openMeterCalls serves path and returns every call the server made to
// OpenMeter for it, one "METHOD URI" line each, then the body if any.
func openMeterCalls(t *testing.T, tags bool, path string) (string, *httptest.ResponseRecorder) {
	t.Helper()
	f := tagDimsFake()
	var mu sync.Mutex
	var calls strings.Builder
	f.before = func(r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		mu.Lock()
		defer mu.Unlock()
		calls.WriteString(r.Method + " " + r.URL.RequestURI() + "\n")
		if len(body) > 0 {
			calls.WriteString("  " + strings.TrimSpace(string(body)) + "\n")
		}
	}
	rec := httptest.NewRecorder()
	newAPIWith(t, f, tags).ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/demo"+path, nil))
	if rec.Code != 200 {
		t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
	}
	mu.Lock()
	defer mu.Unlock()
	return calls.String(), rec
}

// With the tag dimensions off, every request, including those that name
// the tag groupings and filters, makes the same OpenMeter calls, byte for
// byte, as the server did before they existed: meters without the tag keys
// refuse a query that groups by them. testdata/openmeter_calls_off was
// written by this test run against the server before the tag dimensions
// (model-cost/06-meters at 03dd5d53); set UPDATE_GOLDEN=1 only for an
// intended change.
func TestTagDimensionsOffQueriesOpenMeterAsBefore(t *testing.T) {
	for _, tc := range tagDimsRequests() {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := openMeterCalls(t, false, tc.path)
			file := filepath.Join("testdata", "openmeter_calls_off", tc.name+".golden.txt")
			if os.Getenv("UPDATE_GOLDEN") != "" {
				if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("OpenMeter calls changed\n got:\n%s\nwant:\n%s", got, want)
			}
			for _, k := range []string{"surface", "agent", "instance"} {
				if strings.Contains(got, k) {
					t.Errorf("a call names %q:\n%s", k, got)
				}
			}
		})
	}
}

// Off, the tag groupings fall back to team, as any unknown by does, and
// the tag and user filters change nothing; receipts carry no tags.
func TestTagDimensionsOffAnswers(t *testing.T) {
	body := func(path string) string {
		_, rec := openMeterCalls(t, false, path)
		return rec.Body.String()
	}
	for _, tc := range []struct{ path, same string }{
		{"/spend?range=24h&by=surface", "/spend?range=24h&by=team"},
		{"/spend?range=24h&by=agent", "/spend?range=24h&by=team"},
		{"/spend?range=24h&by=instance", "/spend?range=24h&by=team"},
		{"/spend?range=24h&by=model&surface=job&user=bob", "/spend?range=24h&by=model"},
		{"/receipts?surface=job&agent=x&instance=y&user=bob", "/receipts"},
	} {
		if got, want := body(tc.path), body(tc.same); got != want {
			t.Errorf("%s answered\n%s\nwant the same as %s:\n%s", tc.path, got, tc.same, want)
		}
	}
	if b := body("/receipts"); strings.Contains(b, `"surface"`) || strings.Contains(b, `"agent"`) || strings.Contains(b, `"instance"`) {
		t.Errorf("receipts carry tags with the tag dimensions off: %s", b)
	}
	if b := body("/spend?range=24h&by=surface"); !strings.Contains(b, `"by":"team"`) {
		t.Errorf("by=surface did not fall back to team: %s", b)
	}
}

// On, the same requests group by and filter on the tags (the PR's
// behaviour, covered in detail by dimensions_test.go).
func TestTagDimensionsOnQueriesTheTags(t *testing.T) {
	got, rec := openMeterCalls(t, true, "/spend?range=24h&by=surface")
	if !strings.Contains(got, "groupBy=surface") || !strings.Contains(got, `"surface"`) {
		t.Errorf("tag dimensions on, but no call groups by surface:\n%s", got)
	}
	if !strings.Contains(rec.Body.String(), `"by":"surface"`) {
		t.Errorf("by=surface not kept: %s", rec.Body)
	}
}

// The console learns from /session whether to offer the tag groupings and
// filters.
func TestSessionSaysWhetherTagDimensionsAreOn(t *testing.T) {
	for _, tags := range []bool{false, true} {
		s := get[openmeter.Session](t, newAPIWith(t, &fakeOpenMeter{}, tags), "/session")
		if s.Features.TagDimensions != tags {
			t.Errorf("tag dimensions %t: session says %t", tags, s.Features.TagDimensions)
		}
	}
}
