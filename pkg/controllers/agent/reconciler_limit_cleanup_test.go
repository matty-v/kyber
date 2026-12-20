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
