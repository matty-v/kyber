package api

import (
	"context"
	"os"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestFindMachineNodeAgentPodUsesChartComponentAndMachineNode(t *testing.T) {
	chart, err := os.ReadFile("../../deploy/helm/kyber/templates/node-agent/daemonset.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(chart), "app.kubernetes.io/component: node-agent") {
		t.Fatal("node-agent DaemonSet no longer emits the discovery component label")
	}

	tests := []struct {
		name    string
		node    string
		pods    []corev1.Pod
		want    string
		wantErr bool
	}{
		{
			name: "finds chart pod on machine bound node",
			node: "worker-a",
			pods: []corev1.Pod{
				{ObjectMeta: metav1.ObjectMeta{Name: "on-other-node", Labels: map[string]string{"app.kubernetes.io/component": "node-agent"}}, Spec: corev1.PodSpec{NodeName: "worker-b"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "legacy-name-label", Labels: map[string]string{"app.kubernetes.io/name": "node-agent", "kyber.io/machine": "machine-a"}}, Spec: corev1.PodSpec{NodeName: "worker-a"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "chart-pod", Labels: map[string]string{"app.kubernetes.io/name": "kyber", "app.kubernetes.io/component": "node-agent"}}, Spec: corev1.PodSpec{NodeName: "worker-a"}},
			},
			want: "chart-pod",
		},
		{name: "unbound machine does not choose arbitrary pod", node: "", pods: []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "some-pod", Labels: map[string]string{"app.kubernetes.io/component": "node-agent"}}, Spec: corev1.PodSpec{NodeName: "worker-a"}}}},
		{name: "no pod on bound node", node: "worker-a", pods: []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "other", Labels: map[string]string{"app.kubernetes.io/component": "node-agent"}}, Spec: corev1.PodSpec{NodeName: "worker-b"}}}},
		{name: "ambiguous pods fail closed", node: "worker-a", wantErr: true, pods: []corev1.Pod{
			{ObjectMeta: metav1.ObjectMeta{Name: "one", Labels: map[string]string{"app.kubernetes.io/component": "node-agent"}}, Spec: corev1.PodSpec{NodeName: "worker-a"}},
			{ObjectMeta: metav1.ObjectMeta{Name: "two", Labels: map[string]string{"app.kubernetes.io/component": "node-agent"}}, Spec: corev1.PodSpec{NodeName: "worker-a"}},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			for i := range tc.pods {
				if _, err := client.CoreV1().Pods("kyber-system").Create(context.Background(), &tc.pods[i], metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			got, err := findMachineNodeAgentPod(context.Background(), client, "kyber-system", tc.node)
			if (err != nil) != tc.wantErr {
				t.Fatalf("findMachineNodeAgentPod() error = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("findMachineNodeAgentPod() = %q, want %q", got, tc.want)
			}
		})
	}
}
