package api

import (
	"errors"
	"io"
	"net/http"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/limitstore"
	"github.com/matty-v/kyber/pkg/runtimes"
	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

// WithLimitStore wires the store behind
// POST /internal/agents/{name}/subscription-limits (MAT-237). Without it the
// route answers 503.
func WithLimitStore(store limitstore.Store) InternalServerOption {
	return func(s *InternalServer) { s.limitStore = store }
}

// handleSubscriptionLimitsPost handles
// POST /internal/agents/{name}/subscription-limits: an in-pod poller's
// subscription-limits report, forwarded by the status sidecar.
//
// agentName is the server-trusted name: handleAgentRoutes has already run
// authorizeAgentSelf, so a pod can only write its own record, and nothing in
// the body can name another agent. The handler validates the report, checks
// the Agent still exists and that its runtime declares the feature, stamps
// the Agent UID and observed-at, and replaces the agent's stored reading.
//
// Returns 204 on success, 400 for a malformed report, 404 when the Agent does
// not exist, 409 while it is being deleted, 413 for an oversized body, 422
// when its runtime does not declare subscription-limits, and 503 when the
// store or the Agent registry is unavailable.
func (s *InternalServer) handleSubscriptionLimitsPost(w http.ResponseWriter, r *http.Request, agentName string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.limitStore == nil || s.k8sClient == nil {
		http.Error(w, "not configured", http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, subscriptionlimits.MaxReportBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	report, err := subscriptionlimits.ParseReport(body)
	if err != nil {
		// The reason names only the offending field, never its content.
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Prefer the uncached reader the durable usage path uses, so the UID
	// stamped below is the current Agent's even right after a name is reused.
	reader := s.usageAgentReader
	if reader == nil {
		reader = s.k8sClient
	}
	agent := &kyberv1.Agent{}
	if err := reader.Get(r.Context(), types.NamespacedName{Namespace: s.namespace, Name: agentName}, agent); err != nil {
		if apierrors.IsNotFound(err) {
			http.Error(w, "agent not found", http.StatusNotFound)
			return
		}
		http.Error(w, "agent unavailable", http.StatusServiceUnavailable)
		return
	}
	if !agent.DeletionTimestamp.IsZero() {
		// The delete finalizer removes the stored reading; do not put one back.
		http.Error(w, "agent is being deleted", http.StatusConflict)
		return
	}
	if d, ok := runtimes.Describe(agent.Spec.Runtime); !ok || !d.Supports(runtimes.SubscriptionLimits) {
		http.Error(w, "subscription limits are not reported by this runtime", http.StatusUnprocessableEntity)
		return
	}
	reading := &subscriptionlimits.Reading{
		Provider:   report.Provider,
		Account:    report.Account,
		Limits:     report.Limits,
		AgentUID:   string(agent.UID),
		ObservedAt: time.Now().UTC(),
	}
	if err := s.limitStore.Put(r.Context(), agentName, reading); err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
