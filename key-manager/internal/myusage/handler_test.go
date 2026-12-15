package myusage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/api"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/secrets"
	sharedlimits "github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/spend"
)

func amt(t *testing.T, s string) sharedlimits.Amount {
	t.Helper()
	a, err := sharedlimits.ParseAmount(s)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

type fakeCosts struct {
	rows  []spend.Row
	err   error
	asked [][]string
}

func (f *fakeCosts) Features(context.Context) ([]spend.Feature, error) {
	return []spend.Feature{{ID: "f", Priced: true}}, f.err
}

func (f *fakeCosts) Grouped(_ context.Context, _ string, _, _ time.Time, dims []string) ([]spend.Row, error) {
	f.asked = append(f.asked, dims)
	return f.rows, f.err
}

type fakeKeys struct {
	keys []secrets.KeyInfo
	err  error
}

func (f fakeKeys) ListKeysForUser(context.Context, string) ([]secrets.KeyInfo, error) {
	return f.keys, f.err
}

var now = func() time.Time { return time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC) }

func serve(t *testing.T, h *Handler, user *api.UserInfo) *httptest.ResponseRecorder {
	t.Helper()
	h.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	var srv http.Handler = mux
	if user != nil {
		srv = api.AuthMiddleware(api.AuthConfig{DevMode: true, DevIdentity: *user})(mux)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/usage/me", nil))
	return rec
}

func row(t *testing.T, subject, model, key, agent, cost string) spend.Row {
	return spend.Row{Dimensions: map[string]string{"subject": subject, "model": model, "api_key": key, "agent": agent}, Cost: amt(t, cost)}
}

// TestOnlyTheCallersSpend: another subject's rows and the unattributed
// bucket never count, and the breakdowns add up to the total.
func TestOnlyTheCallersSpend(t *testing.T) {
	costs := &fakeCosts{rows: []spend.Row{
		row(t, "sub-ada", "llama", "user-ada-1", "notebook", "0.40"),
		row(t, "sub-ada", "llama", "", "", "0.10"),
		row(t, "sub-ada", "qwen", "user-ada-2", "notebook", "1.5"),
		row(t, "sub-bob", "llama", "user-bob-1", "x", "99"),
		row(t, "", "llama", "", "", "50"),
	}}
	keys := fakeKeys{keys: []secrets.KeyInfo{{ClientID: "user-ada-1", Description: "Notebook", ModelName: "llama", Namespace: "ns"}}}
	rec := serve(t, NewHandler(costs, keys, true, now), &api.UserInfo{Username: "ada", Subject: "sub-ada"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "bob") || strings.Contains(rec.Body.String(), "99") {
		t.Fatalf("another person's spend leaked: %s", rec.Body)
	}
	var ans struct {
		Subject     string `json:"subject"`
		Total       string `json:"total"`
		Currency    string `json:"currency"`
		PeriodStart string `json:"periodStart"`
		ResetsAt    string `json:"resetsAt"`
		ByModel     []struct{ Model, Spent string }
		ByKey       []struct{ ClientID, Description, ModelName, Namespace, Spent string }
		ByAgent     []struct{ Agent, Spent string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil {
		t.Fatal(err)
	}
	if ans.Subject != "sub-ada" || ans.Total != "2" || ans.Currency != "USD" {
		t.Errorf("answer = %+v", ans)
	}
	if ans.PeriodStart != "2026-12-01T00:00:00Z" || ans.ResetsAt != "2027-01-01T00:00:00Z" {
		t.Errorf("period = %s to %s", ans.PeriodStart, ans.ResetsAt)
	}
	if len(ans.ByModel) != 2 || ans.ByModel[0].Model != "qwen" || ans.ByModel[0].Spent != "1.5" || ans.ByModel[1].Spent != "0.5" {
		t.Errorf("byModel = %+v", ans.ByModel)
	}
	if len(ans.ByKey) != 3 || ans.ByKey[1].ClientID != "user-ada-1" || ans.ByKey[1].Description != "Notebook" || ans.ByKey[2].ClientID != "" {
		t.Errorf("byKey = %+v", ans.ByKey)
	}
	if len(ans.ByAgent) != 2 || ans.ByAgent[0].Agent != "notebook" || ans.ByAgent[0].Spent != "1.9" {
		t.Errorf("byAgent = %+v", ans.ByAgent)
	}
	if got := strings.Join(costs.asked[0], ","); got != "subject,model,api_key,agent" {
		t.Errorf("grouped by %s", got)
	}
}

// TestNoAgentKey: without the agent key nothing groups by it, and byAgent
// is null.
func TestNoAgentKey(t *testing.T) {
	costs := &fakeCosts{}
	rec := serve(t, NewHandler(costs, fakeKeys{}, false, now), &api.UserInfo{Username: "ada", Subject: "sub-ada"})
	if !strings.Contains(rec.Body.String(), `"byAgent":null`) {
		t.Errorf("body = %s", rec.Body)
	}
	if got := strings.Join(costs.asked[0], ","); got != "subject,model,api_key" {
		t.Errorf("grouped by %s", got)
	}
}

// TestFailsClosed: no sign-in is 401, OpenMeter down is 503 with
// Retry-After, and a caller with no subject reads nothing.
func TestFailsClosed(t *testing.T) {
	if rec := serve(t, NewHandler(&fakeCosts{}, fakeKeys{}, false, now), nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("no user: %d", rec.Code)
	}

	rec := serve(t, NewHandler(&fakeCosts{err: errors.New("down")}, fakeKeys{}, false, now), &api.UserInfo{Subject: "s"})
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Errorf("OpenMeter down: %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}

	costs := &fakeCosts{rows: []spend.Row{row(t, "", "llama", "", "", "50")}}
	rec = serve(t, NewHandler(costs, fakeKeys{}, false, now), &api.UserInfo{Username: "dev"})
	if rec.Code != http.StatusOK || len(costs.asked) != 0 || !strings.Contains(rec.Body.String(), `"total":"0"`) {
		t.Errorf("no subject: %d %s, asked %v", rec.Code, rec.Body, costs.asked)
	}
}

// TestKeyNamesAreOnlyLabels: a failed key list still answers the spend.
func TestKeyNamesAreOnlyLabels(t *testing.T) {
	costs := &fakeCosts{rows: []spend.Row{row(t, "s", "m", "k", "", "1")}}
	rec := serve(t, NewHandler(costs, fakeKeys{err: errors.New("boom")}, false, now), &api.UserInfo{Subject: "s"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"clientId":"k"`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}
