package driver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/klog/v2"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/internal/config"
	"github.com/isac322/versitygw-cosi-driver/internal/state"
)

func (s *ProvisionerServer) identityMode() string {
	if s.iam != nil {
		return config.IdentityModeStandaloneIAM
	}
	return config.IdentityModeLegacyAdmin
}

func (s *ProvisionerServer) grantRecord(ctx context.Context, req *cosi.DriverGrantBucketAccessRequest) (record *state.GrantRecord, needsCreate bool, err error) {
	if s.store == nil {
		if s.iam != nil {
			return nil, false, status.Error(codes.FailedPrecondition, "standalone IAM requires a grant store")
		}
		return nil, false, nil
	}
	intent := &state.GrantRecord{
		AccountID: req.GetAccountId(), IdentityMode: s.identityMode(),
		Protocol: int32(req.GetProtocol().GetType()), AuthType: int32(req.GetAuthenticationType().GetType()),
		Buckets: make([]state.Bucket, 0, len(req.GetBuckets())), Parameters: req.GetParameters(),
	}
	for _, bucket := range req.GetBuckets() {
		intent.Buckets = append(intent.Buckets, state.Bucket{
			BucketID: bucket.GetBucketId(), ObjectData: int32(bucket.GetObjectDataAccessMode().GetMode()),
			ObjectMetadata: int32(bucket.GetObjectMetadataAccessMode().GetMode()), BucketMetadata: int32(bucket.GetBucketMetadataAccessMode().GetMode()),
		})
	}
	slices.SortFunc(intent.Buckets, func(a, b state.Bucket) int { return strings.Compare(a.BucketID, b.BucketID) })
	// encoding/json orders string map keys and omits both empty and nil Parameters.
	canonical, err := json.Marshal(intent)
	if err != nil {
		return nil, false, status.Error(codes.Internal, "could not encode grant intent")
	}
	hash := sha256.Sum256(canonical)
	intent.IntentHash = hex.EncodeToString(hash[:])

	record, err = s.store.Get(ctx, intent.AccountID)
	switch {
	case errors.Is(err, state.ErrNotFound):
		return intent, true, nil
	case err != nil:
		return nil, false, stateRPCError(err)
	case record.IntentHash != intent.IntentHash:
		return nil, false, status.Error(codes.AlreadyExists, "account already has a different grant intent")
	default:
		return record, false, nil
	}
}

func (s *ProvisionerServer) storedGrant(ctx context.Context, accountID string) (*state.GrantRecord, error) {
	if s.store == nil {
		return nil, nil
	}
	record, err := s.store.Get(ctx, accountID)
	if errors.Is(err, state.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, stateRPCError(err)
	}
	return record, nil
}

func (s *ProvisionerServer) deleteGrantRecord(ctx context.Context, accountID string) error {
	if s.store == nil {
		return nil
	}
	if err := s.store.Delete(ctx, accountID); err != nil {
		return stateRPCError(err)
	}
	return nil
}

// Only call this for a reservation created by the current grant when backend
// ownership checks establish that no access could have been provisioned.
func (s *ProvisionerServer) rollbackGrantReservation(ctx context.Context, accountID string) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	if err := s.deleteGrantRecord(cleanupCtx, accountID); err != nil {
		klog.FromContext(ctx).Error(err, "Grant reservation rollback failed", "accountId", accountID)
	}
}

func stateRPCError(err error) error {
	// Secret API responses can include credentials; do not surface the error body.
	switch {
	case errors.Is(err, state.ErrAlreadyExists), errors.Is(err, state.ErrConflict), errors.Is(err, state.ErrNotFound):
		return status.Error(codes.Aborted, "grant state changed; retry the request")
	default:
		return status.Error(backendCode(err), "grant state operation failed")
	}
}
