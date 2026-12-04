package api

import (
	"context"

	"k8s.io/apimachinery/pkg/types"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
)

// appendInboundRun adds one AgentInboundRun to agent.status.inboundRuns,
// trimming to MaxInboundRunsPerBinding entries PER BINDING (oldest dropped
// first). The cap is per-binding so a noisy binding can't starve the
// others.
//
// Failure modes are intentionally non-fatal for the caller: this function
// returns the error so the caller can log it, but the receiver's HTTP
// response should NOT change based on whether status persistence succeeded.
// A status-write failure is an operational/observability degradation, not
// a security or correctness problem.
func (s *Server) appendInboundRun(ctx context.Context, agentName string, run kyberv1.AgentInboundRun) error {
	key := types.NamespacedName{Name: agentName, Namespace: s.Namespace}
	return patchAgentStatus(ctx, s.K8sClient, s.APIReader, key, func(status *kyberv1.AgentStatus) {
		status.InboundRuns = appendInboundRunCapped(status.InboundRuns, run, MaxInboundRunsPerBinding)
	})
}

// appendInboundRunCapped appends run to the ring buffer and trims so that
// no binding name has more than cap entries. Older entries for the same
// binding are dropped first. Entries for other bindings are never evicted
// by this call — the cap is enforced PER BINDING, not in aggregate.
//
// Order is preserved (oldest-first). Callers that need per-binding latest
// should scan from the tail.
//
// Complexity: O(n) where n = total entries. n is bounded by
// (#bindings × MaxInboundRunsPerBinding) which in practice is well under
// a few hundred — cheap enough that we don't need a smarter data
// structure.
func appendInboundRunCapped(existing []kyberv1.AgentInboundRun, run kyberv1.AgentInboundRun, cap int) []kyberv1.AgentInboundRun {
	out := append([]kyberv1.AgentInboundRun(nil), existing...)
	out = append(out, run)

	// Count entries with the same binding name. We only need to drop
	// entries for the binding we just appended into — other bindings
	// can't exceed their cap as a result of this single append.
	count := 0
	for _, e := range out {
		if e.BindingName == run.BindingName {
			count++
		}
	}
	if count <= cap {
		return out
	}
	// Drop the oldest matching entries until count == cap. Callers append
	// one at a time, so in practice this loop runs at most once — but the
	// loop form is robust if the caller ever batches.
	for count > cap {
		for i, e := range out {
			if e.BindingName == run.BindingName {
				out = append(out[:i], out[i+1:]...)
				count--
				break
			}
		}
	}
	return out
}
