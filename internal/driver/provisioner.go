package driver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	smithy "github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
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

	client     *versitygw.Client
	s3Endpoint string // S3 endpoint returned in credentials for bucket consumers
	region     string

	accessLocksMu sync.Mutex
	accessLocks   map[string]*bucketAccessLock
}

type bucketAccessLock struct {
	mu   sync.Mutex
	refs int // guarded by accessLocksMu
}

// NewProvisionerServer creates a new ProvisionerServer.
// s3Endpoint is the S3 API URL that bucket consumers will use.
func NewProvisionerServer(client *versitygw.Client, s3Endpoint, region string) *ProvisionerServer {
	return &ProvisionerServer{
		client:     client,
		s3Endpoint: s3Endpoint,
		region:     region,
	}
}

func mapToGRPCError(err error, msg string) error {
	if errors.Is(err, versitygw.ErrBucketPolicyNotPersisted) {
		return status.Errorf(codes.FailedPrecondition, "%s: %v", msg, err)
	}

	if apiErr, ok := errors.AsType[smithy.APIError](err); ok {
		switch apiErr.ErrorCode() {
		case "BucketAlreadyExists":
			return status.Errorf(codes.AlreadyExists, "%s: %v", msg, err)
		case "NoSuchBucket":
			return status.Errorf(codes.NotFound, "%s: %v", msg, err)
		case "InvalidBucketName":
			return status.Errorf(codes.InvalidArgument, "%s: %v", msg, err)
		case "BucketNotEmpty":
			return status.Errorf(codes.FailedPrecondition, "%s: %v", msg, err)
		}
	}

	if errors.Is(err, context.Canceled) {
		return status.Errorf(codes.Canceled, "%s: %v", msg, err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return status.Errorf(codes.DeadlineExceeded, "%s: %v", msg, err)
	}

	return status.Errorf(codes.Internal, "%s: %v", msg, err)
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

	if len(req.GetParameters()) > 0 {
		return nil, status.Errorf(codes.InvalidArgument, "unsupported parameters: this driver does not accept any parameters")
	}

	if err := s.client.CreateBucket(ctx, req.GetName()); err != nil {
		return nil, mapToGRPCError(err, "create bucket")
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
		if apiErr, ok := errors.AsType[smithy.APIError](err); ok && apiErr.ErrorCode() == "AccessDenied" {
			if response, ok := errors.AsType[*smithyhttp.ResponseError](err); ok && response.HTTPStatusCode() == http.StatusForbidden {
				return nil, status.Errorf(codes.FailedPrecondition, "delete bucket: %v", err)
			}
		}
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
			return nil, mapToGRPCError(createErr, fmt.Sprintf("create user %q", accountID))
		}
		secret, err = s.existingUserSecret(ctx, accountID)
		if err != nil {
			return nil, err
		}
	}

	if err := s.client.PutBucketPolicy(ctx, bucketID, accountID); err != nil {
		if created {
			if cleanupErr := s.client.DeleteUser(context.WithoutCancel(ctx), accountID); cleanupErr != nil {
				klog.ErrorS(cleanupErr, "Failed to roll back bucket access user", "accountId", accountID)
			}
		}
		return nil, mapToGRPCError(err, "put bucket policy")
	}

	return &cosi.DriverGrantBucketAccessResponse{
		AccountId: accountID,
		Credentials: map[string]*cosi.CredentialDetails{
			"s3": {
				Secrets: map[string]string{
					"accessKeyID":     accountID,
					"accessSecretKey": secret,
					"endpoint":        s.s3Endpoint,
					"region":          s.region,
				},
			},
		},
	}, nil
}

func (s *ProvisionerServer) existingUserSecret(ctx context.Context, accountID string) (string, error) {
	users, err := s.client.ListUsers(ctx)
	if err != nil {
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

	if err := s.client.RemoveBucketPolicyPrincipal(ctx, bucketID, accountID); err != nil {
		return nil, mapToGRPCError(err, "remove bucket policy principal")
	}

	if err := s.client.DeleteUser(ctx, accountID); err != nil {
		return nil, mapToGRPCError(err, fmt.Sprintf("delete user %q", accountID))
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
