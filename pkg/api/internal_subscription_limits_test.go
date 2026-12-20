package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/matty-v/kyber/pkg/api"
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/briefstore"
	"github.com/matty-v/kyber/pkg/limitstore"
	"github.com/matty-v/kyber/pkg/podtoken"
	"github.com/matty-v/kyber/pkg/runtimes"
	_ "github.com/matty-v/kyber/pkg/runtimes/claudecode"
	_ "github.com/matty-v/kyber/pkg/runtimes/codex"
	_ "github.com/matty-v/kyber/pkg/runtimes/hermes"
	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

const validLimitsReport = `{"provider":"anthropic","account":{"email":"matt@example.com","plan":"max"},"limits":[` +
	`{"kind":"weekly","percentUsed":29,"resetsAt":"2099-01-01T00:00:00Z","windowMinutes":10080},` +
	`{"kind":"weekly","scope":"Fable","percentUsed":54,"resetsAt":"2099-01-01T00:00:00Z"}]}`

func limitsAgent(name, runtime, uid string) *kyberv1.Agent {
	return &kyberv1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kyber-system", UID: types.UID(uid)},
		Spec:       kyberv1.AgentSpec{Runtime: runtime},
	}
}

// limitsInternalKey is the pod-token signing key the tests' internal server
// verifies against. It is a fixture, not a credential.
func limitsInternalKey() []byte {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	return key
}

// newLimitsInternalServer serves the internal API with pod-token auth
// enforced, over the given agents and store.
func newLimitsInternalServer(t *testing.T, store limitstore.Store, agents ...*kyberv1.Agent) *httptest.Server {
	t.Helper()
	builder := fake.NewClientBuilder().WithScheme(mustNewScheme(t))
	for _, agent := range agents {
		builder = builder.WithObjects(agent)
	}
	options := []api.InternalServerOption{
		api.WithKubeClient(builder.Build(), "kyber-system"),
		api.WithInternalAuth(api.NewHMACInternalAuthenticator(limitsInternalKey()), false),
	}
	if store != nil {
		options = append(options, api.WithLimitStore(store))
	}
	ts := httptest.NewServer(api.NewInternalServer(briefstore.NewMemoryStore(), options...).Handler())
	t.Cleanup(ts.Close)
	return ts
}

func postLimits(t *testing.T, ts *httptest.Server, method, agent, tokenFor, body string) int {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+"/internal/agents/"+agent+"/subscription-limits", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if tokenFor != "" {
		req.Header.Set("Authorization", "Bearer "+podtoken.Sign(tokenFor, limitsInternalKey()))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func storedLimits(t *testing.T, store limitstore.Store, agent string) *subscriptionlimits.Reading {
	t.Helper()
	got, err := store.Get(context.Background(), agent)
	if err != nil {
		t.Fatalf("Get %s: %v", agent, err)
	}
	return got
}

func TestInternalSubscriptionLimitsValidation(t *testing.T) {
	oversized := `{"provider":"anthropic","account":{"email":"matt@example.com"},"limits":[],"pad":"` +
		strings.Repeat("x", subscriptionlimits.MaxReportBytes) + `"}`
	tests := []struct {
		name       string
		method     string
		body       string
		wantStatus int
		// check runs against the stored reading; nil means nothing may be stored.
		check func(t *testing.T, got *subscriptionlimits.Reading)
	}{
		{
			name: "valid report is stored with trusted fields stamped by the server", method: http.MethodPost,
			body: validLimitsReport, wantStatus: http.StatusNoContent,
			check: func(t *testing.T, got *subscriptionlimits.Reading) {
				if got.Provider != subscriptionlimits.ProviderAnthropic || got.Account != (subscriptionlimits.Account{Email: "matt@example.com", Plan: "max"}) {
					t.Errorf("provider/account = %s %+v", got.Provider, got.Account)
				}
				if len(got.Limits) != 2 || got.Limits[0].Scope != "" || got.Limits[0].PercentUsed != 29 || got.Limits[0].WindowMinutes != 10080 ||
					got.Limits[1].Scope != "Fable" || got.Limits[1].PercentUsed != 54 || got.Limits[1].ResetsAt == nil {
					t.Errorf("limits = %+v", got.Limits)
				}
				if got.AgentUID != "uid-alice" {
					t.Errorf("AgentUID = %q, want the Agent's UID", got.AgentUID)
				}
				if age := time.Since(got.ObservedAt); age < 0 || age > time.Minute {
					t.Errorf("ObservedAt = %v, want now", got.ObservedAt)
				}
			},
		},
		{
			name: "percent is clamped to 0..100", method: http.MethodPost,
			body:       `{"provider":"openai","account":{"email":"matt@example.com"},"limits":[{"kind":"session","percentUsed":250},{"kind":"weekly","percentUsed":-4}]}`,
			wantStatus: http.StatusNoContent,
			check: func(t *testing.T, got *subscriptionlimits.Reading) {
				if len(got.Limits) != 2 || got.Limits[0].PercentUsed != 100 || got.Limits[1].PercentUsed != 0 {
					t.Errorf("limits = %+v, want 100 and 0", got.Limits)
				}
			},
		},
		{
			name: "pod-supplied observed-at, agent and UID are ignored", method: http.MethodPost,
			body:       `{"agent":"bob","agentUID":"uid-bob","observedAt":"1999-01-01T00:00:00Z","provider":"anthropic","account":{"email":"matt@example.com"},"limits":[]}`,
			wantStatus: http.StatusNoContent,
			check: func(t *testing.T, got *subscriptionlimits.Reading) {
				if got.AgentUID != "uid-alice" || got.ObservedAt.Year() == 1999 {
					t.Errorf("trusted fields taken from the body: %+v", got)
				}
				if got.Limits == nil || len(got.Limits) != 0 {
					t.Errorf("limits = %#v, want an empty list", got.Limits)
				}
			},
		},
		{name: "malformed json", method: http.MethodPost, body: `{"provider":`, wantStatus: http.StatusBadRequest},
		{name: "empty body", method: http.MethodPost, body: ``, wantStatus: http.StatusBadRequest},
		{name: "unknown provider", method: http.MethodPost, body: `{"provider":"google","account":{"email":"a@example.com"},"limits":[]}`, wantStatus: http.StatusBadRequest},
		{name: "missing account email", method: http.MethodPost, body: `{"provider":"anthropic","account":{},"limits":[]}`, wantStatus: http.StatusBadRequest},
		{name: "unknown limit kind", method: http.MethodPost, body: `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":[{"kind":"weekly_all","percentUsed":1}]}`, wantStatus: http.StatusBadRequest},
		{name: "limit without percent", method: http.MethodPost, body: `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":[{"kind":"weekly"}]}`, wantStatus: http.StatusBadRequest},
		{name: "oversized body", method: http.MethodPost, body: oversized, wantStatus: http.StatusRequestEntityTooLarge},
		{name: "put is not allowed", method: http.MethodPut, body: validLimitsReport, wantStatus: http.StatusMethodNotAllowed},
		{name: "delete is not allowed", method: http.MethodDelete, body: ``, wantStatus: http.StatusMethodNotAllowed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := limitstore.NewMemoryStore()
			ts := newLimitsInternalServer(t, store, limitsAgent("alice", "claude-code", "uid-alice"))
			if got := postLimits(t, ts, tc.method, "alice", "alice", tc.body); got != tc.wantStatus {
				t.Fatalf("status = %d, want %d", got, tc.wantStatus)
			}
			got := storedLimits(t, store, "alice")
			if tc.check == nil {
				if got != nil {
					t.Fatalf("a refused report was stored: %+v", got)
				}
				return
			}
			if got == nil {
				t.Fatal("nothing stored")
			}
			tc.check(t, got)
		})
	}
}

// A pod can only write its own record: the agent comes from the pod token and
// the path it authorises, never from the body.
func TestInternalSubscriptionLimitsPodCanOnlyWriteItsOwnReading(t *testing.T) {
	tests := []struct {
		name       string
		path       string // agent in the URL
		tokenFor   string // identity in the pod token; "" sends none
		wantStatus int
		wantStored string // agent that must hold a reading afterwards; "" for none
	}{
		{"own token writes own reading", "alice", "alice", http.StatusNoContent, "alice"},
		{"another pod's token is refused", "alice", "bob", http.StatusForbidden, ""},
		{"own token on another agent's path is refused", "bob", "alice", http.StatusForbidden, ""},
		{"no token is refused", "alice", "", http.StatusUnauthorized, ""},
		{"node-agent identity is refused", "alice", podtoken.NodeAgentIdentity, http.StatusForbidden, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := limitstore.NewMemoryStore()
			ts := newLimitsInternalServer(t, store, limitsAgent("alice", "claude-code", "uid-alice"), limitsAgent("bob", "claude-code", "uid-bob"))
			if got := postLimits(t, ts, http.MethodPost, tc.path, tc.tokenFor, validLimitsReport); got != tc.wantStatus {
				t.Fatalf("status = %d, want %d", got, tc.wantStatus)
			}
			for _, agent := range []string{"alice", "bob"} {
				got := storedLimits(t, store, agent)
				if (got != nil) != (agent == tc.wantStored) {
					t.Errorf("stored reading for %s = %+v, want stored=%v", agent, got, agent == tc.wantStored)
				}
			}
		})
	}
}

func TestInternalSubscriptionLimitsRequiresACurrentSupportedAgent(t *testing.T) {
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
			ts := newLimitsInternalServer(t, tc.store, agents...)
			if got := postLimits(t, ts, http.MethodPost, "alice", "alice", validLimitsReport); got != tc.wantStatus {
				t.Fatalf("status = %d, want %d", got, tc.wantStatus)
			}
			if tc.store != nil {
				if got := storedLimits(t, tc.store, "alice"); got != nil {
					t.Fatalf("a refused report was stored: %+v", got)
				}
			}
		})
	}
}

// Enumerates the whole registry (AGENTS.md, shared harness changes): a report
// is accepted exactly when the agent's runtime declares subscription-limits,
// so a future runtime is refused until it is qualified.
func TestInternalSubscriptionLimitsFollowsTheRuntimeDeclaration(t *testing.T) {
	descriptors := runtimes.Descriptors()
	if len(descriptors) < 3 {
		t.Fatalf("expected every registered runtime, got %d descriptors", len(descriptors))
	}
	for _, d := range descriptors {
		t.Run(d.ID, func(t *testing.T) {
			store := limitstore.NewMemoryStore()
			ts := newLimitsInternalServer(t, store, limitsAgent("alice", d.ID, "uid-alice"))
			want := http.StatusUnprocessableEntity
			if d.Supports(runtimes.SubscriptionLimits) {
				want = http.StatusNoContent
			}
			if got := postLimits(t, ts, http.MethodPost, "alice", "alice", validLimitsReport); got != want {
				t.Fatalf("status = %d, want %d", got, want)
			}
			if got := storedLimits(t, store, "alice"); (got != nil) != d.Supports(runtimes.SubscriptionLimits) {
				t.Fatalf("stored = %+v, declared = %v", got, d.Supports(runtimes.SubscriptionLimits))
			}
		})
	}
}
