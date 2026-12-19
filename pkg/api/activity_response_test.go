package api

import (
	"encoding/json"
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"strings"
	"testing"
	"time"
)

func TestAgentActivityPreservesStopIntent(t *testing.T) {
	a := &kyberv1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "stopping"}, Spec: kyberv1.AgentSpec{DesiredPhase: kyberv1.AgentPhaseStopped}, Status: kyberv1.AgentStatus{Phase: kyberv1.AgentPhaseRunning}}
	got := agentToResponse(a)
	if got.Phase != kyberv1.AgentPhaseRunning || got.DesiredPhase != kyberv1.AgentPhaseStopped {
		t.Fatalf("lifecycle intent lost: %+v", got)
	}
}

func TestAgentLegacyActivityDoesNotInventWorkLease(t *testing.T) {
	a := &kyberv1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "legacy"}, Status: kyberv1.AgentStatus{Phase: kyberv1.AgentPhaseRunning, Activity: &kyberv1.ActivityStatus{State: "working"}}}
	got := agentToResponse(a)
	if got.Activity == nil || got.Activity.State != "working" {
		t.Fatal("legacy diagnostics lost")
	}
	if got.Activity.Work != nil {
		t.Fatal("legacy activity acquired an unverified current-work projection")
	}
}

func TestAdmittedActivityProjectionExpiresAndHidesObserverMetadata(t *testing.T) {
	now := time.Now().UTC()
	a := &kyberv1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "native", UID: "agent-life"}, Status: kyberv1.AgentStatus{Phase: kyberv1.AgentPhaseRunning, Activity: &kyberv1.ActivityStatus{Work: &kyberv1.WorkObservation{AgentUID: "agent-life", PodUID: "private-pod", ContainerID: "private-container", Epoch: "private-epoch", Sequence: 1, Complete: true, Foreground: 1, ObservedAt: metav1.NewMicroTime(now), ReceivedAt: metav1.NewMicroTime(now), LastWorkedAt: metav1.NewMicroTime(now), StateSince: metav1.NewMicroTime(now)}}}}
	got := admittedWorkView(a, now)
	if got == nil || got.State != "working" || got.ForegroundCount != 1 {
		t.Fatalf("live projection=%+v", got)
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private-") {
		t.Fatal("public projection exposed private observer identity")
	}
	if expired := admittedWorkView(a, now.Add(time.Minute)); expired.State != "unavailable" || expired.ForegroundCount != 0 {
		t.Fatalf("expired projection=%+v", expired)
	}
	a.Spec.DesiredPhase = kyberv1.AgentPhaseStopped
	if stopped := admittedWorkView(a, now); stopped.State != "excluded" {
		t.Fatalf("stop intent projection=%+v", stopped)
	}
}

func TestAdmittedActivityProjectionSubagentCounts(t *testing.T) {
	now := time.Now().UTC()
	n := func(v int32) *int32 { return &v }
	cases := []struct {
		name         string
		change       func(*kyberv1.WorkObservation)
		wantState    string
		wantJSON     []string // substrings that must appear
		wantAbsent   bool     // neither subagent field may appear
		wantFg, want int
	}{
		{"working sums foreground and background subagents", func(w *kyberv1.WorkObservation) {
			w.Foreground, w.Background, w.ForegroundSubagents, w.BackgroundSubagents = 3, 2, n(2), n(1)
		}, "working", []string{`"subagentCount":3`, `"backgroundSubagentCount":1`, `"foregroundCount":3`, `"backgroundCount":2`}, false, 3, 2},
		{"background only", func(w *kyberv1.WorkObservation) {
			w.Foreground, w.Background, w.ForegroundSubagents, w.BackgroundSubagents = 0, 2, n(0), n(2)
		}, "background", []string{`"subagentCount":2`, `"backgroundSubagentCount":2`}, false, 0, 2},
		{"known zero is sent", func(w *kyberv1.WorkObservation) {
			w.Foreground, w.ForegroundSubagents, w.BackgroundSubagents = 1, n(0), n(0)
		}, "working", []string{`"subagentCount":0`, `"backgroundSubagentCount":0`}, false, 1, 0},
		{"old sidecar without counts", func(w *kyberv1.WorkObservation) { w.Foreground = 1 }, "working", nil, true, 1, 0},
		{"incomplete inventory", func(w *kyberv1.WorkObservation) {
			w.Foreground, w.Complete, w.ForegroundSubagents, w.BackgroundSubagents = 1, false, n(1), n(0)
		}, "unavailable", nil, true, 0, 0},
		{"expired inventory", func(w *kyberv1.WorkObservation) {
			old := metav1.NewMicroTime(now.Add(-2 * time.Minute))
			w.Foreground, w.ObservedAt, w.LastWorkedAt, w.ForegroundSubagents, w.BackgroundSubagents = 1, old, old, n(1), n(0)
		}, "unavailable", nil, true, 0, 0},
		{"stored counts exceeding totals are dropped", func(w *kyberv1.WorkObservation) {
			w.Foreground, w.Background, w.ForegroundSubagents, w.BackgroundSubagents = 1, 0, n(2), n(0)
		}, "working", nil, true, 1, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			work := &kyberv1.WorkObservation{AgentUID: "agent-life", Sequence: 1, Complete: true, ObservedAt: metav1.NewMicroTime(now), ReceivedAt: metav1.NewMicroTime(now), LastWorkedAt: metav1.NewMicroTime(now)}
			c.change(work)
			a := &kyberv1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "native", UID: "agent-life"}, Status: kyberv1.AgentStatus{Phase: kyberv1.AgentPhaseRunning, Activity: &kyberv1.ActivityStatus{Work: work}}}
			got := admittedWorkView(a, now)
			if got == nil || got.State != c.wantState || got.ForegroundCount != c.wantFg || got.BackgroundCount != c.want {
				t.Fatalf("projection=%+v", got)
			}
			data, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range c.wantJSON {
				if !strings.Contains(string(data), s) {
					t.Fatalf("%s missing %s", data, s)
				}
			}
			if c.wantAbsent && (strings.Contains(string(data), "subagentCount") || strings.Contains(string(data), "SubagentCount")) {
				t.Fatalf("unknown subagent count was sent: %s", data)
			}
		})
	}
}
