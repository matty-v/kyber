package api

import (
	"context"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// patchAgentStatus retries changes to list fields against a fresh resource
// version so appends from different API replicas cannot overwrite each other.
func patchAgentStatus(ctx context.Context, writer client.Client, reader client.Reader, key client.ObjectKey, mutate func(*kyberv1.AgentStatus)) error {
	if reader == nil {
		reader = writer
	}
	var uid types.UID
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		agent := &kyberv1.Agent{}
		if err := reader.Get(ctx, key, agent); err != nil {
			return err
		}
		if uid != "" && agent.UID != uid {
			return apierrors.NewNotFound(kyberv1.GroupVersion.WithResource("agents").GroupResource(), key.Name)
		}
		uid = agent.UID
		patch := client.MergeFromWithOptions(agent.DeepCopy(), client.MergeFromWithOptimisticLock{})
		mutate(&agent.Status)
		return writer.Status().Patch(ctx, agent, patch)
	})
}
