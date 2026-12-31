//go:build integration

package contract

import (
	"context"
	"io"
	"net/http"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/matty-v/kyber/internal/testutil"
	"github.com/matty-v/kyber/pkg/api"
)

// TestContract_AgentPermissionDenials validates the permission-denials read
// against openapi.yaml. The in-pod reader is replaced by canned documents of
// the shape it prints.
func TestContract_AgentPermissionDenials(t *testing.T) {
	codex := sampleAgentObj("rey")
	codex.Spec.Runtime = "codex"
	objs := []client.Object{sampleAgentObj("vader"), subagentContractPod("vader"), sampleAgentObj("leia"), subagentContractPod("leia"),
		codex, subagentContractPod("rey"), sampleAgentObj("finn")}

	reader := func(_ context.Context, pod, _ string, _ []string, _ io.Reader) ([]byte, []byte, error) {
		if pod == "agent-leia" {
			return []byte(`{"denials":[],"more":false}`), nil, nil
		}
		return []byte(`{"denials":[` +
			`{"at":"2026-12-30T19:12:52.000Z","kind":"approval","toolName":"Write","toolInput":"{\"file_path\":\"/synthetic\"}","reason":"Needed an approval."},` +
			`{"at":"2026-12-30T19:12:50.000Z","kind":"classifier","toolName":"Bash","toolInput":"{\"command\":\"synthetic\"}","reason":""}],"more":true}`), nil, nil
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
		{"two refusals", "/api/v1/agents/vader/permission-denials", http.StatusOK},
		{"nothing refused", "/api/v1/agents/leia/permission-denials", http.StatusOK},
		{"not reported by runtime", "/api/v1/agents/rey/permission-denials", http.StatusOK},
		{"no running pod", "/api/v1/agents/finn/permission-denials", http.StatusConflict},
		{"unknown agent", "/api/v1/agents/nobody/permission-denials", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := validateContract(t, h, authedReq(t, http.MethodGet, tc.path, nil))
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			if rr.Code == http.StatusOK && rr.Header().Get("Cache-Control") != "no-store" && tc.name != "not reported by runtime" {
				t.Fatalf("Cache-Control = %q", rr.Header().Get("Cache-Control"))
			}
		})
	}
}
