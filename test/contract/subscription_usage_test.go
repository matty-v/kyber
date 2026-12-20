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
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/limitstore"
	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

// TestContract_AgentSubscriptionUsage validates the subscription usage
// consent setting (MAT-237) against openapi.yaml on the create, update and
// read routes, with the field both present and absent.
func TestContract_AgentSubscriptionUsage(t *testing.T) {
	create := func(extra map[string]interface{}) map[string]interface{} {
		body := map[string]interface{}{
			"name": "new-agent", "machine": "worker-1", "runtime": "claude-code", "model": "claude-sonnet-4",
			"resources": map[string]interface{}{"cpu": "1", "memory": "2Gi", "disk": "50Gi"},
			"secrets":   map[string]interface{}{"authType": "oauth"},
		}
		for k, v := range extra {
			body[k] = v
		}
		return body
	}
	off := false
	optedOut := sampleAgentObj("dave")
	optedOut.Spec.SubscriptionUsage = &kyberv1.AgentSubscriptionUsage{Enabled: &off}

	for _, tc := range []struct {
		name        string
		seed        *kyberv1.Agent
		method      string
		path        string
		body        map[string]interface{}
		want        int
		wantEnabled string
	}{
		{name: "create without the field defaults to on", method: http.MethodPost, path: "/api/v1/agents",
			body: create(nil), want: http.StatusCreated, wantEnabled: "true"},
		{name: "create opted out", method: http.MethodPost, path: "/api/v1/agents",
			body: create(map[string]interface{}{"subscriptionUsage": map[string]interface{}{"enabled": false}}),
			want: http.StatusCreated, wantEnabled: "false"},
		{name: "read an agent that predates the setting", seed: sampleAgentObj("dave"), method: http.MethodGet,
			path: "/api/v1/agents/dave", want: http.StatusOK, wantEnabled: "true"},
		{name: "read an opted-out agent", seed: optedOut, method: http.MethodGet,
			path: "/api/v1/agents/dave", want: http.StatusOK, wantEnabled: "false"},
		{name: "update turns it off", seed: sampleAgentObj("dave"), method: http.MethodPatch, path: "/api/v1/agents/dave",
			body: map[string]interface{}{"subscriptionUsage": map[string]interface{}{"enabled": false}},
			want: http.StatusOK, wantEnabled: "false"},
		{name: "update turns it on again", seed: optedOut, method: http.MethodPatch, path: "/api/v1/agents/dave",
			body: map[string]interface{}{"subscriptionUsage": map[string]interface{}{"enabled": true}},
			want: http.StatusOK, wantEnabled: "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var h http.Handler
			if tc.seed != nil {
				h = newContractServer(t, sampleMachineObj("worker-1"), tc.seed.DeepCopy())
			} else {
				h = newContractServer(t, sampleMachineObj("worker-1"))
			}
			rr := validateContract(t, h, authedReq(t, tc.method, tc.path, tc.body))
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			if want := `"subscriptionUsage":{"enabled":` + tc.wantEnabled + `}`; !strings.Contains(rr.Body.String(), want) {
				t.Fatalf("response lacks %s: %s", want, rr.Body.String())
			}
		})
	}
}

// TestContract_UsageLimitsOmitsOptedOutAgent: an opted-out agent's reading is
// not served by GET /api/v1/usage/limits.
func TestContract_UsageLimitsOmitsOptedOutAgent(t *testing.T) {
	off := false
	vader, rey := sampleAgentObj("vader"), sampleAgentObj("rey")
	vader.UID, rey.UID = types.UID("uid-vader"), types.UID("uid-rey")
	rey.Spec.SubscriptionUsage = &kyberv1.AgentSubscriptionUsage{Enabled: &off}
	store := limitstore.NewMemoryStore()
	for agent, email := range map[string]string{"vader": "operator@example.com", "rey": "second@example.com"} {
		if err := store.Put(context.Background(), agent, &subscriptionlimits.Reading{
			Provider: subscriptionlimits.ProviderAnthropic,
			Account:  subscriptionlimits.Account{Email: email},
			Limits:   []subscriptionlimits.Limit{{Kind: subscriptionlimits.KindWeekly, PercentUsed: 29}},
			AgentUID: "uid-" + agent, ObservedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("seeding %s: %v", agent, err)
		}
	}
	srv := &api.Server{SecurityAudit: testutil.NewSecurityAudit(),
		K8sClient: fake.NewClientBuilder().WithScheme(newContractScheme(t)).WithObjects(vader, rey).Build(),
		APIKey:    contractAPIKey, Namespace: contractNS, LimitStore: store}
	rr := validateContract(t, srv.BuildHandler(), authedReq(t, http.MethodGet, "/api/v1/usage/limits", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	if body := rr.Body.String(); !strings.Contains(body, "operator@example.com") || strings.Contains(body, "second@example.com") || strings.Contains(body, `"rey"`) {
		t.Fatalf("opted-out agent must be absent: %s", body)
	}
}
