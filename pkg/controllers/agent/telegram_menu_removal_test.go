package agent

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// recordingMenuRemover records each Secret it was asked to clear and whether
// that Secret still existed in the cluster at that moment.
type recordingMenuRemover struct {
	k8s          client.Client
	removed      []string
	tokens       []string
	stillPresent []bool
}

func (r *recordingMenuRemover) Remove(ctx context.Context, sec *corev1.Secret) {
	r.removed = append(r.removed, sec.Name)
	r.tokens = append(r.tokens, string(sec.Data[TelegramTokenKey]))
	err := r.k8s.Get(ctx, types.NamespacedName{Name: sec.Name, Namespace: sec.Namespace}, &corev1.Secret{})
	r.stillPresent = append(r.stillPresent, err == nil)
}

// TestReconciler_Deletion_RemovesTelegramConsoleButtonBeforeDeletingToken:
// the bot token is the only thing that can take the console menu button off
// an agent's bot (MAT-236), so the finalizer has to use it before deleting
// the Secret that holds it — and only for the Telegram Secret.
func TestReconciler_Deletion_RemovesTelegramConsoleButtonBeforeDeletingToken(t *testing.T) {
	k8sClient, teardown := setupEnvtest(t)
	defer teardown()

	const ns = "test-telegram-menu-removal"
	r := newReconciler(k8sClient, buildTestScheme())
	remover := &recordingMenuRemover{k8s: k8sClient}
	r.TelegramMenu = remover

	if err := k8sClient.Create(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
		t.Fatalf("creating namespace: %v", err)
	}
	agent := newTestAgent("alice", ns)
	if err := k8sClient.Create(context.Background(), agent); err != nil {
		t.Fatalf("creating agent: %v", err)
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "alice", Namespace: ns}}
	reconcileN(t, r, req, 1)

	for name, data := range map[string]map[string][]byte{
		"alice-telegram": {TelegramTokenKey: []byte("123:abc"), TelegramAllowedUserIDsKey: []byte("1000000001")},
		"alice-oauth":    {"token": []byte("oauth")},
	} {
		sec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{"kyber.io/agent": "alice"}},
			Data:       data,
		}
		if err := k8sClient.Create(context.Background(), sec); err != nil {
			t.Fatalf("creating secret %s: %v", name, err)
		}
	}

	if err := k8sClient.Delete(context.Background(), getAgent(t, k8sClient, req.NamespacedName)); err != nil {
		t.Fatalf("deleting agent: %v", err)
	}
	reconcileN(t, r, req, 3)

	if len(remover.removed) != 1 || remover.removed[0] != "alice-telegram" {
		t.Fatalf("Remove called for %v, want exactly [alice-telegram]", remover.removed)
	}
	if remover.tokens[0] != "123:abc" {
		t.Errorf("Remove was handed token %q, want the stored bot token", remover.tokens[0])
	}
	if !remover.stillPresent[0] {
		t.Error("the Telegram Secret was already deleted when Remove ran")
	}
	err := k8sClient.Get(context.Background(), types.NamespacedName{Name: "alice-telegram", Namespace: ns}, &corev1.Secret{})
	if !errors.IsNotFound(err) {
		t.Errorf("alice-telegram should be deleted after the button is removed, got err=%v", err)
	}
}
