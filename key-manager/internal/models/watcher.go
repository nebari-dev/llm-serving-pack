package models

import (
	"context"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	llmv1alpha1 "github.com/nebari-dev/llm-serving-pack/operator/api/v1alpha1"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

// ModelInfo is a simplified view of an LLMModel or PassthroughModel for
// the key manager. Both kinds share the same api-keys Secret naming and
// access semantics, so the rest of the key-manager treats them uniformly.
type ModelInfo struct {
	Name        string
	Namespace   string
	ModelName   string   // LLMModel: spec.model.name; PassthroughModel: provider hostname
	Public      bool     // spec.access.public
	Groups      []string // spec.access.groups
	Passthrough bool     // true when backed by a PassthroughModel CR
	Provider    string   // provider hostname, set for passthrough entries
	Models      []string // model ids this entry serves: LLMModel: [spec.model.name]; PassthroughModel: spec.models.declared

	// Readiness, copied from the CR's status as the operator last wrote it.
	// The key manager does not judge readiness itself.
	Phase           string // status.phase; "" until the operator's first reconcile
	ReadyReplicas   int32  // LLMModel: status.replicas.ready; always 0 for a PassthroughModel
	DesiredReplicas int32  // LLMModel: status.replicas.desired; always 0 for a PassthroughModel

	// Health detail for admins only. GET /api/models serializes ModelInfo
	// as it is, so these carry json:"-" to stay out of that answer: a
	// condition message can name internal resources.
	Conditions         []metav1.Condition `json:"-"` // status.conditions
	ModelSize          string             `json:"-"` // LLMModel: status.modelSize, set after download
	Generation         int64              `json:"-"` // metadata.generation
	ObservedGeneration int64              `json:"-"` // status.observedGeneration
	CreatedAt          time.Time          `json:"-"` // metadata.creationTimestamp
}

// Watcher watches LLMModel and PassthroughModel CRs and maintains an
// in-memory cache.
type Watcher struct {
	client    client.Client
	groupForm oidc.GroupForm
	mu        sync.RWMutex
	models    map[string]ModelInfo // key: "<kind>/namespace/name"
}

// Option configures a Watcher.
type Option func(*Watcher)

// WithGroupForm sets how access groups are compared with the user's groups
// claim. The default is oidc.GroupFormPath.
func WithGroupForm(f oidc.GroupForm) Option {
	return func(w *Watcher) { w.groupForm = f }
}

// NewWatcher creates a new Watcher using the given controller-runtime client.
func NewWatcher(c client.Client, opts ...Option) *Watcher {
	w := &Watcher{
		client:    c,
		groupForm: oidc.GroupFormPath,
		models:    make(map[string]ModelInfo),
	}
	for _, opt := range opts {
		opt(w)
	}
	return w
}

// Sync refreshes the in-memory cache by listing all LLMModels and
// PassthroughModels across all namespaces. Cache keys are kind-prefixed so
// an LLMModel and a PassthroughModel sharing a name (discouraged: their
// api-keys Secrets would collide) cannot silently evict each other.
func (w *Watcher) Sync(ctx context.Context) error {
	list := &llmv1alpha1.LLMModelList{}
	if err := w.client.List(ctx, list); err != nil {
		return err
	}

	ptList := &llmv1alpha1.PassthroughModelList{}
	if err := w.client.List(ctx, ptList); err != nil {
		return err
	}

	updated := make(map[string]ModelInfo, len(list.Items)+len(ptList.Items))
	for _, m := range list.Items {
		key := "llmmodel/" + m.Namespace + "/" + m.Name

		public := false
		if m.Spec.Access.Public != nil {
			public = *m.Spec.Access.Public
		}

		groups := make([]string, len(m.Spec.Access.Groups))
		copy(groups, m.Spec.Access.Groups)

		updated[key] = ModelInfo{
			Name:      m.Name,
			Namespace: m.Namespace,
			ModelName: m.Spec.Model.Name,
			Public:    public,
			Groups:    groups,
			Models:    []string{m.Spec.Model.Name},

			Phase:           string(m.Status.Phase),
			ReadyReplicas:   m.Status.Replicas.Ready,
			DesiredReplicas: m.Status.Replicas.Desired,

			Conditions:         copyConditions(m.Status.Conditions),
			ModelSize:          m.Status.ModelSize,
			Generation:         m.Generation,
			ObservedGeneration: m.Status.ObservedGeneration,
			CreatedAt:          m.CreationTimestamp.Time,
		}
	}

	for _, pm := range ptList.Items {
		key := "passthroughmodel/" + pm.Namespace + "/" + pm.Name

		public := false
		if pm.Spec.Access.Public != nil {
			public = *pm.Spec.Access.Public
		}

		groups := make([]string, len(pm.Spec.Access.Groups))
		copy(groups, pm.Spec.Access.Groups)

		// The operator publishes the resolved provider address on status, so
		// the key-manager never resolves backends (or links their SDKs). The
		// spec hostname covers CRs an older operator has not reconciled yet;
		// providers without one (Bedrock) show empty until first reconcile.
		hostname := pm.Status.ProviderHostname
		if hostname == "" {
			hostname = pm.Spec.Provider.Hostname
		}
		updated[key] = ModelInfo{
			Name:        pm.Name,
			Namespace:   pm.Namespace,
			ModelName:   hostname,
			Public:      public,
			Groups:      groups,
			Passthrough: true,
			Provider:    hostname,
			Models:      append([]string(nil), pm.Spec.Models.Declared...),
			Phase:       string(pm.Status.Phase),

			Conditions:         copyConditions(pm.Status.Conditions),
			Generation:         pm.Generation,
			ObservedGeneration: pm.Status.ObservedGeneration,
			CreatedAt:          pm.CreationTimestamp.Time,
		}
	}

	w.mu.Lock()
	w.models = updated
	w.mu.Unlock()

	return nil
}

// copyConditions returns a copy of cs, so a cached ModelInfo never shares
// a slice with the listed object.
func copyConditions(cs []metav1.Condition) []metav1.Condition {
	if len(cs) == 0 {
		return nil
	}
	return append([]metav1.Condition(nil), cs...)
}

// ListModels returns all cached models.
func (w *Watcher) ListModels() []ModelInfo {
	w.mu.RLock()
	defer w.mu.RUnlock()

	result := make([]ModelInfo, 0, len(w.models))
	for _, m := range w.models {
		result = append(result, m)
	}
	return result
}

// FilterModelsForUser returns models accessible by a user with the given groups.
// A model is accessible if:
// - model.Public is true, OR
// - any of the user's groups matches any of the model's groups.
//
// Both sides are normalized to the watcher's group form first, so in path
// form "llm" and "/llm" name the same group. A group that normalizes to ""
// matches nothing.
func (w *Watcher) FilterModelsForUser(groups []string) []ModelInfo {
	w.mu.RLock()
	defer w.mu.RUnlock()

	userGroups := make(map[string]struct{}, len(groups))
	for _, g := range groups {
		if n := w.groupForm.Normalize(g); n != "" {
			userGroups[n] = struct{}{}
		}
	}

	var result []ModelInfo
	for _, m := range w.models {
		if m.Public {
			result = append(result, m)
			continue
		}
		for _, g := range m.Groups {
			if _, ok := userGroups[w.groupForm.Normalize(g)]; ok {
				result = append(result, m)
				break
			}
		}
	}
	return result
}
