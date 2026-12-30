package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"
)

func permissionModeAgent(t *testing.T, s *Server) kyberv1.Agent {
	t.Helper()
	var got kyberv1.Agent
	if err := s.K8sClient.Get(context.Background(), types.NamespacedName{Namespace: fdNS, Name: "wedge"}, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// The mode is a launch argument: a running agent restarts to apply it, a
// stopped one is left stopped and picks it up at its next start.
func TestSetPermissionModeAppliesAndResets(t *testing.T) {
	for _, tc := range []struct {
		phase   kyberv1.AgentPhase
		restart bool
	}{
		{kyberv1.AgentPhaseRunning, true},
		{kyberv1.AgentPhaseStopped, false},
	} {
		t.Run(string(tc.phase), func(t *testing.T) {
			s := newSetModelServer(t, nil)
			effortTestAgent(t, s, tc.phase, "")
			rr := effortTestRequest(s, http.MethodPost, "/api/v1/agents/wedge/set-permission-mode", `{"permissionMode":"auto"}`)
			if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"permissionMode":"auto"`) {
				t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
			}
			got := permissionModeAgent(t, s)
			if got.Spec.PermissionMode != kyberv1.PermissionModeAuto {
				t.Fatalf("permission mode = %q, want auto", got.Spec.PermissionMode)
			}
			if restarting := got.Spec.DesiredPhase == kyberv1.AgentPhaseRestarting; restarting != tc.restart {
				t.Fatalf("desiredPhase = %q, restart wanted = %v", got.Spec.DesiredPhase, tc.restart)
			}
			rr = effortTestRequest(s, http.MethodPost, "/api/v1/agents/wedge/set-permission-mode", `{"permissionMode":""}`)
			if rr.Code != 200 || strings.Contains(rr.Body.String(), `"permissionMode"`) {
				t.Fatalf("reset: status=%d body=%s", rr.Code, rr.Body.String())
			}
			if got := permissionModeAgent(t, s); got.Spec.PermissionMode != "" {
				t.Fatalf("permission mode after reset = %q, want empty", got.Spec.PermissionMode)
			}
		})
	}
}

func TestSetPermissionModeRejectsBadInput(t *testing.T) {
	for name, body := range map[string]string{
		"unknown mode":  `{"permissionMode":"bypassPermissions"}`,
		"missing field": `{}`,
		"unknown field": `{"permissionMode":"auto","force":true}`,
		"not a string":  `{"permissionMode":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			s := newSetModelServer(t, nil)
			effortTestAgent(t, s, kyberv1.AgentPhaseRunning, "")
			rr := effortTestRequest(s, http.MethodPost, "/api/v1/agents/wedge/set-permission-mode", body)
			if rr.Code != 400 {
				t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
			}
			if got := permissionModeAgent(t, s); got.Spec.PermissionMode != "" || got.Spec.DesiredPhase == kyberv1.AgentPhaseRestarting {
				t.Fatalf("rejected request changed the agent: %+v", got.Spec)
			}
		})
	}
}

// A runtime with no reviewed mode ignores the field, so accepting "auto"
// there would leave an operator believing an unreviewed agent is reviewed.
func TestPermissionModeAutoOnlyWhereTheRuntimeDeclaresIt(t *testing.T) {
	for _, runtime := range []string{"codex", "hermes", "no-such-runtime"} {
		if msg := validatePermissionMode(runtime, kyberv1.PermissionModeAuto); msg == "" {
			t.Errorf("%s accepted auto", runtime)
		}
		if msg := validatePermissionMode(runtime, ""); msg != "" {
			t.Errorf("%s refused the default: %s", runtime, msg)
		}
	}
	if msg := validatePermissionMode("claude-code", kyberv1.PermissionModeAuto); msg != "" {
		t.Errorf("claude-code refused auto: %s", msg)
	}

	s := newSetModelServer(t, nil)
	agent := effortTestAgent(t, s, kyberv1.AgentPhaseRunning, "")
	agent.Spec.Runtime = "codex"
	if err := s.K8sClient.Update(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	rr := effortTestRequest(s, http.MethodPost, "/api/v1/agents/wedge/set-permission-mode", `{"permissionMode":"auto"}`)
	if rr.Code != 400 || !strings.Contains(rr.Body.String(), "no reviewed permission mode") {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if got := permissionModeAgent(t, s); got.Spec.PermissionMode != "" {
		t.Fatalf("permission mode = %q, want empty", got.Spec.PermissionMode)
	}
}

// The general update path must not become a second way to set it.
func TestUpdateAgentRefusesPermissionMode(t *testing.T) {
	s := newSetModelServer(t, nil)
	effortTestAgent(t, s, kyberv1.AgentPhaseRunning, "")
	for _, method := range []string{http.MethodPatch, http.MethodPut} {
		rr := effortTestRequest(s, method, "/api/v1/agents/wedge", `{"permissionMode":"auto"}`)
		if rr.Code == 200 {
			t.Fatalf("%s accepted permissionMode: %s", method, rr.Body.String())
		}
	}
	if got := permissionModeAgent(t, s); got.Spec.PermissionMode != "" {
		t.Fatalf("permission mode = %q, want empty", got.Spec.PermissionMode)
	}
}

// A runtime image built before the setting existed ignores it and launches
// unreviewed. A new "auto" needs the first-party image built from this
// control plane's source; a reset is always allowed.
func TestSetPermissionModeNeedsAMatchingRuntimeImage(t *testing.T) {
	s := newSetModelServer(t, nil)
	effortTestAgent(t, s, kyberv1.AgentPhaseRunning, "")
	s.RuntimeImages["claude-code"] = "ghcr.io/matty-v/kyber-claude-code:2222222222222222222222222222222222222222"
	rr := effortTestRequest(s, http.MethodPost, "/api/v1/agents/wedge/set-permission-mode", `{"permissionMode":"auto"}`)
	if rr.Code != 400 || !strings.Contains(rr.Body.String(), "update the runtime images") {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if got := permissionModeAgent(t, s); got.Spec.PermissionMode != "" {
		t.Fatalf("permission mode = %q, want empty", got.Spec.PermissionMode)
	}

	agent := permissionModeAgent(t, s)
	agent.Spec.PermissionMode = kyberv1.PermissionModeAuto
	if err := s.K8sClient.Update(context.Background(), &agent); err != nil {
		t.Fatal(err)
	}
	rr = effortTestRequest(s, http.MethodPost, "/api/v1/agents/wedge/set-permission-mode", `{"permissionMode":""}`)
	if rr.Code != 200 {
		t.Fatalf("reset: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if got := permissionModeAgent(t, s); got.Spec.PermissionMode != "" {
		t.Fatalf("permission mode after reset = %q, want empty", got.Spec.PermissionMode)
	}
}
