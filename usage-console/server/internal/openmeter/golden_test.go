package openmeter_test

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// Requests that name none of surface, agent or instance answer byte for byte
// as they did before those dimensions existed. Set UPDATE_GOLDEN=1 to rewrite
// testdata after an intended change.
func TestUntaggedRequestsAnswerAsBefore(t *testing.T) {
	f := &fakeOpenMeter{cost: map[string]float64{"mock/small": 0.001, "mock/large": 0.01}}
	f.request("a1", now.Add(-3*time.Hour), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 10, "output": 10})
	f.request("a2", now.Add(-2*time.Hour), alice("mock/small", "login", "jwt"), map[string]int{"input": 30})
	f.request("a0", now.Add(-30*time.Hour), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 100})
	f.request("b1", now.Add(-time.Hour), bob("mock/large", "key-b1"), map[string]int{"input": 5, "output": 5})
	f.request("b2", now.Add(-time.Hour), bob("mock/unpriced", "key-b1"), map[string]int{"input": 7})
	refused := bob("mock/small", "key-b1")
	refused["response_code"], refused["usage_reported"] = "429", "false"
	f.request("b3", now.Add(-30*time.Minute), refused, nil)
	since := strconv.FormatInt(now.Add(-24*time.Hour).UnixMilli(), 10)

	// With the meters' tag dimensions on or off, alike.
	for _, tags := range []bool{true, false} {
		h := newAPIWith(t, f, tags)
		for _, tc := range []struct{ name, path string }{
			{"spend_team", "/spend?range=24h&by=team"},
			{"spend_person", "/spend?range=7d&by=person"},
			{"spend_key", "/spend?range=24h&by=key"},
			{"spend_model", "/spend?range=24h&by=model"},
			{"spend_project", "/spend?range=24h&by=project"},
			{"spend_provider", "/spend?range=24h&by=provider"},
			{"receipts", "/receipts?limit=50"},
			{"receipts_team", "/receipts?team=team-b&verdict=allowed"},
			{"receipts_count", "/receipts/count?since=" + since},
			{"receipts_count_team", "/receipts/count?since=" + since + "&team=team-a"},
		} {
			t.Run(tc.name+"/tags="+strconv.FormatBool(tags), func(t *testing.T) {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/demo"+tc.path, nil))
				if rec.Code != 200 {
					t.Fatalf("%d %s", rec.Code, rec.Body)
				}
				file := filepath.Join("testdata", tc.name+".golden.json")
				if os.Getenv("UPDATE_GOLDEN") != "" {
					if err := os.MkdirAll("testdata", 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(file, rec.Body.Bytes(), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				want, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if got := rec.Body.String(); got != string(want) {
					t.Errorf("answer changed\n got: %s\nwant: %s", got, want)
				}
			})
		}
	}
}
