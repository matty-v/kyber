package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/matty-v/kyber/pkg/api"
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/briefstore"
	"github.com/matty-v/kyber/pkg/limitstore"
	_ "github.com/matty-v/kyber/pkg/runtimes/claudecode"
	_ "github.com/matty-v/kyber/pkg/runtimes/codex"
	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

// limitsPipeline wires the real pieces of the subscription-limits path
// (MAT-237): the sidecar's forwarder route, the control plane's internal
// handler, one shared store, and the public read API.
type limitsPipeline struct {
	sidecar *httptest.Server
	public  http.Handler
	store   limitstore.Store
}

const limitsPipelineAPIKey = "limits-pipeline-test-key"

func newLimitsPipeline(t *testing.T, sidecarAgent string, agents ...*kyberv1.Agent) limitsPipeline {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := kyberv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	builder := fake.NewClientBuilder().WithScheme(scheme)
	for _, agent := range agents {
		builder = builder.WithObjects(agent)
	}
	k8s := builder.Build()
	store := limitstore.NewMemoryStore()
	internal := httptest.NewServer(api.NewInternalServer(briefstore.NewMemoryStore(),
		api.WithKubeClient(k8s, "kyber-system"), api.WithLimitStore(store)).Handler())
	t.Cleanup(internal.Close)
	mux := http.NewServeMux()
	registerUsageForwarders(mux, &http.Client{Timeout: postTimeout}, config{AgentName: sidecarAgent, ControlPlaneURL: internal.URL}, nil, testLogger(0))
	sidecar := httptest.NewServer(mux)
	t.Cleanup(sidecar.Close)
	public := (&api.Server{K8sClient: k8s, APIKey: limitsPipelineAPIKey, Namespace: "kyber-system", LimitStore: store}).BuildHandler()
	return limitsPipeline{sidecar: sidecar, public: public, store: store}
}

func (p limitsPipeline) post(t *testing.T, body string) int {
	t.Helper()
	resp, err := http.Post(p.sidecar.URL+"/subscription-limits", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func (p limitsPipeline) read(t *testing.T) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/usage/limits", nil)
	req.Header.Set("Authorization", "Bearer "+limitsPipelineAPIKey)
	rr := httptest.NewRecorder()
	p.public.ServeHTTP(rr, req)
	return rr.Code, rr.Body.String()
}

func pipelineAgent(name, runtime string) *kyberv1.Agent {
	return &kyberv1.Agent{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kyber-system", UID: types.UID("uid-" + name)},
		Spec: kyberv1.AgentSpec{Runtime: runtime}}
}

// Round trip: a poller's POST to the sidecar comes back from
// GET /api/v1/usage/limits, attributed to the sidecar's own agent.
func TestSubscriptionLimitsRoundTrip(t *testing.T) {
	p := newLimitsPipeline(t, "alice", pipelineAgent("alice", "claude-code"), pipelineAgent("bob", "codex"))
	before := time.Now().Add(-time.Second)
	// The body names another agent and a made-up observed-at; neither is used.
	report := `{"agent":"bob","observedAt":"1999-01-01T00:00:00Z","provider":"anthropic","account":{"email":"Matt@Example.com","plan":"max"},"limits":[` +
		`{"kind":"session","percentUsed":12,"resetsAt":"2000-01-01T00:00:00Z","windowMinutes":300},` +
		`{"kind":"weekly","percentUsed":29,"resetsAt":"2099-01-01T00:00:00Z","windowMinutes":10080},` +
		`{"kind":"weekly","scope":"Fable","percentUsed":154,"resetsAt":"2099-01-01T00:00:00Z"}]}`
	if got := p.post(t, report); got != http.StatusNoContent {
		t.Fatalf("sidecar status = %d, want 204", got)
	}
	if got, err := p.store.Get(context.Background(), "bob"); err != nil || got != nil {
		t.Fatalf("the body's agent name was honoured: %+v, %v", got, err)
	}
	code, raw := p.read(t)
	if code != http.StatusOK {
		t.Fatalf("read status = %d %s", code, raw)
	}
	var body struct {
		Subscriptions []struct {
			Provider string `json:"provider"`
			Account  struct{ Email, Plan string }
			Limits   []struct {
				Kind          string  `json:"kind"`
				Scope         string  `json:"scope"`
				PercentUsed   float64 `json:"percentUsed"`
				ResetsAt      string  `json:"resetsAt"`
				WindowMinutes int     `json:"windowMinutes"`
				Stale         bool    `json:"stale"`
			} `json:"limits"`
			ObservedAt  time.Time `json:"observedAt"`
			SourceAgent string    `json:"sourceAgent"`
			Agents      []string  `json:"agents"`
		} `json:"subscriptions"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("decoding %s: %v", raw, err)
	}
	if len(body.Subscriptions) != 1 {
		t.Fatalf("subscriptions = %s", raw)
	}
	sub := body.Subscriptions[0]
	if sub.Provider != "anthropic" || sub.Account.Email != "matt@example.com" || sub.Account.Plan != "max" {
		t.Errorf("provider/account = %s %+v", sub.Provider, sub.Account)
	}
	if sub.SourceAgent != "alice" || len(sub.Agents) != 1 || sub.Agents[0] != "alice" {
		t.Errorf("sourceAgent/agents = %q %v, want alice", sub.SourceAgent, sub.Agents)
	}
	if sub.ObservedAt.Before(before) || sub.ObservedAt.After(time.Now().Add(time.Second)) {
		t.Errorf("observedAt = %v, want the time the control plane accepted it", sub.ObservedAt)
	}
	want := []struct {
		kind, scope, resetsAt string
		percent               float64
		window                int
		stale                 bool
	}{
		{"session", "", "2000-01-01T00:00:00Z", 12, 300, true},
		{"weekly", "", "2099-01-01T00:00:00Z", 29, 10080, false},
		{"weekly", "Fable", "2099-01-01T00:00:00Z", 100, 0, false}, // 154 clamped
	}
	if len(sub.Limits) != len(want) {
		t.Fatalf("limits = %+v", sub.Limits)
	}
	for i, w := range want {
		got := sub.Limits[i]
		if got.Kind != w.kind || got.Scope != w.scope || got.ResetsAt != w.resetsAt || got.PercentUsed != w.percent || got.WindowMinutes != w.window || got.Stale != w.stale {
			t.Errorf("limits[%d] = %+v, want %+v", i, got, w)
		}
	}

	// A later report replaces the reading: latest only, no history.
	if got := p.post(t, `{"provider":"anthropic","account":{"email":"matt@example.com","plan":"max"},"limits":[{"kind":"weekly","percentUsed":31}]}`); got != http.StatusNoContent {
		t.Fatalf("second post status = %d", got)
	}
	if _, raw := p.read(t); !strings.Contains(raw, `"percentUsed":31`) || strings.Contains(raw, "Fable") {
		t.Errorf("second reading did not replace the first: %s", raw)
	}
}

// The sidecar turns a control-plane refusal into a failed forward, and caps
// the body at 8 KiB before it leaves the pod.
func TestSubscriptionLimitsSidecarRefusals(t *testing.T) {
	valid := `{"provider":"openai","account":{"email":"matt@example.com"},"limits":[{"kind":"weekly","percentUsed":10}]}`
	tests := []struct {
		name       string
		runtime    string
		method     string
		body       string
		wantStatus int
	}{
		{"malformed report", "codex", http.MethodPost, `{"provider":"openai"}`, http.StatusBadGateway},
		{"runtime that does not declare the feature", "made-up", http.MethodPost, valid, http.StatusBadGateway},
		{"oversized body is refused at the sidecar", "codex", http.MethodPost,
			`{"provider":"openai","account":{"email":"matt@example.com"},"limits":[],"pad":"` + strings.Repeat("x", subscriptionlimits.MaxReportBytes) + `"}`, http.StatusBadRequest},
		{"put is not allowed", "codex", http.MethodPut, valid, http.StatusMethodNotAllowed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := newLimitsPipeline(t, "alice", pipelineAgent("alice", tc.runtime))
			req, err := http.NewRequest(tc.method, p.sidecar.URL+"/subscription-limits", bytes.NewReader([]byte(tc.body)))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
			if got, err := p.store.Get(context.Background(), "alice"); err != nil || got != nil {
				t.Fatalf("a refused report was stored: %+v, %v", got, err)
			}
			if _, raw := p.read(t); !strings.Contains(raw, `"subscriptions":[]`) {
				t.Errorf("read after refusal = %s", raw)
			}
		})
	}
}

// enabledCheck asks the sidecar's GET /subscription-limits, the collector's
// consent check before each cycle (MAT-237).
func enabledCheck(t *testing.T, sidecarURL string) (int, string, string) {
	t.Helper()
	resp, err := http.Get(sidecarURL + "/subscription-limits")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, strings.TrimSpace(string(body)), resp.Header.Get("Content-Type")
}

// The check goes through the real control-plane handler: the sidecar passes
// its 200 body through unchanged, it follows the operator's setting without a
// restart, and reports keep flowing on the same path.
func TestSubscriptionLimitsEnabledCheckPassesThrough(t *testing.T) {
	off := false
	for _, tc := range []struct {
		name    string
		setting *kyberv1.AgentSubscriptionUsage
		want    string
		post    int
	}{
		{"on by default", nil, `{"enabled":true}`, http.StatusNoContent},
		// The control plane refuses the report (403); the sidecar says 502.
		{"opted out", &kyberv1.AgentSubscriptionUsage{Enabled: &off}, `{"enabled":false}`, http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := pipelineAgent("alice", "codex")
			agent.Spec.SubscriptionUsage = tc.setting
			p := newLimitsPipeline(t, "alice", agent)
			status, body, contentType := enabledCheck(t, p.sidecar.URL)
			if status != http.StatusOK || body != tc.want {
				t.Fatalf("status = %d, body = %q, want 200 %s", status, body, tc.want)
			}
			if !strings.HasPrefix(contentType, "application/json") {
				t.Errorf("Content-Type = %q", contentType)
			}
			// The check stores nothing, and POST still works as before.
			if got, err := p.store.Get(context.Background(), "alice"); err != nil || got != nil {
				t.Fatalf("the check stored a reading: %+v, %v", got, err)
			}
			report := `{"provider":"openai","account":{"email":"matt@example.com"},"limits":[{"kind":"weekly","percentUsed":10}]}`
			if got := p.post(t, report); got != tc.post {
				t.Fatalf("post status = %d, want %d", got, tc.post)
			}
		})
	}
}

// Anything but a control-plane 200 is 502, so the collector falls back to
// KYBER_SUBSCRIPTION_USAGE instead of trusting a body it cannot rely on.
func TestSubscriptionLimitsEnabledCheckFailuresAreBadGateway(t *testing.T) {
	sidecarFor := func(t *testing.T, controlPlaneURL string) string {
		t.Helper()
		mux := http.NewServeMux()
		registerUsageForwarders(mux, &http.Client{Timeout: postTimeout}, config{AgentName: "alice", ControlPlaneURL: controlPlaneURL}, nil, testLogger(0))
		sidecar := httptest.NewServer(mux)
		t.Cleanup(sidecar.Close)
		return sidecar.URL
	}
	for _, status := range []int{http.StatusNoContent, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status)+" from the control plane", func(t *testing.T) {
			var gotMethod, gotPath string
			cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath = r.Method, r.URL.Path
				w.WriteHeader(status)
				if status != http.StatusNoContent {
					_, _ = w.Write([]byte(`{"enabled":true}`))
				}
			}))
			t.Cleanup(cp.Close)
			got, body, _ := enabledCheck(t, sidecarFor(t, cp.URL))
			if got != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502", got)
			}
			if strings.Contains(body, `"enabled"`) {
				t.Fatalf("a failed check passed a body through: %s", body)
			}
			if gotMethod != http.MethodGet || gotPath != "/internal/agents/alice/subscription-limits" {
				t.Fatalf("forwarded %s %s", gotMethod, gotPath)
			}
		})
	}

	t.Run("runtime that does not declare the feature", func(t *testing.T) {
		p := newLimitsPipeline(t, "alice", pipelineAgent("alice", "made-up"))
		if got, body, _ := enabledCheck(t, p.sidecar.URL); got != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502: %s", got, body)
		}
	})

	t.Run("control plane unreachable", func(t *testing.T) {
		cp := httptest.NewServer(http.NotFoundHandler())
		unreachable := cp.URL
		cp.Close()
		if got, body, _ := enabledCheck(t, sidecarFor(t, unreachable)); got != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502: %s", got, body)
		}
	})
}
