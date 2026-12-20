package api

import (
	"net/http"
	"sort"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

// subscriptionLimitsResponse is the body of GET /api/v1/usage/limits.
type subscriptionLimitsResponse struct {
	Subscriptions []subscriptionView `json:"subscriptions"`
}

// subscriptionView is one provider account, shared by one or more agents.
type subscriptionView struct {
	Provider subscriptionlimits.Provider `json:"provider"`
	Account  subscriptionlimits.Account  `json:"account"`
	Limits   []subscriptionLimitView     `json:"limits"`
	// ObservedAt and SourceAgent describe the freshest reading among Agents.
	ObservedAt  time.Time `json:"observedAt"`
	SourceAgent string    `json:"sourceAgent"`
	// Agents are the agents on this subscription that the caller may access.
	Agents []string `json:"agents"`
}

type subscriptionLimitView struct {
	Kind          subscriptionlimits.Kind `json:"kind"`
	Scope         string                  `json:"scope,omitempty"`
	PercentUsed   float64                 `json:"percentUsed"`
	ResetsAt      *time.Time              `json:"resetsAt,omitempty"`
	WindowMinutes int                     `json:"windowMinutes,omitempty"`
	// Stale is true once ResetsAt has passed: the window has reset since the
	// reading, so PercentUsed is out of date until the next reading.
	Stale bool `json:"stale"`
}

// handleUsageLimits serves GET /api/v1/usage/limits (MAT-237): the latest
// subscription-limits reading per provider account.
//
// It requires usage:read and applies the same Agent-access rule as the other
// usage routes: only readings from agents in the caller's agentResources are
// considered at all, so a subscription the caller can reach through no agent
// does not appear, and the agents list never names an agent the caller cannot
// access. Agents whose operator turned subscription usage storage off are
// left out. Readings are matched to the current Agent by UID, so a reading left
// by a deleted agent is never shown for a later agent of the same name.
func (s *Server) handleUsageLimits(w http.ResponseWriter, r *http.Request) {
	// The response carries account emails.
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if !s.requireScope(w, r, "", "usage-limits-read", ScopeUsageRead) {
		return
	}
	if s.LimitStore == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "limits_unavailable", "subscription limits storage unavailable")
		return
	}
	caller := callerFrom(r.Context())
	if caller == nil {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	reader := s.APIReader
	if reader == nil {
		reader = s.K8sClient
	}
	if reader == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "agent_unavailable", "agent registry unavailable")
		return
	}
	list := &kyberv1.AgentList{}
	if err := reader.List(r.Context(), list, client.InNamespace(s.Namespace)); err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "agent_unavailable", "agent registry unavailable")
		return
	}
	uids := make(map[string]string, len(list.Items))
	names := make([]string, 0, len(list.Items))
	for i := range list.Items {
		agent := &list.Items[i]
		if !agent.DeletionTimestamp.IsZero() || !caller.AgentResources.Has(s.Namespace+"/"+agent.Name) {
			continue
		}
		if !agent.SubscriptionUsageEnabled() {
			// Opted out by the operator: never shown, even if a reading has
			// not been deleted yet.
			continue
		}
		uids[agent.Name] = string(agent.UID)
		names = append(names, agent.Name)
	}
	sort.Strings(names)
	readings, err := s.LimitStore.GetMany(r.Context(), names)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "limits_unavailable", "subscription limits storage unavailable")
		return
	}
	now := time.Now()
	type subscriptionKey struct {
		provider subscriptionlimits.Provider
		email    string
	}
	groups := map[subscriptionKey]*subscriptionView{}
	freshest := map[subscriptionKey]*subscriptionlimits.Reading{}
	for _, name := range names { // sorted, so ties and agent lists are stable
		reading := readings[name]
		if reading == nil || reading.AgentUID != uids[name] {
			continue
		}
		key := subscriptionKey{reading.Provider, reading.Account.Email}
		view := groups[key]
		if view == nil {
			view = &subscriptionView{Provider: reading.Provider}
			groups[key] = view
		}
		view.Agents = append(view.Agents, name)
		if best := freshest[key]; best == nil || reading.ObservedAt.After(best.ObservedAt) {
			freshest[key] = reading
			view.SourceAgent = name
		}
	}
	response := subscriptionLimitsResponse{Subscriptions: make([]subscriptionView, 0, len(groups))}
	for key, view := range groups {
		reading := freshest[key]
		view.Account = reading.Account
		view.ObservedAt = reading.ObservedAt.UTC()
		view.Limits = make([]subscriptionLimitView, 0, len(reading.Limits))
		for _, limit := range reading.Limits {
			view.Limits = append(view.Limits, subscriptionLimitView{
				Kind: limit.Kind, Scope: limit.Scope, PercentUsed: limit.PercentUsed,
				ResetsAt: limit.ResetsAt, WindowMinutes: limit.WindowMinutes, Stale: limit.Stale(now),
			})
		}
		response.Subscriptions = append(response.Subscriptions, *view)
	}
	sort.Slice(response.Subscriptions, func(i, j int) bool {
		a, b := response.Subscriptions[i], response.Subscriptions[j]
		if a.Provider != b.Provider {
			return a.Provider < b.Provider
		}
		return a.Account.Email < b.Account.Email
	})
	writeJSON(w, http.StatusOK, response)
}
