package agent

import (
	"context"
	stderrors "errors"
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/limitstore"
	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

type failingLimitStore struct{ limitstore.Store }

func (failingLimitStore) Delete(context.Context, string) error {
	return stderrors.New("redis unavailable")
}

// The delete finalizer removes the agent's subscription-limits reading
// (MAT-237). This exercises cleanupAgentStores directly, with no cluster, so
// it runs wherever the envtest assets are missing; the envtest finalizer test
// in reconciler_orphan_cleanup_test.go covers the same store end to end.
func TestCleanupAgentStoresReapsSubscriptionLimits(t *testing.T) {
	ctx := context.Background()
	seeded := func() limitstore.Store {
		store := limitstore.NewMemoryStore()
		for _, name := range []string{"dave", "han"} {
			if err := store.Put(ctx, name, &subscriptionlimits.Reading{
				Provider: subscriptionlimits.ProviderAnthropic,
				Account:  subscriptionlimits.Account{Email: name + "@example.com"},
			}); err != nil {
				t.Fatalf("seeding %s: %v", name, err)
			}
		}
		return store
	}
	tests := []struct {
		name         string
		wrap         func(limitstore.Store) limitstore.Store // nil: store not configured
		wantFailed   []string
		wantDaveGone bool
	}{
		{"reading is deleted", func(s limitstore.Store) limitstore.Store { return s }, nil, true},
		{"a failed delete is reported by label", func(s limitstore.Store) limitstore.Store { return failingLimitStore{s} }, []string{"subscription-limits"}, false},
		{"an unconfigured store is skipped", nil, nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := seeded()
			r := &AgentReconciler{}
			if tc.wrap != nil {
				r.LimitStore = tc.wrap(store)
			}
			agent := &kyberv1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "dave", Namespace: "kyber-system", UID: "uid-dave"}}
			if failed := r.cleanupAgentStores(ctx, agent); !reflect.DeepEqual(failed, tc.wantFailed) {
				t.Fatalf("failed stores = %v, want %v", failed, tc.wantFailed)
			}
			if dave, _ := store.Get(ctx, "dave"); (dave == nil) != tc.wantDaveGone {
				t.Errorf("dave's reading = %+v, want gone=%v", dave, tc.wantDaveGone)
			}
			if han, _ := store.Get(ctx, "han"); han == nil {
				t.Error("han's reading must survive dave's deletion")
			}
		})
	}
}

// An opted-out agent's stored reading is deleted on reconcile (MAT-237): this
// is what covers a spec edited outside the API and a reading that raced the
// opt-out. An agent with the setting absent or on keeps its reading.
func TestDropSubscriptionUsageIfOptedOut(t *testing.T) {
	ctx := context.Background()
	on, off := true, false
	tests := []struct {
		name     string
		setting  *kyberv1.AgentSubscriptionUsage
		wrap     func(limitstore.Store) limitstore.Store // nil: store not configured
		wantOK   bool
		wantGone bool
	}{
		{"absent setting keeps the reading", nil, func(s limitstore.Store) limitstore.Store { return s }, true, false},
		{"explicit on keeps the reading", &kyberv1.AgentSubscriptionUsage{Enabled: &on}, func(s limitstore.Store) limitstore.Store { return s }, true, false},
		{"off deletes the reading", &kyberv1.AgentSubscriptionUsage{Enabled: &off}, func(s limitstore.Store) limitstore.Store { return s }, true, true},
		{"a failed delete is reported for retry", &kyberv1.AgentSubscriptionUsage{Enabled: &off}, func(s limitstore.Store) limitstore.Store { return failingLimitStore{s} }, false, false},
		{"an on agent never touches a failing store", nil, func(s limitstore.Store) limitstore.Store { return failingLimitStore{s} }, true, false},
		{"an unconfigured store is skipped", &kyberv1.AgentSubscriptionUsage{Enabled: &off}, nil, true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := limitstore.NewMemoryStore()
			for _, name := range []string{"dave", "han"} {
				if err := store.Put(ctx, name, &subscriptionlimits.Reading{
					Provider: subscriptionlimits.ProviderAnthropic,
					Account:  subscriptionlimits.Account{Email: name + "@example.com"},
				}); err != nil {
					t.Fatalf("seeding %s: %v", name, err)
				}
			}
			r := &AgentReconciler{}
			if tc.wrap != nil {
				r.LimitStore = tc.wrap(store)
			}
			agent := &kyberv1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "dave", Namespace: "kyber-system", UID: "uid-dave"}}
			agent.Spec.SubscriptionUsage = tc.setting
			if ok := r.dropSubscriptionUsageIfOptedOut(ctx, agent); ok != tc.wantOK {
				t.Fatalf("dropSubscriptionUsageIfOptedOut = %v, want %v", ok, tc.wantOK)
			}
			if dave, _ := store.Get(ctx, "dave"); (dave == nil) != tc.wantGone {
				t.Errorf("dave's reading = %+v, want gone=%v", dave, tc.wantGone)
			}
			if han, _ := store.Get(ctx, "han"); han == nil {
				t.Error("han's reading must survive")
			}
		})
	}
}
