package driver

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/versity/versitygw/auth"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/klog/v2"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/internal/state"
	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

const iamPolicyName = "versitygw-cosi-driver"

type iamStatement struct {
	Effect    string
	Action    []string
	Resource  []string
	Condition map[string]map[string]string `json:",omitempty"`
}

func iamPolicyDocument(buckets []*cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket, prefix string) ([]byte, error) {
	statements := make([]iamStatement, 0, len(buckets))
	for _, bucket := range buckets {
		access := policyForModes(bucket, prefix)
		if len(access.Actions) != 0 {
			statements = append(statements, iamStatement{Effect: "Allow", Action: access.Actions, Resource: access.Resources})
		}
		if access.ListObjects {
			statements = append(statements, iamStatement{
				Effect: "Allow", Action: []string{auth.ListBucketAction.String(), auth.ListBucketVersionsAction.String()},
				Resource:  []string{"arn:aws:s3:::" + bucket.GetBucketId()},
				Condition: map[string]map[string]string{"StringLike": {"s3:prefix": prefix + "*"}},
			})
		}
	}
	// IAM rejects an empty Statement array. An all-ANY grant has no inline policy.
	if len(statements) == 0 {
		return nil, nil
	}
	document, err := json.Marshal(struct {
		Version   string
		Statement []iamStatement
	}{"2012-10-17", statements})
	if err != nil {
		return nil, versitygw.ErrInvalidPolicy
	}
	if len(document) > versitygw.MaxIAMInlinePolicyBytes {
		return nil, versitygw.ErrPolicyTooLarge
	}
	return document, nil
}

func (s *ProvisionerServer) grantIAM(ctx context.Context, record *state.GrantRecord, policy []byte) (keyID, secret string, err error) {
	userName := record.AccountID
	user, err := s.iam.EnsureIAMUser(ctx, userName, versitygw.IAMUserPath)
	if err != nil {
		return "", "", iamRPCError(err, "ensure IAM user")
	}
	keys, err := s.iam.ListIAMAccessKeys(ctx, userName)
	if err != nil {
		return "", "", iamRPCError(err, "list IAM access keys")
	}
	if record.SecretAccessKey != "" && slices.Contains(keys, record.AccessKeyID) {
		if err := s.putIAMPolicy(ctx, userName, policy); err != nil {
			return "", "", err
		}
		return record.AccessKeyID, record.SecretAccessKey, nil
	}

	// IAM returns secrets only at creation. Recover from an interrupted mint by
	// deleting unreadable keys only after establishing ownership above.
	for _, key := range keys {
		if err := s.iam.DeleteIAMAccessKey(ctx, userName, key); err != nil {
			return "", "", iamRPCError(err, "delete unreadable IAM access key")
		}
	}
	if err := s.putIAMPolicy(ctx, userName, policy); err != nil {
		return "", "", err
	}
	keyID, secret, err = s.iam.CreateIAMAccessKey(ctx, userName)
	if err != nil {
		return "", "", iamRPCError(err, "create IAM access key")
	}
	record.IAMUserName, record.IAMUserPath, record.IAMUserARN = user.Name, user.Path, user.ARN
	record.AccessKeyID, record.SecretAccessKey = keyID, secret
	if err := s.store.Update(ctx, record); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if cleanupErr := s.iam.DeleteIAMAccessKey(cleanupCtx, userName, keyID); cleanupErr != nil {
			klog.FromContext(ctx).Error(iamRPCError(cleanupErr, "delete IAM access key"), "Grant rollback failed", "accountId", userName)
		}
		return "", "", stateRPCError(err)
	}
	return keyID, secret, nil
}

func (s *ProvisionerServer) putIAMPolicy(ctx context.Context, userName string, policy []byte) error {
	var err error
	if len(policy) == 0 {
		err = s.iam.DeleteIAMUserInlinePolicy(ctx, userName, iamPolicyName)
	} else {
		err = s.iam.PutIAMUserInlinePolicy(ctx, userName, iamPolicyName, policy)
	}
	if err != nil {
		return iamRPCError(err, "apply IAM user policy")
	}
	return nil
}

func (s *ProvisionerServer) revokeIAM(ctx context.Context, accountID string) error {
	if s.store == nil {
		return status.Error(codes.FailedPrecondition, "standalone IAM requires a grant store")
	}
	record, err := s.storedGrant(ctx, accountID)
	if err != nil {
		return err
	}
	if record != nil && record.IdentityMode != s.identityMode() {
		return nil
	}
	user, err := s.iam.GetIAMUser(ctx, accountID)
	if errors.Is(err, versitygw.ErrIAMNoSuchEntity) {
		return s.deleteGrantRecord(ctx, accountID)
	}
	if err != nil {
		return iamRPCError(err, "look up IAM user")
	}
	if user.Name != accountID || user.Path != versitygw.IAMUserPath {
		return nil
	}

	if err := s.iam.DeleteIAMUserInlinePolicy(ctx, accountID, iamPolicyName); err != nil {
		return iamRPCError(err, "delete IAM user policy")
	}
	keys, err := s.iam.ListIAMAccessKeys(ctx, accountID)
	if err != nil && !errors.Is(err, versitygw.ErrIAMNoSuchEntity) {
		return iamRPCError(err, "list IAM access keys")
	}
	for _, key := range keys {
		if err := s.iam.DeleteIAMAccessKey(ctx, accountID, key); err != nil {
			return iamRPCError(err, "delete IAM access key")
		}
	}
	if err := s.iam.DeleteIAMUser(ctx, accountID); err != nil {
		return iamRPCError(err, "delete IAM user")
	}
	return s.deleteGrantRecord(ctx, accountID)
}

func iamRPCError(err error, operation string) error {
	switch {
	case errors.Is(err, versitygw.ErrUserConflict):
		return status.Error(codes.AlreadyExists, "existing IAM user is not owned by the driver")
	case errors.Is(err, versitygw.ErrPolicyTooLarge):
		return status.Error(codes.ResourceExhausted, "IAM user inline policy exceeds 2048 bytes")
	case errors.Is(err, versitygw.ErrIAMNoSuchEntity):
		return status.Error(codes.NotFound, operation+": IAM entity not found")
	default:
		return status.Error(backendCode(err), operation+": VersityGW IAM API request failed")
	}
}
