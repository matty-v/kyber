//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/matty-v/kyber/pkg/api"
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/usagestore"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestUsageOnlyKeyReadsSelectedAgentAcrossPages(t *testing.T) {
	const key = "scoped-usage-fixture"
	store, err := usagestore.NewPostgresStore(sharedDB)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -2)
	alpha, priorAlpha, beta := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, entry := range []struct {
		name, uid string
		count     int
	}{
		{"alpha", alpha, 2},
		{"alpha", priorAlpha, 1},
		{"beta", beta, 1},
	} {
		t.Cleanup(func() {
			if err := store.DeleteAgent(context.Background(), entry.uid); err != nil {
				t.Error(err)
			}
		})
		route, err := store.ResolveRoute(ctx, entry.uid, usagestore.RouteRevision{Runtime: "hermes", Kind: "native"})
		if err != nil {
			t.Fatal(err)
		}
		for i := range entry.count {
			output := int64(i + 1)
			_, inserted, err := store.Ingest(ctx, usagestore.Event{
				AgentUID: entry.uid, Agent: entry.name, ObservedAt: day.AddDate(0, 0, i).Add(time.Hour),
				Runtime: "hermes", SourceFormat: "hermes-jsonl", SourceVersion: "1",
				SourceIdentity: fmt.Sprintf("call-%d", i), Coverage: "observed", ConfiguredRoute: "native",
				RouteID: route, Model: "fixture-model", ModelEvidence: "observed", Output: &output,
			})
			if err != nil || !inserted {
				t.Fatalf("inserting usage fixture: inserted=%v, err=%v", inserted, err)
			}
		}
	}

	agents := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(
		&kyberv1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "alpha", UID: types.UID(alpha)}},
		&kyberv1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "beta", UID: types.UID(beta)}},
	).Build()
	handler := (&api.Server{
		Namespace: testNamespace, K8sClient: agents, APIKey: testAPIKey, UsageStore: store,
		Callers: []api.ScopedCaller{{
			Name: "Usage reader", Key: key, PrincipalID: "principal_usage_reader", TenantID: "tenant_usage",
			CredentialID: "credential_usage_reader", CredentialGeneration: 1,
			AgentResources: []string{testNamespace + "/alpha"}, Scopes: []string{string(api.ScopeUsageRead)},
		}},
	}).BuildHandler()
	get := func(path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+key)
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, request)
		if result.Code != status {
			t.Fatalf("%s returned %d, want %d: %s", path, result.Code, status, result.Body.String())
		}
		return result
	}

	end := day.AddDate(0, 0, 2)
	for _, endpoint := range []struct {
		kind, params string
	}{
		{"events", fmt.Sprintf("start=%s&end=%s", day.Format(time.RFC3339), end.Format(time.RFC3339))},
		{"aggregates", fmt.Sprintf("start=%s&end=%s&bucket=day", day.Format(time.DateOnly), end.Format(time.DateOnly))},
	} {
		t.Run(endpoint.kind, func(t *testing.T) {
			base := "/api/v1/usage/" + endpoint.kind + "?" + endpoint.params + "&limit=1&model=fixture-model"
			get(base+"&agent=beta", http.StatusNotFound)
			for _, agentFilter := range []string{"", "&agent=alpha"} {
				cursor := ""
				for i := range 2 {
					var page struct {
						Events     []usagestore.Event          `json:"events"`
						Rows       []usagestore.DailyAggregate `json:"rows"`
						NextCursor string                      `json:"nextCursor"`
					}
					response := get(base+agentFilter+cursor, http.StatusOK)
					if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
						t.Fatal(err)
					}
					switch endpoint.kind {
					case "events":
						if len(page.Events) != 1 || page.Events[0].AgentUID != alpha {
							t.Fatalf("unexpected events page: %s", response.Body)
						}
					case "aggregates":
						if len(page.Rows) != 1 || page.Rows[0].AgentUID != alpha || page.Rows[0].EventCount != 1 {
							t.Fatalf("unexpected aggregates page: %s", response.Body)
						}
					}
					if (i == 0) != (page.NextCursor != "") {
						t.Fatalf("unexpected pagination on page %d: %s", i+1, response.Body)
					}
					cursor = "&cursor=" + page.NextCursor
				}
			}
		})
	}
}
