// Package myusage serves GET /api/usage/me: the caller's own spend this
// month, broken down by model, API key and agent. It answers only for the
// subject of the caller's own token; no parameter names anyone else.
package myusage

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/api"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/secrets"
	sharedlimits "github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/spend"
)

// Route is the one route this package serves.
const Route = "GET /api/usage/me"

// spendTimeout bounds the OpenMeter reads, below the key manager's 30s
// WriteTimeout, as the limits API's does.
const spendTimeout = 20 * time.Second

// KeyLister names the caller's keys, so a key's spend can carry its
// description and model.
type KeyLister interface {
	ListKeysForUser(ctx context.Context, username string) ([]secrets.KeyInfo, error)
}

// Handler serves Route. It must sit behind api.AuthMiddleware.
type Handler struct {
	costs spend.Grouper
	keys  KeyLister
	// agents says the meters carry the agent key, so spend splits by agent.
	agents bool
	now    func() time.Time
	logger *slog.Logger

	timeout time.Duration
}

// NewHandler returns a Handler over costs. agents is true when OpenMeter's
// meters group by agent (the bundled OpenMeter's meters.tagDimensions).
func NewHandler(costs spend.Grouper, keys KeyLister, agents bool, now func() time.Time) *Handler {
	return &Handler{costs: costs, keys: keys, agents: agents, now: now, logger: slog.Default(), timeout: spendTimeout}
}

// RegisterRoutes registers Route on mux.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc(Route, h.me)
}

// Answer is GET /api/usage/me's body.
type Answer struct {
	Subject     string              `json:"subject"`
	PeriodStart time.Time           `json:"periodStart"`
	ResetsAt    time.Time           `json:"resetsAt"`
	Currency    string              `json:"currency"`
	Total       sharedlimits.Amount `json:"total"`
	ByModel     []ModelRow          `json:"byModel"`
	ByKey       []KeyRow            `json:"byKey"`
	// ByAgent is null when the meters carry no agent key.
	ByAgent []AgentRow `json:"byAgent"`
}

// ModelRow is the spend on one model id ("" for usage with none recorded).
type ModelRow struct {
	Model string              `json:"model"`
	Spent sharedlimits.Amount `json:"spent"`
}

// KeyRow is the spend through one API key. ClientID "" is calls made with
// a sign-in token rather than a key. Description, ModelName and Namespace
// are empty for a key that no longer exists.
type KeyRow struct {
	ClientID    string              `json:"clientId"`
	Description string              `json:"description"`
	ModelName   string              `json:"modelName"`
	Namespace   string              `json:"namespace"`
	Spent       sharedlimits.Amount `json:"spent"`
}

// AgentRow is the spend tagged with one agent ("" for untagged calls).
type AgentRow struct {
	Agent string              `json:"agent"`
	Spent sharedlimits.Amount `json:"spent"`
}

func (h *Handler) me(w http.ResponseWriter, r *http.Request) {
	user, ok := api.UserFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	start, end := sharedlimits.Period(h.now())
	ans := Answer{
		Subject: user.Subject, PeriodStart: start, ResetsAt: end, Currency: "USD",
		ByModel: []ModelRow{}, ByKey: []KeyRow{},
	}
	if h.agents {
		ans.ByAgent = []AgentRow{}
	}
	// No subject (the dev-mode identity): nothing is attributed to it, and
	// the unattributed spend is nobody's to see.
	if user.Subject == "" {
		writeJSON(w, ans)
		return
	}

	dims := []string{"model", "api_key"}
	if h.agents {
		dims = append(dims, "agent")
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.timeout)
	defer cancel()
	rows, err := spend.Subject(ctx, h.costs, user.Subject, start, end, dims)
	if err != nil {
		h.logger.Error("reading spend failed", "error", err)
		w.Header().Set("Retry-After", "30")
		http.Error(w, "spend unavailable", http.StatusServiceUnavailable)
		return
	}
	keys, err := h.keys.ListKeysForUser(r.Context(), user.Username)
	if err != nil {
		// The key names are labels only: the spend still answers.
		h.logger.Error("listing keys for usage failed", "error", err)
	}

	byModel, byKey, byAgent := map[string]sharedlimits.Amount{}, map[string]sharedlimits.Amount{}, map[string]sharedlimits.Amount{}
	for _, row := range rows {
		ans.Total = ans.Total.Add(row.Cost)
		byModel[row.Dimensions["model"]] = byModel[row.Dimensions["model"]].Add(row.Cost)
		byKey[row.Dimensions["api_key"]] = byKey[row.Dimensions["api_key"]].Add(row.Cost)
		if h.agents {
			byAgent[row.Dimensions["agent"]] = byAgent[row.Dimensions["agent"]].Add(row.Cost)
		}
	}
	for m, a := range byModel {
		ans.ByModel = append(ans.ByModel, ModelRow{Model: m, Spent: a})
	}
	info := make(map[string]secrets.KeyInfo, len(keys))
	for _, k := range keys {
		info[k.ClientID] = k
	}
	for id, a := range byKey {
		k := info[id]
		ans.ByKey = append(ans.ByKey, KeyRow{ClientID: id, Description: k.Description, ModelName: k.ModelName, Namespace: k.Namespace, Spent: a})
	}
	for ag, a := range byAgent {
		ans.ByAgent = append(ans.ByAgent, AgentRow{Agent: ag, Spent: a})
	}
	// Most spent first; ties by name, so the order is stable.
	slices.SortFunc(ans.ByModel, func(a, b ModelRow) int { return cmp.Or(b.Spent.Cmp(a.Spent), cmp.Compare(a.Model, b.Model)) })
	slices.SortFunc(ans.ByKey, func(a, b KeyRow) int { return cmp.Or(b.Spent.Cmp(a.Spent), cmp.Compare(a.ClientID, b.ClientID)) })
	slices.SortFunc(ans.ByAgent, func(a, b AgentRow) int { return cmp.Or(b.Spent.Cmp(a.Spent), cmp.Compare(a.Agent, b.Agent)) })
	writeJSON(w, ans)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(v)
}
