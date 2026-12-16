package state

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
)

const (
	intentKey = "intent.json"
	accessKey = "access-key-id"
	secretKey = "secret-access-key"
)

// KubeSecretStore stores records in Opaque Secrets in a single namespace.
type KubeSecretStore struct{ secrets coreclient.SecretInterface }

// NewKubeSecretStore uses the supplied namespace-scoped Secret client.
func NewKubeSecretStore(secrets coreclient.SecretInterface) *KubeSecretStore {
	return &KubeSecretStore{secrets: secrets}
}

func secretName(accountID string) string {
	hash := sha256.Sum256([]byte(accountID))
	return "vgw-cosi-grant-" + hex.EncodeToString(hash[:16])
}

// Get loads the grant record from its Secret.
func (s *KubeSecretStore) Get(ctx context.Context, accountID string) (*GrantRecord, error) {
	secret, err := s.secrets.Get(ctx, secretName(accountID), metav1.GetOptions{})
	if err != nil {
		return nil, secretError(err)
	}
	var record GrantRecord
	if err := json.Unmarshal(secret.Data[intentKey], &record); err != nil || record.AccountID != accountID {
		return nil, errors.New("invalid grant record in Secret")
	}
	record.AccessKeyID = string(secret.Data[accessKey])
	record.SecretAccessKey = string(secret.Data[secretKey])
	record.ResourceVersion = secret.ResourceVersion
	return &record, nil
}

// Create reserves the record through an atomic Secret creation.
func (s *KubeSecretStore) Create(ctx context.Context, record *GrantRecord) error {
	secret, err := grantSecret(record)
	if err != nil {
		return err
	}
	stored, err := s.secrets.Create(ctx, secret, metav1.CreateOptions{})
	if err != nil {
		return secretError(err)
	}
	record.ResourceVersion = stored.ResourceVersion
	return nil
}

// Update replaces the Secret if its resource version matches the record.
func (s *KubeSecretStore) Update(ctx context.Context, record *GrantRecord) error {
	if record.ResourceVersion == "" {
		return ErrConflict
	}
	secret, err := grantSecret(record)
	if err != nil {
		return err
	}
	secret.ResourceVersion = record.ResourceVersion
	stored, err := s.secrets.Update(ctx, secret, metav1.UpdateOptions{})
	if err != nil {
		return secretError(err)
	}
	record.ResourceVersion = stored.ResourceVersion
	return nil
}

// Delete removes the grant Secret if it exists.
func (s *KubeSecretStore) Delete(ctx context.Context, accountID string) error {
	err := s.secrets.Delete(ctx, secretName(accountID), metav1.DeleteOptions{})
	if err == nil || apierrors.IsNotFound(err) {
		return nil
	}
	return secretError(err)
}

func grantSecret(record *GrantRecord) (*corev1.Secret, error) {
	intent, err := json.Marshal(record)
	if err != nil {
		return nil, fmt.Errorf("encode grant record: %w", err)
	}
	secret := &corev1.Secret{
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{intentKey: intent, accessKey: []byte(record.AccessKeyID), secretKey: []byte(record.SecretAccessKey)},
	}
	secret.Name = secretName(record.AccountID)
	secret.Labels = map[string]string{
		"app.kubernetes.io/managed-by":                        "versitygw-cosi-driver",
		"versitygw-cosi-driver.isac322.github.io/record-type": "grant",
	}
	return secret, nil
}

func secretError(err error) error {
	switch {
	case apierrors.IsNotFound(err):
		return ErrNotFound
	case apierrors.IsAlreadyExists(err):
		return ErrAlreadyExists
	case apierrors.IsConflict(err):
		return ErrConflict
	default:
		return fmt.Errorf("grant Secret operation: %w", err)
	}
}
