package api

import (
	"bytes"
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func permissionModeReportFixture(t *testing.T, mutate func(*kyberv1.Agent)) (*InternalServer, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = kyberv1.AddToScheme(scheme)
	agent := &kyberv1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "fixture", Namespace: "test", Generation: 3}}
	agent.Spec.Runtime = "claude-code"
	agent.Spec.PermissionMode = kyberv1.PermissionModeAuto
	agent.Status.PodName = "agent-fixture"
	if mutate != nil {
		mutate(agent)
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "agent-fixture", Namespace: "test", UID: types.UID("current")}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(agent).WithObjects(agent, pod).Build()
	return &InternalServer{k8sClient: c, namespace: "test"}, c
}

func postPermissionMode(s *InternalServer, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.handlePermissionModeReport(w, httptest.NewRequest("POST", "/", bytes.NewBufferString(body)), "fixture")
	return w
}

func permissionModeCondition(t *testing.T, c client.Client) *metav1.Condition {
	t.Helper()
	got := &kyberv1.Agent{}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "test", Name: "fixture"}, got); err != nil {
		t.Fatal(err)
	}
	return meta.FindStatusCondition(got.Status.Conditions, kyberv1.AgentConditionPermissionModeNotApplied)
}

// A harness that declined auto mode reports the mode it is really in; the
// condition names both. The next report that agrees clears it.
func TestPermissionModeReportSetsAndClearsTheCondition(t *testing.T) {
	s, c := permissionModeReportFixture(t, nil)
	if w := postPermissionMode(s, `{"configured":"auto","actual":"auto","podUID":"current"}`); w.Code != 204 {
		t.Fatalf("matching report: %d %s", w.Code, w.Body.String())
	}
	if cond := permissionModeCondition(t, c); cond != nil {
		t.Fatalf("matching report set the condition: %+v", cond)
	}
	if w := postPermissionMode(s, `{"configured":"auto","actual":"default","podUID":"current"}`); w.Code != 204 {
		t.Fatalf("declined report: %d %s", w.Code, w.Body.String())
	}
	cond := permissionModeCondition(t, c)
	if cond == nil || cond.Status != metav1.ConditionTrue || !strings.Contains(cond.Message, `"default"`) || !strings.Contains(cond.Message, `"auto"`) {
		t.Fatalf("condition after a declined report: %+v", cond)
	}
	if w := postPermissionMode(s, `{"configured":"auto","actual":"auto","podUID":"current"}`); w.Code != 204 {
		t.Fatalf("recovered report: %d %s", w.Code, w.Body.String())
	}
	if cond := permissionModeCondition(t, c); cond != nil {
		t.Fatalf("condition not cleared: %+v", cond)
	}
}

// The report comes from inside the agent's pod. It is refused unless it is
// well formed, from the current pod, and about the mode still configured.
func TestPermissionModeReportRejectsStaleAndMalformed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		mutate func(*kyberv1.Agent)
		code   int
	}{
		{"old pod", `{"configured":"auto","actual":"default","podUID":"old"}`, nil, 409},
		{"mode since reset", `{"configured":"auto","actual":"default","podUID":"current"}`, func(a *kyberv1.Agent) { a.Spec.PermissionMode = "" }, 409},
		{"runtime without the feature", `{"configured":"auto","actual":"default","podUID":"current"}`, func(a *kyberv1.Agent) { a.Spec.Runtime = "codex" }, 409},
		{"no pod uid", `{"configured":"auto","actual":"default"}`, nil, 400},
		{"mode is not a name", `{"configured":"auto","actual":"default; rm -rf /","podUID":"current"}`, nil, 400},
		{"over-long mode", `{"configured":"auto","actual":"` + strings.Repeat("a", 33) + `","podUID":"current"}`, nil, 400},
		{"extra field", `{"configured":"auto","actual":"default","podUID":"current","note":"x"}`, nil, 400},
		{"not json", `nope`, nil, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, c := permissionModeReportFixture(t, tc.mutate)
			if w := postPermissionMode(s, tc.body); w.Code != tc.code {
				t.Fatalf("status %d want %d: %s", w.Code, tc.code, w.Body.String())
			}
			if cond := permissionModeCondition(t, c); cond != nil {
				t.Fatalf("refused report changed the agent: %+v", cond)
			}
		})
	}
}

// The problem is shown only while it can describe the running pod.
func TestAgentResponseShowsPermissionModeProblemOnlyWhenCurrent(t *testing.T) {
	base := func() *kyberv1.Agent {
		a := &kyberv1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "fixture", Namespace: "test"}}
		a.Spec.Runtime = "claude-code"
		a.Spec.PermissionMode = kyberv1.PermissionModeAuto
		a.Status.Phase = kyberv1.AgentPhaseRunning
		meta.SetStatusCondition(&a.Status.Conditions, metav1.Condition{Type: kyberv1.AgentConditionPermissionModeNotApplied, Status: metav1.ConditionTrue, Reason: "HarnessInOtherMode", Message: "not applied"})
		return a
	}
	if got := agentToResponse(base()).PermissionModeProblem; got != "not applied" {
		t.Fatalf("running auto agent: problem = %q", got)
	}
	reset := base()
	reset.Spec.PermissionMode = ""
	if got := agentToResponse(reset).PermissionModeProblem; got != "" {
		t.Fatalf("mode reset: problem = %q", got)
	}
	stopped := base()
	stopped.Status.Phase = kyberv1.AgentPhaseStopped
	if got := agentToResponse(stopped).PermissionModeProblem; got != "" {
		t.Fatalf("stopped agent: problem = %q", got)
	}
}
