package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/models"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

var (
	adminUser    = &UserInfo{Username: "ada", Groups: []string{"/llm-usage-admins"}}
	nonAdminUser = &UserInfo{Username: "bob", Groups: []string{"/llm"}}
)

func healthModels() []models.ModelInfo {
	older := metav1.NewTime(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	newer := metav1.NewTime(time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC))
	return []models.ModelInfo{
		{
			Name: "zeta", Namespace: "team-b", ModelName: "org/zeta", Models: []string{"org/zeta"},
			Groups: []string{"/restricted"}, Phase: "Degraded", ReadyReplicas: 1, DesiredReplicas: 2,
			ModelSize: "15Gi", Generation: 3, ObservedGeneration: 3,
			CreatedAt: older.Time,
			Conditions: []metav1.Condition{
				{Type: "SecurityPoliciesReady", Status: metav1.ConditionTrue, Reason: "Applied", LastTransitionTime: older},
				{Type: "ExternalEndpointReady", Status: metav1.ConditionFalse, Reason: "RouteNotAccepted", Message: "route not accepted", LastTransitionTime: newer},
			},
		},
		{
			Name: "openrouter", Namespace: "team-a", Passthrough: true, Provider: "openrouter.ai",
			Models: []string{"a", "b"}, Public: true, Phase: "Ready",
		},
	}
}

// TestAdminModelsOnlyForAdmins: a person outside the admin groups gets 403,
// and with no admin groups configured nobody is an admin.
func TestAdminModelsOnlyForAdmins(t *testing.T) {
	lister := &mockModelLister{models: healthModels()}

	h := newHandlerWithMocks(lister, &mockKeyManager{}).WithAdminGroups([]string{"llm-usage-admins"}, oidc.GroupFormPath)
	if rr := callHandler(t, h, http.MethodGet, "/api/admin/models", nil, nonAdminUser); rr.Code != http.StatusForbidden {
		t.Errorf("non-admin: status %d, want 403", rr.Code)
	}
	if rr := callHandler(t, h, http.MethodGet, "/api/admin/models", nil, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("no user: status %d, want 401", rr.Code)
	}
	if rr := callHandler(t, h, http.MethodGet, "/api/admin/models", nil, adminUser); rr.Code != http.StatusOK {
		t.Errorf("admin: status %d, want 200", rr.Code)
	}

	none := newHandlerWithMocks(lister, &mockKeyManager{})
	if rr := callHandler(t, none, http.MethodGet, "/api/admin/models", nil, adminUser); rr.Code != http.StatusForbidden {
		t.Errorf("no admin groups: status %d, want 403", rr.Code)
	}
}

// TestAdminModelsAnswer pins the answer's shape: every model, sorted by
// namespace then name, camelCase fields, conditions newest change first.
func TestAdminModelsAnswer(t *testing.T) {
	h := newHandlerWithMocks(&mockModelLister{models: healthModels()}, &mockKeyManager{}).
		WithAdminGroups([]string{"llm-usage-admins"}, oidc.GroupFormPath)
	rr := callHandler(t, h, http.MethodGet, "/api/admin/models", nil, adminUser)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}

	var raw struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw.Models) != 2 {
		t.Fatalf("model count = %d, want 2", len(raw.Models))
	}
	for _, f := range []string{
		"kind", "namespace", "name", "modelIds", "provider", "public", "groups", "phase",
		"readyReplicas", "desiredReplicas", "modelSize", "generation", "observedGeneration",
		"createdAt", "conditions",
	} {
		if _, ok := raw.Models[0][f]; !ok {
			t.Errorf("field %q missing", f)
		}
	}

	var resp struct {
		Models []modelHealth `json:"models"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	first, second := resp.Models[0], resp.Models[1]
	if first.Name != "openrouter" || first.Kind != "PassthroughModel" || first.Provider != "openrouter.ai" {
		t.Errorf("first = %+v, want the team-a PassthroughModel", first)
	}
	if first.CreatedAt != nil || len(first.Conditions) != 0 || first.Groups == nil {
		t.Errorf("first: createdAt %v, conditions %v, groups %v", first.CreatedAt, first.Conditions, first.Groups)
	}
	if second.Kind != "LLMModel" || second.Phase != "Degraded" || second.ReadyReplicas != 1 || second.DesiredReplicas != 2 || second.ModelSize != "15Gi" {
		t.Errorf("second = %+v", second)
	}
	if len(second.Conditions) != 2 || second.Conditions[0].Type != "ExternalEndpointReady" || second.Conditions[0].Message != "route not accepted" {
		t.Errorf("conditions not newest first: %+v", second.Conditions)
	}
}

// TestGetModelsKeepsHealthOut: the admin-only fields never reach
// GET /api/models, which any signed-in person may call.
func TestGetModelsKeepsHealthOut(t *testing.T) {
	h := newHandlerWithMocks(&mockModelLister{models: healthModels()}, &mockKeyManager{})
	rr := callHandler(t, h, http.MethodGet, "/api/models", nil, testUser)
	body := rr.Body.String()
	for _, leak := range []string{"Conditions", "route not accepted", "ModelSize", "15Gi", "Generation", "CreatedAt"} {
		if strings.Contains(body, leak) {
			t.Errorf("/api/models carries %q: %s", leak, body)
		}
	}
}

// TestGetMeSaysAdmin: /api/me reports whether the admin routes answer the
// caller.
func TestGetMeSaysAdmin(t *testing.T) {
	h := newHandlerWithMocks(&mockModelLister{}, &mockKeyManager{}).
		WithAdminGroups([]string{"llm-usage-admins"}, oidc.GroupFormPath)
	for _, tc := range []struct {
		user *UserInfo
		want bool
	}{{adminUser, true}, {nonAdminUser, false}} {
		rr := callHandler(t, h, http.MethodGet, "/api/me", nil, tc.user)
		var resp struct {
			Admin *bool `json:"admin"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Admin == nil || *resp.Admin != tc.want {
			t.Errorf("%s: admin = %v, want %v", tc.user.Username, resp.Admin, tc.want)
		}
	}
}
