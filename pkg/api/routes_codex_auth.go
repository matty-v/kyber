package api

import (
	"log/slog"
	"net/http"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/runtimes"
)

// handleCodexDeviceAuth discards a Codex subscription credential and starts a
// fresh in-pod `codex login --device-auth` attempt. The placeholder Secret is
// intentional: its new resourceVersion opens the NeedsAuth recovery gate, and
// start-codex.sh replaces {} through the interactive device flow. The existing
// Codex credential syncer then persists the resulting auth.json back here.
func (s *Server) handleCodexDeviceAuth(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}

	agent := &kyberv1.Agent{}
	key := types.NamespacedName{Name: name, Namespace: s.Namespace}
	if err := s.K8sClient.Get(r.Context(), key, agent); err != nil {
		if k8serrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "not_found", "agent '"+name+"' not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to get agent")
		return
	}
	descriptor, _ := runtimes.Describe(agent.Spec.Runtime)
	mode, _ := descriptor.Auth(agent.Spec.Secrets.AuthType)
	if mode.Flow != "device-code" {
		writeJSONErrorWithField(w, http.StatusConflict, "invalid_auth_mode",
			"device auth is available only for Codex agents using a ChatGPT subscription", "secrets.authType")
		return
	}
	if !s.authorizePhase(w, r, name, kyberv1.AgentPhaseRunning) {
		return
	}
	if agent.Spec.Inference != nil {
		writeJSONError(w, http.StatusConflict, "custom_inference", "agent uses a custom inference credential; update that Secret and retry startup")
		return
	}

	strategy, ok := runtimes.AuthenticationFor(agent.Spec.Runtime)
	if !ok {
		writeJSONError(w, 501, "auth_unsupported", "runtime authentication unavailable")
		return
	}
	credentials, prepareErr := strategy.Prepare(r.Context(), agent.Spec.Secrets.AuthType, runtimes.AuthInput{}, runtimes.AuthOptions{})
	if prepareErr != nil || len(credentials) != 1 || credentials[0].Suffix != mode.SecretSuffix {
		writeJSONError(w, 502, "auth_reset_failed", "runtime could not prepare device authentication")
		return
	}
	secret := &corev1.Secret{}
	secretKey := types.NamespacedName{Name: runtimes.CredentialName(agent.Spec.Runtime, name, agent.Spec.Secrets.AuthType), Namespace: s.Namespace}
	err := s.K8sClient.Get(r.Context(), secretKey, secret)
	switch {
	case k8serrors.IsNotFound(err):
		secret = newAgentCredentialSecret(secretKey, agent, credentials[0].Data)
		if err := s.K8sClient.Create(r.Context(), secret); err != nil {
			slog.Error("failed to create codex auth secret", "name", name, "error", err)
			writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to start Codex device auth")
			return
		}
	case err != nil:
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to read Codex auth secret")
		return
	default:
		secret.Data = credentials[0].Data
		if err := s.K8sClient.Update(r.Context(), secret); err != nil {
			slog.Error("failed to reset codex auth secret", "name", name, "error", err)
			writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to start Codex device auth")
			return
		}
	}

	// Re-arm the recovery gate BEFORE the spec patch, exactly as an explicit
	// Start does. Writing {} above is not enough on its own: on every retry the
	// Secret already holds {}, Kubernetes does not bump resourceVersion for a
	// byte-identical update, and the controller's claim still matches — so the
	// gate stays shut and this endpoint becomes a silent no-op that still
	// answers 204. See rearmRecoveryGate for the full reasoning.
	if err := s.rearmRecoveryGate(r.Context(), agent); err != nil {
		slog.Error("failed to clear recovery input", "name", name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to start Codex device auth")
		return
	}

	current := &kyberv1.Agent{}
	if err := s.K8sClient.Get(r.Context(), key, current); err != nil ||
		current.UID != agent.UID || current.Spec.Runtime != agent.Spec.Runtime || current.Spec.Secrets.AuthType != agent.Spec.Secrets.AuthType ||
		current.Spec.DesiredPhase == kyberv1.AgentPhaseStopped || current.Spec.DesiredPhase == kyberv1.AgentPhaseRestarting {
		writeJSONError(w, http.StatusConflict, "agent_changed", "agent changed during authorization; retry")
		return
	}
	// The credential is saved; starting waits for the disk archive job.
	if rejectArchiveHeld(w, current) {
		return
	}
	patch := client.MergeFromWithOptions(current.DeepCopy(), client.MergeFromWithOptimisticLock{})
	current.Spec.DesiredPhase = kyberv1.AgentPhaseRunning
	// Codex starts the device login only at boot. An agent that was Running
	// when this was asked for has a live pod that would never see the reset
	// Secret, so the call answered 204 and nothing happened (MAT-244, as
	// MAT-221 fixed for Claude Code). Restart it, the way POST /restart does.
	if agent.Status.Phase == kyberv1.AgentPhaseRunning && current.Status.Phase == kyberv1.AgentPhaseRunning {
		current.Spec.DesiredPhase = kyberv1.AgentPhaseRestarting
	}
	if err := s.K8sClient.Patch(r.Context(), current, patch); err != nil {
		writeJSONError(w, http.StatusConflict, "agent_changed", "agent changed during authorization; retry")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
