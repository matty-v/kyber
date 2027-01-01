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

// Subscription limits are declared per runtime (MAT-237): Claude Code reads
// its usage report and Codex its app-server rate limits; Hermes has no
// subscription. Enumerates the whole registry so a new runtime cannot inherit
// the capability by accident, and pins the availability rule: the feature
// needs no boot evidence, so it is available whenever a declaring agent runs.
func TestSubscriptionLimitsDeclaredOnlyByQualifiedRuntimes(t *testing.T) {
	qualified := map[string]bool{"claude-code": true, "codex": true}
	descriptors := runtimes.Descriptors()
	if len(descriptors) < 3 {
		t.Fatalf("expected every registered runtime, got %d descriptors", len(descriptors))
	}
	now := time.Now()
	for _, d := range descriptors {
		for _, tc := range []struct {
			name      string
			mutate    func(*kyberv1.Agent)
			wantState string // for a qualified runtime
			wantWhy   string
		}{
			{"running", func(*kyberv1.Agent) {}, "available", "supported"},
			{"running without boot evidence", func(a *kyberv1.Agent) { a.Status.Runtime.Capabilities = nil }, "available", "supported"},
			{"stopped", func(a *kyberv1.Agent) { a.Status.Phase = kyberv1.AgentPhaseStopped }, "unavailable", "agent_not_running"},
			{"needs auth", func(a *kyberv1.Agent) { a.Status.Phase = kyberv1.AgentPhaseNeedsAuth }, "unavailable", "agent_not_running"},
			{"runtime unusable", func(a *kyberv1.Agent) { unusable := false; a.Status.Runtime.Usable = &unusable }, "unavailable", "runtime_unusable"},
		} {
			t.Run(d.ID+"/"+tc.name, func(t *testing.T) {
				if got := d.Supports(runtimes.SubscriptionLimits); got != qualified[d.ID] {
					t.Fatalf("%s declares subscription-limits=%v, want %v", d.ID, got, qualified[d.ID])
				}
				a := &kyberv1.Agent{}
				a.Spec.Runtime = d.ID
				a.Status.Phase = kyberv1.AgentPhaseRunning
				tc.mutate(a)
				got, present := runtimes.AvailabilityMap(a, now)[runtimes.SubscriptionLimits]
				if !present {
					t.Fatal("runtimeCapabilities omits subscription-limits")
				}
				if got != runtimes.AvailabilityFor(a, runtimes.SubscriptionLimits, now) {
					t.Fatalf("AvailabilityMap %+v disagrees with AvailabilityFor", got)
				}
				if !qualified[d.ID] {
					if got.Supported || got.State != "unavailable" || got.Reason != "unsupported" {
						t.Fatalf("an undeclared runtime reports %+v", got)
					}
					return
				}
				if !got.Supported || got.State != tc.wantState || got.Reason != tc.wantWhy {
					t.Fatalf("got %+v, want supported %s (%s)", got, tc.wantState, tc.wantWhy)
				}
			})
		}
	}
}

// Session input (a message typed into the live session, and Escape to
// interrupt a turn) is declared per runtime: only Claude Code and Codex had
// their key behaviour proven on real agents; Hermes was not tested.
// Enumerates the whole registry so a new runtime cannot inherit the
// capability by accident, and pins the availability rule the console gates
// on: the feature needs no boot evidence, so it is available whenever a
// declaring agent runs.
func TestSessionInputDeclaredOnlyByQualifiedRuntimes(t *testing.T) {
	qualified := map[string]bool{"claude-code": true, "codex": true}
	descriptors := runtimes.Descriptors()
	if len(descriptors) < 3 {
		t.Fatalf("expected every registered runtime, got %d descriptors", len(descriptors))
	}
	now := time.Now()
	for _, d := range descriptors {
		for _, tc := range []struct {
			name      string
			mutate    func(*kyberv1.Agent)
			wantState string // for a qualified runtime
			wantWhy   string
		}{
			{"running", func(*kyberv1.Agent) {}, "available", "supported"},
			{"running without boot evidence", func(a *kyberv1.Agent) { a.Status.Runtime.Capabilities = nil }, "available", "supported"},
			{"stopped", func(a *kyberv1.Agent) { a.Status.Phase = kyberv1.AgentPhaseStopped }, "unavailable", "agent_not_running"},
			{"needs auth", func(a *kyberv1.Agent) { a.Status.Phase = kyberv1.AgentPhaseNeedsAuth }, "unavailable", "agent_not_running"},
			{"runtime unusable", func(a *kyberv1.Agent) { unusable := false; a.Status.Runtime.Usable = &unusable }, "unavailable", "runtime_unusable"},
		} {
			t.Run(d.ID+"/"+tc.name, func(t *testing.T) {
				if got := d.Supports(runtimes.SessionInput); got != qualified[d.ID] {
					t.Fatalf("%s declares session-input=%v, want %v", d.ID, got, qualified[d.ID])
				}
				a := &kyberv1.Agent{}
				a.Spec.Runtime = d.ID
				a.Status.Phase = kyberv1.AgentPhaseRunning
				tc.mutate(a)
				got, present := runtimes.AvailabilityMap(a, now)[runtimes.SessionInput]
				if !present {
					t.Fatal("runtimeCapabilities omits session-input")
				}
				if got != runtimes.AvailabilityFor(a, runtimes.SessionInput, now) {
					t.Fatalf("AvailabilityMap %+v disagrees with AvailabilityFor", got)
				}
				if !qualified[d.ID] {
					if got.Supported || got.State != "unavailable" || got.Reason != "unsupported" {
						t.Fatalf("an undeclared runtime reports %+v", got)
					}
					return
				}
				if !got.Supported || got.State != tc.wantState || got.Reason != tc.wantWhy {
					t.Fatalf("got %+v, want supported %s (%s)", got, tc.wantState, tc.wantWhy)
				}
			})
		}
	}
}

// Terminal keys (one named key pressed in the harness's pane, the safety net
// for a wait Kyber cannot read) are declared by exactly the runtimes that
// declare session-input: the same script carries both. Enumerates the whole
// registry so a new runtime cannot inherit the capability by accident, and
// pins the availability rule the console gates on.
func TestSessionKeysDeclaredOnlyByQualifiedRuntimes(t *testing.T) {
	qualified := map[string]bool{"claude-code": true, "codex": true}
	descriptors := runtimes.Descriptors()
	if len(descriptors) < 3 {
		t.Fatalf("expected every registered runtime, got %d descriptors", len(descriptors))
	}
	now := time.Now()
	for _, d := range descriptors {
		for _, tc := range []struct {
			name      string
			mutate    func(*kyberv1.Agent)
			wantState string // for a qualified runtime
			wantWhy   string
		}{
			{"running", func(*kyberv1.Agent) {}, "available", "supported"},
			{"running without boot evidence", func(a *kyberv1.Agent) { a.Status.Runtime.Capabilities = nil }, "available", "supported"},
			{"stopped", func(a *kyberv1.Agent) { a.Status.Phase = kyberv1.AgentPhaseStopped }, "unavailable", "agent_not_running"},
			{"runtime unusable", func(a *kyberv1.Agent) { unusable := false; a.Status.Runtime.Usable = &unusable }, "unavailable", "runtime_unusable"},
		} {
			t.Run(d.ID+"/"+tc.name, func(t *testing.T) {
				if got := d.Supports(runtimes.SessionKeys); got != qualified[d.ID] {
					t.Fatalf("%s declares session-keys=%v, want %v", d.ID, got, qualified[d.ID])
				}
				if d.Supports(runtimes.SessionKeys) != d.Supports(runtimes.SessionInput) {
					t.Fatalf("%s declares session-keys and session-input differently; one script carries both", d.ID)
				}
				a := &kyberv1.Agent{}
				a.Spec.Runtime = d.ID
				a.Status.Phase = kyberv1.AgentPhaseRunning
				tc.mutate(a)
				got, present := runtimes.AvailabilityMap(a, now)[runtimes.SessionKeys]
				if !present {
					t.Fatal("runtimeCapabilities omits session-keys")
				}
				if got != runtimes.AvailabilityFor(a, runtimes.SessionKeys, now) {
					t.Fatalf("AvailabilityMap %+v disagrees with AvailabilityFor", got)
				}
				if !qualified[d.ID] {
					if got.Supported || got.State != "unavailable" || got.Reason != "unsupported" {
						t.Fatalf("an undeclared runtime reports %+v", got)
					}
					return
				}
				if !got.Supported || got.State != tc.wantState || got.Reason != tc.wantWhy {
					t.Fatalf("got %+v, want supported %s (%s)", got, tc.wantState, tc.wantWhy)
				}
			})
		}
	}
}

// Screen prompts (a choice the harness drew itself, read off its tmux pane
// and answered with verified keys) are declared per runtime: only Claude
// Code's prompt was captured and its keys proven on a real agent; Codex and
// Hermes were not examined. Enumerates the whole registry so a new runtime
// cannot be screen-read by accident.
func TestScreenPromptDeclaredOnlyByQualifiedRuntimes(t *testing.T) {
	qualified := map[string]bool{"claude-code": true}
	descriptors := runtimes.Descriptors()
	if len(descriptors) < 3 {
		t.Fatalf("expected every registered runtime, got %d descriptors", len(descriptors))
	}
	now := time.Now()
	for _, d := range descriptors {
		t.Run(d.ID, func(t *testing.T) {
			if got := d.Supports(runtimes.ScreenPrompt); got != qualified[d.ID] {
				t.Fatalf("%s declares screen-prompt=%v, want %v", d.ID, got, qualified[d.ID])
			}
			a := &kyberv1.Agent{}
			a.Spec.Runtime = d.ID
			a.Status.Phase = kyberv1.AgentPhaseRunning
			got, present := runtimes.AvailabilityMap(a, now)[runtimes.ScreenPrompt]
			if !present {
				t.Fatal("runtimeCapabilities omits screen-prompt")
			}
			if got.Supported != qualified[d.ID] || (got.State == "available") != qualified[d.ID] {
				t.Fatalf("%s reports %+v", d.ID, got)
			}
		})
	}
}
