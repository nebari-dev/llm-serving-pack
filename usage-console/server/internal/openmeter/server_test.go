package openmeter_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/usage-console/server/internal/model"
	"github.com/nebari-dev/llm-serving-pack/usage-console/server/internal/openmeter"
)

var now = time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)

func newAPI(t *testing.T, f *fakeOpenMeter) http.Handler {
	t.Helper()
	om := f.server(t)
	return (&openmeter.Server{Client: openmeter.NewClient(om.URL, ""), Tenant: "demo", Now: func() time.Time { return now }, Identity: openmeter.DevIdentity{}, TagDimensions: true}).Handler()
}

func get[T any](t *testing.T, h http.Handler, path string) T {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/demo"+path, nil))
	if rec.Code != 200 {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
	}
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("GET %s: %v in %s", path, err, rec.Body)
	}
	return out
}

func alice(model, key, path string) map[string]any {
	return map[string]any{
		"access_path": path, "api_key": key, "model": model, "model_resource": "mock-provider",
		"team": "team-a", "user": "alice", "response_code": "200", "response_flags": "", "usage_reported": "true", "duration_ms": 20,
	}
}

func TestReceiptsAreOnePerGatewayRequestNewestFirst(t *testing.T) {
	f := &fakeOpenMeter{}
	f.request("req-1", now.Add(-2*time.Minute), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 6, "cache_read": 5, "output": 6})
	f.request("req-2", now.Add(-time.Minute), alice("mock/large", "login", "jwt"), map[string]int{"input": 7, "output": 9})

	rs := get[[]model.Receipt](t, newAPI(t, f), "/receipts?limit=50")

	if len(rs) != 2 {
		t.Fatalf("got %d receipts, want 2: %+v", len(rs), rs)
	}
	r := rs[1]
	if rs[0].ID != "req-2" || r.ID != "req-1" {
		t.Fatalf("order %s, %s", rs[0].ID, r.ID)
	}
	if r.Project != "mock-provider" || r.ProjectID != "team-a/mock-provider" {
		t.Fatalf("project %q %q", r.Project, r.ProjectID)
	}
	if r.Team != "team-a" || r.Actor != "alice" || r.KeyID != "key-a1" || r.ResolvedModel != "mock/small" || r.RequestedModel != "mock/small" {
		t.Fatalf("identity %+v", r)
	}
	// OpenMeter's input count leaves out cached tokens; a receipt's includes them.
	if r.InputTokens != 11 || r.CachedInputTokens != 5 || r.OutputTokens != 6 {
		t.Fatalf("tokens in %d cached %d out %d", r.InputTokens, r.CachedInputTokens, r.OutputTokens)
	}
	if r.Status != 200 || r.Verdict != "allowed" || r.TS != now.Add(-2*time.Minute).UnixMilli() || r.DurationMS != 20 {
		t.Fatalf("status %d verdict %s ts %d duration %d", r.Status, r.Verdict, r.TS, r.DurationMS)
	}
}

// Receipts are priced the way OpenMeter's cost queries price usage, so they
// add up to the Spend page: a manual override beats the synced price, the
// newest price in effect now wins, and a token type with no rate leaves the
// request unpriced.
func TestReceiptCostMatchesOpenMeterPricing(t *testing.T) {
	f := &fakeOpenMeter{
		overrides: []map[string]any{
			price("mock", "mock/small", now.Add(-24*time.Hour), map[string]string{"input_per_token": "0.001", "cache_read_per_token": "0.0001", "output_per_token": "0.002"}),
		},
		prices: []map[string]any{
			price("mock", "mock/small", now.Add(-48*time.Hour), map[string]string{"input_per_token": "9", "output_per_token": "9"}),
			price("bedrock", "amazon.nova-2-lite", now.Add(-48*time.Hour), map[string]string{"input_per_token": "0.00000033", "output_per_token": "0.00000275"}),
			price("bedrock", "amazon.nova-2-lite", now.Add(-24*time.Hour), map[string]string{"input_per_token": "0.00000066", "output_per_token": "0.0000055"}),
			price("bedrock", "amazon.nova-2-lite", now.Add(time.Hour), map[string]string{"input_per_token": "1", "output_per_token": "1"}),
		},
	}
	f.request("req-1", now.Add(-2*time.Minute), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 6, "cache_read": 5, "output": 6})
	nova := alice("amazon.nova-2-lite", "key-a2", "api_key")
	nova["model_resource"] = "bedrock"
	f.request("req-2", now.Add(-time.Minute), nova, map[string]int{"input": 1000, "output": 100})
	unknown := alice("mock/unpriced", "key-a1", "api_key")
	f.request("req-3", now.Add(-30*time.Second), unknown, map[string]int{"input": 3})
	// Nova's price has no cache rate.
	f.request("req-4", now.Add(-20*time.Second), nova, map[string]int{"input": 10, "cache_read": 4})

	rs := get[[]model.Receipt](t, newAPI(t, f), "/receipts")
	cost := map[string]*float64{}
	for _, r := range rs {
		cost[r.ID] = r.CostUSD
	}
	near := func(id string, want float64) {
		t.Helper()
		if cost[id] == nil || *cost[id] < want-1e-12 || *cost[id] > want+1e-12 {
			t.Fatalf("%s cost %v, want %v", id, cost[id], want)
		}
	}
	near("req-1", 6*0.001+5*0.0001+6*0.002)
	near("req-2", 1000*0.00000066+100*0.0000055)
	for _, id := range []string{"req-3", "req-4"} {
		if cost[id] != nil {
			t.Fatalf("%s costs %v, want unknown (null)", id, *cost[id])
		}
	}
}

// The gateway sends no token counts for a stream the caller cancelled. The
// request still shows, marked truncated, with an unknown cost.
func TestCancelledStreamIsATruncatedReceipt(t *testing.T) {
	f := &fakeOpenMeter{overrides: []map[string]any{
		price("mock", "mock/large", now.Add(-time.Hour), map[string]string{"input_per_token": "0.003", "output_per_token": "0.015"}),
	}}
	d := alice("mock/large", "key-a1", "api_key")
	d["usage_reported"], d["response_flags"] = "false", "DR"
	f.request("req-1", now.Add(-time.Minute), d, nil)

	rs := get[[]model.Receipt](t, newAPI(t, f), "/receipts")

	if len(rs) != 1 || rs[0].Verdict != "truncated" || rs[0].CostUSD != nil || rs[0].InputTokens != 0 {
		t.Fatalf("got %+v", rs)
	}
	if rs[0].ErrorCode == "" {
		t.Fatalf("no reason given: %+v", rs[0])
	}
}

func bob(model, key string) map[string]any {
	d := alice(model, key, "api_key")
	d["team"], d["user"] = "team-b", "bob"
	return d
}

// Spend groups usage the way the console's Spend page asks: the range, the
// same span before it for the deltas, biggest spend first.
func TestSpendByTeamComparesWithThePreviousRange(t *testing.T) {
	f := &fakeOpenMeter{cost: map[string]float64{"mock/small": 0.001, "mock/large": 0.01}}
	f.request("a1", now.Add(-3*time.Hour), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 10, "output": 10})
	f.request("a2", now.Add(-2*time.Hour), alice("mock/small", "login", "jwt"), map[string]int{"input": 30})
	f.request("a0", now.Add(-30*time.Hour), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 100})
	f.request("b1", now.Add(-time.Hour), bob("mock/large", "key-b1"), map[string]int{"input": 5, "output": 5})
	f.request("b2", now.Add(-time.Hour), bob("mock/unpriced", "key-b1"), map[string]int{"input": 7})

	v := get[openmeter.SpendView](t, newAPI(t, f), "/spend?range=24h&by=team")

	if v.By != "team" || v.To != now.UnixMilli() || v.From != now.Add(-24*time.Hour).UnixMilli() {
		t.Fatalf("window %+v", v)
	}
	if len(v.Rows) != 2 {
		t.Fatalf("rows %+v", v.Rows)
	}
	b, a := v.Rows[0], v.Rows[1]
	if b.ID != "team-b" || b.SpendUSD != 0.1 || b.Requests != 2 || b.Tokens != 17 || b.Unpriced != 1 {
		t.Fatalf("team-b %+v", b)
	}
	if a.ID != "team-a" || a.SpendUSD != 0.05 || a.PrevSpendUSD != 0.1 || a.Requests != 2 || a.Tokens != 50 || a.Unpriced != 0 {
		t.Fatalf("team-a %+v", a)
	}
	if v.Unpriced != 1 {
		t.Fatalf("unpriced %d", v.Unpriced)
	}
}

// A model resource with no priced feature (one not in
// openmeter.modelResources) still has its tokens counted, from the llm_tokens
// meter, and its requests are marked unpriced rather than shown as free
// (#308). key-b2's only request reported no token counts, so its cell has
// nothing to price and isn't unpriced.
func TestSpendCountsTokensOfUnpricedResources(t *testing.T) {
	f := &fakeOpenMeter{cost: map[string]float64{"mock/small": 0.001}}
	f.request("a1", now.Add(-2*time.Hour), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 10, "output": 10})
	scratch := func(key string) map[string]any {
		d := bob("mock/small", key)
		d["model_resource"] = "journey-918b463c"
		return d
	}
	f.request("b1", now.Add(-time.Hour), scratch("key-b1"), map[string]int{"input": 3, "output": 6})
	noCounts := scratch("key-b2")
	noCounts["usage_reported"] = "false"
	f.request("b2", now.Add(-time.Hour), noCounts, nil)
	api := newAPI(t, f)

	views := map[string]map[string]openmeter.SpendRow{}
	for _, by := range []string{"project", "person", "team"} {
		v := get[openmeter.SpendView](t, api, "/spend?range=24h&by="+by)
		if v.Unpriced != 1 || v.Trend.Unpriced != 1 || v.Period.Unpriced != 1 {
			t.Fatalf("by %s: unpriced %d, trend %d, month %d, want 1 each", by, v.Unpriced, v.Trend.Unpriced, v.Period.Unpriced)
		}
		views[by] = map[string]openmeter.SpendRow{}
		for _, r := range v.Rows {
			views[by][r.ID] = r
		}
	}
	want := func(by, id string, spend float64, requests, tokens, unpriced int) {
		t.Helper()
		r := views[by][id]
		if r.ID != id || r.SpendUSD != spend || r.Requests != requests || r.Tokens != tokens || r.Unpriced != unpriced {
			t.Fatalf("by %s, %s: %+v, want spend %v requests %d tokens %d unpriced %d", by, id, r, spend, requests, tokens, unpriced)
		}
	}
	want("project", "mock-provider", 0.02, 1, 20, 0)
	want("project", "journey-918b463c", 0, 2, 9, 1)
	// The journey suite reads tokens per person and per team (F10).
	want("person", "bob", 0, 2, 9, 1)
	want("team", "team-b", 0, 2, 9, 1)
	want("team", "team-a", 0.02, 1, 20, 0)

	if s := get[openmeter.Summary](t, api, "/summary?range=24h"); s.Current.Unpriced != 1 {
		t.Fatalf("summary %+v, want 1 unpriced", s.Current)
	}
	unpriced := map[string]int{}
	for _, k := range get[[]model.APIKey](t, api, "/keys") {
		unpriced[k.ID] = k.Unpriced24h
	}
	if unpriced["key-a1"] != 0 || unpriced["key-b1"] != 1 || unpriced["key-b2"] != 0 {
		t.Fatalf("keys' unpriced24h %v, want key-b1 1 and the others 0", unpriced)
	}
}

// Only requests that reported tokens count as having no price. A 429 shares
// its cell with the served request when they fall in the same window, so
// counting the cell's requests made the hourly views disagree with the rest.
func TestUnpricedCountsOnlyRequestsWithTokens(t *testing.T) {
	f := &fakeOpenMeter{}
	served := bob("mock/small", "key-b1")
	served["model_resource"] = "selfhosted"
	f.request("b1", now.Add(-2*time.Hour), served, map[string]int{"input": 3, "output": 6})
	refused := bob("mock/small", "key-b1")
	refused["model_resource"], refused["response_code"], refused["usage_reported"] = "selfhosted", "429", "false"
	// One 429 in the served request's hour, one in another.
	f.request("r1", now.Add(-2*time.Hour+10*time.Minute), refused, nil)
	f.request("r2", now.Add(-5*time.Hour), refused, nil)
	api := newAPI(t, f)

	v := get[openmeter.SpendView](t, api, "/spend?range=24h&by=project")
	if v.Unpriced != 1 || v.Trend.Unpriced != 1 || v.Period.Unpriced != 1 || len(v.Rows) != 1 || v.Rows[0].Requests != 3 || v.Rows[0].Unpriced != 1 {
		t.Fatalf("spend: unpriced %d, trend %d, month %d, rows %+v, want 1 unpriced of 3 requests everywhere", v.Unpriced, v.Trend.Unpriced, v.Period.Unpriced, v.Rows)
	}
	if s := get[openmeter.Summary](t, api, "/summary?range=24h"); s.Current.Unpriced != 1 {
		t.Fatalf("summary %+v, want 1 unpriced", s.Current)
	}
	for _, k := range get[[]model.APIKey](t, api, "/keys") {
		if k.ID == "key-b1" && k.Unpriced24h != 1 {
			t.Fatalf("key-b1 unpriced24h %d, want 1", k.Unpriced24h)
		}
	}
}

// A model priced at $0, like an OpenRouter :free model, is priced: its
// requests cost nothing and aren't counted as having no price.
func TestFreeModelIsPriced(t *testing.T) {
	f := &fakeOpenMeter{cost: map[string]float64{"mock/free": 0}}
	f.request("a1", now.Add(-time.Hour), alice("mock/free", "key-a1", "api_key"), map[string]int{"input": 5, "output": 5})
	v := get[openmeter.SpendView](t, newAPI(t, f), "/spend?range=24h&by=project")
	if v.Unpriced != 0 || len(v.Rows) != 1 || v.Rows[0].Tokens != 10 || v.Rows[0].Unpriced != 0 {
		t.Fatalf("unpriced %d, rows %+v, want one row with 10 tokens and none unpriced", v.Unpriced, v.Rows)
	}
}

// OpenMeter keeps storing events while the console reads it. A priced request
// stored between two of the reads is never counted as having no price.
func TestRequestStoredDuringTheReadsIsNotUnpriced(t *testing.T) {
	for _, before := range []string{"/meters/llm_tokens/", "/features/f-mock/cost/", "/features/f-bedrock/cost/", "/meters/llm_requests/"} {
		f := &fakeOpenMeter{cost: map[string]float64{"mock/small": 0.001}}
		f.request("a1", now.Add(-2*time.Hour), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 5, "output": 5})
		stored := false
		f.before = func(r *http.Request) {
			if !stored && strings.Contains(r.URL.Path, before) {
				stored = true
				f.mu.Lock()
				f.request("late", now.Add(-time.Minute), alice("mock/small", "key-new", "api_key"), map[string]int{"input": 5, "output": 5})
				f.mu.Unlock()
			}
		}
		if s := get[openmeter.Summary](t, newAPI(t, f), "/summary?range=24h"); s.Current.Unpriced != 0 {
			t.Fatalf("stored before %s: %+v, want none unpriced", before, s.Current)
		}
	}
}

// The Spend chart: one bar per hour over 24h, split by the dimension, and the
// month-end projection from month-to-date plus the trailing daily average.
func TestSpendTrendAndMonthProjection(t *testing.T) {
	f := &fakeOpenMeter{cost: map[string]float64{"mock/small": 0.001}}
	f.request("a1", now.Add(-150*time.Minute), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 100})
	f.request("b1", now.Add(-90*time.Minute), bob("mock/small", "key-b1"), map[string]int{"input": 200})
	// Earlier this month, outside the 24h range.
	f.request("a0", now.Add(-5*24*time.Hour), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 700})

	v := get[openmeter.SpendView](t, newAPI(t, f), "/spend?range=24h&by=team")

	tr := v.Trend
	if tr.BucketMS != time.Hour.Milliseconds() || len(tr.Points) != 24 {
		t.Fatalf("buckets %d x %d", len(tr.Points), tr.BucketMS)
	}
	last := tr.Points[len(tr.Points)-1]
	if last.T != now.Truncate(time.Hour).UnixMilli() {
		t.Fatalf("last bucket %d", last.T)
	}
	// 09:30 and 10:30 land in the buckets at 09:00 and 10:00.
	at := func(h int) map[string]float64 { return tr.Points[len(tr.Points)-1-h].Values }
	if at(3)["team-a"] != 0.1 || at(2)["team-b"] != 0.2 {
		t.Fatalf("points %+v %+v", at(3), at(2))
	}
	if len(tr.Order) != 2 || tr.Order[0] != "team-a" {
		t.Fatalf("order %v (30-day spend: team-a 0.8, team-b 0.2)", tr.Order)
	}
	p := v.Period
	if p.MonthToDateUSD != 1.0 || p.TrailingDays != 7 || math.Abs(p.TrailingDailyUSD-1.0/7) > 1e-9 {
		t.Fatalf("period %+v", p)
	}
	if math.Abs(p.ProjectedUSD-(1.0+p.TrailingDailyUSD*p.RemainingDays)) > 1e-9 {
		t.Fatalf("projected %+v", p)
	}
}

// Every call the console makes when it loads answers, so it opens.
func TestConsoleStartupCallsAnswer(t *testing.T) {
	f := &fakeOpenMeter{cost: map[string]float64{"mock/small": 0.001}}
	f.request("a1", now.Add(-90*time.Minute), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 100})
	f.request("a2", now.Add(-80*time.Minute), alice("mock/small", "login", "jwt"), map[string]int{"input": 10})
	f.request("b1", now.Add(-50*time.Hour), bob("mock/small", "key-b1"), map[string]int{"input": 200})
	h := newAPI(t, f)

	for _, p := range []string{"/models", "/receipts?limit=240"} {
		get[[]map[string]any](t, h, p)
	}

	teams := get[[]model.Team](t, h, "/teams")
	if len(teams) != 2 || teams[0].ID != "team-a" || teams[1].ID != "team-b" {
		t.Fatalf("teams %+v", teams)
	}
	projects := get[[]model.Project](t, h, "/projects")
	if len(projects) != 2 || projects[0].Team != "team-a" || projects[0].Name != "mock-provider" {
		t.Fatalf("projects %+v", projects)
	}

	// Keys are the API keys seen in the last 30 days; a Keycloak login isn't one.
	keys := get[[]map[string]any](t, h, "/keys")
	if len(keys) != 2 {
		t.Fatalf("keys %+v", keys)
	}
	k := keys[0]
	if k["id"] != "key-a1" || k["owner"] != "alice" || k["team"] != "team-a" || k["project"] != "mock-provider" {
		t.Fatalf("key %+v", k)
	}
	if k["requests24h"] != 1.0 || k["spend24hUsd"] != 0.1 || len(k["hourly24h"].([]any)) != 24 || k["lastUsedAt"] != float64(now.Add(-90*time.Minute).Truncate(time.Hour).UnixMilli()) {
		t.Fatalf("key usage %+v", k)
	}
	if keys[1]["id"] != "key-b1" || keys[1]["requests24h"] != 0.0 {
		t.Fatalf("idle key %+v", keys[1])
	}

	traffic := get[[]model.SeriesPoint](t, h, "/series/traffic?range=24h")
	sum := 0
	for _, p := range traffic {
		sum += p.Allowed
	}
	if len(traffic) != 48 || sum != 2 {
		t.Fatalf("traffic %d points, %d allowed", len(traffic), sum)
	}
	days := get[[]model.SpendPoint](t, h, "/series/spend?days=30")
	if len(days) != 30 || days[29].Day != "10-20" || days[29].ByTeam["team-a"] != 0.11 || days[27].ByTeam["team-b"] != 0.2 {
		t.Fatalf("spend series %+v", days[27:])
	}
}

// With no identity provider configured, everyone is the same viewer: dev
// mode, so the console offers no sign-out.
func TestSessionIsAViewer(t *testing.T) {
	s := get[openmeter.Session](t, newAPI(t, &fakeOpenMeter{}), "/session")

	if s.Tenant.ID != "demo" || len(s.Actor.Roles) != 1 || s.Actor.Roles[0] != "viewer" || s.Auth.Mode != "dev" {
		t.Fatalf("session %+v", s)
	}
}

// Overview's numbers: requests and spend for the range against the span
// before, and the team whose spend rose most.
func TestSummaryComparesRanges(t *testing.T) {
	f := &fakeOpenMeter{cost: map[string]float64{"mock/small": 0.001}}
	f.request("a1", now.Add(-time.Hour), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 100})
	f.request("b1", now.Add(-2*time.Hour), bob("mock/small", "key-b1"), map[string]int{"input": 400})
	f.request("b0", now.Add(-30*time.Hour), bob("mock/small", "key-b1"), map[string]int{"input": 100})
	f.request("a0", now.Add(-31*time.Hour), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 100})

	s := get[openmeter.Summary](t, newAPI(t, f), "/summary?range=24h")

	if s.Current.Requests != 2 || s.Current.SpendUSD != 0.5 || s.Previous.Requests != 2 || s.Previous.SpendUSD != 0.2 {
		t.Fatalf("totals %+v / %+v", s.Current, s.Previous)
	}
	if s.TopTeamIncrease == nil || s.TopTeamIncrease.Team != "team-b" || s.TopTeamIncrease.DeltaUSD != 0.3 {
		t.Fatalf("top increase %+v", s.TopTeamIncrease)
	}
}

// Spend by key keeps each person's Keycloak-login usage apart: "login" is
// not one shared key.
func TestSpendByKeySplitsLoginUsageByPerson(t *testing.T) {
	f := &fakeOpenMeter{cost: map[string]float64{"mock/small": 0.001}}
	f.request("a1", now.Add(-time.Hour), alice("mock/small", "login", "jwt"), map[string]int{"input": 100})
	b := bob("mock/small", "login")
	b["access_path"] = "jwt"
	f.request("b1", now.Add(-time.Hour), b, map[string]int{"input": 300})

	v := get[openmeter.SpendView](t, newAPI(t, f), "/spend?range=24h&by=key")

	if len(v.Rows) != 2 || v.Rows[0].ID != "login:bob" || v.Rows[0].Label != "bob (Keycloak login)" || v.Rows[1].ID != "login:alice" || !v.Rows[0].NoDrill {
		t.Fatalf("rows %+v", v.Rows)
	}
}

// Traffic's count answers from OpenMeter for the window, with the same
// filters as the list, so the two agree.
func TestReceiptCount(t *testing.T) {
	f := &fakeOpenMeter{}
	f.request("a1", now.Add(-2*time.Hour), alice("mock/small", "key-a1", "api_key"), nil)
	f.request("a2", now.Add(-time.Hour), alice("mock/large", "key-a1", "api_key"), nil)
	f.request("a3", now.Add(-26*time.Hour), alice("mock/small", "key-a1", "api_key"), nil)
	refused := bob("mock/small", "key-b1")
	refused["response_code"], refused["usage_reported"] = "429", "false"
	f.request("b1", now.Add(-time.Hour), refused, nil)
	h := newAPI(t, f)

	since := "since=" + strconv.FormatInt(now.Add(-24*time.Hour).UnixMilli(), 10)
	for q, want := range map[string]int{
		since:                                       3,
		since + "&model=mock/small":                 2,
		since + "&team=team-a&key=key-a1":           2,
		since + "&project=team-b/mock-provider":     1,
		since + "&verdict=throttled":                1,
		since + "&verdict=allowed&model=mock/small": 1,
	} {
		c := get[openmeter.ReceiptCount](t, h, "/receipts/count?"+q)
		if c.Count != want {
			t.Errorf("%s: count %+v, want %d", q, c, want)
		}
	}
}

// openStream opens /stream/traffic?query and returns each receipt it
// sends, once the stream says it is ready.
func openStream(t *testing.T, ctx context.Context, url, query string) func() model.Receipt {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, "GET", url+"/api/v1/demo/stream/traffic?"+query, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	events := make(chan model.Receipt, 16)
	ready := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(res.Body)
		for sc.Scan() {
			if sc.Text() == ": ready" {
				close(ready)
			}
			if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				var r model.Receipt
				var d struct{ Count int }
				if json.Unmarshal([]byte(data), &r) == nil && r.ID != "" {
					events <- r
				} else if json.Unmarshal([]byte(data), &d) == nil && d.Count > 0 {
					// A dropped event, as a receipt with only its count.
					events <- model.Receipt{ID: "dropped", Status: d.Count}
				}
			}
		}
	}()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("stream never ready")
	}
	return func() model.Receipt {
		t.Helper()
		select {
		case r := <-events:
			return r
		case <-ctx.Done():
			t.Fatal("no receipt on the stream")
		}
		return model.Receipt{}
	}
}

func streamAPI(t *testing.T, f *fakeOpenMeter) *httptest.Server {
	t.Helper()
	om := f.server(t)
	srv := httptest.NewServer((&openmeter.Server{Client: openmeter.NewClient(om.URL, ""), Tenant: "demo", Now: func() time.Time { return now }, Poll: 20 * time.Millisecond, Identity: openmeter.DevIdentity{}, TagDimensions: true}).Handler())
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakeOpenMeter) add(e map[string]any) {
	f.mu.Lock()
	f.events = append(f.events, e)
	f.mu.Unlock()
}

// Live Traffic: requests that reach OpenMeter after the page opened arrive
// on the stream, and arrive again when their token counts land later.
func TestStreamSendsNewAndUpdatedReceipts(t *testing.T) {
	f := &fakeOpenMeter{}
	f.request("old", now.Add(-time.Hour), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 1})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	next := openStream(t, ctx, streamAPI(t, f).URL, "")

	// What was already there when the stream opened isn't sent again.
	f.add(event("new", "llm.request", now, alice("mock/small", "key-a1", "api_key")))
	if r := next(); r.ID != "new" || r.InputTokens != 0 {
		t.Fatalf("first %+v", r)
	}
	f.add(event("new:input", "llm.tokens", now, map[string]any{"token_type": "input", "tokens": 9, "user": "alice"}))
	if r := next(); r.ID != "new" || r.InputTokens != 9 {
		t.Fatalf("update %+v", r)
	}
}

// A filtered Traffic view gets only the receipts its filters match.
func TestStreamFollowsTrafficFilters(t *testing.T) {
	f := &fakeOpenMeter{}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	next := openStream(t, ctx, streamAPI(t, f).URL, "team=team-b")

	f.add(event("a1", "llm.request", now, alice("mock/small", "key-a1", "api_key")))
	f.add(event("b1", "llm.request", now.Add(time.Second), bob("mock/small", "key-b1")))
	if r := next(); r.ID != "b1" {
		t.Fatalf("got %s, want only team-b's b1", r.ID)
	}
}

// Open streams share one read of OpenMeter per poll: more tabs don't mean
// more load.
func TestStreamsShareOnePoller(t *testing.T) {
	f := &fakeOpenMeter{}
	srv := streamAPI(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for range 8 {
		openStream(t, ctx, srv.URL, "")
	}
	f.mu.Lock()
	f.eventReads = 0
	f.mu.Unlock()
	const polls = 15
	time.Sleep(polls * 20 * time.Millisecond)
	f.mu.Lock()
	reads := f.eventReads
	f.mu.Unlock()
	// One poller reads about once per poll; eight would read eight times as often.
	if reads > polls+5 {
		t.Fatalf("%d event reads over %d polls with 8 streams open", reads, polls)
	}
}

// Provider is the OpenMeter provider of each model resource's price feature.
func TestSpendByProvider(t *testing.T) {
	f := &fakeOpenMeter{cost: map[string]float64{"mock/small": 0.001, "amazon.nova-2-lite": 0.0001}}
	f.request("a1", now.Add(-time.Hour), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 100})
	nova := alice("amazon.nova-2-lite", "key-a2", "api_key")
	nova["model_resource"] = "bedrock"
	f.request("a2", now.Add(-time.Hour), nova, map[string]int{"input": 100})

	v := get[openmeter.SpendView](t, newAPI(t, f), "/spend?range=24h&by=provider")

	if v.By != "provider" || len(v.Rows) != 2 || v.Rows[0].ID != "mock" || v.Rows[1].ID != "bedrock" || v.Rows[1].SpendUSD != 0.01 {
		t.Fatalf("rows %+v", v.Rows)
	}
}

// Gateway model IDs are priced under OpenMeter's canonical IDs: Bedrock's
// region prefix and version suffix go, and a dot between digits becomes a
// hyphen, as OpenMeter's cost queries look them up.
func TestReceiptCostFindsPricesUnderOpenMeterModelIDs(t *testing.T) {
	f := &fakeOpenMeter{prices: []map[string]any{
		price("bedrock", "amazon.nova-2-lite", now.Add(-time.Hour), map[string]string{"input_per_token": "0.000001", "output_per_token": "0.000002"}),
		price("bedrock", "xai.grok-4-6", now.Add(-time.Hour), map[string]string{"input_per_token": "0.00001", "output_per_token": "0.00002"}),
	}}
	for id, m := range map[string]string{"r1": "us.amazon.nova-2-lite-v1:0", "r2": "us.xai.grok-4.6"} {
		d := alice(m, "key-a1", "api_key")
		d["model_resource"] = "bedrock"
		f.request(id, now.Add(-time.Minute), d, map[string]int{"input": 1000, "output": 100})
	}

	rs := get[[]model.Receipt](t, newAPI(t, f), "/receipts")

	cost := map[string]float64{}
	for _, r := range rs {
		if r.CostUSD == nil {
			t.Fatalf("%s (%s) unpriced", r.ID, r.ResolvedModel)
		}
		cost[r.ID] = *r.CostUSD
	}
	if cost["r1"] != 0.0012 || cost["r2"] != 0.012 {
		t.Fatalf("costs %v", cost)
	}
}

// A request the gateway refused after identifying the caller (a key not yet
// allowed on the model, a rate limit) has no tokens because it never reached
// the model: it is blocked or throttled, not a truncated stream.
func TestRefusedRequestsAreBlockedOrThrottled(t *testing.T) {
	f := &fakeOpenMeter{}
	for id, code := range map[string]string{"r403": "403", "r429": "429"} {
		d := alice("mock/small", "key-a1", "api_key")
		d["response_code"], d["usage_reported"] = code, "false"
		f.request(id, now.Add(-time.Minute), d, nil)
	}

	rs := get[[]model.Receipt](t, newAPI(t, f), "/receipts")

	verdict := map[string]string{}
	for _, r := range rs {
		verdict[r.ID] = r.Verdict
	}
	if verdict["r403"] != "blocked" || verdict["r429"] != "throttled" {
		t.Fatalf("verdicts %v", verdict)
	}
}

// A request ID can hold a colon (Envoy keeps a caller's x-request-id from
// trusted hops); its token events still find their request.
func TestReceiptTokensForARequestIDWithAColon(t *testing.T) {
	f := &fakeOpenMeter{}
	f.request("lb:7f3a", now.Add(-time.Minute), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 4, "output": 2})

	rs := get[[]model.Receipt](t, newAPI(t, f), "/receipts")

	if len(rs) != 1 || rs[0].InputTokens != 4 || rs[0].OutputTokens != 2 {
		t.Fatalf("got %+v", rs)
	}
}

// Traffic's filters narrow the receipts on the server: each named value of a
// dimension is allowed, dimensions combine, and since/before bound the time.
func TestReceiptsFollowTrafficFilters(t *testing.T) {
	f := &fakeOpenMeter{}
	f.request("a1", now.Add(-50*time.Minute), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 1})
	f.request("a2", now.Add(-40*time.Minute), alice("mock/large", "key-a2", "api_key"), map[string]int{"input": 1})
	f.request("b1", now.Add(-30*time.Minute), bob("mock/small", "key-b1"), map[string]int{"input": 1})
	refused := bob("mock/small", "key-b1")
	refused["response_code"], refused["usage_reported"] = "429", "false"
	f.request("b2", now.Add(-20*time.Minute), refused, nil)
	f.request("b3", now.Add(-10*time.Minute), bob("mock/small", "key-b1"), map[string]int{"input": 1})
	h := newAPI(t, f)
	ids := func(q string) string {
		t.Helper()
		var out []string
		for _, r := range get[[]model.Receipt](t, h, "/receipts?"+q) {
			out = append(out, r.ID)
		}
		return strings.Join(out, ",")
	}
	ms := func(d time.Duration) string { return strconv.FormatInt(now.Add(-d).UnixMilli(), 10) }

	for q, want := range map[string]string{
		"team=team-a":                                      "a2,a1",
		"key=key-a1&key=key-b1":                            "b3,b2,b1,a1",
		"project=team-b/mock-provider":                     "b3,b2,b1",
		"model=mock/large":                                 "a2",
		"verdict=throttled":                                "b2",
		"team=team-b&verdict=allowed":                      "b3,b1",
		"since=" + ms(45*time.Minute):                      "b3,b2,b1,a2",
		"before=" + ms(25*time.Minute):                     "b1,a2,a1",
		"team=team-b&limit=1&before=" + ms(15*time.Minute): "b2",
	} {
		if got := ids(q); got != want {
			t.Errorf("%s: got %s, want %s", q, got, want)
		}
	}
}

// Prices come from every page of OpenMeter's features and overrides, not
// only the first.
func TestReceiptCostReadsEveryPageOfFeaturesAndOverrides(t *testing.T) {
	f := &fakeOpenMeter{}
	for i := range 150 {
		f.features = append(f.features, feature(fmt.Sprintf("f-%d", i), fmt.Sprintf("other-%d", i), "other"))
		f.overrides = append(f.overrides, price("other", fmt.Sprintf("model-%d", i), now.Add(-time.Hour), map[string]string{"input_per_token": "1"}))
	}
	f.features = append(f.features, feature("f-mock", "mock-provider", "mock"))
	f.overrides = append(f.overrides, price("mock", "mock/small", now.Add(-time.Hour), map[string]string{"input_per_token": "0.5"}))
	f.request("r1", now.Add(-time.Minute), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 2})

	rs := get[[]model.Receipt](t, newAPI(t, f), "/receipts")

	if len(rs) != 1 || rs[0].CostUSD == nil || *rs[0].CostUSD != 1 {
		t.Fatalf("got %+v", rs)
	}
}

// A request made before a price change costs what OpenMeter's cost queries
// charge for it, today's price, so receipts keep adding up to Spend.
func TestReceiptCostUsesThePriceInEffectNowLikeSpend(t *testing.T) {
	f := &fakeOpenMeter{prices: []map[string]any{
		price("mock", "mock/small", now.Add(-72*time.Hour), map[string]string{"input_per_token": "1"}),
		price("mock", "mock/small", now.Add(-time.Hour), map[string]string{"input_per_token": "2"}),
	}}
	f.request("r1", now.Add(-48*time.Hour), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 3})

	rs := get[[]model.Receipt](t, newAPI(t, f), "/receipts")

	if len(rs) != 1 || rs[0].CostUSD == nil || *rs[0].CostUSD != 6 {
		t.Fatalf("got %+v", rs)
	}
}

// Opening a past day reads that day from OpenMeter, not every newer event
// down to it.
func TestReceiptsForAPastDayReadOnlyThatDay(t *testing.T) {
	f := &fakeOpenMeter{}
	for i := range 2000 {
		f.request(fmt.Sprintf("new-%d", i), now.Add(-time.Duration(i)*time.Second), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 1})
	}
	day := now.Add(-48 * time.Hour)
	for i := range 3 {
		f.request(fmt.Sprintf("old-%d", i), day.Add(time.Duration(i)*time.Minute), bob("mock/small", "key-b1"), map[string]int{"input": 2, "output": 1})
	}
	q := fmt.Sprintf("/receipts?since=%d&before=%d", day.Add(-time.Hour).UnixMilli(), day.Add(time.Hour).UnixMilli())

	rs := get[[]model.Receipt](t, newAPI(t, f), q)

	if len(rs) != 3 || rs[0].ID != "old-2" || rs[0].InputTokens != 2 || rs[0].OutputTokens != 1 {
		t.Fatalf("got %+v", rs)
	}
	if f.eventsServed > 20 {
		t.Fatalf("read %d events from OpenMeter for 3 requests", f.eventsServed)
	}
}

// A rare filter doesn't read the whole window in one call: the read stops
// after a bounded number of requests and says where to carry on.
func TestReceiptsScanStopsAndSaysHowFarItGot(t *testing.T) {
	f := &fakeOpenMeter{}
	for i := range 5100 {
		f.events = append(f.events, event(fmt.Sprintf("a%d", i), "llm.request", now.Add(-time.Duration(i)*time.Second), alice("mock/small", "key-a1", "api_key")))
	}
	f.events = append(f.events, event("b-old", "llm.request", now.Add(-3*time.Hour), bob("mock/small", "key-b1")))
	h := newAPI(t, f)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/demo/receipts?team=team-b", nil))

	to, err := strconv.ParseInt(rec.Header().Get("X-Receipts-Continue-Before"), 10, 64)
	if rec.Code != 200 || err != nil || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("%d %q %s", rec.Code, rec.Header().Get("X-Receipts-Continue-Before"), rec.Body)
	}
	// Asking again from there finds the older match, with no header.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", fmt.Sprintf("/api/v1/demo/receipts?team=team-b&before=%d", to), nil))
	if rec.Header().Get("X-Receipts-Continue-Before") != "" || !strings.Contains(rec.Body.String(), `"b-old"`) {
		t.Fatalf("second read %q %s", rec.Header().Get("X-Receipts-Continue-Before"), rec.Body)
	}
}

// Prices are read from OpenMeter once a minute, not on every list.
func TestReceiptPricesAreReused(t *testing.T) {
	f := &fakeOpenMeter{}
	f.request("r1", now.Add(-time.Minute), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 1})
	h := newAPI(t, f)

	get[[]model.Receipt](t, h, "/receipts")
	get[[]model.Receipt](t, h, "/receipts")

	if f.featureReads != 1 {
		t.Fatalf("features read %d times", f.featureReads)
	}
}

// A burst between two polls reaches the live view whole, and a quiet
// team's request in it still reaches that team's filtered view.
func TestStreamKeepsUpWithABurst(t *testing.T) {
	f := &fakeOpenMeter{}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv := streamAPI(t, f)
	all := openStream(t, ctx, srv.URL, "")
	teamB := openStream(t, ctx, srv.URL, "team=team-b")

	f.mu.Lock()
	for i := range 300 {
		at := now.Add(-time.Duration(i) * time.Millisecond)
		f.events = append(f.events, event(fmt.Sprintf("a%d", i), "llm.request", at, alice("mock/small", "key-a1", "api_key")))
		if i == 250 {
			f.events = append(f.events, event("b1", "llm.request", at, bob("mock/small", "key-b1")))
		}
	}
	f.mu.Unlock()

	seen := map[string]bool{}
	for len(seen) < 301 {
		seen[all().ID] = true
	}
	if r := teamB(); r.ID != "b1" {
		t.Fatalf("team-b's view got %s", r.ID)
	}
}

// A window too busy to read whole is reported on the stream, once: the
// console can say the live view has gaps.
func TestStreamReportsWhatItCouldNotRead(t *testing.T) {
	f := &fakeOpenMeter{}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	next := openStream(t, ctx, streamAPI(t, f).URL, "")

	f.mu.Lock()
	for i := range 5100 {
		f.events = append(f.events, event(fmt.Sprintf("a%d", i), "llm.request", now.Add(-time.Duration(i)*10*time.Millisecond), alice("mock/small", "key-a1", "api_key")))
	}
	f.mu.Unlock()

	dropped := 0
	for received := 0; received < 5000; {
		if r := next(); r.ID == "dropped" {
			dropped += r.Status
		} else {
			received++
		}
	}
	// The next poll reads the same window and reports nothing new.
	f.add(event("late", "llm.request", now, alice("mock/small", "key-a1", "api_key")))
	for r := next(); r.ID != "late"; r = next() {
		if r.ID == "dropped" {
			dropped += r.Status
		}
	}
	// Event times are whole seconds, so the count is good to within the
	// requests of the second the read stopped in.
	if dropped < 1 || dropped > 100 {
		t.Fatalf("reported %d dropped, want about 100", dropped)
	}
}

// Busy but keeping up: when each poll's read overlaps the one before, the
// requests between them were all read, and nothing is reported missed.
func TestStreamDoesNotReportOverlapAsMissed(t *testing.T) {
	f := &fakeOpenMeter{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	next := openStream(t, ctx, streamAPI(t, f).URL, "")
	burst := func(prefix string, n int, newest time.Time, gap time.Duration) {
		f.mu.Lock()
		for i := range n {
			f.events = append(f.events, event(fmt.Sprintf("%s%d", prefix, i), "llm.request", newest.Add(-time.Duration(i)*gap), alice("mock/small", "key-a1", "api_key")))
		}
		f.mu.Unlock()
	}
	// More than one read holds: the oldest 100 are missed.
	burst("a", 5100, now.Add(-10*time.Second), 10*time.Millisecond)
	dropped := 0
	for received := 0; received < 5000; {
		if r := next(); r.ID == "dropped" {
			dropped += r.Status
		} else {
			received++
		}
	}
	// The count follows the read's receipts.
	for dropped == 0 {
		if r := next(); r.ID == "dropped" {
			dropped += r.Status
		}
	}
	first := dropped
	// 300 newer ones: the next read leaves out the window's oldest 300 (3s
	// of the burst), but the read before already had them.
	burst("b", 300, now, 10*time.Millisecond)
	for received := 0; received < 300; {
		if r := next(); r.ID == "dropped" {
			dropped += r.Status
		} else if strings.HasPrefix(r.ID, "b") {
			received++
		}
	}
	f.add(event("late", "llm.request", now.Add(time.Second), alice("mock/small", "key-a1", "api_key")))
	for r := next(); r.ID != "late"; r = next() {
		if r.ID == "dropped" {
			dropped += r.Status
		}
	}
	if first < 1 || dropped != first {
		t.Fatalf("reported %d missed for the burst and %d more after it, want some and then none", first, dropped-first)
	}
}
