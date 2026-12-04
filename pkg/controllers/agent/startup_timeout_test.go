package agent

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/runtimes/hermes"
)

func TestStartupTimeoutForPodHonorsLongerLivenessBudget(t *testing.T) {
	pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{
		Name: AgentContainerName,
		LivenessProbe: &corev1.Probe{
			InitialDelaySeconds: 300,
			PeriodSeconds:       30,
			FailureThreshold:    3,
		},
	}}}}

	if got, want := startupTimeoutForPod(pod), 390*time.Second; got != want {
		t.Fatalf("startupTimeoutForPod() = %v, want %v", got, want)
	}
}

func TestStartupTimeoutForPodKeepsDefaultFloor(t *testing.T) {
	for name, pod := range map[string]*corev1.Pod{
		"nil pod": nil,
		"no probe": &corev1.Pod{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: AgentContainerName}},
		}},
		"short probe": &corev1.Pod{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: AgentContainerName,
				LivenessProbe: &corev1.Probe{
					InitialDelaySeconds: 5,
					PeriodSeconds:       5,
					FailureThreshold:    3,
				},
			}},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := startupTimeoutForPod(pod); got != startupTimeoutSeconds {
				t.Fatalf("startupTimeoutForPod() = %v, want %v", got, startupTimeoutSeconds)
			}
		})
	}
}

func TestReconciler_HermesColdStartupBudgetAndRetryLimit(t *testing.T) {
	c, stop := setupEnvtest(t)
	defer stop()
	ctx := t.Context()
	r := newReconciler(c, buildTestScheme())
	t.Setenv(hermes.RuntimeImageEnv, "kyber/hermes:test")
	r.AdapterRegistry["hermes"] = hermes.NewAdapter()
	agent := newTestAgent("slow-hermes", "default")
	agent.Spec.Runtime = "hermes"
	agent.Spec.Model = ""
	agent.Spec.Secrets.AuthType = kyberv1.AgentAuthTypeAPIKey
	if err := c.Create(ctx, agent); err != nil {
		t.Fatal(err)
	}
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(agent)}
	reconcileN(t, r, req, 1)

	podKey := client.ObjectKey{Namespace: agent.Namespace, Name: AgentPodName(agent.Name)}
	var pod corev1.Pod
	if err := c.Get(ctx, podKey, &pod); err != nil {
		t.Fatal(err)
	}
	if budget := startupTimeoutForPod(&pod); budget != 30*time.Minute || pod.Spec.Containers[0].StartupProbe == nil {
		t.Fatalf("Hermes pod startup budget = %s, want 30m with a startup probe", budget)
	}
	pod.Status.Phase = corev1.PodRunning
	if err := c.Status().Update(ctx, &pod); err != nil {
		t.Fatal(err)
	}
	reconcileN(t, r, req, 1)

	setStartupAge := func(age time.Duration) {
		t.Helper()
		current := getAgent(t, c, req.NamespacedName)
		if current.Status.Phase != kyberv1.AgentPhaseStarting {
			t.Fatalf("phase = %s, want Starting", current.Status.Phase)
		}
		at := metav1.NewTime(time.Now().Add(-age))
		current.Status.LastTransition = &at
		current.Status.RestartCount = maxRestartRetries - 1
		if err := c.Status().Update(ctx, current); err != nil {
			t.Fatal(err)
		}
	}

	setStartupAge(12 * time.Minute) // beyond the release's old timeout
	reconcileN(t, r, req, 1)
	var stillStarting corev1.Pod
	if err := c.Get(ctx, podKey, &stillStarting); err != nil || stillStarting.UID != pod.UID || podTerminating(&stillStarting) {
		t.Fatalf("cold start interrupted: pod UID=%s err=%v", stillStarting.UID, err)
	}

	setStartupAge(31 * time.Minute)
	reconcileN(t, r, req, 3)
	failed := getAgent(t, c, req.NamespacedName)
	if failed.Status.Phase != kyberv1.AgentPhaseFailed || failed.Status.RestartCount != maxRestartRetries {
		t.Fatalf("timeout must exhaust the retry budget exactly once: %+v", failed.Status)
	}
	if !strings.Contains(failed.Status.Message, "30m0s after startup began") || !strings.Contains(failed.Status.Message, "retry limit") {
		t.Fatalf("failed status lacks effective budget and retry limit: %q", failed.Status.Message)
	}
}
