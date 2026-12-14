package api

import (
	"cmp"
	"net/http"
	"slices"
	"time"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/models"
)

// admin wraps next so only a person in one of the admin groups reaches it.
// Anyone else signed in gets 403.
func (h *Handler) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := UserFromContext(r.Context())
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !h.isAdmin(user) {
			http.Error(w, "forbidden: not an admin", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

// modelHealth is one model in GET /api/admin/models: the CR's status as the
// operator last wrote it, at most one resync old.
type modelHealth struct {
	Kind               string            `json:"kind"` // LLMModel or PassthroughModel
	Namespace          string            `json:"namespace"`
	Name               string            `json:"name"`
	ModelIDs           []string          `json:"modelIds"`
	Provider           string            `json:"provider"` // "" for an LLMModel
	Public             bool              `json:"public"`
	Groups             []string          `json:"groups"`
	Phase              string            `json:"phase"`
	ReadyReplicas      int32             `json:"readyReplicas"`
	DesiredReplicas    int32             `json:"desiredReplicas"`
	ModelSize          string            `json:"modelSize"`
	Generation         int64             `json:"generation"`
	ObservedGeneration int64             `json:"observedGeneration"`
	CreatedAt          *time.Time        `json:"createdAt"`
	Conditions         []healthCondition `json:"conditions"` // newest change first
}

// healthCondition is one entry of status.conditions.
type healthCondition struct {
	Type               string     `json:"type"`
	Status             string     `json:"status"` // True, False or Unknown
	Reason             string     `json:"reason"`
	Message            string     `json:"message"`
	LastTransitionTime *time.Time `json:"lastTransitionTime"`
}

// getAdminModels handles GET /api/admin/models: every model, whoever may use
// it, with its health. Sorted by namespace, then name, then kind.
func (h *Handler) getAdminModels(w http.ResponseWriter, _ *http.Request) {
	all := h.lister.ListModels()
	out := make([]modelHealth, 0, len(all))
	for _, m := range all {
		out = append(out, toModelHealth(m))
	}
	slices.SortFunc(out, func(a, b modelHealth) int {
		return cmp.Or(
			cmp.Compare(a.Namespace, b.Namespace),
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.Kind, b.Kind),
		)
	})
	writeJSON(w, http.StatusOK, map[string]any{"models": out})
}

func toModelHealth(m models.ModelInfo) modelHealth {
	kind := "LLMModel"
	if m.Passthrough {
		kind = "PassthroughModel"
	}
	conds := make([]healthCondition, 0, len(m.Conditions))
	for _, c := range m.Conditions {
		conds = append(conds, healthCondition{
			Type:               c.Type,
			Status:             string(c.Status),
			Reason:             c.Reason,
			Message:            c.Message,
			LastTransitionTime: timeOrNil(c.LastTransitionTime.Time),
		})
	}
	// Newest change first; ties by type, so the order is stable.
	slices.SortStableFunc(conds, func(a, b healthCondition) int {
		return cmp.Or(
			compareTimeDesc(a.LastTransitionTime, b.LastTransitionTime),
			cmp.Compare(a.Type, b.Type),
		)
	})
	return modelHealth{
		Kind:               kind,
		Namespace:          m.Namespace,
		Name:               m.Name,
		ModelIDs:           orEmpty(m.Models),
		Provider:           m.Provider,
		Public:             m.Public,
		Groups:             orEmpty(m.Groups),
		Phase:              m.Phase,
		ReadyReplicas:      m.ReadyReplicas,
		DesiredReplicas:    m.DesiredReplicas,
		ModelSize:          m.ModelSize,
		Generation:         m.Generation,
		ObservedGeneration: m.ObservedGeneration,
		CreatedAt:          timeOrNil(m.CreatedAt),
		Conditions:         conds,
	}
}

// timeOrNil returns nil for the zero time, so the JSON says null rather
// than year 1.
func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// compareTimeDesc orders later times first and a missing time last.
func compareTimeDesc(a, b *time.Time) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	}
	return b.Compare(*a)
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
