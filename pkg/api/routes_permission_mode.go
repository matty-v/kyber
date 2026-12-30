package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/reasoningeffort"
	"github.com/matty-v/kyber/pkg/runtimes"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// validatePermissionMode returns why mode cannot be set on an agent of this
// runtime, or "" when it can. Empty (the runtime's default) is always valid.
func validatePermissionMode(runtime, mode string) string {
	switch mode {
	case "":
		return ""
	case kyberv1.PermissionModeAuto:
	default:
		return `permission mode must be "auto" or empty`
	}
	d, ok := runtimes.Describe(runtime)
	if !ok || !d.Supports(runtimes.AutoPermissionMode) {
		name := runtime
		if ok {
			name = d.Name
		}
		return fmt.Sprintf("%s has no reviewed permission mode in Kyber", name)
	}
	return ""
}

// permissionModeImageProblem returns why this installation's runtime image
// cannot be trusted to honour mode, or "" when it can. An image built before
// the setting existed ignores KYBER_PERMISSION_MODE and launches unreviewed,
// so a new "auto" is accepted only when the configured image is the
// first-party one built from this control plane's source. Resetting to the
// default is always allowed.
func (s *Server) permissionModeImageProblem(runtime, mode string) string {
	if mode == "" || reasoningeffort.SourceImageSupported(runtime, s.RuntimeImages[runtime], s.BuildSHA) {
		return ""
	}
	return "this installation's runtime image may not support the permission mode setting; update the runtime images to match the control plane"
}

// setAgentPermissionMode is POST /api/v1/agents/{name}/set-permission-mode
// with {"permissionMode":"auto"} or {"permissionMode":""} (reset to the
// runtime's default). The mode is a launch argument, so a running agent is
// restarted to apply it; a stopped one picks it up at its next start.
func (s *Server) setAgentPermissionMode(w http.ResponseWriter, r *http.Request, name string) {
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	var req struct {
		PermissionMode *string `json:"permissionMode"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.PermissionMode == nil {
		writeJSONErrorWithField(w, 400, "VALIDATION_ERROR", "permissionMode must be an explicit string; use empty to reset", "permissionMode")
		return
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		writeJSONError(w, 400, "bad_request", "expected one JSON object")
		return
	}
	if !s.requireManagementAudit(w, r, "lifecycle:write", "agent", name, ScopeLifecycleWrite, false) {
		return
	}
	var agent kyberv1.Agent
	if err := s.K8sClient.Get(r.Context(), types.NamespacedName{Namespace: s.Namespace, Name: name}, &agent); err != nil {
		writeJSONError(w, 404, "not_found", "agent unavailable")
		return
	}
	if agent.DeletionTimestamp != nil {
		writeJSONError(w, 409, "conflict", "agent is being deleted")
		return
	}
	if agent.Spec.PermissionMode == *req.PermissionMode {
		completeManagementMutation(r, "lifecycle:write")
		writeJSON(w, 200, agentToResponse(&agent))
		return
	}
	if msg := validatePermissionMode(agent.Spec.Runtime, *req.PermissionMode); msg != "" {
		writeJSONErrorWithField(w, 400, "VALIDATION_ERROR", msg, "permissionMode")
		return
	}
	if msg := s.permissionModeImageProblem(agent.Spec.Runtime, *req.PermissionMode); msg != "" {
		writeJSONErrorWithField(w, 400, "VALIDATION_ERROR", msg, "permissionMode")
		return
	}
	patch := client.MergeFromWithOptions(agent.DeepCopy(), client.MergeFromWithOptimisticLock{})
	agent.Spec.PermissionMode = *req.PermissionMode
	if agent.Status.Phase == kyberv1.AgentPhaseFailed {
		if agent.Annotations == nil {
			agent.Annotations = map[string]string{}
		}
		// Same rule as set-effort: a configuration edit does not grant a
		// Failed agent a fresh restart budget.
		agent.Annotations[kyberv1.AnnotationPassiveConfigGeneration] = strconv.FormatInt(agent.Generation+1, 10)
	}
	// An observed Running phase can still have a Stop/NeedsAuth intent queued.
	// A configuration edit must not revive the Agent or override that request.
	runnableIntent := agent.Spec.DesiredPhase == "" || agent.Spec.DesiredPhase == kyberv1.AgentPhaseRunning || agent.Spec.DesiredPhase == kyberv1.AgentPhaseRestarting
	if !archiveHeld(&agent) && runnableIntent {
		switch agent.Status.Phase {
		case kyberv1.AgentPhaseRunning, kyberv1.AgentPhaseStarting, kyberv1.AgentPhaseRestarting:
			agent.Spec.DesiredPhase = kyberv1.AgentPhaseRestarting
		}
	}
	beginManagementMutation(r)
	if err := s.K8sClient.Patch(r.Context(), &agent, patch); err != nil {
		if k8serrors.IsConflict(err) {
			writeJSONError(w, 409, "conflict", "agent changed; refresh before applying the permission mode")
			return
		}
		writeJSONError(w, 500, "internal_error", "could not update the permission mode")
		return
	}
	completeManagementMutation(r, "lifecycle:write")
	writeJSON(w, 200, agentToResponse(&agent))
}
