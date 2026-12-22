package models_test

import (
	"context"
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/models"
	llmv1alpha1 "github.com/nebari-dev/llm-serving-pack/operator/api/v1alpha1"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

func boolPtr(b bool) *bool { return &b }

func buildScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := llmv1alpha1.AddToScheme(s); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	return s
}

func makeLLMModel(name, namespace, modelName string, public *bool, groups []string) *llmv1alpha1.LLMModel {
	return &llmv1alpha1.LLMModel{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: llmv1alpha1.LLMModelSpec{
			Model: llmv1alpha1.ModelSpec{
				Name:   modelName,
				Source: llmv1alpha1.ModelSourceHuggingFace,
			},
			Resources: llmv1alpha1.ResourceSpec{
				GPU: llmv1alpha1.GPUSpec{Count: 1, Type: "nvidia"},
			},
			Access: llmv1alpha1.AccessSpec{
				Public: public,
				Groups: groups,
			},
		},
	}
}

func TestWatcher_Sync(t *testing.T) {
	scheme := buildScheme(t)

	model := makeLLMModel("gpt-model", "default", "openai/gpt-4", boolPtr(false), []string{"data-team"})
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(model).Build()

	w := models.NewWatcher(fakeClient)
	if err := w.Sync(context.Background()); err != nil {
		t.Fatalf("Sync error: %v", err)
	}

	listed := w.ListModels()
	if len(listed) != 1 {
		t.Fatalf("expected 1 model, got %d", len(listed))
	}
	got := listed[0]
	if got.Name != "gpt-model" {
		t.Errorf("expected Name=gpt-model, got %s", got.Name)
	}
	if got.Namespace != "default" {
		t.Errorf("expected Namespace=default, got %s", got.Namespace)
	}
	if got.ModelName != "openai/gpt-4" {
		t.Errorf("expected ModelName=openai/gpt-4, got %s", got.ModelName)
	}
}

func TestWatcher_BedrockIdentityAndGroupFilter(t *testing.T) {
	pm := makePassthroughModel("bedrock", "default", "", boolPtr(false), []string{"bedrock-users"})
	pm.Spec.Provider = llmv1alpha1.ProviderSpec{
		Backend: &llmv1alpha1.ProviderBackend{
			Type: llmv1alpha1.BackendBedrock, Bedrock: &llmv1alpha1.BedrockBackend{Region: "us-west-2"},
		},
	}
	// The operator publishes the resolved address; the key-manager displays
	// it without resolving (or linking) any provider backend itself.
	pm.Status.ProviderHostname = "bedrock-runtime.us-west-2.amazonaws.com"
	fakeClient := fake.NewClientBuilder().WithScheme(buildScheme(t)).WithObjects(pm).Build()
	w := models.NewWatcher(fakeClient)
	if err := w.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	listed := w.ListModels()
	if len(listed) != 1 || listed[0].Provider != "bedrock-runtime.us-west-2.amazonaws.com" || listed[0].ModelName == "" {
		t.Fatalf("Bedrock must have a provider identity: %+v", listed)
	}
	if len(w.FilterModelsForUser([]string{"bedrock-users"})) != 1 || len(w.FilterModelsForUser([]string{"other-team"})) != 0 {
		t.Fatal("Bedrock must retain group filtering")
	}
}

func TestWatcher_ListModels(t *testing.T) {
	scheme := buildScheme(t)

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		makeLLMModel("model-a", "default", "org/model-a", boolPtr(false), []string{"team-a"}),
		makeLLMModel("model-b", "default", "org/model-b", boolPtr(true), nil),
	).Build()

	w := models.NewWatcher(fakeClient)
	if err := w.Sync(context.Background()); err != nil {
		t.Fatalf("Sync error: %v", err)
	}

	listed := w.ListModels()
	if len(listed) != 2 {
		t.Fatalf("expected 2 models, got %d", len(listed))
	}
}

func TestWatcher_FilterModelsForUser(t *testing.T) {
	tests := []struct {
		name       string
		llmModels  []*llmv1alpha1.LLMModel
		userGroups []string
		wantNames  []string
	}{
		{
			name: "matching group returns model",
			llmModels: []*llmv1alpha1.LLMModel{
				makeLLMModel("private-model", "default", "org/private", boolPtr(false), []string{"data-team"}),
			},
			userGroups: []string{"data-team"},
			wantNames:  []string{"private-model"},
		},
		{
			name: "no matching groups returns empty",
			llmModels: []*llmv1alpha1.LLMModel{
				makeLLMModel("private-model", "default", "org/private", boolPtr(false), []string{"data-team"}),
			},
			userGroups: []string{"other-team"},
			wantNames:  []string{},
		},
		{
			name: "public model always returned regardless of groups",
			llmModels: []*llmv1alpha1.LLMModel{
				makeLLMModel("public-model", "default", "org/public", boolPtr(true), nil),
			},
			userGroups: []string{"some-random-group"},
			wantNames:  []string{"public-model"},
		},
		{
			name: "empty user groups only returns public models",
			llmModels: []*llmv1alpha1.LLMModel{
				makeLLMModel("public-model", "default", "org/public", boolPtr(true), nil),
				makeLLMModel("private-model", "default", "org/private", boolPtr(false), []string{"data-team"}),
			},
			userGroups: []string{},
			wantNames:  []string{"public-model"},
		},
		{
			name: "multiple models returns correct subset",
			llmModels: []*llmv1alpha1.LLMModel{
				makeLLMModel("public-model", "default", "org/public", boolPtr(true), nil),
				makeLLMModel("team-a-model", "default", "org/a", boolPtr(false), []string{"team-a"}),
				makeLLMModel("team-b-model", "default", "org/b", boolPtr(false), []string{"team-b"}),
				makeLLMModel("shared-model", "default", "org/shared", boolPtr(false), []string{"team-a", "team-b"}),
			},
			userGroups: []string{"team-a"},
			wantNames:  []string{"public-model", "team-a-model", "shared-model"},
		},
		{
			name: "nil public field treated as non-public",
			llmModels: []*llmv1alpha1.LLMModel{
				makeLLMModel("nil-public-model", "default", "org/nil", nil, []string{"data-team"}),
			},
			userGroups: []string{},
			wantNames:  []string{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scheme := buildScheme(t)

			builder := fake.NewClientBuilder().WithScheme(scheme)
			for _, m := range tc.llmModels {
				builder = builder.WithObjects(m)
			}
			fakeClient := builder.Build()

			w := models.NewWatcher(fakeClient)
			if err := w.Sync(context.Background()); err != nil {
				t.Fatalf("Sync error: %v", err)
			}

			got := w.FilterModelsForUser(tc.userGroups)

			gotNames := make(map[string]bool)
			for _, m := range got {
				gotNames[m.Name] = true
			}

			if len(got) != len(tc.wantNames) {
				t.Errorf("expected %d models, got %d: %v", len(tc.wantNames), len(got), gotNames)
				return
			}

			for _, wantName := range tc.wantNames {
				if !gotNames[wantName] {
					t.Errorf("expected model %q in result, got: %v", wantName, gotNames)
				}
			}
		})
	}
}

// TestWatcher_FilterModelsForUserGroupForm pins #232: NIC's Keycloak puts
// full group paths in the groups claim ("/llm"), while access.groups may name
// the group bare ("llm"). In path form both sides are compared as paths; in
// name form (a role claim) values are compared exactly as written.
func TestWatcher_FilterModelsForUserGroupForm(t *testing.T) {
	tests := []struct {
		name        string
		form        oidc.GroupForm
		modelGroups []string
		userGroups  []string
		wantVisible bool
	}{
		{name: "path: bare access group matches a full-path claim", form: oidc.GroupFormPath, modelGroups: []string{"llm"}, userGroups: []string{"/llm"}, wantVisible: true},
		{name: "path: full-path access group matches a full-path claim", form: oidc.GroupFormPath, modelGroups: []string{"/llm"}, userGroups: []string{"/llm"}, wantVisible: true},
		{name: "path: full-path access group matches a bare claim", form: oidc.GroupFormPath, modelGroups: []string{"/llm"}, userGroups: []string{"llm"}, wantVisible: true},
		{name: "path: a nested group is not the top-level group", form: oidc.GroupFormPath, modelGroups: []string{"llm"}, userGroups: []string{"/other/llm"}, wantVisible: false},
		{name: "path: a bare slash matches nothing", form: oidc.GroupFormPath, modelGroups: []string{"/"}, userGroups: []string{"/"}, wantVisible: false},
		{name: "name: values are compared as written", form: oidc.GroupFormName, modelGroups: []string{"ops"}, userGroups: []string{"ops"}, wantVisible: true},
		{name: "name: no slash is added", form: oidc.GroupFormName, modelGroups: []string{"llm"}, userGroups: []string{"/llm"}, wantVisible: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fakeClient := fake.NewClientBuilder().WithScheme(buildScheme(t)).
				WithObjects(makeLLMModel("private-model", "default", "org/private", boolPtr(false), tc.modelGroups)).
				Build()

			w := models.NewWatcher(fakeClient, models.WithGroupForm(tc.form))
			if err := w.Sync(context.Background()); err != nil {
				t.Fatalf("Sync error: %v", err)
			}

			got := len(w.FilterModelsForUser(tc.userGroups)) == 1
			if got != tc.wantVisible {
				t.Errorf("model groups %v, user groups %v: visible = %v, want %v", tc.modelGroups, tc.userGroups, got, tc.wantVisible)
			}
		})
	}
}

func makePassthroughModel(name, namespace, hostname string, public *bool, groups []string) *llmv1alpha1.PassthroughModel {
	return &llmv1alpha1.PassthroughModel{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: llmv1alpha1.PassthroughModelSpec{
			Provider: llmv1alpha1.ProviderSpec{
				Hostname:             hostname,
				CredentialSecretName: "provider-key",
			},
			Models: llmv1alpha1.PassthroughModels{CatchAll: true},
			Access: llmv1alpha1.AccessSpec{
				Public: public,
				Groups: groups,
			},
		},
	}
}

func TestWatcher_SyncIncludesPassthroughModels(t *testing.T) {
	scheme := buildScheme(t)

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		makeLLMModel("gpt-model", "default", "openai/gpt-4", boolPtr(false), []string{"data-team"}),
		makePassthroughModel("openrouter", "default", "openrouter.ai", boolPtr(false), []string{"llm"}),
	).Build()

	w := models.NewWatcher(fakeClient)
	if err := w.Sync(context.Background()); err != nil {
		t.Fatalf("Sync error: %v", err)
	}

	listed := w.ListModels()
	if len(listed) != 2 {
		t.Fatalf("expected 2 models, got %d", len(listed))
	}

	var pt *models.ModelInfo
	for i := range listed {
		if listed[i].Passthrough {
			pt = &listed[i]
		}
	}
	if pt == nil {
		t.Fatal("expected a passthrough entry in the cache")
	}
	if pt.Name != "openrouter" || pt.Namespace != "default" {
		t.Errorf("passthrough identity = %s/%s", pt.Namespace, pt.Name)
	}
	if pt.ModelName != "openrouter.ai" {
		t.Errorf("passthrough ModelName = %q, want provider hostname", pt.ModelName)
	}
	if pt.Provider != "openrouter.ai" {
		t.Errorf("passthrough Provider = %q", pt.Provider)
	}
}

func TestWatcher_SyncToleratesSameNameAcrossKinds(t *testing.T) {
	scheme := buildScheme(t)

	// Same CR name for an LLMModel and a PassthroughModel: discouraged
	// (their api-keys Secrets would collide) but the cache must not
	// silently drop one of them.
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		makeLLMModel("shared-name", "default", "org/model", boolPtr(true), nil),
		makePassthroughModel("shared-name", "default", "openrouter.ai", boolPtr(true), nil),
	).Build()

	w := models.NewWatcher(fakeClient)
	if err := w.Sync(context.Background()); err != nil {
		t.Fatalf("Sync error: %v", err)
	}
	if got := len(w.ListModels()); got != 2 {
		t.Fatalf("expected 2 cache entries, got %d", got)
	}
}

func TestWatcher_FilterModelsForUserIncludesPassthrough(t *testing.T) {
	tests := []struct {
		name       string
		userGroups []string
		wantNames  []string
	}{
		{
			name:       "group member sees gated passthrough",
			userGroups: []string{"llm"},
			wantNames:  []string{"openrouter", "public-pt"},
		},
		{
			name:       "outsider sees only public passthrough",
			userGroups: []string{"unrelated"},
			wantNames:  []string{"public-pt"},
		},
		{
			name:       "no groups sees only public passthrough",
			userGroups: nil,
			wantNames:  []string{"public-pt"},
		},
	}

	scheme := buildScheme(t)
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		makePassthroughModel("openrouter", "default", "openrouter.ai", boolPtr(false), []string{"llm"}),
		makePassthroughModel("public-pt", "default", "api.openai.com", boolPtr(true), nil),
	).Build()

	w := models.NewWatcher(fakeClient)
	if err := w.Sync(context.Background()); err != nil {
		t.Fatalf("Sync error: %v", err)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := w.FilterModelsForUser(tt.userGroups)
			names := map[string]bool{}
			for _, m := range got {
				names[m.Name] = true
			}
			if len(got) != len(tt.wantNames) {
				t.Fatalf("got %d models (%v), want %d", len(got), names, len(tt.wantNames))
			}
			for _, n := range tt.wantNames {
				if !names[n] {
					t.Errorf("expected model %q in result", n)
				}
			}
		})
	}
}

func TestWatcher_ModelsListsServedIDs(t *testing.T) {
	scheme := buildScheme(t)

	declared := makePassthroughModel("openrouter", "default", "openrouter.ai", boolPtr(false), []string{"llm"})
	declared.Spec.Models = llmv1alpha1.PassthroughModels{Declared: []string{"a", "b"}}
	catchAll := makePassthroughModel("catch", "default", "example.com", boolPtr(false), []string{"llm"})
	llm := makeLLMModel("gpt-model", "default", "openai/gpt-4", boolPtr(false), []string{"data-team"})

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(declared, catchAll, llm).Build()
	w := models.NewWatcher(fakeClient)
	if err := w.Sync(context.Background()); err != nil {
		t.Fatalf("Sync error: %v", err)
	}

	tests := []struct {
		name       string
		entry      string
		wantModels []string
		wantModel  string
		wantProv   string
	}{
		{"passthrough declares two ids", "openrouter", []string{"a", "b"}, "openrouter.ai", "openrouter.ai"},
		{"passthrough with no declared ids", "catch", nil, "example.com", "example.com"},
		{"llmmodel lists its model name", "gpt-model", []string{"openai/gpt-4"}, "openai/gpt-4", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got *models.ModelInfo
			for _, m := range w.ListModels() {
				if m.Name == tc.entry {
					m := m
					got = &m
				}
			}
			if got == nil {
				t.Fatalf("entry %q not listed", tc.entry)
			}
			if !reflect.DeepEqual(got.Models, tc.wantModels) {
				t.Errorf("Models = %v, want %v", got.Models, tc.wantModels)
			}
			if got.ModelName != tc.wantModel || got.Provider != tc.wantProv {
				t.Errorf("ModelName/Provider = %q/%q, want %q/%q", got.ModelName, got.Provider, tc.wantModel, tc.wantProv)
			}
		})
	}
}

// Readiness is the operator's status copied as is: the phase for both kinds,
// and the replica counts for an LLMModel.
func TestWatcher_SyncCopiesReadiness(t *testing.T) {
	scheme := buildScheme(t)

	ready := makeLLMModel("ready", "default", "org/ready", boolPtr(true), nil)
	ready.Status.Phase = llmv1alpha1.PhaseReady
	ready.Status.Replicas = llmv1alpha1.ReplicaStatus{Ready: 2, Desired: 2}

	downloading := makeLLMModel("downloading", "default", "org/downloading", boolPtr(true), nil)
	downloading.Status.Phase = llmv1alpha1.PhaseDownloading
	downloading.Status.Replicas = llmv1alpha1.ReplicaStatus{Ready: 0, Desired: 1}

	// Not reconciled yet: no status at all.
	fresh := makeLLMModel("fresh", "default", "org/fresh", boolPtr(true), nil)

	provider := makePassthroughModel("openrouter", "default", "openrouter.ai", boolPtr(true), nil)
	provider.Status.Phase = llmv1alpha1.PassthroughPhaseError

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(ready, downloading, fresh, provider).Build()

	w := models.NewWatcher(fakeClient)
	if err := w.Sync(context.Background()); err != nil {
		t.Fatalf("Sync error: %v", err)
	}

	type readiness struct {
		phase          string
		ready, desired int32
	}
	got := map[string]readiness{}
	for _, m := range w.ListModels() {
		got[m.Name] = readiness{m.Phase, m.ReadyReplicas, m.DesiredReplicas}
	}
	want := map[string]readiness{
		"ready":       {"Ready", 2, 2},
		"downloading": {"Downloading", 0, 1},
		"fresh":       {"", 0, 0},
		"openrouter":  {"Error", 0, 0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("readiness = %+v, want %+v", got, want)
	}
}

// TestWatcher_SyncCopiesHealth: the admin-only health fields come from the
// CR as the operator last wrote it, conditions included, for both kinds.
func TestWatcher_SyncCopiesHealth(t *testing.T) {
	scheme := buildScheme(t)
	when := metav1.NewTime(metav1.Now().Rfc3339Copy().Time)

	served := makeLLMModel("served", "default", "org/served", boolPtr(true), nil)
	served.Generation = 3
	served.CreationTimestamp = when // the fake client does not set it
	served.Status.ObservedGeneration = 2
	served.Status.ModelSize = "15Gi"
	served.Status.Conditions = []metav1.Condition{{
		Type: "ExternalEndpointReady", Status: metav1.ConditionFalse,
		Reason: "RouteNotAccepted", Message: "route not accepted", LastTransitionTime: when,
	}}

	provider := makePassthroughModel("openrouter", "default", "openrouter.ai", boolPtr(true), nil)
	provider.Status.Conditions = []metav1.Condition{{
		Type: "BackendConfigured", Status: metav1.ConditionTrue, Reason: "Applied", LastTransitionTime: when,
	}}

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(served, provider).Build()
	w := models.NewWatcher(fakeClient)
	if err := w.Sync(context.Background()); err != nil {
		t.Fatalf("Sync error: %v", err)
	}

	byName := map[string]models.ModelInfo{}
	for _, m := range w.ListModels() {
		byName[m.Name] = m
	}
	s := byName["served"]
	if s.ModelSize != "15Gi" || s.ObservedGeneration != 2 || s.Generation == 0 {
		t.Errorf("served health = size %q, observed %d, generation %d", s.ModelSize, s.ObservedGeneration, s.Generation)
	}
	if len(s.Conditions) != 1 || s.Conditions[0].Reason != "RouteNotAccepted" || s.Conditions[0].Message != "route not accepted" {
		t.Errorf("served conditions = %+v", s.Conditions)
	}
	if s.CreatedAt.IsZero() {
		t.Error("served CreatedAt is zero")
	}
	p := byName["openrouter"]
	if len(p.Conditions) != 1 || p.Conditions[0].Type != "BackendConfigured" {
		t.Errorf("provider conditions = %+v", p.Conditions)
	}
	if p.ModelSize != "" {
		t.Errorf("provider ModelSize = %q, want empty", p.ModelSize)
	}
}
