package controller

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	llmv1alpha1 "github.com/nebari-dev/nebari-llm-serving-pack/operator/api/v1alpha1"
	"github.com/nebari-dev/nebari-llm-serving-pack/operator/internal/controller/reconcilers"
)

// setDeploymentReady sets the ready replica count of an existing Deployment.
func setDeploymentReady(t *testing.T, c client.Client, key types.NamespacedName, ready int32) {
	t.Helper()
	dep := &appsv1.Deployment{}
	if err := c.Get(context.Background(), key, dep); err != nil {
		t.Fatalf("getting Deployment %s: %v", key, err)
	}
	dep.Status.Replicas = 1
	dep.Status.ReadyReplicas = ready
	if err := c.Status().Update(context.Background(), dep); err != nil {
		t.Fatalf("updating Deployment %s status: %v", key, err)
	}
}

// seedReadyEndpointPicker creates model's endpoint picker Deployment with a
// ready replica, for tests about something other than the picker. The
// reconciler's update keeps the seeded status.
func seedReadyEndpointPicker(t *testing.T, c client.Client, model *llmv1alpha1.LLMModel) {
	t.Helper()
	pool, err := reconcilers.BuildInferencePoolResources(model, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	pool.EPPDeployment.Namespace = model.Namespace
	if err := c.Create(context.Background(), pool.EPPDeployment); err != nil {
		t.Fatalf("seeding the endpoint picker Deployment: %v", err)
	}
	setDeploymentReady(t, c, client.ObjectKeyFromObject(pool.EPPDeployment), 1)
}

// eppKey is the endpoint picker Deployment of model.
func eppKey(model *llmv1alpha1.LLMModel) types.NamespacedName {
	return types.NamespacedName{Namespace: model.Namespace, Name: model.Name + "-epp"}
}

// TestLLMModelWaitsForEndpointPicker covers issue #283. The endpoint picker is
// created only once the model's pods are ready, and Envoy's ext_proc call to a
// picker with no ready replica fails closed with a 500. Until the picker has a
// ready replica the model must not report Ready.
func TestLLMModelWaitsForEndpointPicker(t *testing.T) {
	ctx := context.Background()
	r, c, model := newPolicyTestReconciler(t)
	req := reconcileRequest(model.Name)

	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	setDeploymentReady(t, c, client.ObjectKeyFromObject(model), 1)

	steps := []struct {
		name        string
		eppReady    *int32 // set before the reconcile when non-nil
		wantPhase   llmv1alpha1.LLMModelPhase
		wantStatus  metav1.ConditionStatus
		wantReason  string
		wantRequeue time.Duration
	}{
		{
			name:      "picker created without a ready replica",
			wantPhase: llmv1alpha1.PhaseStarting, wantStatus: metav1.ConditionUnknown,
			wantReason: reasonEndpointPickerPending, wantRequeue: endpointPickerPendingRequeue,
		},
		{
			name: "picker ready", eppReady: ptr.To[int32](1),
			wantPhase: llmv1alpha1.PhaseReady, wantStatus: metav1.ConditionTrue,
			wantReason: reasonApplied, wantRequeue: 0,
		},
		{
			name: "picker loses its ready replica", eppReady: ptr.To[int32](0),
			wantPhase: llmv1alpha1.PhaseStarting, wantStatus: metav1.ConditionUnknown,
			wantReason: reasonEndpointPickerPending, wantRequeue: endpointPickerPendingRequeue,
		},
	}
	for i, step := range steps {
		if step.eppReady != nil {
			setDeploymentReady(t, c, eppKey(model), *step.eppReady)
		}
		result, err := r.Reconcile(ctx, req)
		if err != nil {
			t.Fatalf("step %d (%s): reconcile error: %v", i, step.name, err)
		}
		stored := &llmv1alpha1.LLMModel{}
		if err := c.Get(ctx, req.NamespacedName, stored); err != nil {
			t.Fatal(err)
		}
		if stored.Status.Phase != step.wantPhase {
			t.Errorf("step %d (%s): phase = %s, want %s", i, step.name, stored.Status.Phase, step.wantPhase)
		}
		cond := meta.FindStatusCondition(stored.Status.Conditions, CondInferencePoolReady)
		if cond == nil {
			t.Fatalf("step %d (%s): no %s condition", i, step.name, CondInferencePoolReady)
		}
		if cond.Status != step.wantStatus || cond.Reason != step.wantReason {
			t.Errorf("step %d (%s): %s = %s/%s (%q), want %s/%s", i, step.name, CondInferencePoolReady,
				cond.Status, cond.Reason, cond.Message, step.wantStatus, step.wantReason)
		}
		if step.wantReason == reasonEndpointPickerPending && !strings.Contains(cond.Message, eppKey(model).String()) {
			t.Errorf("step %d (%s): message %q does not name the picker Deployment %s", i, step.name, cond.Message, eppKey(model))
		}
		if result.RequeueAfter != step.wantRequeue {
			t.Errorf("step %d (%s): RequeueAfter = %s, want %s", i, step.name, result.RequeueAfter, step.wantRequeue)
		}
		// The endpoint routes are accepted from the start (the fixture seeds
		// them), so only the picker holds the model back.
		for _, condType := range []string{CondExternalEndpointReady, CondInternalEndpointReady} {
			if ec := meta.FindStatusCondition(stored.Status.Conditions, condType); ec == nil || ec.Status != metav1.ConditionTrue {
				t.Errorf("step %d (%s): %s = %+v, want True", i, step.name, condType, ec)
			}
		}
	}
}

// TestEndpointPickerPendingDoesNotHideFailures checks the order of the phase
// rules in Reconcile: a model whose routes fail to apply, or whose
// SecurityPolicy CRD is missing, reports Degraded while its picker has no
// ready replica, since Degraded says more than Starting.
func TestEndpointPickerPendingDoesNotHideFailures(t *testing.T) {
	tests := []struct {
		name   string
		inject func(r *LLMModelReconciler, c *policyFailureClient)
	}{
		{"route apply failure", func(r *LLMModelReconciler, c *policyFailureClient) {
			r.Client = &routeFailureClient{Client: c, fail: true}
		}},
		{"missing SecurityPolicy CRD", func(_ *LLMModelReconciler, c *policyFailureClient) {
			c.missing = true
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			r, c, model := newPolicyTestReconciler(t)
			req := reconcileRequest(model.Name)
			if _, err := r.Reconcile(ctx, req); err != nil {
				t.Fatal(err)
			}
			setDeploymentReady(t, c, client.ObjectKeyFromObject(model), 1)
			tt.inject(r, c)

			if _, err := r.Reconcile(ctx, req); err != nil {
				t.Fatal(err)
			}
			stored := &llmv1alpha1.LLMModel{}
			if err := c.Get(ctx, req.NamespacedName, stored); err != nil {
				t.Fatal(err)
			}
			if stored.Status.Phase != llmv1alpha1.PhaseDegraded {
				t.Errorf("phase = %s, want %s", stored.Status.Phase, llmv1alpha1.PhaseDegraded)
			}
			if cond := meta.FindStatusCondition(stored.Status.Conditions, CondInferencePoolReady); cond == nil || cond.Reason != reasonEndpointPickerPending {
				t.Errorf("%s = %+v, want reason %s", CondInferencePoolReady, cond, reasonEndpointPickerPending)
			}
		})
	}
}

// deploymentReadErrorClient fails every Get of one Deployment with err.
type deploymentReadErrorClient struct {
	client.Client
	key types.NamespacedName
	err error
}

func (c *deploymentReadErrorClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*appsv1.Deployment); ok && key == c.key {
		return c.err
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

// TestInferencePoolConditionWhenPickerUnreadable covers a picker Deployment
// the client cannot return. Right after the reconciler creates it, the
// manager's cache may not have it yet; that NotFound is expected and stays out
// of the message. Any other error is kept, since it says why the operator
// cannot see the picker.
func TestInferencePoolConditionWhenPickerUnreadable(t *testing.T) {
	ctx := context.Background()
	r, c, model := newPolicyTestReconciler(t)
	pool, err := reconcilers.BuildInferencePoolResources(model, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	pool.EPPDeployment.Namespace = model.Namespace
	key := eppKey(model)
	denied := apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, key.Name, errors.New("denied"))

	tests := []struct {
		name       string
		client     client.Client
		wantErrMsg string
	}{
		{name: "not created yet", client: c},
		{name: "read denied", client: &deploymentReadErrorClient{Client: c, key: key, err: denied}, wantErrMsg: denied.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r.Client = tt.client
			cond := r.inferencePoolCondition(ctx, nil, pool.EPPDeployment)
			if cond.Status != metav1.ConditionUnknown || cond.Reason != reasonEndpointPickerPending {
				t.Fatalf("condition = %s/%s, want %s/%s", cond.Status, cond.Reason, metav1.ConditionUnknown, reasonEndpointPickerPending)
			}
			if !strings.Contains(cond.Message, key.String()) {
				t.Errorf("message %q does not name the picker Deployment %s", cond.Message, key)
			}
			if tt.wantErrMsg == "" && strings.Contains(cond.Message, "not found") {
				t.Errorf("message %q carries the NotFound error", cond.Message)
			}
			if tt.wantErrMsg != "" && !strings.Contains(cond.Message, tt.wantErrMsg) {
				t.Errorf("message %q does not carry the read error %q", cond.Message, tt.wantErrMsg)
			}
		})
	}
}
