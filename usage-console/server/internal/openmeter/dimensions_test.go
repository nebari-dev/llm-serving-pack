package openmeter_test

import (
	"context"
	"math"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/usage-console/server/internal/model"
	"github.com/nebari-dev/llm-serving-pack/usage-console/server/internal/openmeter"
)

// tagged is alice's request with the agent tags the collector keeps.
func tagged(model, key, surface, agent, instance string) map[string]any {
	d := alice(model, key, "api_key")
	d["surface"], d["agent"], d["instance"] = surface, agent, instance
	return d
}

// taggedFake holds usage before the tags existed (empty values) and usage
// from a chat session, a job and a platform call.
func taggedFake() *fakeOpenMeter {
	f := &fakeOpenMeter{cost: map[string]float64{"mock/small": 0.001}}
	f.request("p1", now.Add(-5*time.Hour), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 10})
	f.request("c1", now.Add(-4*time.Hour), tagged("mock/small", "key-a1", "chat", "session", "conv-1"), map[string]int{"input": 20})
	f.request("c2", now.Add(-3*time.Hour), tagged("mock/small", "key-a1", "chat", "session", "conv-2"), map[string]int{"input": 30})
	f.request("j1", now.Add(-2*time.Hour), tagged("mock/small", "key-a1", "job", "job", "job-9"), map[string]int{"input": 40})
	f.request("x1", now.Add(-time.Hour), tagged("mock/small", "key-a1", "platform", "explain", ""), map[string]int{"input": 50})
	return f
}

func TestSpendGroupsBySurfaceAgentAndInstance(t *testing.T) {
	h := newAPI(t, taggedFake())
	for _, tc := range []struct {
		by   string
		want map[string]int // id -> tokens
		usd  map[string]float64
	}{
		{"surface", map[string]int{"": 10, "chat": 50, "job": 40, "platform": 50}, map[string]float64{"": 0.01, "chat": 0.05, "job": 0.04, "platform": 0.05}},
		{"agent", map[string]int{"": 10, "session": 50, "job": 40, "explain": 50}, map[string]float64{"": 0.01, "session": 0.05, "job": 0.04, "explain": 0.05}},
		{"instance", map[string]int{"": 60, "conv-1": 20, "conv-2": 30, "job-9": 40}, map[string]float64{"": 0.06, "conv-1": 0.02, "conv-2": 0.03, "job-9": 0.04}},
	} {
		t.Run(tc.by, func(t *testing.T) {
			v := get[openmeter.SpendView](t, h, "/spend?range=24h&by="+tc.by)
			if v.By != tc.by {
				t.Fatalf("by %q", v.By)
			}
			got, usd := map[string]int{}, map[string]float64{}
			for _, r := range v.Rows {
				got[r.ID], usd[r.ID] = r.Tokens, r.SpendUSD
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("rows %+v, want %v", v.Rows, tc.want)
			}
			for id, want := range tc.usd {
				if math.Abs(usd[id]-want) > 1e-9 {
					t.Errorf("%q spend %v, want %v", id, usd[id], want)
				}
			}
			if len(v.Trend.Order) != len(tc.want) {
				t.Errorf("trend order %v", v.Trend.Order)
			}
			total := 0.0
			for _, r := range v.Rows {
				total += r.SpendUSD
			}
			if math.Abs(total-0.15) > 1e-9 {
				t.Errorf("spend %v, want 0.15", total)
			}
		})
	}
}

func TestReceiptsCarryAndFilterBySurfaceAgentAndInstance(t *testing.T) {
	h := newAPI(t, taggedFake())
	ids := func(q string) []string {
		t.Helper()
		var out []string
		for _, r := range get[[]model.Receipt](t, h, "/receipts?"+q) {
			out = append(out, r.ID)
		}
		return out
	}
	for _, tc := range []struct {
		q    string
		want []string
	}{
		{"surface=chat", []string{"c2", "c1"}},
		{"surface=chat&surface=job", []string{"j1", "c2", "c1"}},
		{"agent=explain", []string{"x1"}},
		{"agent=session&agent=explain", []string{"x1", "c2", "c1"}},
		{"instance=conv-1", []string{"c1"}},
		{"instance=conv-1&instance=job-9", []string{"j1", "c1"}},
		{"surface=chat&instance=conv-2", []string{"c2"}},
		{"surface=chat&agent=job", nil},
	} {
		if got := ids(tc.q); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.q, got, tc.want)
		}
	}

	byID := map[string]model.Receipt{}
	for _, r := range get[[]model.Receipt](t, h, "/receipts") {
		byID[r.ID] = r
	}
	for id, want := range map[string][3]string{
		"c1": {"chat", "session", "conv-1"}, "j1": {"job", "job", "job-9"}, "x1": {"platform", "explain", ""}, "p1": {"", "", ""},
	} {
		r := byID[id]
		if got := [3]string{r.Surface, r.Agent, r.Instance}; got != want {
			t.Errorf("%s carries %v, want %v", id, got, want)
		}
	}
}

func TestReceiptCountFiltersBySurfaceAgentAndInstance(t *testing.T) {
	h := newAPI(t, taggedFake())
	since := "since=" + strconv.FormatInt(now.Add(-24*time.Hour).UnixMilli(), 10)
	for q, want := range map[string]int{
		since:                                5,
		since + "&surface=chat":              2,
		since + "&surface=chat&surface=job":  3,
		since + "&agent=explain":             1,
		since + "&instance=job-9":            1,
		since + "&instance=conv-1&agent=job": 0,
	} {
		if c := get[openmeter.ReceiptCount](t, h, "/receipts/count?"+q); c.Count != want {
			t.Errorf("%s: count %d, want %d", q, c.Count, want)
		}
	}
}

func TestStreamFollowsSurfaceAgentAndInstanceFilters(t *testing.T) {
	f := &fakeOpenMeter{}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	next := openStream(t, ctx, streamAPI(t, f).URL, "surface=job&instance=job-1&instance=job-2")

	f.add(event("c1", "llm.request", now, tagged("mock/small", "key-a1", "chat", "session", "conv-1")))
	f.add(event("j0", "llm.request", now.Add(time.Second), tagged("mock/small", "key-a1", "job", "job", "job-0")))
	f.add(event("j2", "llm.request", now.Add(2*time.Second), tagged("mock/small", "key-a1", "job", "job", "job-2")))
	if r := next(); r.ID != "j2" || r.Surface != "job" || r.Agent != "job" || r.Instance != "job-2" {
		t.Fatalf("got %+v, want only j2", r)
	}
}

// filterFake has two people, two surfaces and two agents.
func filterFake() *fakeOpenMeter {
	f := &fakeOpenMeter{cost: map[string]float64{"mock/small": 0.001}}
	f.request("a1", now.Add(-4*time.Hour), tagged("mock/small", "key-a1", "chat", "pi", "conv-1"), map[string]int{"input": 10})
	f.request("a2", now.Add(-3*time.Hour), tagged("mock/small", "key-a1", "chat", "session", "conv-2"), map[string]int{"input": 20})
	f.request("a3", now.Add(-2*time.Hour), tagged("mock/small", "key-a1", "job", "pi", "job-1"), map[string]int{"input": 40})
	b := tagged("mock/small", "key-b1", "chat", "pi", "conv-3")
	b["team"], b["user"] = "team-b", "bob"
	f.request("b1", now.Add(-time.Hour), b, map[string]int{"input": 80})
	f.request("a0", now.Add(-30*time.Hour), tagged("mock/small", "key-a1", "chat", "pi", "conv-1"), map[string]int{"input": 5})
	return f
}

func TestSpendFiltersLikeReceipts(t *testing.T) {
	h := newAPI(t, filterFake())
	for _, tc := range []struct {
		q    string
		usd  map[string]float64
		prev map[string]float64
	}{
		{"by=surface&agent=pi", map[string]float64{"chat": 0.09, "job": 0.04}, map[string]float64{"chat": 0.005}},
		{"by=surface&agent=pi&agent=session", map[string]float64{"chat": 0.11, "job": 0.04}, nil},
		{"by=agent&surface=chat", map[string]float64{"pi": 0.09, "session": 0.02}, nil},
		{"by=agent&instance=conv-1&instance=job-1", map[string]float64{"pi": 0.05}, nil},
		{"by=agent&user=alice", map[string]float64{"pi": 0.05, "session": 0.02}, nil},
		{"by=surface&user=bob&agent=session", map[string]float64{}, nil},
		{"by=team&surface=job", map[string]float64{"team-a": 0.04}, nil},
	} {
		v := get[openmeter.SpendView](t, h, "/spend?range=24h&"+tc.q)
		got := map[string]float64{}
		for _, r := range v.Rows {
			if r.SpendUSD != 0 {
				got[r.ID] = r.SpendUSD
			}
		}
		if !reflect.DeepEqual(got, tc.usd) && len(got)+len(tc.usd) > 0 {
			t.Errorf("%s: rows %v, want %v", tc.q, got, tc.usd)
		}
		if tc.prev != nil {
			for _, r := range v.Rows {
				if math.Abs(r.PrevSpendUSD-tc.prev[r.ID]) > 1e-9 {
					t.Errorf("%s: %s previous %v", tc.q, r.ID, r.PrevSpendUSD)
				}
			}
		}
		trend := 0.0
		for _, p := range v.Trend.Points {
			for _, x := range p.Values {
				trend += x
			}
		}
		sum := 0.0
		for _, x := range tc.usd {
			sum += x
		}
		if math.Abs(trend-sum) > 1e-9 {
			t.Errorf("%s: trend %v, want %v", tc.q, trend, sum)
		}
	}
}

func TestReceiptsFilterByUser(t *testing.T) {
	h := newAPI(t, filterFake())
	var ids []string
	for _, r := range get[[]model.Receipt](t, h, "/receipts?user=bob") {
		ids = append(ids, r.ID)
	}
	if !slices.Equal(ids, []string{"b1"}) {
		t.Errorf("receipts %v", ids)
	}
	since := "since=" + strconv.FormatInt(now.Add(-24*time.Hour).UnixMilli(), 10)
	for q, want := range map[string]int{since + "&user=alice": 3, since + "&user=alice&user=bob": 4, since + "&user=carol": 0} {
		if c := get[openmeter.ReceiptCount](t, h, "/receipts/count?"+q); c.Count != want {
			t.Errorf("%s: %d, want %d", q, c.Count, want)
		}
	}
}
