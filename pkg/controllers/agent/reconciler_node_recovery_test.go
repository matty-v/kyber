package agent

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	pkgruntimes "github.com/matty-v/kyber/pkg/runtimes"
)

func setupNodeRecoveryTest(t *testing.T) (client.Client, *AgentReconciler, types.NamespacedName, func()) {
	t.Helper()
	k8sClient, teardown := setupEnvtest(t)
	ctx := context.Background()
	namespace := "test-node-recovery"
	if err := k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}); err != nil {
		teardown()
		t.Fatalf("creating namespace: %v", err)
	}
	machine := &kyberv1.Machine{
		ObjectMeta: metav1.ObjectMeta{Name: "node-01", Namespace: namespace},
		Spec: kyberv1.MachineSpec{
			Provider: kyberv1.MachineProviderFake, DesiredPhase: kyberv1.MachinePhaseRunning,
		},
	}
	if err := k8sClient.Create(ctx, machine); err != nil {
		teardown()
		t.Fatalf("creating machine: %v", err)
	}
	patch := client.MergeFrom(machine.DeepCopy())
	machine.Status.Phase = kyberv1.MachinePhaseReady
	machine.Status.NodeName = "old-node"
	if err := k8sClient.Status().Patch(ctx, machine, patch); err != nil {
		teardown()
		t.Fatalf("setting machine Ready: %v", err)
	}
	agent := newTestAgent("dave", namespace)
	agent.Spec.Runtime = "claude-code"
	agent.Spec.DesiredPhase = kyberv1.AgentPhaseRunning
	if err := k8sClient.Create(ctx, agent); err != nil {
		teardown()
		t.Fatalf("creating agent: %v", err)
	}
	r := newReconciler(k8sClient, buildTestScheme())
	r.MachineGetter = &KubernetesMachineGetter{Client: k8sClient}
	key := types.NamespacedName{Name: agent.Name, Namespace: namespace}
	reconcileN(t, r, ctrl.Request{NamespacedName: key}, 1)
	return k8sClient, r, key, teardown
}

func setNodeRecoveryAgentFailed(t *testing.T, c client.Client, key types.NamespacedName) {
	t.Helper()
	agent := getAgent(t, c, key)
	patch := client.MergeFrom(agent.DeepCopy())
	agent.Status.Phase = kyberv1.AgentPhaseFailed
	agent.Status.RestartCount = 1
	past := metav1.NewTime(time.Now().Add(-time.Hour))
	agent.Status.LastTransition = &past
	if err := c.Status().Patch(context.Background(), agent, patch); err != nil {
		t.Fatalf("setting agent Failed: %v", err)
	}
}

func setNodeRecoveryMachine(t *testing.T, c client.Client, namespace string, phase kyberv1.MachinePhase, node string) {
	t.Helper()
	ctx := context.Background()
	machine := &kyberv1.Machine{}
	if err := c.Get(ctx, types.NamespacedName{Name: "node-01", Namespace: namespace}, machine); err != nil {
		t.Fatalf("getting machine: %v", err)
	}
	patch := client.MergeFrom(machine.DeepCopy())
	machine.Status.Phase = phase
	machine.Status.NodeName = node
	if err := c.Status().Patch(ctx, machine, patch); err != nil {
		t.Fatalf("updating machine: %v", err)
	}
}

func TestReconciler_FailedAgentReplacesPendingPodPinnedToOldNode(t *testing.T) {
	c, r, key, teardown := setupNodeRecoveryTest(t)
	defer teardown()
	ctx := context.Background()
	podKey := types.NamespacedName{Name: AgentPodName(key.Name), Namespace: key.Namespace}
	oldPod := &corev1.Pod{}
	if err := c.Get(ctx, podKey, oldPod); err != nil {
		t.Fatalf("getting old pod: %v", err)
	}
	pvcKey := types.NamespacedName{Name: PVCName(key.Name), Namespace: key.Namespace}
	pvc := &corev1.PersistentVolumeClaim{}
	if err := c.Get(ctx, pvcKey, pvc); err != nil {
		t.Fatalf("getting agent PVC: %v", err)
	}
	pvcUID := pvc.UID
	patch := client.MergeFrom(oldPod.DeepCopy())
	oldPod.Status.Phase = corev1.PodPending
	oldPod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable}}
	if err := c.Status().Patch(ctx, oldPod, patch); err != nil {
		t.Fatalf("marking old pod unschedulable: %v", err)
	}
	setNodeRecoveryAgentFailed(t, c, key)
	setNodeRecoveryMachine(t, c, key.Namespace, kyberv1.MachinePhaseReady, "new-node")
	// Infrastructure recovery must work even if earlier crashes used the
	// ordinary retry budget.
	agent := getAgent(t, c, key)
	statusPatch := client.MergeFrom(agent.DeepCopy())
	agent.Status.RestartCount = maxRestartRetries
	if err := c.Status().Patch(ctx, agent, statusPatch); err != nil {
		t.Fatalf("setting exhausted crash retry count: %v", err)
	}

	req := ctrl.Request{NamespacedName: key}
	reconcileN(t, r, req, 1)
	if phase := getAgent(t, c, key).Status.Phase; phase != kyberv1.AgentPhaseWaitingForMachine {
		t.Fatalf("phase after clearing stale pod = %q, want WaitingForMachine", phase)
	}
	if err := c.Get(ctx, podKey, &corev1.Pod{}); !errors.IsNotFound(err) {
		t.Fatalf("stale Pending pod still exists: %v", err)
	}
	reconcileN(t, r, req, 1)
	if phase := getAgent(t, c, key).Status.Phase; phase != kyberv1.AgentPhaseCreating {
		t.Fatalf("phase after replacement = %q, want Creating", phase)
	}
	replacement := &corev1.Pod{}
	if err := c.Get(ctx, podKey, replacement); err != nil {
		t.Fatalf("getting replacement pod: %v", err)
	}
	if replacement.UID == oldPod.UID || podRequiredHostname(replacement) != "new-node" {
		t.Errorf("replacement pod uid/hostname = %q/%q, want new UID/new-node", replacement.UID, podRequiredHostname(replacement))
	}
	if err := c.Get(ctx, pvcKey, pvc); err != nil || pvc.UID != pvcUID {
		t.Errorf("PVC changed during pod replacement: uid=%q, err=%v", pvc.UID, err)
	}
	statusPatch = client.MergeFrom(replacement.DeepCopy())
	replacement.Status.Phase = corev1.PodRunning
	replacement.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	if err := c.Status().Patch(ctx, replacement, statusPatch); err != nil {
		t.Fatalf("marking replacement pod Ready: %v", err)
	}
	reconcileN(t, r, req, 2)
	if phase := getAgent(t, c, key).Status.Phase; phase != kyberv1.AgentPhaseRunning {
		t.Errorf("phase after replacement pod became Ready = %q, want Running", phase)
	}
}

func TestStaleNodePendingPodRequiresHostnameDrift(t *testing.T) {
	c, r, key, teardown := setupNodeRecoveryTest(t)
	defer teardown()
	ctx := context.Background()
	agent := getAgent(t, c, key)
	pod := &corev1.Pod{}
	if err := c.Get(ctx, types.NamespacedName{Name: AgentPodName(key.Name), Namespace: key.Namespace}, pod); err != nil {
		t.Fatalf("getting pod: %v", err)
	}
	pod.Status.Phase = corev1.PodPending
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable}}
	if r.isStaleNodePendingPod(ctx, agent, pod, "old-node") {
		t.Error("same-hostname Pending pod was considered stale")
	}
	pod.Status.Phase = corev1.PodRunning
	if r.isStaleNodePendingPod(ctx, agent, pod, "new-node") {
		t.Error("Running pod was considered stale")
	}
	pod.Status.Phase = corev1.PodPending
	pod.Status.Conditions = nil
	if r.isStaleNodePendingPod(ctx, agent, pod, "new-node") {
		t.Error("Pending pod without an Unschedulable condition was considered stale")
	}
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable}}
	pod.OwnerReferences = nil
	if r.isStaleNodePendingPod(ctx, agent, pod, "new-node") {
		t.Error("pod without Agent ownership was considered stale")
	}
	pod.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(agent, kyberv1.GroupVersion.WithKind("Agent"))}
	agent.Spec.DesiredPhase = kyberv1.AgentPhaseStopped
	agent.Status.Phase = kyberv1.AgentPhaseFailed
	event, err := r.classifyEvent(ctx, agent, pod)
	if err != nil || event != EventDesiredStopped {
		t.Errorf("operator Stop precedence: event=%q err=%v, want DesiredStopped", event, err)
	}
}

func TestReconciler_MachineRecoveryResumesExistingReplacementAcrossRuntimes(t *testing.T) {
	c, r, fixture, stop := setupNodeRecoveryTest(t)
	defer stop()
	ctx := t.Context()
	t.Setenv("KYBER_AGENT_RUNTIME_IMAGE", "kyber/claude:test")
	t.Setenv("KYBER_CODEX_RUNTIME_IMAGE", "kyber/codex:test")
	t.Setenv("KYBER_HERMES_RUNTIME_IMAGE", "kyber/hermes:test")
	setNodeRecoveryMachine(t, c, fixture.Namespace, kyberv1.MachinePhaseReady, "new-node")
	for _, runtime := range pkgruntimes.All() {
		t.Run(runtime.Type(), func(t *testing.T) {
			r.AdapterRegistry[runtime.Type()] = runtime.Adapter()
			agent := newTestAgent("resume-"+runtime.Type(), fixture.Namespace)
			agent.Spec.Runtime = runtime.Type()
			agent.Spec.Model = ""
			agent.Spec.DesiredPhase = kyberv1.AgentPhaseRunning
			if runtime.Type() == "hermes" {
				agent.Spec.Secrets.AuthType = kyberv1.AgentAuthTypeAPIKey
			}
			if err := c.Create(ctx, agent); err != nil {
				t.Fatal(err)
			}
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(agent)}
			oldGeneration := agent.Generation
			agent.Spec.Resources.CPU = resource.MustParse("200m")
			if err := c.Update(ctx, agent); err != nil {
				t.Fatal(err)
			}
			agent.Status.Phase = kyberv1.AgentPhaseWaitingForMachine
			if err := c.Status().Update(ctx, agent); err != nil {
				t.Fatal(err)
			}
			// Model a successful Pod create followed by a lost phase write.
			if err := r.createPod(ctx, agent); err != nil {
				t.Fatal(err)
			}
			podKey := client.ObjectKey{Namespace: agent.Namespace, Name: AgentPodName(agent.Name)}
			var pod corev1.Pod
			if err := c.Get(ctx, podKey, &pod); err != nil {
				t.Fatal(err)
			}
			uid := pod.UID
			pvcKey := client.ObjectKey{Namespace: agent.Namespace, Name: PVCName(agent.Name)}
			var pvc corev1.PersistentVolumeClaim
			if err := c.Get(ctx, pvcKey, &pvc); err != nil {
				t.Fatal(err)
			}
			pvcUID := pvc.UID

			reconcileN(t, r, req, 2)
			current := getAgent(t, c, req.NamespacedName)
			if current.Status.Phase != kyberv1.AgentPhaseCreating {
				t.Fatalf("pending replacement after lost WaitingForMachine phase write = %s, want Creating", current.Status.Phase)
			}

			// Model an Agent already left Failed by older controllers, including
			// failure to record the generation applied by this replacement.
			current.Status.Phase = kyberv1.AgentPhaseFailed
			current.Status.ObservedGeneration = oldGeneration
			if err := c.Status().Update(ctx, current); err != nil {
				t.Fatal(err)
			}
			pod.Status.Phase = corev1.PodPending
			pod.Status.Conditions = []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
			}}
			if err := c.Status().Update(ctx, &pod); err != nil {
				t.Fatal(err)
			}
			result, err := r.Reconcile(ctx, req)
			if err != nil || result.RequeueAfter <= 0 {
				t.Fatalf("unschedulable replacement should wait for pod or Machine updates: %+v, err=%v", result, err)
			}
			if phase := getAgent(t, c, req.NamespacedName).Status.Phase; phase != kyberv1.AgentPhaseFailed {
				t.Fatalf("unschedulable replacement phase = %s, want Failed", phase)
			}

			binding := &corev1.Binding{
				ObjectMeta: metav1.ObjectMeta{Name: pod.Name, Namespace: pod.Namespace},
				Target:     corev1.ObjectReference{Kind: "Node", Name: "new-node"},
			}
			if err := c.SubResource("binding").Create(ctx, &pod, binding); err != nil {
				t.Fatal(err)
			}
			if err := c.Get(ctx, podKey, &pod); err != nil {
				t.Fatal(err)
			}
			pod.Status.Phase = corev1.PodRunning
			pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}
			if err := c.Status().Update(ctx, &pod); err != nil {
				t.Fatal(err)
			}
			reconcileN(t, r, req, 3)
			if phase := getAgent(t, c, req.NamespacedName).Status.Phase; phase != kyberv1.AgentPhaseStarting {
				t.Fatalf("running unready replacement phase = %s, want Starting", phase)
			}
			pod.Status.Conditions[0].Status = corev1.ConditionTrue
			if err := c.Status().Update(ctx, &pod); err != nil {
				t.Fatal(err)
			}
			reconcileN(t, r, req, 2)
			current = getAgent(t, c, req.NamespacedName)
			if current.Status.Phase != kyberv1.AgentPhaseRunning || current.Status.RestartCount != 0 ||
				current.Status.ObservedGeneration != current.Generation {
				t.Fatalf("replacement did not converge to Running with the same retry budget: %+v", current.Status)
			}
			// The release's Ready replacements were created before the
			// pod config annotation existed. They also must recover in place.
			delete(pod.Annotations, agentPodConfigHashAnnotation)
			if err := c.Update(ctx, &pod); err != nil {
				t.Fatal(err)
			}
			current.Status.Phase = kyberv1.AgentPhaseFailed
			if err := c.Status().Update(ctx, current); err != nil {
				t.Fatal(err)
			}
			reconcileN(t, r, req, 3)
			if phase := getAgent(t, c, req.NamespacedName).Status.Phase; phase != kyberv1.AgentPhaseRunning {
				t.Fatalf("legacy Ready replacement phase = %s, want Running", phase)
			}
			if err := c.Get(ctx, podKey, &pod); err != nil || pod.UID != uid || podTerminating(&pod) {
				t.Fatalf("replacement pod was changed: UID=%s, err=%v", pod.UID, err)
			}
			if err := c.Get(ctx, pvcKey, &pvc); err != nil || pvc.UID != pvcUID {
				t.Fatalf("persistent claim was changed: UID=%s, err=%v", pvc.UID, err)
			}
		})
	}
}

func TestReconciler_MachineRecoveryRejectsForeignPodAndStaleAgentStatus(t *testing.T) {
	c, r, key, stop := setupNodeRecoveryTest(t)
	defer stop()
	ctx := t.Context()
	req := ctrl.Request{NamespacedName: key}
	agent := getAgent(t, c, key)
	agent.Status.Phase = kyberv1.AgentPhaseWaitingForMachine
	if err := c.Status().Update(ctx, agent); err != nil {
		t.Fatal(err)
	}
	podKey := client.ObjectKey{Namespace: key.Namespace, Name: AgentPodName(key.Name)}
	var pod corev1.Pod
	if err := c.Get(ctx, podKey, &pod); err != nil {
		t.Fatal(err)
	}

	// A concurrent Stop must invalidate an adoption computed before that edit.
	stale := agent.DeepCopy()
	agent.Spec.DesiredPhase = kyberv1.AgentPhaseStopped
	if err := c.Update(ctx, agent); err != nil {
		t.Fatal(err)
	}
	if err := r.updatePhase(ctx, stale, kyberv1.AgentPhaseCreating, "", EventExistingPod, &pod); !errors.IsConflict(err) {
		t.Fatalf("updating from stale Agent state = %v, want conflict", err)
	}

	pod.OwnerReferences[0].UID = types.UID("previous-agent")
	if err := c.Update(ctx, &pod); err != nil {
		t.Fatal(err)
	}
	pod.Status.Phase = corev1.PodFailed
	if err := c.Status().Update(ctx, &pod); err != nil {
		t.Fatal(err)
	}
	uid := pod.UID
	if _, err := r.Reconcile(ctx, req); err == nil {
		t.Fatal("recovery with a foreign pod must fail")
	}
	if err := r.createPod(ctx, agent); err == nil {
		t.Fatal("creation with a foreign terminal pod must fail")
	}
	if err := c.Get(ctx, podKey, &pod); err != nil || pod.UID != uid || podTerminating(&pod) {
		t.Fatalf("foreign pod was changed: UID=%s, err=%v", pod.UID, err)
	}
}
