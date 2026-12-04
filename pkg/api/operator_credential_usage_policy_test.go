package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/operatorcredentials"
	"github.com/matty-v/kyber/pkg/usagestore"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestManagedUsagePolicyRequiresExactAgentTargets(t *testing.T) {
	snapshot, actor := mutationFixture(t)
	for _, action := range []string{"create", "update"} {
		for _, tc := range []struct {
			name      string
			scopes    []string
			agents    []string
			machines  []string
			wantValid bool
		}{
			{name: "empty"},
			{name: "wildcard", agents: []string{"kyber-system/*"}},
			{name: "unqualified", agents: []string{"alpha"}},
			{name: "wrong namespace", agents: []string{"another-namespace/alpha"}},
			{name: "usage only", agents: []string{"kyber-system/alpha"}, wantValid: true},
			{name: "with fleet metrics", scopes: []string{string(ScopeMetricsRead)}, agents: []string{"kyber-system/alpha"}, wantValid: true},
			{name: "with machine access but no agent", scopes: []string{string(ScopeMachineLogsRead)}, machines: []string{"kyber-system/host"}},
			{name: "with agent and machine access", scopes: []string{string(ScopeMachineLogsRead)}, agents: []string{"kyber-system/alpha"}, machines: []string{"kyber-system/host"}, wantValid: true},
		} {
			t.Run(action+"/"+tc.name, func(t *testing.T) {
				request := credentialMutationRequest{
					OperationID: uuid.NewString(), Action: action,
					Policy: &credentialMutationPolicy{
						Name: "Usage reader", Role: operatorcredentials.RoleRestricted,
						Scopes:         append([]string{string(ScopeUsageRead)}, tc.scopes...),
						AgentResources: tc.agents, MachineResources: tc.machines,
					},
				}
				key := mutationFixtureKey()
				if action == "create" {
					request.Key = key
				} else {
					request.CredentialID = "https://issuer.invalid/credential/client"
					key = "client-key-fixture"
				}
				next, _, err := prepareManagedCredentialMutation(snapshot, actor, request, time.Now())
				if !tc.wantValid {
					if !errors.Is(err, errCredentialMutationInvalid) {
						t.Fatalf("want invalid policy, got %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				registry, err := compileRegistryCredentials(next, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				caller, err := registry.authenticate(registryBearer(key))
				if err != nil {
					t.Fatal(err)
				}
				if !caller.AgentResources.Has("kyber-system/alpha") || caller.AgentResources.Has("kyber-system/beta") {
					t.Fatal("usage reader did not receive the exact Agent grant")
				}
			})
		}
	}
}

func TestUsageOnlyCredentialsSelectCurrentAgentUID(t *testing.T) {
	const key = "usage-reader-fixture"
	configured := ScopedCaller{
		Name: "Usage reader", Key: key, PrincipalID: "usage-reader", TenantID: "usage-tenant",
		CredentialID: "usage-reader", CredentialGeneration: 1, Scopes: []string{string(ScopeUsageRead)},
		AgentResources: []string{"kyber-system/alpha"},
	}
	snapshot, actor := mutationFixture(t)
	now := time.Now()
	request := credentialMutationRequest{
		OperationID: uuid.NewString(), Action: "create", Key: mutationFixtureKey(),
		Policy: &credentialMutationPolicy{
			Name: "Usage reader", Role: operatorcredentials.RoleRestricted,
			Scopes: configured.Scopes, AgentResources: configured.AgentResources,
		},
	}
	next, _, err := prepareManagedCredentialMutation(snapshot, actor, request, now)
	if err != nil {
		t.Fatal(err)
	}

	imported, err := NewAPIKeyAuthenticator("admin-fixture", configured).
		prepareCredentialAdoption(t.Context(), "kyber-system", adoptionFixtureOperation())
	if err != nil {
		t.Fatal(err)
	}

	scheme := runtime.NewScheme()
	if err := kyberv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	agents := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&kyberv1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "kyber-system", Name: "alpha", UID: "current-alpha"}},
		&kyberv1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "kyber-system", Name: "beta", UID: "current-beta"}},
	).Build()

	for _, tc := range []struct {
		name      string
		bearer    string
		authority OperatorCredentialAuthority
	}{
		{name: "configuration", bearer: key},
		{name: "imported configuration", bearer: key, authority: &memoryOperatorAuthority{document: imported.document}},
		{name: "managed registry", bearer: request.Key, authority: &memoryOperatorAuthority{document: next}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &Server{Namespace: "kyber-system", APIKey: "admin-fixture", Callers: []ScopedCaller{configured},
				OperatorCredentialAuthority: tc.authority, K8sClient: agents, UsageStore: &usagestore.PostgresStore{}}
			server.BuildHandler() // Initialize the production request authenticator.
			for _, kind := range []string{"events", "aggregates"} {
				params := "?start=2026-10-10T00:00:00Z&end=2026-10-11T00:00:00Z"
				if kind == "aggregates" {
					params = "?start=2026-10-10&end=2026-10-11&bucket=day"
				}
				for _, agent := range []string{"", "&agent=alpha", "&agent=beta"} {
					req := httptest.NewRequest(http.MethodGet, "/api/v1/usage/"+kind+params+agent, nil)
					req.Header.Set("Authorization", "Bearer "+tc.bearer)
					w := httptest.NewRecorder()
					handler := authMiddleware(server.auth, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						query, ok := server.parseUsageQuery(w, r, kind)
						if ok && !reflect.DeepEqual(query.Filter.AgentUIDs, []string{"current-alpha"}) {
							t.Errorf("%s%s selected Agent UIDs %v", kind, agent, query.Filter.AgentUIDs)
						}
					}))
					handler.ServeHTTP(w, req)
					want := http.StatusOK
					if agent == "&agent=beta" {
						want = http.StatusNotFound
					}
					if w.Code != want {
						t.Fatalf("%s%s returned %d, want %d: %s", kind, agent, w.Code, want, w.Body.String())
					}
				}
			}
		})
	}
}
