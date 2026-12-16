package driver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"

	smithy "github.com/aws/smithy-go"
	"github.com/versity/versitygw/auth"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/klog/v2"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

// ProvisionerServer implements the COSI ProvisionerServer interface.
type ProvisionerServer struct {
	cosi.UnimplementedProvisionerServer

	client               *versitygw.Client
	s3AdvertisedEndpoint string
	region               string

	accessLocksMu sync.Mutex
	accessLocks   map[string]*bucketAccessLock
}

type bucketAccessLock struct {
	mu   sync.Mutex
	refs int // guarded by accessLocksMu
}

// NewProvisionerServer creates a new ProvisionerServer.
// s3AdvertisedEndpoint is the S3 API URL that bucket consumers will use.
func NewProvisionerServer(client *versitygw.Client, s3AdvertisedEndpoint, region string) *ProvisionerServer {
	return &ProvisionerServer{
		client:               client,
		s3AdvertisedEndpoint: s3AdvertisedEndpoint,
		region:               region,
	}
}

func mapToGRPCError(err error, msg string) error {
	switch {
	case errors.Is(err, versitygw.ErrGatewayAuth):
		return status.Errorf(codes.FailedPrecondition, "%s: %s", msg, versitygw.ErrGatewayAuth)
	case errors.Is(err, versitygw.ErrPermissionDenied):
		return status.Errorf(codes.PermissionDenied, "%s: %s", msg, versitygw.ErrPermissionDenied)
	case errors.Is(err, versitygw.ErrPolicyTooLarge):
		return status.Errorf(codes.ResourceExhausted, "%s: %s", msg, versitygw.ErrPolicyTooLarge)
	case errors.Is(err, versitygw.ErrPolicyStatementConflict):
		return status.Errorf(codes.AlreadyExists, "%s: %s", msg, versitygw.ErrPolicyStatementConflict)
	case errors.Is(err, versitygw.ErrBucketPolicyNotPersisted):
		return status.Errorf(codes.FailedPrecondition, "%s: %s", msg, versitygw.ErrBucketPolicyNotPersisted)
	case errors.Is(err, context.Canceled):
		return status.Errorf(codes.Canceled, "%s: request canceled", msg)
	case errors.Is(err, context.DeadlineExceeded):
		return status.Errorf(codes.DeadlineExceeded, "%s: deadline exceeded", msg)
	}

	if apiErr, ok := errors.AsType[smithy.APIError](err); ok {
		switch apiErr.ErrorCode() {
		case "BucketAlreadyExists":
			return status.Errorf(codes.AlreadyExists, "%s: bucket already exists", msg)
		case "NoSuchBucket":
			return status.Errorf(codes.NotFound, "%s: bucket does not exist", msg)
		case "InvalidBucketName":
			return status.Errorf(codes.InvalidArgument, "%s: invalid bucket name", msg)
		case "BucketNotEmpty":
			return status.Errorf(codes.FailedPrecondition, "%s: bucket is not empty", msg)
		}
	}

	return status.Errorf(codes.Internal, "%s: operation failed", msg)
}

func validateBucketName(name string) error {
	if len(name) < 3 || len(name) > 63 {
		return status.Errorf(codes.InvalidArgument, "bucket name must be between 3 and 63 characters, got %d", len(name))
	}
	for _, c := range name {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return status.Errorf(codes.InvalidArgument, "bucket name contains invalid character %q", c)
		}
	}
	first, last := name[0], name[len(name)-1]
	if (first < 'a' || first > 'z') && (first < '0' || first > '9') {
		return status.Errorf(codes.InvalidArgument, "bucket name must start with a lowercase letter or number")
	}
	if (last < 'a' || last > 'z') && (last < '0' || last > '9') {
		return status.Errorf(codes.InvalidArgument, "bucket name must end with a lowercase letter or number")
	}
	return nil
}

// DriverCreateBucket creates a new bucket on versitygw.
func (s *ProvisionerServer) DriverCreateBucket(ctx context.Context, req *cosi.DriverCreateBucketRequest) (*cosi.DriverCreateBucketResponse, error) {
	klog.V(4).InfoS("DriverCreateBucket", "name", req.GetName())

	if err := validateBucketName(req.GetName()); err != nil {
		return nil, err
	}

	config, err := parseBucketParameters(req.GetParameters())
	if err != nil {
		return nil, err
	}

	if err := s.client.CreateBucket(ctx, req.GetName()); err != nil {
		return nil, mapToGRPCError(err, "create bucket")
	}
	if len(req.GetParameters()) != 0 {
		if err := s.client.ConfigureBucket(ctx, req.GetName(), config); err != nil {
			if configErr, ok := errors.AsType[*versitygw.BucketConfigurationNotPersistedError](err); ok {
				return nil, status.Error(codes.FailedPrecondition, configErr.Error())
			}
			return nil, mapToGRPCError(err, "configure bucket")
		}
	}

	return &cosi.DriverCreateBucketResponse{
		BucketId: req.GetName(),
		BucketInfo: &cosi.Protocol{
			Type: &cosi.Protocol_S3{
				S3: &cosi.S3{
					Region:           s.region,
					SignatureVersion: cosi.S3SignatureVersion_S3V4,
				},
			},
		},
	}, nil
}

// DriverDeleteBucket deletes a bucket from versitygw.
func (s *ProvisionerServer) DriverDeleteBucket(ctx context.Context, req *cosi.DriverDeleteBucketRequest) (*cosi.DriverDeleteBucketResponse, error) {
	klog.V(4).InfoS("DriverDeleteBucket", "bucketId", req.GetBucketId())

	if req.GetBucketId() == "" {
		return nil, status.Error(codes.InvalidArgument, "bucket_id is required")
	}

	if err := s.client.DeleteBucket(ctx, req.GetBucketId()); err != nil {
		return nil, mapToGRPCError(err, "delete bucket")
	}

	return &cosi.DriverDeleteBucketResponse{}, nil
}

// DriverGrantBucketAccess creates a user and grants it access to the bucket.
func (s *ProvisionerServer) DriverGrantBucketAccess(ctx context.Context, req *cosi.DriverGrantBucketAccessRequest) (*cosi.DriverGrantBucketAccessResponse, error) {
	bucketID := req.GetBucketId()
	accountID := req.GetName()
	klog.V(4).InfoS("DriverGrantBucketAccess", "bucketId", bucketID, "name", accountID)

	if bucketID == "" {
		return nil, status.Error(codes.InvalidArgument, "bucket_id is required")
	}
	if accountID == "" {
		return nil, status.Error(codes.InvalidArgument, "name is required")
	}
	if strings.ContainsAny(accountID, "/*") {
		return nil, status.Error(codes.InvalidArgument, "name must not contain '/' or '*'")
	}

	switch req.GetAuthenticationType() {
	case cosi.AuthenticationType_Key:
		// supported
	case cosi.AuthenticationType_IAM:
		return nil, status.Error(codes.InvalidArgument, "the driver does not implement COSI IAM authentication")
	default:
		return nil, status.Errorf(codes.InvalidArgument, "unsupported authentication_type: %v", req.GetAuthenticationType())
	}

	mode := versitygw.AccessFull
	if value, ok := req.GetParameters()["accessMode"]; ok {
		mode = versitygw.AccessMode(value)
		if !mode.Valid() {
			return nil, status.Error(codes.InvalidArgument, "accessMode must be full, read-only, write-only, or read-write")
		}
	}
	prefix, hasPrefix := req.GetParameters()["objectPrefix"]
	if hasPrefix {
		if !versitygw.ValidObjectPrefix(prefix) {
			return nil, status.Error(codes.InvalidArgument, "objectPrefix must be a literal directory prefix ending in '/'")
		}
		if mode == versitygw.AccessFull {
			return nil, status.Error(codes.InvalidArgument, "objectPrefix requires accessMode read-only, write-only, or read-write")
		}
	}

	lock := s.lockBucketAccess(bucketID)
	defer s.unlockBucketAccess(bucketID, lock)

	secret, err := generateSecretKey()
	if err != nil {
		return nil, mapToGRPCError(err, "generate secret key")
	}

	createErr := s.client.CreateUser(ctx, accountID, secret, string(auth.RoleUser))
	created := createErr == nil
	if !created {
		if !errors.Is(createErr, auth.ErrUserExists) {
			return nil, mapToGRPCError(createErr, "create user")
		}
		secret, err = s.existingUserSecret(ctx, accountID)
		if err != nil {
			return nil, err
		}
	}

	var policyErr error
	if hasPrefix {
		policyErr = s.client.PutPrefixedBucketPolicy(ctx, bucketID, accountID, mode, prefix)
	} else {
		policyErr = s.client.PutBucketPolicy(ctx, bucketID, accountID, mode)
	}
	if policyErr != nil {
		if created {
			if cleanupErr := s.client.DeleteUser(context.WithoutCancel(ctx), accountID); cleanupErr != nil {
				klog.ErrorS(mapToGRPCError(cleanupErr, "delete user"), "Failed to roll back bucket access user", "accountId", accountID)
			}
		}
		return nil, mapToGRPCError(policyErr, "put bucket policy")
	}

	return &cosi.DriverGrantBucketAccessResponse{
		AccountId: accountID,
		Credentials: map[string]*cosi.CredentialDetails{
			"s3": {
				Secrets: map[string]string{
					"accessKeyID":     accountID,
					"accessSecretKey": secret,
					"endpoint":        s.s3AdvertisedEndpoint,
					"region":          s.region,
				},
			},
		},
	}, nil
}

func (s *ProvisionerServer) existingUserSecret(ctx context.Context, accountID string) (string, error) {
	users, err := s.client.ListUsers(ctx)
	if err != nil {
		if errors.Is(err, versitygw.ErrGatewayAuth) {
			return "", mapToGRPCError(err, "list users")
		}
		return "", status.Errorf(codes.FailedPrecondition, "cannot verify existing account %q: list users failed", accountID)
	}
	for i := range users {
		account := &users[i]
		if account.Access != accountID {
			continue
		}
		if account.Role != auth.RoleUser {
			return "", status.Errorf(codes.FailedPrecondition, "existing account %q must have the user role", accountID)
		}
		return account.Secret, nil
	}
	return "", status.Errorf(codes.FailedPrecondition, "existing account %q was not returned by list users", accountID)
}

// DriverRevokeBucketAccess removes the user's principal from the bucket policy and deletes the user.
func (s *ProvisionerServer) DriverRevokeBucketAccess(ctx context.Context, req *cosi.DriverRevokeBucketAccessRequest) (*cosi.DriverRevokeBucketAccessResponse, error) {
	bucketID := req.GetBucketId()
	accountID := req.GetAccountId()
	klog.V(4).InfoS("DriverRevokeBucketAccess", "bucketId", bucketID, "accountId", accountID)

	if bucketID == "" {
		return nil, status.Error(codes.InvalidArgument, "bucket_id is required")
	}
	if accountID == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id is required")
	}

	lock := s.lockBucketAccess(bucketID)
	defer s.unlockBucketAccess(bucketID, lock)

	policyErr := s.client.RemoveBucketPolicyPrincipal(ctx, bucketID, accountID)
	if policyErr != nil && !errors.Is(policyErr, versitygw.ErrPolicyTooLarge) &&
		!errors.Is(policyErr, versitygw.ErrBucketPolicyNotPersisted) &&
		!errors.Is(policyErr, versitygw.ErrPolicyStatementConflict) {
		return nil, mapToGRPCError(policyErr, "remove bucket policy principal")
	}

	if err := s.client.DeleteUser(ctx, accountID); err != nil {
		return nil, mapToGRPCError(err, "delete user")
	}
	if policyErr != nil {
		// Disable the credentials now; let COSI retry the policy edit.
		return nil, mapToGRPCError(policyErr, "remove bucket policy principal")
	}

	return &cosi.DriverRevokeBucketAccessResponse{}, nil
}

// Hold the bucket lock through account creation and rollback so retries cannot
// reuse an account while the grant that created it is still in flight.
func (s *ProvisionerServer) lockBucketAccess(bucket string) *bucketAccessLock {
	s.accessLocksMu.Lock()
	if s.accessLocks == nil {
		s.accessLocks = make(map[string]*bucketAccessLock)
	}
	lock := s.accessLocks[bucket]
	if lock == nil {
		lock = &bucketAccessLock{}
		s.accessLocks[bucket] = lock
	}
	lock.refs++
	s.accessLocksMu.Unlock()

	lock.mu.Lock()
	return lock
}

func (s *ProvisionerServer) unlockBucketAccess(bucket string, lock *bucketAccessLock) {
	lock.mu.Unlock()
	s.accessLocksMu.Lock()
	lock.refs--
	if lock.refs == 0 {
		delete(s.accessLocks, bucket)
	}
	s.accessLocksMu.Unlock()
}

func generateSecretKey() (string, error) {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return hex.EncodeToString(b), nil
}
