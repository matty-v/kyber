package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/runtimes"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var permissionModeName = regexp.MustCompile(`^[A-Za-z]{1,32}$`)

// handlePermissionModeReport records which permission mode the agent's
// harness says it is running in (MAT-267). The pod's prompt hook sends it
// once per pod and observed mode. A harness that is not in the configured
// mode sets PermissionModeNotApplied; one that is clears it.
//
// The report is evidence from inside the agent's pod, so it can only move
// that one condition, only for the current pod, and only while the mode it
// names is still the configured one.
func (s *InternalServer) handlePermissionModeReport(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if s.k8sClient == nil {
		http.Error(w, "not configured", 503)
		return
	}
	var body struct {
		Configured string `json:"configured"`
		Actual     string `json:"actual"`
		PodUID     string `json:"podUID"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil || dec.Decode(&struct{}{}) != io.EOF ||
		!permissionModeName.MatchString(body.Configured) || !permissionModeName.MatchString(body.Actual) ||
		body.PodUID == "" || len(body.PodUID) > 128 {
		http.Error(w, "invalid permission mode report", 400)
		return
	}
	reader := s.usageAgentReader
	if reader == nil {
		reader = s.k8sClient
	}
	agent := &kyberv1.Agent{}
	if reader.Get(r.Context(), types.NamespacedName{Namespace: s.namespace, Name: name}, agent) != nil {
		http.Error(w, "agent unavailable", 404)
		return
	}
	if d, ok := runtimes.Describe(agent.Spec.Runtime); !ok || !d.Supports(runtimes.AutoPermissionMode) {
		http.Error(w, "runtime has no permission mode", 409)
		return
	}
	if agent.Spec.PermissionMode != body.Configured {
		http.Error(w, "stale permission mode report", 409)
		return
	}
	pod := &corev1.Pod{}
	if agent.Status.PodName == "" || reader.Get(r.Context(), types.NamespacedName{Namespace: s.namespace, Name: agent.Status.PodName}, pod) != nil || string(pod.UID) != body.PodUID {
		http.Error(w, "stale pod report", 409)
		return
	}
	before := agent.DeepCopy()
	changed := false
	if body.Actual == body.Configured {
		changed = meta.RemoveStatusCondition(&agent.Status.Conditions, kyberv1.AgentConditionPermissionModeNotApplied)
	} else {
		changed = meta.SetStatusCondition(&agent.Status.Conditions, metav1.Condition{
			Type:               kyberv1.AgentConditionPermissionModeNotApplied,
			Status:             metav1.ConditionTrue,
			Reason:             "HarnessInOtherMode",
			ObservedGeneration: agent.Generation,
			Message: fmt.Sprintf("The harness is running in its %q permission mode, not %q. It may have declined the mode (a model that does not support it, or the mode is disabled for this account), or the mode was changed in the terminal. Actions that need approval are denied while prompts are suppressed.",
				body.Actual, body.Configured),
		})
	}
	if changed {
		if s.k8sClient.Status().Patch(r.Context(), agent, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})) != nil {
			http.Error(w, "permission mode update unavailable", 503)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
