//go:build integration

package contract

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/matty-v/kyber/internal/testutil"
	"github.com/matty-v/kyber/pkg/api"
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
)

// TestContract_AgentMessageAndInterrupt validates POST …/message and POST
// …/interrupt against openapi.yaml. The in-pod script is replaced by canned
// output: its result is chosen by the agent's name.
func TestContract_AgentMessageAndInterrupt(t *testing.T) {
	hermes := sampleAgentObj("chewie")
	hermes.Spec.Runtime = "hermes"
	codex := sampleAgentObj("rey")
	codex.Spec.Runtime = "codex"
	hermes.Status.Phase, codex.Status.Phase = kyberv1.AgentPhaseRunning, kyberv1.AgentPhaseRunning
	objs := []client.Object{hermes, codex, sampleAgentObj("finn")}
	for _, name := range []string{"vader", "leia", "lando", "luke", "han", "poe", "yoda"} {
		agent := sampleAgentObj(name)
		agent.Status.Phase = kyberv1.AgentPhaseRunning
		objs = append(objs, agent)
	}

	script := func(_ context.Context, pod, mode, _ string, stdin io.Reader) ([]byte, []byte, error) {
		if _, err := io.ReadAll(stdin); err != nil {
			return nil, nil, err
		}
		switch pod {
		case "agent-leia":
			return []byte("dialog_open\n"), nil, nil
		case "agent-lando":
			return []byte("busy\n"), nil, nil
		case "agent-luke":
			return []byte("session_restart_in_progress\n"), nil, nil
		case "agent-poe":
			return []byte("agent_session_absent\n"), nil, nil
		case "agent-yoda":
			return []byte("failed\n"), nil, nil
		case "agent-han":
			return nil, []byte("runuser: failed to execute /usr/local/bin/kyber-session-input: No such file or directory\n"), errors.New("command terminated with exit code 127")
		case "agent-rey":
			if mode == "interrupt" {
				return []byte("not_working\n"), nil, nil
			}
		}
		if mode == "interrupt" {
			return []byte("interrupted\n"), nil, nil
		}
		return []byte("sent\n"), nil, nil
	}
	srv := &api.Server{SecurityAudit: testutil.NewSecurityAudit(),
		K8sClient:        fake.NewClientBuilder().WithScheme(newContractScheme(t)).WithObjects(objs...).Build(),
		APIKey:           contractAPIKey,
		Namespace:        contractNS,
		SessionInputExec: script,
	}
	h := srv.BuildHandler()

	message := map[string]any{"text": "Reply with only: KIWI\nand nothing else"}
	for _, tc := range []struct {
		name, agent, route string
		want               int
		code               string
	}{
		{"message sent", "vader", "message", http.StatusNoContent, ""},
		{"message sent on Codex", "rey", "message", http.StatusNoContent, ""},
		{"message: dialog open", "leia", "message", http.StatusConflict, "dialog_open"},
		{"message: busy", "lando", "message", http.StatusConflict, "busy"},
		{"message: session restarting", "luke", "message", http.StatusConflict, "session_restart_in_progress"},
		{"message: no session", "poe", "message", http.StatusConflict, "agent_session_absent"},
		{"message: agent not running", "finn", "message", http.StatusConflict, "agent_not_running"},
		{"message: unsupported runtime", "chewie", "message", http.StatusUnprocessableEntity, "unsupported"},
		{"message: failed", "yoda", "message", http.StatusInternalServerError, "failed"},
		{"message: image too old", "han", "message", http.StatusNotImplemented, "runtime_image_too_old"},
		{"message: unknown agent", "nobody", "message", http.StatusNotFound, "not_found"},
		{"interrupted", "vader", "interrupt", http.StatusNoContent, ""},
		{"interrupt: not working", "rey", "interrupt", http.StatusConflict, "not_working"},
		{"interrupt: dialog open", "leia", "interrupt", http.StatusConflict, "dialog_open"},
		{"interrupt: busy", "lando", "interrupt", http.StatusConflict, "busy"},
		{"interrupt: agent not running", "finn", "interrupt", http.StatusConflict, "agent_not_running"},
		{"interrupt: unsupported runtime", "chewie", "interrupt", http.StatusUnprocessableEntity, "unsupported"},
		{"interrupt: failed", "yoda", "interrupt", http.StatusInternalServerError, "failed"},
		{"interrupt: image too old", "han", "interrupt", http.StatusNotImplemented, "runtime_image_too_old"},
		{"interrupt: unknown agent", "nobody", "interrupt", http.StatusNotFound, "not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body any
			if tc.route == "message" {
				body = message
			}
			rr := validateContract(t, h, authedReq(t, http.MethodPost, "/api/v1/agents/"+tc.agent+"/"+tc.route, body))
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			if tc.code == "" {
				if rr.Body.Len() != 0 {
					t.Fatalf("a 204 with a body: %s", rr.Body.String())
				}
			} else if !strings.Contains(rr.Body.String(), `"`+tc.code+`"`) {
				t.Fatalf("want code %s: %s", tc.code, rr.Body.String())
			}
		})
	}

	for name, body := range map[string]any{
		"unknown field": map[string]any{"text": "hello", "runtime": "codex"},
		"no text":       map[string]any{},
		"blank text":    map[string]any{"text": " \n "},
		"text too long": map[string]any{"text": strings.Repeat("a", 4001)},
	} {
		t.Run("message bad body: "+name, func(t *testing.T) {
			rr := validateContractResponseOnly(t, h, authedReq(t, http.MethodPost, "/api/v1/agents/vader/message", body))
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
			}
		})
	}
}

// TestContract_AgentKey validates POST …/key against openapi.yaml. The
// in-pod script is replaced by canned output: its result is chosen by the
// agent's name.
func TestContract_AgentKey(t *testing.T) {
	hermes := sampleAgentObj("chewie")
	hermes.Spec.Runtime = "hermes"
	codex := sampleAgentObj("rey")
	codex.Spec.Runtime = "codex"
	hermes.Status.Phase, codex.Status.Phase = kyberv1.AgentPhaseRunning, kyberv1.AgentPhaseRunning
	objs := []client.Object{hermes, codex, sampleAgentObj("finn")}
	for _, name := range []string{"vader", "lando", "luke", "han", "poe", "yoda"} {
		agent := sampleAgentObj(name)
		agent.Status.Phase = kyberv1.AgentPhaseRunning
		objs = append(objs, agent)
	}

	var stdins []string
	script := func(_ context.Context, pod, mode, _ string, stdin io.Reader) ([]byte, []byte, error) {
		body, err := io.ReadAll(stdin)
		if err != nil {
			return nil, nil, err
		}
		if mode != "key" {
			return []byte("failed\n"), nil, nil
		}
		stdins = append(stdins, string(body))
		switch pod {
		case "agent-lando":
			return []byte("busy\n"), nil, nil
		case "agent-luke":
			return []byte("session_restart_in_progress\n"), nil, nil
		case "agent-poe":
			return []byte("agent_session_absent\n"), nil, nil
		case "agent-yoda":
			return []byte("failed\n"), nil, nil
		case "agent-han":
			return nil, []byte("runuser: failed to execute /usr/local/bin/kyber-session-input: No such file or directory\n"), errors.New("command terminated with exit code 127")
		}
		return []byte("sent\n"), nil, nil
	}
	srv := &api.Server{SecurityAudit: testutil.NewSecurityAudit(),
		K8sClient:        fake.NewClientBuilder().WithScheme(newContractScheme(t)).WithObjects(objs...).Build(),
		APIKey:           contractAPIKey,
		Namespace:        contractNS,
		SessionInputExec: script,
	}
	h := srv.BuildHandler()

	for _, tc := range []struct {
		name, agent, key string
		want             int
		code             string
	}{
		{"enter sent", "vader", "enter", http.StatusNoContent, ""},
		{"escape sent", "vader", "escape", http.StatusNoContent, ""},
		{"a digit sent", "vader", "2", http.StatusNoContent, ""},
		{"sent on Codex", "rey", "down", http.StatusNoContent, ""},
		{"busy", "lando", "enter", http.StatusConflict, "busy"},
		{"session restarting", "luke", "enter", http.StatusConflict, "session_restart_in_progress"},
		{"no session", "poe", "enter", http.StatusConflict, "agent_session_absent"},
		{"agent not running", "finn", "enter", http.StatusConflict, "agent_not_running"},
		{"unsupported runtime", "chewie", "enter", http.StatusUnprocessableEntity, "unsupported"},
		{"failed", "yoda", "enter", http.StatusInternalServerError, "failed"},
		{"image too old", "han", "enter", http.StatusNotImplemented, "runtime_image_too_old"},
		{"unknown agent", "nobody", "enter", http.StatusNotFound, "not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdins = nil
			rr := validateContract(t, h, authedReq(t, http.MethodPost, "/api/v1/agents/"+tc.agent+"/key", map[string]any{"key": tc.key}))
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			if tc.code == "" {
				if rr.Body.Len() != 0 {
					t.Fatalf("a 204 with a body: %s", rr.Body.String())
				}
				if len(stdins) != 1 || stdins[0] != tc.key {
					t.Fatalf("the script was given %q, want only %q", stdins, tc.key)
				}
			} else if !strings.Contains(rr.Body.String(), `"`+tc.code+`"`) {
				t.Fatalf("want code %s: %s", tc.code, rr.Body.String())
			}
		})
	}

	for name, body := range map[string]any{
		"unknown field":    map[string]any{"key": "enter", "text": "hello"},
		"no key":           map[string]any{},
		"a key not listed": map[string]any{"key": "q"},
		"text":             map[string]any{"key": "yes please"},
		"a message's body": map[string]any{"text": "hello"},
	} {
		t.Run("bad body: "+name, func(t *testing.T) {
			stdins = nil
			rr := validateContractResponseOnly(t, h, authedReq(t, http.MethodPost, "/api/v1/agents/vader/key", body))
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
			}
			if len(stdins) != 0 {
				t.Fatal("the script ran for a body that is not a key")
			}
		})
	}
}
