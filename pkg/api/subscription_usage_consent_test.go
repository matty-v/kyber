package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/matty-v/kyber/internal/testutil"
	"github.com/matty-v/kyber/pkg/api"
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/briefstore"
	"github.com/matty-v/kyber/pkg/limitstore"
	"github.com/matty-v/kyber/pkg/podtoken"
	"github.com/matty-v/kyber/pkg/runtimes"
	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

// subscriptionUsage is the spec form of the consent setting; nil leaves it
// absent, which is what every agent that predates the setting has.
func subscriptionUsage(enabled *bool) *kyberv1.AgentSubscriptionUsage {
	if enabled == nil {
		return nil
	}
	return &kyberv1.AgentSubscriptionUsage{Enabled: enabled}
}

func seedReading(t *testing.T, store limitstore.Store, agent, uid string) {
	t.Helper()
	if err := store.Put(context.Background(), agent, &subscriptionlimits.Reading{
		Provider: subscriptionlimits.ProviderAnthropic,
		Account:  subscriptionlimits.Account{Email: "matt@example.com"},
		Limits:   []subscriptionlimits.Limit{{Kind: subscriptionlimits.KindWeekly, PercentUsed: 10}},
		AgentUID: uid, ObservedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seeding %s: %v", agent, err)
	}
}

// Ingest is on unless the operator turned it off; off refuses with 403 and
// removes whatever was stored before the opt-out.
func TestInternalSubscriptionLimitsHonorsTheConsentSetting(t *testing.T) {
	tests := []struct {
		name       string
		setting    *kyberv1.AgentSubscriptionUsage
		wantStatus int
		wantStored bool
	}{
		{"absent setting is on", nil, http.StatusNoContent, true},
		{"setting without enabled is on", &kyberv1.AgentSubscriptionUsage{}, http.StatusNoContent, true},
		{"explicit on", subscriptionUsage(boolPtr(true)), http.StatusNoContent, true},
		{"off refuses and deletes the stored reading", subscriptionUsage(boolPtr(false)), http.StatusForbidden, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := limitstore.NewMemoryStore()
			seedReading(t, store, "alice", "uid-alice")
			agent := limitsAgent("alice", "claude-code", "uid-alice")
			agent.Spec.SubscriptionUsage = tc.setting
			ts := newLimitsInternalServer(t, store, agent)
			if got := postLimits(t, ts, http.MethodPost, "alice", "alice", validLimitsReport); got != tc.wantStatus {
				t.Fatalf("status = %d, want %d", got, tc.wantStatus)
			}
			if got := storedLimits(t, store, "alice"); (got != nil) != tc.wantStored {
				t.Errorf("stored reading = %+v, want stored=%v", got, tc.wantStored)
			}
		})
	}
}

// optOutDuringPut turns the agent's setting off while a reading is being
// written, the window between the handler's consent check and its write.
type optOutDuringPut struct {
	limitstore.Store
	client client.Client
	t      *testing.T
}

func (s optOutDuringPut) Put(ctx context.Context, agent string, reading *subscriptionlimits.Reading) error {
	s.t.Helper()
	current := &kyberv1.Agent{}
	if err := s.client.Get(ctx, types.NamespacedName{Namespace: "kyber-system", Name: agent}, current); err != nil {
		s.t.Fatalf("reading agent: %v", err)
	}
	current.Spec.SubscriptionUsage = subscriptionUsage(boolPtr(false))
	if err := s.client.Update(ctx, current); err != nil {
		s.t.Fatalf("opting out: %v", err)
	}
	return s.Store.Put(ctx, agent, reading)
}

func TestInternalSubscriptionLimitsTakesBackAReadingThatRacedAnOptOut(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(mustNewScheme(t)).WithObjects(limitsAgent("alice", "claude-code", "uid-alice")).Build()
	store := limitstore.NewMemoryStore()
	ts := httptest.NewServer(api.NewInternalServer(briefstore.NewMemoryStore(),
		api.WithKubeClient(c, "kyber-system"),
		api.WithInternalAuth(api.NewHMACInternalAuthenticator(limitsInternalKey()), false),
		api.WithLimitStore(optOutDuringPut{Store: store, client: c, t: t}),
	).Handler())
	t.Cleanup(ts.Close)
	if got := postLimits(t, ts, http.MethodPost, "alice", "alice", validLimitsReport); got != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", got)
	}
	if got := storedLimits(t, store, "alice"); got != nil {
		t.Errorf("reading survived the opt-out: %+v", got)
	}
}

// The read API never shows an opted-out agent, even while a reading is still
// in the store, and stops naming it on a subscription it shared.
func TestUsageLimitsOmitsOptedOutAgents(t *testing.T) {
	now := time.Now().UTC()
	tests := []struct {
		name       string
		bobSetting *kyberv1.AgentSubscriptionUsage
		wantAgents []string
	}{
		{"absent setting is listed", nil, []string{"alice", "bob"}},
		{"explicit on is listed", subscriptionUsage(boolPtr(true)), []string{"alice", "bob"}},
		{"off is omitted", subscriptionUsage(boolPtr(false)), []string{"alice"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := limitstore.NewMemoryStore()
			seedLimits(t, store, now,
				seededReading{agent: "alice", provider: subscriptionlimits.ProviderAnthropic, email: "matt@example.com", percent: 20, age: time.Hour, uid: "uid-alice"},
				seededReading{agent: "bob", provider: subscriptionlimits.ProviderAnthropic, email: "matt@example.com", percent: 30, age: time.Minute, uid: "uid-bob"},
			)
			bob := limitsAgent("bob", "claude-code", "uid-bob")
			bob.Spec.SubscriptionUsage = tc.bobSetting
			h := newLimitsServer(t, store, nil, limitsAgent("alice", "claude-code", "uid-alice"), bob)
			rr, body := getLimits(t, h, http.MethodGet, testAPIKey)
			if rr.Code != http.StatusOK || len(body.Subscriptions) != 1 {
				t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
			}
			got := body.Subscriptions[0]
			if len(got.Agents) != len(tc.wantAgents) {
				t.Fatalf("agents = %v, want %v", got.Agents, tc.wantAgents)
			}
			for i, name := range tc.wantAgents {
				if got.Agents[i] != name {
					t.Fatalf("agents = %v, want %v", got.Agents, tc.wantAgents)
				}
			}
			if wantSource := tc.wantAgents[len(tc.wantAgents)-1]; got.SourceAgent != wantSource {
				t.Errorf("sourceAgent = %q, want %q", got.SourceAgent, wantSource)
			}
		})
	}

	t.Run("a subscription reached only through an opted-out agent is absent", func(t *testing.T) {
		store := limitstore.NewMemoryStore()
		seedLimits(t, store, now, seededReading{agent: "bob", provider: subscriptionlimits.ProviderOpenAI, email: "matt@example.com", percent: 30, uid: "uid-bob"})
		bob := limitsAgent("bob", "codex", "uid-bob")
		bob.Spec.SubscriptionUsage = subscriptionUsage(boolPtr(false))
		rr, body := getLimits(t, newLimitsServer(t, store, nil, bob), http.MethodGet, testAPIKey)
		if rr.Code != http.StatusOK || len(body.Subscriptions) != 0 {
			t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
		}
	})
}

// consentServer is the public API over one agent and a limit store.
func consentServer(t *testing.T, store limitstore.Store, agents ...*kyberv1.Agent) (http.Handler, client.Client) {
	t.Helper()
	builder := fake.NewClientBuilder().WithScheme(mustNewScheme(t)).WithObjects(defaultMachine())
	for _, agent := range agents {
		builder = builder.WithObjects(agent)
	}
	c := builder.Build()
	s := &api.Server{SecurityAudit: testutil.NewSecurityAudit(),
		K8sClient: c, APIKey: testAPIKey, Namespace: "kyber-system",
		ValidRuntimes: map[string]bool{"claude-code": true},
	}
	if store != nil {
		s.LimitStore = store
	}
	return s.BuildHandler(), c
}

type agentConsentBody struct {
	SubscriptionUsage *struct {
		Enabled *bool `json:"enabled"`
	} `json:"subscriptionUsage"`
}

func decodeConsent(t *testing.T, rr *httptest.ResponseRecorder) bool {
	t.Helper()
	var body agentConsentBody
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decoding %s: %v", rr.Body.String(), err)
	}
	if body.SubscriptionUsage == nil || body.SubscriptionUsage.Enabled == nil {
		t.Fatalf("response has no subscriptionUsage.enabled: %s", rr.Body.String())
	}
	return *body.SubscriptionUsage.Enabled
}

func storedConsent(t *testing.T, c client.Client, name string) *kyberv1.Agent {
	t.Helper()
	agent := &kyberv1.Agent{}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "kyber-system", Name: name}, agent); err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	return agent
}

// PATCH carries the setting; turning it off deletes the stored reading at
// once, and an agent that predates the setting reads as on.
func TestAgents_PatchSubscriptionUsage(t *testing.T) {
	tests := []struct {
		name        string
		initial     *kyberv1.AgentSubscriptionUsage
		patch       map[string]interface{}
		wantEnabled bool
		wantStored  bool
	}{
		{"turning it off deletes the reading", nil,
			map[string]interface{}{"subscriptionUsage": map[string]interface{}{"enabled": false}}, false, false},
		{"turning it on again keeps nothing from deleting", subscriptionUsage(boolPtr(false)),
			map[string]interface{}{"subscriptionUsage": map[string]interface{}{"enabled": true}}, true, true},
		{"an unrelated edit leaves an absent setting on", nil,
			map[string]interface{}{"sessionResume": true}, true, true},
		{"an unrelated edit leaves it off", subscriptionUsage(boolPtr(false)),
			map[string]interface{}{"sessionResume": true}, false, false},
		{"an object without enabled changes nothing", subscriptionUsage(boolPtr(false)),
			map[string]interface{}{"subscriptionUsage": map[string]interface{}{}}, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := limitstore.NewMemoryStore()
			seedReading(t, store, "dave", "uid-dave")
			agent := sampleAgentCRD("dave")
			agent.Spec.SubscriptionUsage = tc.initial
			h, c := consentServer(t, store, agent)

			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, authedRequest(t, http.MethodPatch, "/api/v1/agents/dave", tc.patch))
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
			}
			if got := decodeConsent(t, rr); got != tc.wantEnabled {
				t.Errorf("response enabled = %v, want %v", got, tc.wantEnabled)
			}
			if got := storedConsent(t, c, "dave").SubscriptionUsageEnabled(); got != tc.wantEnabled {
				t.Errorf("spec enabled = %v, want %v", got, tc.wantEnabled)
			}
			if got := storedLimits(t, store, "dave"); (got != nil) != tc.wantStored {
				t.Errorf("stored reading = %+v, want stored=%v", got, tc.wantStored)
			}
		})
	}

	t.Run("works without a limit store", func(t *testing.T) {
		h, c := consentServer(t, nil, sampleAgentCRD("dave"))
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, authedRequest(t, http.MethodPatch, "/api/v1/agents/dave",
			map[string]interface{}{"subscriptionUsage": map[string]interface{}{"enabled": false}}))
		if rr.Code != http.StatusOK || storedConsent(t, c, "dave").SubscriptionUsageEnabled() {
			t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
		}
	})
}

// Create carries the setting, defaulting to on with nothing written to spec.
func TestAgents_CreateSubscriptionUsage(t *testing.T) {
	tests := []struct {
		name        string
		setting     interface{} // nil omits the field
		wantEnabled bool
		wantSpecNil bool
	}{
		{"omitted is on and leaves spec empty", nil, true, true},
		{"explicit on", map[string]interface{}{"enabled": true}, true, false},
		{"off", map[string]interface{}{"enabled": false}, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, c := consentServer(t, limitstore.NewMemoryStore())
			body := map[string]interface{}{
				"name": "dave", "machine": "worker-1", "runtime": "claude-code",
				"resources": map[string]interface{}{"cpu": "1", "memory": "2Gi", "disk": "50Gi"},
				"secrets":   map[string]interface{}{"authType": "api-key", "anthropicApiKey": "sk-ant-test"},
			}
			if tc.setting != nil {
				body["subscriptionUsage"] = tc.setting
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, authedRequest(t, http.MethodPost, "/api/v1/agents", body))
			if rr.Code != http.StatusCreated {
				t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
			}
			if got := decodeConsent(t, rr); got != tc.wantEnabled {
				t.Errorf("response enabled = %v, want %v", got, tc.wantEnabled)
			}
			agent := storedConsent(t, c, "dave")
			if agent.SubscriptionUsageEnabled() != tc.wantEnabled || (agent.Spec.SubscriptionUsage == nil) != tc.wantSpecNil {
				t.Errorf("spec.subscriptionUsage = %+v, want enabled=%v nil=%v", agent.Spec.SubscriptionUsage, tc.wantEnabled, tc.wantSpecNil)
			}
		})
	}
}

// getLimitsEnabled asks the collector's consent check,
// GET /internal/agents/{agent}/subscription-limits, with tokenFor's pod token.
func getLimitsEnabled(t *testing.T, ts *httptest.Server, agent, tokenFor string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/internal/agents/"+agent+"/subscription-limits", nil)
	if err != nil {
		t.Fatal(err)
	}
	if tokenFor != "" {
		req.Header.Set("Authorization", "Bearer "+podtoken.Sign(tokenFor, limitsInternalKey()))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

// The collector asks before each cycle; the answer follows the setting, so a
// toggle reaches it without a pod restart. The check stores and deletes
// nothing.
func TestInternalSubscriptionLimitsEnabledCheck(t *testing.T) {
	tests := []struct {
		name    string
		setting *kyberv1.AgentSubscriptionUsage
		want    bool
	}{
		{"absent setting is on", nil, true},
		{"setting without enabled is on", &kyberv1.AgentSubscriptionUsage{}, true},
		{"explicit on", subscriptionUsage(boolPtr(true)), true},
		{"off", subscriptionUsage(boolPtr(false)), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := limitstore.NewMemoryStore()
			seedReading(t, store, "alice", "uid-alice")
			agent := limitsAgent("alice", "claude-code", "uid-alice")
			agent.Spec.SubscriptionUsage = tc.setting
			ts := newLimitsInternalServer(t, store, agent)
			status, raw := getLimitsEnabled(t, ts, "alice", "alice")
			if status != http.StatusOK {
				t.Fatalf("status = %d: %s", status, raw)
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(raw), &body); err != nil {
				t.Fatalf("decoding %q: %v", raw, err)
			}
			if got, ok := body["enabled"].(bool); !ok || got != tc.want || len(body) != 1 {
				t.Fatalf("body = %s, want exactly {\"enabled\":%v}", raw, tc.want)
			}
			if storedLimits(t, store, "alice") == nil {
				t.Error("the check deleted the stored reading")
			}
		})
	}

	t.Run("follows a toggle on the next check", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(mustNewScheme(t)).WithObjects(limitsAgent("alice", "codex", "uid-alice")).Build()
		ts := httptest.NewServer(api.NewInternalServer(briefstore.NewMemoryStore(),
			api.WithKubeClient(c, "kyber-system"),
			api.WithInternalAuth(api.NewHMACInternalAuthenticator(limitsInternalKey()), false),
			api.WithLimitStore(limitstore.NewMemoryStore()),
		).Handler())
		t.Cleanup(ts.Close)
		for _, enabled := range []bool{false, true, false} {
			agent := &kyberv1.Agent{}
			if err := c.Get(context.Background(), types.NamespacedName{Namespace: "kyber-system", Name: "alice"}, agent); err != nil {
				t.Fatal(err)
			}
			agent.Spec.SubscriptionUsage = subscriptionUsage(boolPtr(enabled))
			if err := c.Update(context.Background(), agent); err != nil {
				t.Fatal(err)
			}
			want := `{"enabled":true}`
			if !enabled {
				want = `{"enabled":false}`
			}
			if status, raw := getLimitsEnabled(t, ts, "alice", "alice"); status != http.StatusOK || strings.TrimSpace(raw) != want {
				t.Fatalf("after setting %v: status = %d, body = %q, want %s", enabled, status, raw, want)
			}
		}
	})
}

// The check keeps the POST's statuses for an agent that could not report.
func TestInternalSubscriptionLimitsEnabledCheckRequiresACurrentSupportedAgent(t *testing.T) {
	deleting := limitsAgent("alice", "claude-code", "uid-alice")
	now := metav1.Now()
	deleting.DeletionTimestamp = &now
	deleting.Finalizers = []string{"kyber.io/test"}
	tests := []struct {
		name       string
		agent      *kyberv1.Agent // nil: no such Agent
		store      limitstore.Store
		wantStatus int
	}{
		{"agent does not exist", nil, limitstore.NewMemoryStore(), http.StatusNotFound},
		{"agent is being deleted", deleting, limitstore.NewMemoryStore(), http.StatusConflict},
		{"runtime is not registered", limitsAgent("alice", "made-up", "uid-alice"), limitstore.NewMemoryStore(), http.StatusUnprocessableEntity},
		{"store is not configured", limitsAgent("alice", "claude-code", "uid-alice"), nil, http.StatusServiceUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var agents []*kyberv1.Agent
			if tc.agent != nil {
				agents = append(agents, tc.agent)
			}
			status, raw := getLimitsEnabled(t, newLimitsInternalServer(t, tc.store, agents...), "alice", "alice")
			if status != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", status, tc.wantStatus, raw)
			}
			if strings.Contains(raw, `"enabled"`) {
				t.Fatalf("a refused check answered the setting: %s", raw)
			}
		})
	}
}

// Enumerates the registry: the check answers exactly for runtimes that
// declare subscription-limits, so a future runtime is covered.
func TestInternalSubscriptionLimitsEnabledCheckFollowsTheRuntimeDeclaration(t *testing.T) {
	declaring := 0
	for _, rt := range runtimes.All() {
		descriptor, ok := runtimes.Describe(rt.Type())
		if !ok {
			t.Fatalf("runtime %q has no descriptor", rt.Type())
		}
		want := http.StatusUnprocessableEntity
		if descriptor.Supports(runtimes.SubscriptionLimits) {
			want = http.StatusOK
			declaring++
		}
		t.Run(rt.Type(), func(t *testing.T) {
			ts := newLimitsInternalServer(t, limitstore.NewMemoryStore(), limitsAgent("alice", rt.Type(), "uid-alice"))
			if status, raw := getLimitsEnabled(t, ts, "alice", "alice"); status != want {
				t.Fatalf("status = %d, want %d: %s", status, want, raw)
			}
		})
	}
	if declaring == 0 {
		t.Fatal("no registered runtime declares subscription-limits")
	}
}

// A pod can only ask about itself: another pod's setting is not readable.
func TestInternalSubscriptionLimitsEnabledCheckIsSelfOnly(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		tokenFor   string
		wantStatus int
	}{
		{"own token reads own setting", "alice", "alice", http.StatusOK},
		{"another pod's token is refused", "alice", "bob", http.StatusForbidden},
		{"own token on another agent's path is refused", "bob", "alice", http.StatusForbidden},
		{"no token is refused", "alice", "", http.StatusUnauthorized},
		{"node-agent identity is refused", "alice", podtoken.NodeAgentIdentity, http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bob := limitsAgent("bob", "claude-code", "uid-bob")
			bob.Spec.SubscriptionUsage = subscriptionUsage(boolPtr(false))
			ts := newLimitsInternalServer(t, limitstore.NewMemoryStore(), limitsAgent("alice", "claude-code", "uid-alice"), bob)
			status, raw := getLimitsEnabled(t, ts, tc.path, tc.tokenFor)
			if status != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", status, tc.wantStatus, raw)
			}
			if status != http.StatusOK && strings.Contains(raw, `"enabled"`) {
				t.Fatalf("a refused check answered the setting: %s", raw)
			}
		})
	}
}
