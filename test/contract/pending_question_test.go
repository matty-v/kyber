//go:build integration

package contract

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/matty-v/kyber/internal/testutil"
	"github.com/matty-v/kyber/pkg/api"
)

// TestContract_AgentPendingQuestion validates the pending-question read
// against openapi.yaml. The in-pod reader is replaced by canned documents of
// the shape it prints.
func TestContract_AgentPendingQuestion(t *testing.T) {
	asking := sampleAgentObj("vader")
	codex := sampleAgentObj("rey")
	codex.Spec.Runtime = "codex"
	quiet := sampleAgentObj("leia")
	hermes := sampleAgentObj("chewie")
	hermes.Spec.Runtime = "hermes"
	idle := sampleAgentObj("finn")
	waiting := sampleAgentObj("lando")
	objs := []client.Object{waiting, subagentContractPod("lando"), asking, subagentContractPod("vader"), codex, subagentContractPod("rey"), quiet, subagentContractPod("leia"),
		hermes, subagentContractPod("chewie"), idle}

	reader := func(_ context.Context, pod, _ string, argv []string, _ io.Reader) ([]byte, []byte, error) {
		switch {
		case pod == "agent-leia":
			return []byte(`{"pending":false}`), nil, nil
		case pod == "agent-lando":
			// Waiting for input, question not readable: no text at all.
			return []byte(`{"pending":true,"id":"wait-11111111-2222-3333-4444-555555555555","kind":"other","questions":[]}`), nil, nil
		case pod == "agent-rey":
			// Codex is read by its own reader; the id is the call id.
			if len(argv) < 2 || argv[len(argv)-2] != "codex" {
				return nil, nil, errors.New("a Codex agent was not read by the Codex reader")
			}
			return []byte(`{"pending":true,"id":"call_0123456789abcdef","kind":"question","askedAt":"2026-12-28T20:11:30.704Z","questions":[` +
				`{"text":"Which synthetic shape?","header":"Shape","options":[{"label":"Square"},{"label":"Circle"}],"multiSelect":false}]}`), nil, nil
		}
		return []byte(`{"pending":true,"id":"toolu_01SyntheticAsk","kind":"question","askedAt":"2026-12-28T20:11:30.704Z","questions":[` +
			`{"text":"Which synthetic colour?","header":"Colour","options":[{"label":"Teal","description":"Pick teal"},{"label":"Plum","description":"Pick plum"}],"multiSelect":false},` +
			`{"text":"Which synthetic toppings?","options":[],"multiSelect":true}]}`), nil, nil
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
		{"pending on Claude Code", "/api/v1/agents/vader/pending-question", http.StatusOK},
		{"waiting, question not readable", "/api/v1/agents/lando/pending-question", http.StatusOK},
		{"pending on Codex", "/api/v1/agents/rey/pending-question", http.StatusOK},
		{"nothing pending", "/api/v1/agents/leia/pending-question", http.StatusOK},
		{"not reported by runtime", "/api/v1/agents/chewie/pending-question", http.StatusOK},
		{"no running pod", "/api/v1/agents/finn/pending-question", http.StatusConflict},
		{"unknown agent", "/api/v1/agents/nobody/pending-question", http.StatusNotFound},
		{"stream on a runtime that is not read", "/api/v1/agents/chewie/pending-question?stream=1", http.StatusOK},
		{"stream before the agent runs", "/api/v1/agents/finn/pending-question?stream=1", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := validateContract(t, h, authedReq(t, http.MethodGet, tc.path, nil))
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
		})
	}

	t.Run("stream", func(t *testing.T) {
		lines := validateSubagentStream(t, h, "/api/v1/agents/vader/pending-question?stream=1", "PendingQuestionStreamLine", 1)
		if len(lines) != 1 || lines[0]["type"] != "snapshot" || lines[0]["pending"] != true {
			t.Fatalf("stream lines = %v", lines)
		}
	})
	t.Run("stream while waiting without a readable question", func(t *testing.T) {
		lines := validateSubagentStream(t, h, "/api/v1/agents/lando/pending-question?stream=1", "PendingQuestionStreamLine", 1)
		if len(lines) != 1 || lines[0]["type"] != "snapshot" || lines[0]["pending"] != true || lines[0]["kind"] != "other" || lines[0]["questions"] != nil || lines[0]["askedAt"] != nil {
			t.Fatalf("stream lines = %v", lines)
		}
	})
	t.Run("stream with nothing pending", func(t *testing.T) {
		lines := validateSubagentStream(t, h, "/api/v1/agents/leia/pending-question?stream=1", "PendingQuestionStreamLine", 1)
		if len(lines) != 1 || lines[0]["type"] != "snapshot" || lines[0]["pending"] != false {
			t.Fatalf("stream lines = %v", lines)
		}
	})

	t.Run("bad stream value", func(t *testing.T) {
		rr := validateContractResponseOnly(t, h, authedReq(t, http.MethodGet, "/api/v1/agents/vader/pending-question?stream=yes", nil))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
		}
	})
}
