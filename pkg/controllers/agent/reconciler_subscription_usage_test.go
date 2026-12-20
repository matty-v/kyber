package agent

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/limitstore"
	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

// TestReconciler_SubscriptionUsageOptOut covers the consent setting (MAT-237)
// through Reconcile: an agent with the setting absent keeps its reading; once
// the operator turns it off the next reconcile deletes the reading (and only
// that agent's) without flagging the agent for restart, and a store outage brings the next reconcile forward instead of failing the
// agent's lifecycle.
func TestReconciler_SubscriptionUsageOptOut(t *testing.T) {
	ctx := context.Background()
	k8sClient, teardown := setupEnvtest(t)
	defer teardown()

	r := newReconciler(k8sClient, buildTestScheme())
	store := limitstore.NewMemoryStore()
	r.LimitStore = store

	const ns = "test-usage-consent"
	if err := k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
		t.Fatalf("creating namespace: %v", err)
	}
	seed := func(name string) {
		t.Helper()
		if err := store.Put(ctx, name, &subscriptionlimits.Reading{
			Provider: subscriptionlimits.ProviderAnthropic,
			Account:  subscriptionlimits.Account{Email: name + "@example.com"},
		}); err != nil {
			t.Fatalf("seeding %s: %v", name, err)
		}
	}
	stored := func(name string) bool {
		t.Helper()
		reading, err := store.Get(ctx, name)
		if err != nil {
			t.Fatalf("reading %s: %v", name, err)
		}
		return reading != nil
	}
	seed("dave")
	seed("han")

	if err := k8sClient.Create(ctx, newTestAgent("dave", ns)); err != nil {
		t.Fatalf("creating agent: %v", err)
	}
	key := types.NamespacedName{Name: "dave", Namespace: ns}
	req := ctrl.Request{NamespacedName: key}

	// Setting absent: on. Reconciling never touches the reading.
	reconcileN(t, r, req, 2)
	if !stored("dave") {
		t.Fatal("an agent with the setting absent lost its reading")
	}
	if getAgent(t, k8sClient, key).PodRestartRequired() {
		t.Fatal("agent is dirty before the setting changed")
	}

	// The operator opts out (here by editing the resource directly, the path
	// the API route does not cover).
	off := false
	agent := getAgent(t, k8sClient, key)
	agent.Spec.SubscriptionUsage = &kyberv1.AgentSubscriptionUsage{Enabled: &off}
	if err := k8sClient.Update(ctx, agent); err != nil {
		t.Fatalf("opting out: %v", err)
	}
	reconcileN(t, r, req, 1)
	if stored("dave") {
		t.Fatal("opted-out agent's reading was not deleted")
	}
	if !stored("han") {
		t.Fatal("another agent's reading was deleted")
	}
	// The collector asks the control plane before each cycle, so the toggle
	// needs no new pod and must not flag the agent.
	if getAgent(t, k8sClient, key).PodRestartRequired() {
		t.Error("turning the setting off flagged the agent for restart")
	}

	// A reading that slipped in after the opt-out goes on the next reconcile.
	seed("dave")
	reconcileN(t, r, req, 1)
	if stored("dave") {
		t.Fatal("a reading stored after the opt-out survived a reconcile")
	}

	// Store outage: the reconcile still succeeds and comes back soon.
	seed("dave")
	r.LimitStore = failingLimitStore{store}
	result, err := r.Reconcile(ctx, req)
	if err != nil {
		t.Fatalf("a failed delete must not fail the reconcile: %v", err)
	}
	if result.RequeueAfter <= 0 || result.RequeueAfter > subscriptionUsageDropRetry {
		t.Fatalf("RequeueAfter = %v, want within %v", result.RequeueAfter, subscriptionUsageDropRetry)
	}
	r.LimitStore = store
	reconcileN(t, r, req, 1)
	if stored("dave") {
		t.Fatal("the retry did not delete the reading")
	}

	// Turned on again: readings are kept.
	on := true
	agent = getAgent(t, k8sClient, key)
	agent.Spec.SubscriptionUsage = &kyberv1.AgentSubscriptionUsage{Enabled: &on}
	if err := k8sClient.Update(ctx, agent); err != nil {
		t.Fatalf("opting in: %v", err)
	}
	seed("dave")
	reconcileN(t, r, req, 1)
	if !stored("dave") {
		t.Fatal("an opted-in agent lost its reading")
	}
}
