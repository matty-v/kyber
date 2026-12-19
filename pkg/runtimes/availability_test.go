package runtimes_test

import (
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/runtimes"
	_ "github.com/matty-v/kyber/pkg/runtimes/claudecode"
	_ "github.com/matty-v/kyber/pkg/runtimes/codex"
	_ "github.com/matty-v/kyber/pkg/runtimes/hermes"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"testing"
	"time"
)

func TestAvailabilityRequiresCurrentEvidence(t *testing.T) {
	now := time.Now()
	for _, id := range []string{"claude-code", "codex"} {
		for _, tc := range []struct {
			name, want string
			mutate     func(*kyberv1.Agent)
		}{
			{"ready", "available", func(*kyberv1.Agent) {}},
			{"missing", "unknown", func(a *kyberv1.Agent) { a.Status.Runtime.Capabilities = nil }},
			{"stale", "unknown", func(a *kyberv1.Agent) {
				a.Status.Runtime.Capabilities.ObservedAt = metav1.NewTime(now.Add(-2 * time.Minute))
			}},
			{"different version", "unknown", func(a *kyberv1.Agent) { a.Status.Runtime.Capabilities.InstalledVersion = "different" }},
			{"future contract", "unknown", func(a *kyberv1.Agent) { a.Status.Runtime.Capabilities.ContractVersion = "2.0" }},
			{"not wired", "unavailable", func(a *kyberv1.Agent) { a.Status.Runtime.Capabilities.Features[string(runtimes.JobTurnHooks)] = false }},
			{"stopped", "unavailable", func(a *kyberv1.Agent) { a.Status.Phase = kyberv1.AgentPhaseStopped }},
			{"jobs projection pending", "unavailable", func(a *kyberv1.Agent) {
				a.Generation = 2
				a.Status.ObservedGeneration = 1
				a.Status.ObservedPodConfigHash = a.PodConfigHash()
				a.Status.JobsProjectedGeneration = 1
			}},
			{"jobs projection complete", "available", func(a *kyberv1.Agent) {
				a.Generation = 2
				a.Status.ObservedGeneration = 1
				a.Status.ObservedPodConfigHash = a.PodConfigHash()
				a.Status.JobsProjectedGeneration = 2
			}},
		} {
			t.Run(id+"/"+tc.name, func(t *testing.T) {
				a := &kyberv1.Agent{}
				a.Spec.Runtime = id
				a.Status.Phase = kyberv1.AgentPhaseRunning
				a.Status.Runtime.InstalledVersion = "fixture-version"
				a.Status.Runtime.Capabilities = &kyberv1.RuntimeCapabilitiesObservation{ContractVersion: "1.0", InstalledVersion: "fixture-version", ObservedAt: metav1.NewTime(now), Features: map[string]bool{string(runtimes.JobTurnHooks): true}}
				tc.mutate(a)
				if got := runtimes.AvailabilityFor(a, runtimes.JobTurnHooks, now); got.State != tc.want {
					t.Fatalf("got %+v, want %s", got, tc.want)
				}
			})
		}
	}
}
func TestDescriptorCopiesAndUnsupportedRuntime(t *testing.T) {
	first, ok := runtimes.Describe("codex")
	if !ok {
		t.Fatal("descriptor missing")
	}
	first.AuthModes[0].Name = "changed"
	first.Features[0] = "made-up"
	first.RouteModelEvidence[0].Outcomes["task-receipt"] = "made-up"
	second, _ := runtimes.Describe("codex")
	if second.AuthModes[0].Name == "changed" || second.Supports("made-up") || second.RouteModelEvidence[0].Outcomes["task-receipt"] == "made-up" {
		t.Fatal("mutable shared descriptor")
	}
	a := &kyberv1.Agent{}
	a.Spec.Runtime = "unknown"
	if got := runtimes.AvailabilityFor(a, runtimes.TaskReceipts, time.Now()); got.Supported || got.State != "unavailable" {
		t.Fatalf("unknown runtime advertised: %+v", got)
	}
}

func TestDescriptorFailureExitCodesAreDistinct(t *testing.T) {
	claude, ok := runtimes.Describe("claude-code")
	if !ok {
		t.Fatal("claude-code descriptor missing")
	}
	if claude.AuthFailureExitCode != 2 || claude.AuthServiceFailureExitCode != 44 || claude.CredentialSyncFailureExitCode != 45 {
		t.Fatalf("claude failure exit codes = auth:%d service:%d sync:%d", claude.AuthFailureExitCode, claude.AuthServiceFailureExitCode, claude.CredentialSyncFailureExitCode)
	}
	duplicate := claude
	duplicate.CredentialSyncFailureExitCode = duplicate.AuthFailureExitCode
	if err := duplicate.Validate(); err == nil {
		t.Fatal("descriptor accepted duplicate failure exit codes")
	}
	negative := claude
	negative.AuthServiceFailureExitCode = -1
	if err := negative.Validate(); err == nil {
		t.Fatal("descriptor accepted a negative failure exit code")
	}
	outOfRange := claude
	outOfRange.AuthServiceFailureExitCode = 256
	if err := outOfRange.Validate(); err == nil {
		t.Fatal("descriptor accepted a failure exit code outside the process range")
	}
	reserved := claude
	reserved.AuthServiceFailureExitCode = runtimes.RuntimeProbeFailureExitCode
	if err := reserved.Validate(); err == nil {
		t.Fatal("descriptor accepted the reserved runtime-probe failure exit code")
	}
}

// Subagent visibility is qualified per runtime (MAT-231): only Claude Code's
// on-disk subagent format has been qualified. Enumerates the whole registry so
// a new runtime cannot inherit the capability by accident.
func TestSubagentVisibilityDeclaredOnlyByQualifiedRuntimes(t *testing.T) {
	qualified := map[string]bool{"claude-code": true}
	descriptors := runtimes.Descriptors()
	if len(descriptors) < 3 {
		t.Fatalf("expected every registered runtime, got %d descriptors", len(descriptors))
	}
	now := time.Now()
	for _, d := range descriptors {
		t.Run(d.ID, func(t *testing.T) {
			if got := d.Supports(runtimes.SubagentVisibility); got != qualified[d.ID] {
				t.Fatalf("%s declares subagent-visibility=%v, want %v", d.ID, got, qualified[d.ID])
			}
			a := &kyberv1.Agent{}
			a.Spec.Runtime = d.ID
			a.Status.Phase = kyberv1.AgentPhaseRunning
			got, present := runtimes.AvailabilityMap(a, now)[runtimes.SubagentVisibility]
			if !present {
				t.Fatal("runtimeCapabilities omits subagent-visibility")
			}
			if got.Supported != qualified[d.ID] {
				t.Fatalf("availability %+v disagrees with the descriptor", got)
			}
			if qualified[d.ID] && got.State != "available" {
				t.Fatalf("a running qualified agent reports %+v", got)
			}
		})
	}
}
