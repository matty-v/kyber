package api_test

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

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/matty-v/kyber/pkg/api"
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/briefstore"
	"github.com/matty-v/kyber/pkg/runtimes"
)

// TestAgentAPI_PatchJobs_ReplacesSpecJobs verifies a PATCH with a Jobs
// pointer replaces spec.jobs wholesale.
func TestAgentAPI_PatchJobs_ReplacesSpecJobs(t *testing.T) {
	agent := sampleAgentCRD("chewie")
	agent.Spec.Jobs = []kyberv1.AgentJob{
		{Name: "existing", Schedule: "0 0 * * *", Prompt: "old"},
	}
	handler, fakeClient := buildAgentHandler(t, agent)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	body := `{"jobs":[{"name":"morning","schedule":"0 9 * * *","prompt":"hello"}]}`
	req, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/agents/chewie", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testAPIKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PATCH: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		bodyBytes := readAll(t, resp)
		t.Fatalf("status: got %d, want 200 (body: %s)", resp.StatusCode, bodyBytes)
	}

	got := &kyberv1.Agent{}
	if err := fakeClient.Get(context.Background(), k8stypes.NamespacedName{Name: "chewie", Namespace: "kyber-system"}, got); err != nil {
		t.Fatal(err)
	}
	if len(got.Spec.Jobs) != 1 {
		t.Fatalf("spec.jobs len: got %d, want 1", len(got.Spec.Jobs))
	}
	if got.Spec.Jobs[0].Name != "morning" || got.Spec.Jobs[0].Schedule != "0 9 * * *" {
		t.Errorf("spec.jobs[0]: got %+v, want {morning, 0 9 * * *}", got.Spec.Jobs[0])
	}
}

// TestAgentAPI_PatchJobs_EmptySliceClears verifies that an empty array
// (not nil) clears spec.jobs.
func TestAgentAPI_PatchJobs_EmptySliceClears(t *testing.T) {
	agent := sampleAgentCRD("chewie")
	agent.Spec.Jobs = []kyberv1.AgentJob{{Name: "old", Schedule: "0 0 * * *", Prompt: "x"}}
	handler, fakeClient := buildAgentHandler(t, agent)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	body := `{"jobs":[]}`
	req, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/agents/chewie", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testAPIKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PATCH: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: got %d, want 200", resp.StatusCode)
	}

	got := &kyberv1.Agent{}
	_ = fakeClient.Get(context.Background(), k8stypes.NamespacedName{Name: "chewie", Namespace: "kyber-system"}, got)
	if len(got.Spec.Jobs) != 0 {
		t.Errorf("spec.jobs: expected empty, got %+v", got.Spec.Jobs)
	}
}

// TestAgentAPI_PatchJobs_Rejects covers the validation paths before touching k8s.
func TestAgentAPI_PatchJobs_Rejects(t *testing.T) {
	agent := sampleAgentCRD("chewie")
	handler, _ := buildAgentHandler(t, agent)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	cases := []struct {
		name       string
		body       string
		wantStatus int
		wantField  string
	}{
		{"bad name", `{"jobs":[{"name":"Has Spaces","schedule":"0 0 * * *","prompt":"x"}]}`, 400, "jobs"},
		{"duplicate names", `{"jobs":[{"name":"a","schedule":"0 0 * * *","prompt":"x"},{"name":"a","schedule":"0 0 * * *","prompt":"y"}]}`, 400, "jobs"},
		{"wrong field count", `{"jobs":[{"name":"a","schedule":"0 0 * *","prompt":"x"}]}`, 400, "jobs"},
		{"empty prompt", `{"jobs":[{"name":"a","schedule":"0 0 * * *","prompt":""}]}`, 400, "jobs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/agents/chewie", bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+testAPIKey)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("PATCH: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.wantStatus {
				t.Errorf("status: got %d, want %d", resp.StatusCode, tc.wantStatus)
			}
		})
	}
}

func TestAgentAPI_PatchJobs_RequiresTurnHooks(t *testing.T) {
	for _, runtime := range runtimes.Descriptors() {
		t.Run(runtime.ID, func(t *testing.T) {
			agent := sampleAgentCRD("chewie")
			agent.Spec.Runtime = runtime.ID
			agent.Status.Phase = kyberv1.AgentPhaseRunning
			agent.Status.Runtime = kyberv1.AgentRuntimeStatus{
				Runtime: runtime.ID, InstalledVersion: "1.2.3",
				Capabilities: &kyberv1.RuntimeCapabilitiesObservation{
					ContractVersion: runtimes.ContractVersion, InstalledVersion: "1.2.3",
					ObservedAt: metav1.Now(),
					Features:   map[string]bool{string(runtimes.JobTurnHooks): true},
				},
			}
			handler, _ := buildAgentHandler(t, agent)
			for _, flag := range []string{"exclusive", "clearContextAfter"} {
				req := httptest.NewRequest(http.MethodPatch, "/api/v1/agents/chewie",
					strings.NewReader(`{"jobs":[{"name":"nightly","schedule":"0 0 * * *","prompt":"hello","`+flag+`":true}]}`))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+testAPIKey)
				resp := httptest.NewRecorder()
				handler.ServeHTTP(resp, req)
				want := http.StatusConflict
				if runtime.Supports(runtimes.JobTurnHooks) {
					want = http.StatusOK
				}
				if resp.Code != want {
					t.Fatalf("%s: status %d, want %d: %s", flag, resp.Code, want, resp.Body.String())
				}
			}
		})
	}
}

func TestAgentAPI_PatchJobs_RecoversLegacyAdvancedJobs(t *testing.T) {
	agent := sampleAgentCRD("chewie")
	agent.Spec.Runtime = "hermes"
	agent.Spec.Jobs = []kyberv1.AgentJob{
		{Name: "legacy", Schedule: "0 0 * * *", Prompt: "hello", Exclusive: true, ClearContextAfter: true},
	}
	handler, _ := buildAgentHandler(t, agent)
	for _, step := range []struct {
		name   string
		body   string
		status int
	}{
		{"add basic alongside legacy", `{"jobs":[{"name":"legacy","schedule":"0 0 * * *","prompt":"hello","exclusive":true,"clearContextAfter":true},{"name":"basic","schedule":"0 0 * * *","prompt":"hello"}]}`, 200},
		{"pause legacy", `{"jobs":[{"name":"legacy","schedule":"0 0 * * *","prompt":"hello","exclusive":true,"clearContextAfter":true,"paused":true}]}`, 200},
		{"reject legacy resume", `{"jobs":[{"name":"legacy","schedule":"0 0 * * *","prompt":"hello","exclusive":true,"clearContextAfter":true}]}`, 409},
		{"remove flags", `{"jobs":[{"name":"legacy","schedule":"0 0 * * *","prompt":"hello","paused":true}]}`, 200},
		{"resume basic", `{"jobs":[{"name":"legacy","schedule":"0 0 * * *","prompt":"hello"}]}`, 200},
	} {
		t.Run(step.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPatch, "/api/v1/agents/chewie", strings.NewReader(step.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+testAPIKey)
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if resp.Code != step.status {
				t.Fatalf("status %d, want %d: %s", resp.Code, step.status, resp.Body.String())
			}
		})
	}
}

func TestAgentAPI_GetAgent_ReturnsNewestJobDispatch(t *testing.T) {
	agent := sampleAgentCRD("chewie")
	agent.Spec.Jobs = []kyberv1.AgentJob{{Name: "morning", Schedule: "0 9 * * *", Prompt: "hi"}}
	start := time.Date(2026, 12, 4, 2, 56, 1, 0, time.UTC)
	older := metav1.NewTime(start.Add(-time.Minute))
	agent.Status.Jobs = []kyberv1.AgentJobRun{
		{JobName: "morning", StartedAt: &older, Outcome: kyberv1.AgentJobOutcomeSuccess},
	}

	store := fake.NewClientBuilder().WithScheme(newJobEventsScheme(t)).
		WithStatusSubresource(agent).WithObjects(agent).Build()
	server := &api.Server{K8sClient: store, Namespace: agent.Namespace, APIKey: testAPIKey}
	handler := server.BuildHandler()
	internal := api.NewInternalServer(briefstore.NewMemoryStore(), api.WithKubeClient(store, agent.Namespace))
	for _, body := range []string{
		`{"jobName":"morning","startedAt":"2026-12-04T02:56:01+00:00","finishedAt":"2026-12-04T02:56:01+00:00","outcome":"failed","error":"runtime_capability_unavailable"}`,
		`{"jobName":"morning","startedAt":"2026-12-04T02:55:30+00:00","outcome":"success"}`,
	} {
		resp := httptest.NewRecorder()
		internal.Handler().ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/internal/agents/chewie/job-events", strings.NewReader(body)))
		if resp.Code != http.StatusNoContent {
			t.Fatalf("POST receipt: status %d: %s", resp.Code, resp.Body.String())
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/agents/chewie", nil)
	req.Header.Set("Authorization", "Bearer "+testAPIKey)
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("GET agent: status %d: %s", resp.Code, resp.Body.String())
	}
	var body api.AgentResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Jobs) != 1 || body.Jobs[0].Name != "morning" {
		t.Errorf("jobs: %+v", body.Jobs)
	}
	if len(body.LastJobRuns) != 1 {
		t.Fatalf("lastJobRuns: want one entry, got %+v", body.LastJobRuns)
	}
	run := body.LastJobRuns[0]
	if run.Outcome != "failed" || run.Error != "runtime_capability_unavailable" || run.StartedAt != start.Format(time.RFC3339) {
		t.Errorf("last run: got %+v, want the newer scheduled failure", run)
	}
}

// TestAgentAPI_RunJob_RejectsUnknown confirms POST /jobs/{name}/run returns
// 404 when the agent doesn't declare the named job.
func TestAgentAPI_RunJob_RejectsUnknown(t *testing.T) {
	agent := sampleAgentCRD("chewie")
	handler, _ := buildAgentHandler(t, agent)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/agents/chewie/jobs/ghost/run", nil)
	req.Header.Set("Authorization", "Bearer "+testAPIKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		body := readAll(t, resp)
		t.Errorf("status: got %d, want 404 (%s)", resp.StatusCode, body)
	}
}

// TestAgentAPI_RunJob_ServiceUnavailableWithoutClientset confirms 503 when
// RestConfig/Clientset aren't wired — matches the exec endpoint's behavior.
func TestAgentAPI_RunJob_ServiceUnavailableWithoutClientset(t *testing.T) {
	agent := sampleAgentCRD("chewie")
	agent.Spec.Jobs = []kyberv1.AgentJob{{Name: "morning", Schedule: "0 9 * * *", Prompt: "hi"}}
	handler, _ := buildAgentHandler(t, agent)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/agents/chewie/jobs/morning/run", nil)
	req.Header.Set("Authorization", "Bearer "+testAPIKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status: got %d, want 503", resp.StatusCode)
	}
}

// TestAgentAPI_RunJob_MethodNotAllowed guards against accidental GET handling.
func TestAgentAPI_RunJob_MethodNotAllowed(t *testing.T) {
	agent := sampleAgentCRD("chewie")
	agent.Spec.Jobs = []kyberv1.AgentJob{{Name: "morning", Schedule: "0 9 * * *", Prompt: "hi"}}
	handler, _ := buildAgentHandler(t, agent)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/agents/chewie/jobs/morning/run", nil)
	req.Header.Set("Authorization", "Bearer "+testAPIKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("status: got %d, want 405", resp.StatusCode)
	}
}

// readAll drains the body as a string for failure-path test output.
func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// Prevent unused import when resource{} isn't referenced by this file.
var _ = resource.Quantity{}

// A paused job cannot be run by hand (MAT-90): it would fire the same work
// the source agent still runs.
func TestAgentAPI_RunJob_RejectsPausedJob(t *testing.T) {
	agent := sampleAgentCRD("chewie")
	agent.Spec.Jobs = []kyberv1.AgentJob{{Name: "held", Schedule: "0 9 * * *", Prompt: "wait", Paused: true}}
	handler, _ := buildAgentHandler(t, agent)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/agents/chewie/jobs/held/run", nil)
	req.Header.Set("Authorization", "Bearer "+testAPIKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	if body := readAll(t, resp); resp.StatusCode != http.StatusConflict || !strings.Contains(body, "job_paused") {
		t.Fatalf("status %d body %s, want 409 job_paused", resp.StatusCode, body)
	}
}

func TestAgentAPI_PatchJobs_RoundTripsPaused(t *testing.T) {
	agent := sampleAgentCRD("chewie")
	handler, _ := buildAgentHandler(t, agent)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	body := `{"jobs":[{"name":"held","schedule":"0 9 * * *","prompt":"wait","paused":true}]}`
	req, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/agents/chewie", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testAPIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PATCH: %v", err)
	}
	defer resp.Body.Close()
	got := readAll(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(got, `"paused":true`) {
		t.Fatalf("status %d body %s, want the job returned paused", resp.StatusCode, got)
	}
}
