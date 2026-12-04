package api

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const nodeAgentComponentLabel = "app.kubernetes.io/component=node-agent"

// findMachineNodeAgentPod resolves a node-agent using the Machine's canonical
// Kubernetes node binding and the component label emitted by the Helm chart.
// A missing binding or pod is reported as an empty name. Multiple matches are
// an error rather than an arbitrary choice.
func findMachineNodeAgentPod(ctx context.Context, client kubernetes.Interface, namespace, nodeName string) (string, error) {
	if nodeName == "" {
		return "", nil
	}
	pods, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: nodeAgentComponentLabel})
	if err != nil {
		return "", fmt.Errorf("listing node-agent pods: %w", err)
	}
	var match *corev1.Pod
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.Spec.NodeName != nodeName {
			continue
		}
		if match != nil {
			return "", fmt.Errorf("multiple node-agent pods found on node %q", nodeName)
		}
		match = pod
	}
	if match == nil {
		return "", nil
	}
	return match.Name, nil
}
