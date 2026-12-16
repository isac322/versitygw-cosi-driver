package state

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

func TestKubeSecretStore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	client := fake.NewSimpleClientset()
	client.PrependReactor("create", "secrets", func(action clienttesting.Action) (bool, runtime.Object, error) {
		// The fake tracker does not implement API server resource versions.
		if create, ok := action.(clienttesting.CreateAction); ok {
			if secret, ok := create.GetObject().(*corev1.Secret); ok {
				secret.ResourceVersion = "1"
			}
		}
		return false, nil, nil
	})
	client.PrependReactor("update", "secrets", func(action clienttesting.Action) (bool, runtime.Object, error) {
		update, ok := action.(clienttesting.UpdateAction)
		if !ok {
			return true, nil, errors.New("expected update action")
		}
		secret, ok := update.GetObject().(*corev1.Secret)
		if !ok {
			return true, nil, errors.New("expected Secret update")
		}
		old, err := client.Tracker().Get(action.GetResource(), action.GetNamespace(), secret.Name)
		if err != nil {
			return true, nil, err
		}
		if oldSecret, ok := old.(*corev1.Secret); !ok || secret.ResourceVersion != oldSecret.ResourceVersion {
			return true, nil, apierrors.NewConflict(action.GetResource().GroupResource(), secret.Name, errors.New("stale version"))
		}
		secret.ResourceVersion = "2"
		return false, nil, nil
	})
	secrets := client.CoreV1().Secrets("grant-state")
	store := NewKubeSecretStore(secrets)
	const accountID = "ba-Test/account.with_unsupported_DNS_characters"
	_, err := store.Get(ctx, accountID)
	require.ErrorIs(t, err, ErrNotFound)
	record := &GrantRecord{AccountID: accountID, IdentityMode: "standalone-iam", AccessKeyID: "key-id", SecretAccessKey: "test-key-secret", Buckets: []Bucket{{BucketID: "data"}}}
	require.NoError(t, store.Create(ctx, record))
	require.Equal(t, "1", record.ResourceVersion)
	require.ErrorIs(t, store.Create(ctx, &GrantRecord{AccountID: accountID}), ErrAlreadyExists)
	raw, err := secrets.Get(ctx, secretName(accountID), metav1.GetOptions{})
	require.NoError(t, err)
	require.Regexp(t, `^vgw-cosi-grant-[a-f0-9]{32}$`, raw.Name)
	require.Equal(t, corev1.SecretTypeOpaque, raw.Type)
	require.Equal(t, "versitygw-cosi-driver", raw.Labels["app.kubernetes.io/managed-by"])
	require.Equal(t, "grant", raw.Labels["versitygw-cosi-driver.isac322.github.io/record-type"])
	require.NotContains(t, string(raw.Data[intentKey]), "test-key-secret")
	require.Equal(t, "key-id", string(raw.Data[accessKey]))
	require.Equal(t, "test-key-secret", string(raw.Data[secretKey]))
	stale, err := store.Get(ctx, accountID)
	require.NoError(t, err)
	require.Equal(t, record, stale)
	record.AccessKeyID = "rotated-id"
	require.NoError(t, store.Update(ctx, record))
	require.Equal(t, "2", record.ResourceVersion)
	require.ErrorIs(t, store.Update(ctx, stale), ErrConflict)
	current, err := store.Get(ctx, accountID)
	require.NoError(t, err)
	require.Equal(t, "rotated-id", current.AccessKeyID)
	require.NoError(t, store.Delete(ctx, accountID))
	require.NoError(t, store.Delete(ctx, accountID))
	_, err = store.Get(ctx, accountID)
	require.ErrorIs(t, err, ErrNotFound)
}
