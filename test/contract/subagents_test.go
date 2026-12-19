//go:build integration

package contract

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/matty-v/kyber/internal/testutil"
	"github.com/matty-v/kyber/pkg/api"
	"github.com/matty-v/kyber/pkg/subagents"
)

func subagentContractPod(name string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "agent-" + name, Namespace: contractNS, UID: "contract-pod"},
		Spec: corev1.PodSpec{
			Containers:     []corev1.Container{{Name: "agent"}},
			InitContainers: []corev1.Container{{Name: subagents.ContainerName}},
		},
		Status: corev1.PodStatus{
			Phase:                 corev1.PodRunning,
			ContainerStatuses:     []corev1.ContainerStatus{{Name: "agent", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC))}}}},
			InitContainerStatuses: []corev1.ContainerStatus{{Name: subagents.ContainerName, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}},
		},
	}
}

// TestContract_AgentSubagents validates the live subagent list and steps
// (MAT-231) against openapi.yaml. The in-pod reader is replaced by canned
// documents of the shape it prints.
func TestContract_AgentSubagents(t *testing.T) {
	claude := sampleAgentObj("vader")
	codex := sampleAgentObj("rey")
	codex.Spec.Runtime = "codex"
	idle := sampleAgentObj("finn")
	objs := []client.Object{claude, subagentContractPod("vader"), codex, subagentContractPod("rey"), idle}

	reader := func(_ context.Context, _, _ string, argv []string, _ io.Reader) ([]byte, []byte, error) {
		if argv[4] == "list" {
			return []byte(`{"turnStartedAt":"2026-12-19T09:10:00.000Z","harnessStartedAt":null,"truncated":false,"subagents":[` +
				`{"id":"a1b2c3","type":"Explore","task":"find the retry counter","depth":0,"startedAt":"2026-12-19T09:11:00.000Z","lastActivityAt":"2026-12-19T09:12:00.000Z","toolCalls":9,"state":"running"},` +
				`{"id":"d4e5","type":null,"task":null,"depth":1,"startedAt":null,"lastActivityAt":null,"toolCalls":0,"state":"ended"}]}`), nil, nil
		}
		if argv[6] == "999" {
			return []byte(`{"error":"cursor_out_of_range"}`), nil, nil
		}
		if argv[6] == "4096" {
			return []byte(`{"records":[{"type":"user","message":{"content":"x"}}],"nextCursor":4200,"more":false,"omitted":1,"finished":true}`), nil, nil
		}
		return []byte(`{"records":[{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{}}]}}],"nextCursor":2048,"more":false,"omitted":0,"finished":false}`), nil, nil
	}
	srv := &api.Server{SecurityAudit: testutil.NewSecurityAudit(),
		K8sClient:    fake.NewClientBuilder().WithScheme(newContractScheme(t)).WithObjects(objs...).Build(),
		APIKey:       contractAPIKey,
		Namespace:    contractNS,
		SubagentExec: reader,
	}
	h := srv.BuildHandler()

	for _, tc := range []struct {
		name string
		path string
		want int
	}{
		{"list", "/api/v1/agents/vader/subagents", http.StatusOK},
		{"steps", "/api/v1/agents/vader/subagents/a1b2c3/steps?after=1024", http.StatusOK},
		{"list not reported by runtime", "/api/v1/agents/rey/subagents", http.StatusOK},
		{"steps not reported by runtime", "/api/v1/agents/rey/subagents/a1b2c3/steps", http.StatusOK},
		{"no running pod", "/api/v1/agents/finn/subagents", http.StatusConflict},
		{"unknown agent", "/api/v1/agents/nobody/subagents", http.StatusNotFound},
		{"cursor past the end", "/api/v1/agents/vader/subagents/a1b2c3/steps?after=999", http.StatusConflict},
		{"stream on a runtime that does not report", "/api/v1/agents/rey/subagents?stream=1", http.StatusOK},
		{"stream before the agent runs", "/api/v1/agents/finn/subagents?stream=1", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := validateContract(t, h, authedReq(t, http.MethodGet, tc.path, nil))
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
		})
	}

	// Streams: the NDJSON body has no decoder in the validator, so validate
	// the request, the declared media type, and every line against its line
	// schema.
	t.Run("steps stream", func(t *testing.T) {
		lines := validateSubagentStream(t, h, "/api/v1/agents/vader/subagents/a1b2c3/steps?after=4096&stream=1", "SubagentStepsStreamLine", 0)
		if len(lines) != 2 || lines[0]["type"] != "steps" || lines[1]["type"] != "end" || lines[1]["reason"] != "finished" {
			t.Fatalf("steps stream lines = %v", lines)
		}
	})
	t.Run("list stream", func(t *testing.T) {
		lines := validateSubagentStream(t, h, "/api/v1/agents/vader/subagents?stream=1", "SubagentListStreamLine", 1)
		if len(lines) != 1 || lines[0]["type"] != "snapshot" {
			t.Fatalf("list stream lines = %v", lines)
		}
	})

	t.Run("malformed id", func(t *testing.T) {
		rr := validateContractResponseOnly(t, h, authedReq(t, http.MethodGet, "/api/v1/agents/vader/subagents/XYZ/steps", nil))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
		}
	})
}

// validateSubagentStream opens path over HTTP and validates the request, the
// response media type and each NDJSON line (all of them, or the first n when
// n > 0, after which the client disconnects).
func validateSubagentStream(t *testing.T, h http.Handler, path, lineSchema string, n int) []map[string]any {
	t.Helper()
	req := authedReq(t, http.MethodGet, path, nil)
	route, pathParams, err := openAPIRouter.FindRoute(req)
	if err != nil {
		t.Fatalf("FindRoute(%s): %v", path, err)
	}
	if err := openapi3filter.ValidateRequest(context.Background(), &openapi3filter.RequestValidationInput{
		Request: req, PathParams: pathParams, Route: route,
		Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc},
	}); err != nil {
		t.Errorf("request validation failed for %s: %v", path, err)
	}
	ok := route.Operation.Responses.Status(http.StatusOK)
	if ok == nil || ok.Value.Content.Get("application/x-ndjson") == nil {
		t.Fatalf("%s does not declare an application/x-ndjson 200", path)
	}
	schema := openAPIDoc.Components.Schemas[lineSchema]
	if schema == nil {
		t.Fatalf("no %s schema", lineSchema)
	}

	srv := httptest.NewServer(h)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	live, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
	live.Header = req.Header.Clone()
	resp, err := srv.Client().Do(live)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/x-ndjson" {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("stream %s: %d %s %s", path, resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	var lines []map[string]any
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		var v any
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			t.Fatalf("line %q is not JSON: %v", sc.Text(), err)
		}
		if err := schema.Value.VisitJSON(v); err != nil {
			t.Errorf("line %s does not match %s: %v", sc.Text(), lineSchema, err)
		}
		lines = append(lines, v.(map[string]any))
		if n > 0 && len(lines) == n {
			break
		}
	}
	return lines
}
