//go:build integration

package contract

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/matty-v/kyber/internal/testutil"
	"github.com/matty-v/kyber/pkg/api"
	"github.com/matty-v/kyber/pkg/limitstore"
	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

// TestContract_UsageLimits validates GET /api/v1/usage/limits (MAT-237)
// against openapi.yaml, with every optional field both present and absent.
func TestContract_UsageLimits(t *testing.T) {
	now := time.Now().UTC()
	past, future := now.Add(-time.Hour), now.Add(48*time.Hour)
	seed := func(t *testing.T, store limitstore.Store) {
		t.Helper()
		for agent, reading := range map[string]*subscriptionlimits.Reading{
			"vader": {
				Provider: subscriptionlimits.ProviderAnthropic,
				Account:  subscriptionlimits.Account{Email: "operator@example.com", Plan: "max"},
				Limits: []subscriptionlimits.Limit{
					{Kind: subscriptionlimits.KindSession, PercentUsed: 91.5, ResetsAt: &past, WindowMinutes: 300},
					{Kind: subscriptionlimits.KindWeekly, PercentUsed: 29, ResetsAt: &future, WindowMinutes: 10080},
					{Kind: subscriptionlimits.KindWeekly, Scope: "Fable", PercentUsed: 54, ResetsAt: &future},
				},
				AgentUID: "uid-vader", ObservedAt: now.Add(-time.Minute),
			},
			"rey": {
				Provider: subscriptionlimits.ProviderOpenAI,
				Account:  subscriptionlimits.Account{Email: "operator@example.com"},
				Limits:   []subscriptionlimits.Limit{{Kind: subscriptionlimits.KindOther, Scope: "codex_other", PercentUsed: 0}},
				AgentUID: "uid-rey", ObservedAt: now.Add(-2 * time.Minute),
			},
			"finn": {
				Provider: subscriptionlimits.ProviderOpenAI,
				Account:  subscriptionlimits.Account{Email: "second@example.com", Plan: "plus"},
				Limits:   []subscriptionlimits.Limit{},
				AgentUID: "uid-finn", ObservedAt: now.Add(-3 * time.Minute),
			},
		} {
			if err := store.Put(context.Background(), agent, reading); err != nil {
				t.Fatalf("seeding %s: %v", agent, err)
			}
		}
	}
	vader, rey, finn := sampleAgentObj("vader"), sampleAgentObj("rey"), sampleAgentObj("finn")
	vader.UID, rey.UID, finn.UID = types.UID("uid-vader"), types.UID("uid-rey"), types.UID("uid-finn")
	rey.Spec.Runtime, finn.Spec.Runtime = "codex", "codex"

	for _, tc := range []struct {
		name      string
		seeded    bool
		noStore   bool
		want      int
		wantCount int
	}{
		{name: "subscriptions with session, weekly, scoped and empty limits", seeded: true, want: http.StatusOK, wantCount: 3},
		{name: "no readings", want: http.StatusOK},
		{name: "store not configured", noStore: true, want: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := &api.Server{SecurityAudit: testutil.NewSecurityAudit(),
				K8sClient: fake.NewClientBuilder().WithScheme(newContractScheme(t)).WithObjects(vader, rey, finn).Build(),
				APIKey:    contractAPIKey,
				Namespace: contractNS,
			}
			if !tc.noStore {
				store := limitstore.NewMemoryStore()
				if tc.seeded {
					seed(t, store)
				}
				srv.LimitStore = store
			}
			rr := validateContract(t, srv.BuildHandler(), authedReq(t, http.MethodGet, "/api/v1/usage/limits", nil))
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			if tc.want == http.StatusOK && strings.Count(rr.Body.String(), `"sourceAgent"`) != tc.wantCount {
				t.Fatalf("want %d subscriptions: %s", tc.wantCount, rr.Body.String())
			}
		})
	}

	t.Run("no key", func(t *testing.T) {
		srv := &api.Server{SecurityAudit: testutil.NewSecurityAudit(),
			K8sClient: fake.NewClientBuilder().WithScheme(newContractScheme(t)).Build(),
			APIKey:    contractAPIKey, Namespace: contractNS, LimitStore: limitstore.NewMemoryStore()}
		req := authedReq(t, http.MethodGet, "/api/v1/usage/limits", nil)
		req.Header.Del("Authorization")
		rr := validateContractResponseOnly(t, srv.BuildHandler(), req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
		}
	})
}
