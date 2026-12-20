package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/matty-v/kyber/pkg/api"
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/limitstore"
	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

// limitsBody mirrors the documented response of GET /api/v1/usage/limits.
type limitsBody struct {
	Subscriptions []struct {
		Provider string `json:"provider"`
		Account  struct {
			Email string `json:"email"`
			Plan  string `json:"plan"`
		} `json:"account"`
		Limits []struct {
			Kind          string     `json:"kind"`
			Scope         string     `json:"scope"`
			PercentUsed   float64    `json:"percentUsed"`
			ResetsAt      *time.Time `json:"resetsAt"`
			WindowMinutes int        `json:"windowMinutes"`
			Stale         *bool      `json:"stale"`
		} `json:"limits"`
		ObservedAt  time.Time `json:"observedAt"`
		SourceAgent string    `json:"sourceAgent"`
		Agents      []string  `json:"agents"`
	} `json:"subscriptions"`
}

// seededReading is one stored reading: agent, provider, account, weekly
// percent, age, and the UID it was accepted for.
type seededReading struct {
	agent    string
	provider subscriptionlimits.Provider
	email    string
	plan     string
	percent  float64
	age      time.Duration
	uid      string
}

func newLimitsServer(t *testing.T, store limitstore.Store, callers []api.ScopedCaller, agents ...*kyberv1.Agent) http.Handler {
	t.Helper()
	builder := fake.NewClientBuilder().WithScheme(mustNewScheme(t))
	for _, agent := range agents {
		builder = builder.WithObjects(agent)
	}
	server := &api.Server{K8sClient: builder.Build(), APIKey: testAPIKey, Namespace: "kyber-system", Callers: callers}
	if store != nil {
		server.LimitStore = store
	}
	return server.BuildHandler()
}

func seedLimits(t *testing.T, store limitstore.Store, now time.Time, readings ...seededReading) {
	t.Helper()
	for _, r := range readings {
		reset := now.Add(72 * time.Hour)
		if err := store.Put(context.Background(), r.agent, &subscriptionlimits.Reading{
			Provider: r.provider, Account: subscriptionlimits.Account{Email: r.email, Plan: r.plan},
			Limits:   []subscriptionlimits.Limit{{Kind: subscriptionlimits.KindWeekly, PercentUsed: r.percent, ResetsAt: &reset, WindowMinutes: 10080}},
			AgentUID: r.uid, ObservedAt: now.Add(-r.age),
		}); err != nil {
			t.Fatalf("seeding %s: %v", r.agent, err)
		}
	}
}

func getLimits(t *testing.T, h http.Handler, method, key string) (*httptest.ResponseRecorder, limitsBody) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/v1/usage/limits", nil)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	var body limitsBody
	if rr.Code == http.StatusOK {
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatalf("decoding %s: %v", rr.Body.String(), err)
		}
	}
	return rr, body
}

func TestUsageLimitsGrouping(t *testing.T) {
	const (
		anthropic = subscriptionlimits.ProviderAnthropic
		openai    = subscriptionlimits.ProviderOpenAI
	)
	type wantSubscription struct {
		provider, email, plan, source string
		percent                       float64
		agents                        []string
	}
	tests := []struct {
		name     string
		agents   []string // every agent's UID is "uid-<name>"
		readings []seededReading
		want     []wantSubscription
	}{
		{
			name:   "no readings is an empty list",
			agents: []string{"dave"},
			want:   []wantSubscription{},
		},
		{
			name:   "two agents on one account are one subscription with the freshest reading",
			agents: []string{"dave", "k2so"},
			readings: []seededReading{
				{"dave", anthropic, "matt@example.com", "max", 40, 10 * time.Minute, "uid-dave"},
				{"k2so", anthropic, "matt@example.com", "max", 55, time.Minute, "uid-k2so"},
			},
			want: []wantSubscription{{"anthropic", "matt@example.com", "max", "k2so", 55, []string{"dave", "k2so"}}},
		},
		{
			name:   "the freshest reading wins whichever agent it came from",
			agents: []string{"dave", "k2so"},
			readings: []seededReading{
				{"dave", anthropic, "matt@example.com", "max", 61, time.Minute, "uid-dave"},
				{"k2so", anthropic, "matt@example.com", "pro", 12, time.Hour, "uid-k2so"},
			},
			want: []wantSubscription{{"anthropic", "matt@example.com", "max", "dave", 61, []string{"dave", "k2so"}}},
		},
		{
			name:   "different accounts are two subscriptions",
			agents: []string{"dave", "k2so"},
			readings: []seededReading{
				{"dave", anthropic, "matt@example.com", "max", 40, time.Minute, "uid-dave"},
				{"k2so", anthropic, "alex@example.com", "pro", 80, time.Minute, "uid-k2so"},
			},
			want: []wantSubscription{
				{"anthropic", "alex@example.com", "pro", "k2so", 80, []string{"k2so"}},
				{"anthropic", "matt@example.com", "max", "dave", 40, []string{"dave"}},
			},
		},
		{
			name:   "one email on two providers is two subscriptions",
			agents: []string{"dave", "r2d2"},
			readings: []seededReading{
				{"dave", anthropic, "matt@example.com", "max", 40, time.Minute, "uid-dave"},
				{"r2d2", openai, "matt@example.com", "plus", 15, time.Minute, "uid-r2d2"},
			},
			want: []wantSubscription{
				{"anthropic", "matt@example.com", "max", "dave", 40, []string{"dave"}},
				{"openai", "matt@example.com", "plus", "r2d2", 15, []string{"r2d2"}},
			},
		},
		{
			name:   "an agent without a reading is not listed on any subscription",
			agents: []string{"dave", "idle"},
			readings: []seededReading{
				{"dave", anthropic, "matt@example.com", "max", 40, time.Minute, "uid-dave"},
			},
			want: []wantSubscription{{"anthropic", "matt@example.com", "max", "dave", 40, []string{"dave"}}},
		},
		{
			name:   "a reading whose agent no longer exists is not shown",
			agents: []string{"dave"},
			readings: []seededReading{
				{"dave", anthropic, "matt@example.com", "max", 40, time.Minute, "uid-dave"},
				{"gone", anthropic, "old@example.com", "max", 90, time.Minute, "uid-gone"},
			},
			want: []wantSubscription{{"anthropic", "matt@example.com", "max", "dave", 40, []string{"dave"}}},
		},
		{
			name:   "a reading left by an earlier agent of the same name is not shown",
			agents: []string{"dave", "k2so"},
			readings: []seededReading{
				{"dave", anthropic, "old@example.com", "max", 90, time.Minute, "uid-previous-dave"},
				{"k2so", anthropic, "matt@example.com", "max", 40, time.Minute, "uid-k2so"},
			},
			want: []wantSubscription{{"anthropic", "matt@example.com", "max", "k2so", 40, []string{"k2so"}}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := limitstore.NewMemoryStore()
			now := time.Now()
			seedLimits(t, store, now, tc.readings...)
			var agents []*kyberv1.Agent
			for _, name := range tc.agents {
				agents = append(agents, limitsAgent(name, "claude-code", "uid-"+name))
			}
			rr, body := getLimits(t, newLimitsServer(t, store, nil, agents...), http.MethodGet, testAPIKey)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d %s", rr.Code, rr.Body.String())
			}
			if !strings.Contains(rr.Body.String(), `"subscriptions":[`) {
				t.Fatalf("subscriptions is not a list: %s", rr.Body.String())
			}
			got := []wantSubscription{}
			for _, s := range body.Subscriptions {
				if len(s.Limits) != 1 {
					t.Fatalf("limits = %+v", s.Limits)
				}
				got = append(got, wantSubscription{s.Provider, s.Account.Email, s.Account.Plan, s.SourceAgent, s.Limits[0].PercentUsed, s.Agents})
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got  %+v\nwant %+v", got, tc.want)
			}
			if rr.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", rr.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestUsageLimitsShape(t *testing.T) {
	store := limitstore.NewMemoryStore()
	now := time.Now().UTC().Truncate(time.Second)
	past, future := now.Add(-time.Hour), now.Add(48*time.Hour)
	observedAt := now.Add(-3 * time.Minute)
	if err := store.Put(context.Background(), "dave", &subscriptionlimits.Reading{
		Provider: subscriptionlimits.ProviderAnthropic,
		Account:  subscriptionlimits.Account{Email: "matt@example.com", Plan: "max"},
		Limits: []subscriptionlimits.Limit{
			{Kind: subscriptionlimits.KindSession, PercentUsed: 91, ResetsAt: &past, WindowMinutes: 300},
			{Kind: subscriptionlimits.KindWeekly, PercentUsed: 29, ResetsAt: &future, WindowMinutes: 10080},
			{Kind: subscriptionlimits.KindWeekly, Scope: "Fable", PercentUsed: 54, ResetsAt: &future},
			{Kind: subscriptionlimits.KindOther, Scope: "codex_bengalfox", PercentUsed: 3},
		},
		AgentUID: "uid-dave", ObservedAt: observedAt,
	}); err != nil {
		t.Fatal(err)
	}
	rr, body := getLimits(t, newLimitsServer(t, store, nil, limitsAgent("dave", "claude-code", "uid-dave")), http.MethodGet, testAPIKey)
	if rr.Code != http.StatusOK || len(body.Subscriptions) != 1 {
		t.Fatalf("status = %d %s", rr.Code, rr.Body.String())
	}
	sub := body.Subscriptions[0]
	if !sub.ObservedAt.Equal(observedAt) || sub.SourceAgent != "dave" {
		t.Errorf("observedAt/sourceAgent = %v %q", sub.ObservedAt, sub.SourceAgent)
	}
	tests := []struct {
		name          string
		kind, scope   string
		percent       float64
		resetsAt      *time.Time
		windowMinutes int
		stale         bool
	}{
		{"a limit past its reset time is stale", "session", "", 91, &past, 300, true},
		{"a limit with a reset time ahead is current", "weekly", "", 29, &future, 10080, false},
		{"a scoped limit keeps its scope name", "weekly", "Fable", 54, &future, 0, false},
		{"a limit with no reset time is not stale", "other", "codex_bengalfox", 3, nil, 0, false},
	}
	if len(sub.Limits) != len(tests) {
		t.Fatalf("limits = %+v", sub.Limits)
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := sub.Limits[i] // the reported order is preserved
			if got.Kind != tc.kind || got.Scope != tc.scope || got.PercentUsed != tc.percent || got.WindowMinutes != tc.windowMinutes {
				t.Errorf("limit = %+v", got)
			}
			if (got.ResetsAt == nil) != (tc.resetsAt == nil) || (got.ResetsAt != nil && !got.ResetsAt.Equal(*tc.resetsAt)) {
				t.Errorf("resetsAt = %v, want %v", got.ResetsAt, tc.resetsAt)
			}
			if got.Stale == nil || *got.Stale != tc.stale {
				t.Errorf("stale = %v, want %v", got.Stale, tc.stale)
			}
		})
	}
	// Absent values are omitted, never sent as zero or null; the internal
	// Agent UID is not exposed.
	for _, forbidden := range []string{`"scope":""`, `"windowMinutes":0`, `"resetsAt":null`, "agentUID", "uid-dave"} {
		if strings.Contains(rr.Body.String(), forbidden) {
			t.Errorf("response contains %s: %s", forbidden, rr.Body.String())
		}
	}
}

func TestUsageLimitsAuthorization(t *testing.T) {
	const anthropic = subscriptionlimits.ProviderAnthropic
	callers := []api.ScopedCaller{
		// A narrow key: usage:read on two agents and nothing else.
		{Name: "widget", Key: "limits-widget", PrincipalID: "principal_widget", TenantID: "tenant_test", CredentialID: "credential_widget", CredentialGeneration: 1,
			AgentResources: []string{"kyber-system/dave", "kyber-system/k2so"}, Scopes: []string{"usage:read"}},
		{Name: "stranger", Key: "limits-stranger", PrincipalID: "principal_stranger", TenantID: "tenant_test", CredentialID: "credential_stranger", CredentialGeneration: 1,
			AgentResources: []string{"kyber-system/unrelated"}, Scopes: []string{"usage:read"}},
		{Name: "no-scope", Key: "limits-no-scope", PrincipalID: "principal_metrics", TenantID: "tenant_test", CredentialID: "credential_metrics", CredentialGeneration: 1,
			AgentResources: []string{"kyber-system/dave"}, Scopes: []string{"metrics:read"}},
	}
	type wantSubscription struct {
		email, source string
		percent       float64
		agents        []string
	}
	tests := []struct {
		name       string
		method     string
		key        string
		wantStatus int
		want       []wantSubscription
	}{
		{name: "no key", method: http.MethodGet, key: "", wantStatus: http.StatusUnauthorized},
		{name: "unknown key", method: http.MethodGet, key: "not-a-key", wantStatus: http.StatusUnauthorized},
		{name: "key without usage:read", method: http.MethodGet, key: "limits-no-scope", wantStatus: http.StatusForbidden},
		{name: "post is not allowed", method: http.MethodPost, key: testAPIKey, wantStatus: http.StatusMethodNotAllowed},
		{
			// han is on matt's subscription and holds its freshest reading, but
			// the widget key cannot access han: han is not named and han's
			// reading is not used. leia's subscription is reachable only
			// through leia, so it does not appear.
			name: "restricted usage:read key sees only its agents", method: http.MethodGet, key: "limits-widget", wantStatus: http.StatusOK,
			want: []wantSubscription{{"matt@example.com", "k2so", 55, []string{"dave", "k2so"}}},
		},
		{
			name: "usage:read key with no matching agents gets an empty list", method: http.MethodGet, key: "limits-stranger", wantStatus: http.StatusOK,
			want: []wantSubscription{},
		},
		{
			name: "installation administrator sees every subscription and agent", method: http.MethodGet, key: testAPIKey, wantStatus: http.StatusOK,
			want: []wantSubscription{
				{"leia@example.com", "leia", 70, []string{"leia"}},
				{"matt@example.com", "han", 99, []string{"dave", "han", "k2so"}},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := limitstore.NewMemoryStore()
			seedLimits(t, store, time.Now(),
				seededReading{"dave", anthropic, "matt@example.com", "max", 40, 10 * time.Minute, "uid-dave"},
				seededReading{"k2so", anthropic, "matt@example.com", "max", 55, 5 * time.Minute, "uid-k2so"},
				seededReading{"han", anthropic, "matt@example.com", "max", 99, time.Minute, "uid-han"},
				seededReading{"leia", anthropic, "leia@example.com", "pro", 70, time.Minute, "uid-leia"},
			)
			var agents []*kyberv1.Agent
			for _, name := range []string{"dave", "k2so", "han", "leia"} {
				agents = append(agents, limitsAgent(name, "claude-code", "uid-"+name))
			}
			rr, body := getLimits(t, newLimitsServer(t, store, callers, agents...), tc.method, tc.key)
			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			if tc.wantStatus != http.StatusOK {
				for _, leaked := range []string{"matt@example.com", "leia@example.com"} {
					if strings.Contains(rr.Body.String(), leaked) {
						t.Fatalf("a refused request returned account data: %s", rr.Body.String())
					}
				}
				return
			}
			got := []wantSubscription{}
			for _, s := range body.Subscriptions {
				got = append(got, wantSubscription{s.Account.Email, s.SourceAgent, s.Limits[0].PercentUsed, s.Agents})
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

func TestUsageLimitsWithoutStoreIsUnavailable(t *testing.T) {
	rr, _ := getLimits(t, newLimitsServer(t, nil, nil, limitsAgent("dave", "claude-code", "uid-dave")), http.MethodGet, testAPIKey)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d %s", rr.Code, rr.Body.String())
	}
}
