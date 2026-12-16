package driver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/aws/smithy-go"
	"github.com/versity/versitygw/auth"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"k8s.io/klog/v2"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/internal/config"
	"github.com/isac322/versitygw-cosi-driver/internal/state"
	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

var errLegacyUserConflict = status.Error(codes.AlreadyExists, "access account already exists with a different role")

type accountLock struct {
	sync.Mutex
	users int
}

// ProvisionerServer implements the COSI ProvisionerServer interface.
type ProvisionerServer struct {
	cosi.UnimplementedProvisionerServer

	client             *versitygw.Client
	iam                *versitygw.IAMClient
	store              state.Store
	advertisedEndpoint string
	region             string
	addressingStyle    cosi.S3AddressingStyle_Style

	accountLocksMu sync.Mutex
	accountLocks   map[string]*accountLock
}

// NewProvisionerServer creates a server that advertises s3Endpoint and region to bucket consumers.
func NewProvisionerServer(client *versitygw.Client, s3Endpoint, region string) *ProvisionerServer {
	return NewProvisionerServerWithAddressing(client, s3Endpoint, region, cosi.S3AddressingStyle_PATH)
}

// NewProvisionerServerWithAddressing configures the S3 connection details advertised to workloads.
func NewProvisionerServerWithAddressing(client *versitygw.Client, advertisedEndpoint, region string, style cosi.S3AddressingStyle_Style) *ProvisionerServer {
	return NewProvisionerServerWithIdentity(client, advertisedEndpoint, region, style, nil, nil)
}

// NewProvisionerServerWithIdentity selects standalone IAM when iam is non-nil.
// Standalone IAM requires a grant store; legacy Admin API can operate without one.
func NewProvisionerServerWithIdentity(client *versitygw.Client, advertisedEndpoint, region string, style cosi.S3AddressingStyle_Style, iam *versitygw.IAMClient, store state.Store) *ProvisionerServer {
	if region == "" {
		region = config.DefaultRegion
	}
	return &ProvisionerServer{client: client, advertisedEndpoint: advertisedEndpoint, region: region, addressingStyle: style, iam: iam, store: store}
}

// Hold the account lock before acquiring any bucket policy locks.
func (s *ProvisionerServer) lockAccount(accountID string) *accountLock {
	s.accountLocksMu.Lock()
	lock := s.accountLocks[accountID]
	if lock == nil {
		if s.accountLocks == nil {
			s.accountLocks = make(map[string]*accountLock)
		}
		lock = new(accountLock)
		s.accountLocks[accountID] = lock
	}
	lock.users++
	s.accountLocksMu.Unlock()
	lock.Lock()
	return lock
}

func (s *ProvisionerServer) unlockAccount(accountID string, lock *accountLock) {
	lock.Unlock()
	s.accountLocksMu.Lock()
	lock.users--
	if lock.users == 0 {
		delete(s.accountLocks, accountID)
	}
	s.accountLocksMu.Unlock()
}

// DriverCreateBucket provisions the specified bucket if it is not already owned by the driver.
func (s *ProvisionerServer) DriverCreateBucket(ctx context.Context, req *cosi.DriverCreateBucketRequest) (*cosi.DriverCreateBucketResponse, error) {
	bucket := req.GetBucketId()
	if err := validateBucketName(bucket); err != nil {
		return nil, err
	}
	bucketCfg, err := parseBucketOptions(req.GetProtocols(), req.GetParameters())
	if err != nil {
		return nil, err
	}
	klog.FromContext(ctx).V(4).Info("DriverCreateBucket", "bucketId", bucket)

	if err := s.client.CreateBucket(ctx, bucket); err != nil {
		return nil, bucketRPCError(ctx, err, "create bucket", bucket)
	}
	if err := s.client.ApplyBucketConfiguration(ctx, bucket, bucketCfg); err != nil {
		return nil, bucketRPCError(ctx, err, "configure bucket", bucket)
	}
	return &cosi.DriverCreateBucketResponse{BucketInfo: s.bucketInfo(bucket)}, nil
}

// DriverGetBucket describes an existing bucket without provisioning it.
func (s *ProvisionerServer) DriverGetBucket(ctx context.Context, req *cosi.DriverGetBucketRequest) (*cosi.DriverGetBucketResponse, error) {
	bucket := req.GetBucketId()
	if err := validateBucketName(bucket); err != nil {
		return nil, err
	}
	bucketCfg, owner, err := parseBucketImportOptions(req.GetProtocols(), req.GetParameters())
	if err != nil {
		return nil, err
	}
	if err := s.client.HeadBucketWithOwner(ctx, bucket, owner); err != nil {
		if owner != "" && errors.Is(err, versitygw.ErrPermissionDenied) {
			return nil, status.Error(codes.AlreadyExists, "could not verify the existing bucket's expected owner")
		}
		return nil, bucketRPCError(ctx, err, "get bucket", bucket)
	}
	if err := s.client.CheckBucketConfiguration(ctx, bucket, bucketCfg); err != nil {
		if errors.Is(err, versitygw.ErrBucketConfigurationMismatch) {
			return nil, status.Error(codes.AlreadyExists, "existing bucket does not match the requested configuration")
		}
		return nil, bucketRPCError(ctx, err, "check existing bucket configuration", bucket)
	}
	return &cosi.DriverGetBucketResponse{BucketInfo: s.bucketInfo(bucket)}, nil
}

// DriverDeleteBucket deletes an empty bucket owned by the driver.
func (s *ProvisionerServer) DriverDeleteBucket(ctx context.Context, req *cosi.DriverDeleteBucketRequest) (*cosi.DriverDeleteBucketResponse, error) {
	bucket := req.GetBucketId()
	if err := validateBucketName(bucket); err != nil {
		return nil, err
	}
	if err := validateParametersSize(req.GetParameters()); err != nil {
		return nil, err
	}
	klog.FromContext(ctx).V(4).Info("DriverDeleteBucket", "bucketId", bucket)

	if err := s.client.DeleteBucket(ctx, bucket); err != nil && !errors.Is(err, versitygw.ErrNoSuchBucket) {
		return nil, bucketRPCError(ctx, err, "delete bucket", bucket)
	}
	return &cosi.DriverDeleteBucketResponse{}, nil
}

// DriverGrantBucketAccess grants the requested modes on each bucket to one account.
func (s *ProvisionerServer) DriverGrantBucketAccess(ctx context.Context, req *cosi.DriverGrantBucketAccessRequest) (*cosi.DriverGrantBucketAccessResponse, error) {
	accountID := req.GetAccountId()
	if err := validateAccountID(accountID); err != nil {
		return nil, err
	}
	if err := validateProtocol(req.GetProtocol()); err != nil {
		return nil, err
	}
	if err := validateAuthenticationType(req.GetAuthenticationType()); err != nil {
		return nil, err
	}
	prefix, err := parseAccessOptions(req.GetParameters())
	if err != nil {
		return nil, err
	}
	buckets := req.GetBuckets()
	if len(buckets) == 0 {
		return nil, status.Error(codes.InvalidArgument, "at least one bucket is required")
	}
	if err := validateAccessBuckets(buckets); err != nil {
		return nil, err
	}
	klog.FromContext(ctx).V(4).Info("DriverGrantBucketAccess", "buckets", len(buckets))

	lock := s.lockAccount(accountID)
	defer s.unlockAccount(accountID, lock)

	record, needsCreate, err := s.grantRecord(ctx, req)
	if err != nil {
		return nil, err
	}
	var document []byte
	if s.iam != nil {
		document, err = iamPolicyDocument(buckets, prefix)
		if err != nil {
			return nil, iamRPCError(err, "preflight IAM policy")
		}
	}

	for _, bucket := range buckets {
		id := bucket.GetBucketId()
		if err := s.client.HeadBucket(ctx, id); err != nil {
			return nil, bucketRPCError(ctx, err, "get bucket before grant", id)
		}
	}

	if needsCreate {
		if err := s.store.Create(ctx, record); err != nil {
			return nil, stateRPCError(err)
		}
	}
	if s.iam != nil {
		key, secret, err := s.grantIAM(ctx, record, document, needsCreate)
		if err != nil {
			return nil, err
		}
		return s.accessResponse(buckets, key, secret), nil
	}

	secret, created, err := s.getOrCreateAccessSecret(ctx, accountID)
	if err != nil {
		if needsCreate && errors.Is(err, errLegacyUserConflict) {
			s.rollbackGrantReservation(ctx, accountID)
		}
		return nil, err
	}

	persistedAny := false
	for _, bucket := range buckets {
		id := bucket.GetBucketId()
		policy := policyForModes(bucket, prefix)
		if err := s.client.SetAccessPolicy(ctx, id, accountID, policy); err != nil {
			if created && !persistedAny && canRollbackAccessAccount(err) {
				s.rollbackAccessAccount(ctx, accountID)
			}
			return nil, bucketRPCError(ctx, err, "set access statement", id)
		}
		persistedAny = persistedAny || len(policy.Actions) > 0 || policy.ListObjects
	}
	if record != nil && record.AccessKeyID != accountID {
		// The legacy API can recover the secret; only the successful grant marker is needed here.
		record.AccessKeyID = accountID
		if err := s.store.Update(ctx, record); err != nil {
			return nil, stateRPCError(err)
		}
	}
	return s.accessResponse(buckets, accountID, secret), nil
}

func (s *ProvisionerServer) accessResponse(buckets []*cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket, key, secret string) *cosi.DriverGrantBucketAccessResponse {
	granted := make([]*cosi.DriverGrantBucketAccessResponse_AccessGrantedBucket, 0, len(buckets))
	for _, bucket := range buckets {
		id := bucket.GetBucketId()
		granted = append(granted, &cosi.DriverGrantBucketAccessResponse_AccessGrantedBucket{
			BucketId:   id,
			BucketInfo: s.bucketInfo(id),
		})
	}
	return &cosi.DriverGrantBucketAccessResponse{
		Buckets: granted,
		Credentials: &cosi.CredentialInfo{S3: &cosi.S3CredentialInfo{
			AccessKeyId:     key,
			AccessSecretKey: secret,
		}},
	}
}

// DriverRevokeBucketAccess removes the account's policy statements before deleting the account.
func (s *ProvisionerServer) DriverRevokeBucketAccess(ctx context.Context, req *cosi.DriverRevokeBucketAccessRequest) (*cosi.DriverRevokeBucketAccessResponse, error) {
	accountID := req.GetAccountId()
	if err := validateAccountID(accountID); err != nil {
		return nil, err
	}
	if err := validateProtocol(req.GetProtocol()); err != nil {
		return nil, err
	}
	if err := validateAuthenticationType(req.GetAuthenticationType()); err != nil {
		return nil, err
	}
	if err := validateParametersSize(req.GetParameters()); err != nil {
		return nil, err
	}
	buckets := req.GetBuckets()
	if len(buckets) == 0 {
		return nil, status.Error(codes.InvalidArgument, "at least one bucket is required")
	}
	seen := make(map[string]struct{}, len(buckets))
	bucketIDs := make([]string, 0, len(buckets))
	for _, bucket := range buckets {
		id := bucket.GetBucketId()
		if err := validateBucketName(id); err != nil {
			return nil, err
		}
		if _, exists := seen[id]; !exists {
			seen[id] = struct{}{}
			bucketIDs = append(bucketIDs, id)
		}
	}
	klog.FromContext(ctx).V(4).Info("DriverRevokeBucketAccess", "buckets", len(bucketIDs))

	lock := s.lockAccount(accountID)
	defer s.unlockAccount(accountID, lock)

	record, err := s.storedGrant(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if record != nil && record.IdentityMode != s.identityMode() {
		return nil, status.Error(codes.FailedPrecondition, "grant was created in a different identity mode")
	}

	if s.iam != nil {
		if err := s.revokeIAM(ctx, accountID); err != nil {
			return nil, err
		}
		return &cosi.DriverRevokeBucketAccessResponse{}, nil
	}

	if record != nil {
		bucketIDs = bucketIDs[:0]
		for _, bucket := range record.Buckets {
			bucketIDs = append(bucketIDs, bucket.BucketID)
		}
	}

	account, err := s.client.GetUser(ctx, accountID)
	absent := errors.Is(err, auth.ErrNoSuchUser)
	if !absent {
		if err != nil {
			return nil, adminRPCError(err, "look up access account")
		}
		// The sidecar can request cleanup after a rejected grant. Do not modify foreign accounts or their policies.
		if account.Role != auth.RoleUser {
			return &cosi.DriverRevokeBucketAccessResponse{}, nil
		}
	}

	for _, id := range bucketIDs {
		if err := s.client.RemoveAccessPolicy(ctx, id, accountID); err != nil && !errors.Is(err, versitygw.ErrNoSuchBucket) {
			return nil, bucketRPCError(ctx, err, "remove access statement", id)
		}
	}
	if !absent {
		if err := s.client.DeleteUser(ctx, accountID); err != nil && !errors.Is(err, auth.ErrNoSuchUser) {
			return nil, adminRPCError(err, "delete access account")
		}
	}
	if err := s.deleteGrantRecord(ctx, accountID); err != nil {
		return nil, err
	}
	return &cosi.DriverRevokeBucketAccessResponse{}, nil
}

func (s *ProvisionerServer) bucketInfo(bucket string) *cosi.BucketInfo {
	return &cosi.BucketInfo{S3: &cosi.S3BucketInfo{
		BucketName:      bucket,
		Endpoint:        s.advertisedEndpoint,
		Region:          s.region,
		AddressingStyle: &cosi.S3AddressingStyle{Style: s.addressingStyle},
	}}
}

func (s *ProvisionerServer) getOrCreateAccessSecret(ctx context.Context, accountID string) (secret string, created bool, err error) {
	var random [20]byte
	_, _ = rand.Read(random[:])
	secret = hex.EncodeToString(random[:])

	err = s.client.CreateUser(ctx, accountID, secret, auth.RoleUser)
	if err == nil {
		return secret, true, nil
	}
	if !errors.Is(err, auth.ErrUserExists) {
		return "", false, adminRPCError(err, "create access account")
	}

	account, err := s.client.GetUser(ctx, accountID)
	if err != nil {
		return "", false, adminRPCError(err, "look up access account")
	}
	if account.Role != auth.RoleUser {
		return "", false, errLegacyUserConflict
	}
	if account.Secret == "" {
		return "", false, status.Error(codes.Internal, "existing access account has no secret key")
	}
	return account.Secret, false, nil
}

func canRollbackAccessAccount(err error) bool {
	// A failed read-back cannot establish that the write had no effect.
	if errors.Is(err, versitygw.ErrPolicyVerification) {
		return false
	}
	return errors.Is(err, versitygw.ErrPolicyNotPersisted) ||
		errors.Is(err, versitygw.ErrInvalidPolicy) ||
		errors.Is(err, versitygw.ErrPolicyTooLarge) ||
		errors.Is(err, versitygw.ErrPolicyStatementConflict) ||
		errors.Is(err, versitygw.ErrNoSuchBucket)
}

func (s *ProvisionerServer) rollbackAccessAccount(ctx context.Context, accountID string) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	if err := s.client.DeleteUser(cleanupCtx, accountID); err != nil {
		klog.FromContext(ctx).Error(adminRPCError(err, "delete access account"), "Grant rollback failed", "accountId", accountID)
	}
}

func validateProtocol(protocol *cosi.ObjectProtocol) error {
	if protocol.GetType() != cosi.ObjectProtocol_S3 {
		return status.Error(codes.InvalidArgument, "only the S3 object protocol is supported")
	}
	return nil
}

func validateAuthenticationType(authentication *cosi.AuthenticationType) error {
	if authentication.GetType() != cosi.AuthenticationType_KEY {
		return status.Error(codes.InvalidArgument, "only KEY authentication is supported")
	}
	return nil
}

func validateParametersSize(parameters map[string]string) error {
	const maxBytes = 4096
	size := 0
	for key, value := range parameters {
		// A map entry always encodes both string fields, even when empty.
		entry := protowire.SizeTag(1) + protowire.SizeBytes(len(key)) +
			protowire.SizeTag(2) + protowire.SizeBytes(len(value))
		size += protowire.SizeTag(1) + protowire.SizeBytes(entry) // Parameters uses a one-byte tag in each RPC.
		if size > maxBytes {
			return status.Error(codes.InvalidArgument, "parameters must encode to no more than 4096 bytes")
		}
	}
	return nil
}

func bucketRPCError(ctx context.Context, err error, operation, bucket string) error {
	code, message := bucketErrorDetails(err)
	// Backend XML and transport errors can contain credentials. Log only typed details.
	klog.FromContext(ctx).V(4).Info("S3 operation failed", "operation", operation, "bucketId", bucket, "code", code, "reason", message)
	return status.Error(code, operation+": "+message)
}

func bucketErrorDetails(err error) (code codes.Code, message string) {
	switch {
	case errors.Is(err, versitygw.ErrBucketAlreadyExists):
		return codes.AlreadyExists, "bucket already exists"
	case errors.Is(err, versitygw.ErrNoSuchBucket):
		return codes.NotFound, "bucket does not exist"
	case errors.Is(err, versitygw.ErrBucketNotEmpty):
		return codes.FailedPrecondition, "bucket is not empty"
	case errors.Is(err, versitygw.ErrPolicyVerification):
		return backendCode(err), "could not verify bucket policy after writing it"
	case errors.Is(err, versitygw.ErrPolicyNotPersisted):
		return codes.FailedPrecondition, "gateway did not persist bucket policy"
	case errors.Is(err, versitygw.ErrBucketConfigurationMismatch):
		return codes.FailedPrecondition, "gateway did not confirm the requested bucket configuration"
	case errors.Is(err, versitygw.ErrPolicyStatementConflict):
		return codes.AlreadyExists, "bucket policy statement with matching SID is not owned by the driver"
	case errors.Is(err, versitygw.ErrInvalidPolicy):
		return codes.Internal, "invalid bucket policy"
	case errors.Is(err, versitygw.ErrPolicyTooLarge):
		return codes.ResourceExhausted, "bucket policy exceeds size limit"
	case errors.Is(err, versitygw.ErrGatewayAuth):
		return codes.FailedPrecondition, "gateway rejected configured credentials"
	case errors.Is(err, versitygw.ErrPermissionDenied):
		return codes.PermissionDenied, "permission denied"
	case errors.Is(err, context.Canceled):
		return codes.Canceled, "request canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return codes.DeadlineExceeded, "request deadline exceeded"
	}
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok && apiErr.ErrorCode() == "InvalidBucketName" {
		return codes.InvalidArgument, "invalid bucket name"
	}
	return codes.Internal, "VersityGW S3 request failed"
}

func adminRPCError(err error, operation string) error {
	// An Admin API error body may echo sensitive account data. Do not expose it in a status the sidecar logs.
	return status.Error(backendCode(err), operation+": VersityGW Admin API request failed")
}

func backendCode(err error) codes.Code {
	switch {
	case errors.Is(err, auth.ErrUserExists):
		return codes.AlreadyExists
	case errors.Is(err, auth.ErrNoSuchUser):
		return codes.NotFound
	case errors.Is(err, versitygw.ErrPolicyNotPersisted), errors.Is(err, versitygw.ErrGatewayAuth):
		return codes.FailedPrecondition
	case errors.Is(err, versitygw.ErrPermissionDenied):
		return codes.PermissionDenied
	case errors.Is(err, context.Canceled):
		return codes.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return codes.DeadlineExceeded
	default:
		return codes.Internal
	}
}
