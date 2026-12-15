package driver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"github.com/aws/smithy-go"
	"github.com/versity/versitygw/auth"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/klog/v2"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/internal/config"
	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

// ProvisionerServer implements the COSI ProvisionerServer interface.
type ProvisionerServer struct {
	cosi.UnimplementedProvisionerServer

	client     *versitygw.Client
	s3Endpoint string
	region     string
}

// NewProvisionerServer creates a server that advertises s3Endpoint and region to bucket consumers.
func NewProvisionerServer(client *versitygw.Client, s3Endpoint, region string) *ProvisionerServer {
	if region == "" {
		region = config.DefaultRegion
	}
	return &ProvisionerServer{client: client, s3Endpoint: s3Endpoint, region: region}
}

// DriverCreateBucket provisions the specified bucket if it is not already owned by the driver.
func (s *ProvisionerServer) DriverCreateBucket(ctx context.Context, req *cosi.DriverCreateBucketRequest) (*cosi.DriverCreateBucketResponse, error) {
	bucket := req.GetBucketId()
	if err := validateBucketRequest(bucket, req.GetProtocols(), req.GetParameters()); err != nil {
		return nil, err
	}
	klog.FromContext(ctx).V(4).Info("DriverCreateBucket", "bucketId", bucket)

	if err := s.client.CreateBucket(ctx, bucket); err != nil {
		return nil, bucketRPCError(err, "create bucket", bucket)
	}
	return &cosi.DriverCreateBucketResponse{BucketInfo: s.bucketInfo(bucket)}, nil
}

// DriverGetBucket describes an existing bucket without provisioning it.
func (s *ProvisionerServer) DriverGetBucket(ctx context.Context, req *cosi.DriverGetBucketRequest) (*cosi.DriverGetBucketResponse, error) {
	bucket := req.GetBucketId()
	if err := validateBucketRequest(bucket, req.GetProtocols(), req.GetParameters()); err != nil {
		return nil, err
	}
	if err := s.client.HeadBucket(ctx, bucket); err != nil {
		return nil, bucketRPCError(err, "get bucket", bucket)
	}
	return &cosi.DriverGetBucketResponse{BucketInfo: s.bucketInfo(bucket)}, nil
}

// DriverDeleteBucket deletes an empty bucket owned by the driver.
func (s *ProvisionerServer) DriverDeleteBucket(ctx context.Context, req *cosi.DriverDeleteBucketRequest) (*cosi.DriverDeleteBucketResponse, error) {
	bucket := req.GetBucketId()
	if err := validateBucketName(bucket); err != nil {
		return nil, err
	}
	klog.FromContext(ctx).V(4).Info("DriverDeleteBucket", "bucketId", bucket)

	if err := s.client.DeleteBucket(ctx, bucket); err != nil && !errors.Is(err, versitygw.ErrNoSuchBucket) {
		return nil, bucketRPCError(err, "delete bucket", bucket)
	}
	return &cosi.DriverDeleteBucketResponse{}, nil
}

// DriverGrantBucketAccess grants the requested modes on each bucket to one account.
func (s *ProvisionerServer) DriverGrantBucketAccess(ctx context.Context, req *cosi.DriverGrantBucketAccessRequest) (*cosi.DriverGrantBucketAccessResponse, error) {
	accountID := req.GetAccountId()
	if err := validateAccountID(accountID); err != nil {
		return nil, err
	}
	if err := validateGrantOptions(req.GetProtocol(), req.GetAuthenticationType(), req.GetParameters()); err != nil {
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

	for _, bucket := range buckets {
		id := bucket.GetBucketId()
		if err := s.client.HeadBucket(ctx, id); err != nil {
			return nil, bucketRPCError(err, "get bucket before grant", id)
		}
	}
	secret, err := s.getOrCreateAccessSecret(ctx, accountID)
	if err != nil {
		return nil, err
	}

	// Keep the account and any successful policy changes on failure, so retries can converge.
	granted := make([]*cosi.DriverGrantBucketAccessResponse_AccessGrantedBucket, 0, len(buckets))
	for _, bucket := range buckets {
		id := bucket.GetBucketId()
		actions, resources := policyStatementForModes(bucket)
		if err := s.client.SetAccessStatement(ctx, id, accountID, actions, resources); err != nil {
			return nil, bucketRPCError(err, "set access statement", id)
		}
		granted = append(granted, &cosi.DriverGrantBucketAccessResponse_AccessGrantedBucket{
			BucketId:   id,
			BucketInfo: s.bucketInfo(id),
		})
	}
	return &cosi.DriverGrantBucketAccessResponse{
		Buckets: granted,
		Credentials: &cosi.CredentialInfo{S3: &cosi.S3CredentialInfo{
			AccessKeyId:     accountID,
			AccessSecretKey: secret,
		}},
	}, nil
}

// DriverRevokeBucketAccess removes the account's policy statements before deleting the account.
func (s *ProvisionerServer) DriverRevokeBucketAccess(ctx context.Context, req *cosi.DriverRevokeBucketAccessRequest) (*cosi.DriverRevokeBucketAccessResponse, error) {
	accountID := req.GetAccountId()
	if err := validateAccountID(accountID); err != nil {
		return nil, err
	}
	buckets := req.GetBuckets()
	for _, bucket := range buckets {
		if err := validateBucketName(bucket.GetBucketId()); err != nil {
			return nil, err
		}
	}
	klog.FromContext(ctx).V(4).Info("DriverRevokeBucketAccess", "buckets", len(buckets))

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

	for _, bucket := range buckets {
		id := bucket.GetBucketId()
		if err := s.client.RemoveAccessStatement(ctx, id, accountID); err != nil && !errors.Is(err, versitygw.ErrNoSuchBucket) {
			return nil, bucketRPCError(err, "remove access statement", id)
		}
	}
	if !absent {
		if err := s.client.DeleteUser(ctx, accountID); err != nil && !errors.Is(err, auth.ErrNoSuchUser) {
			return nil, adminRPCError(err, "delete access account")
		}
	}
	return &cosi.DriverRevokeBucketAccessResponse{}, nil
}

func (s *ProvisionerServer) bucketInfo(bucket string) *cosi.BucketInfo {
	return &cosi.BucketInfo{S3: &cosi.S3BucketInfo{
		BucketName:      bucket,
		Endpoint:        s.s3Endpoint,
		Region:          s.region,
		AddressingStyle: &cosi.S3AddressingStyle{Style: cosi.S3AddressingStyle_PATH},
	}}
}

func (s *ProvisionerServer) getOrCreateAccessSecret(ctx context.Context, accountID string) (string, error) {
	var random [20]byte
	_, _ = rand.Read(random[:])
	secret := hex.EncodeToString(random[:])

	err := s.client.CreateUser(ctx, accountID, secret, auth.RoleUser)
	if err == nil {
		return secret, nil
	}
	if !errors.Is(err, auth.ErrUserExists) {
		return "", adminRPCError(err, "create access account")
	}

	account, err := s.client.GetUser(ctx, accountID)
	if err != nil {
		return "", adminRPCError(err, "look up access account")
	}
	if account.Role != auth.RoleUser {
		return "", status.Error(codes.AlreadyExists, "access account already exists with a different role")
	}
	if account.Secret == "" {
		return "", status.Error(codes.Internal, "existing access account has no secret key")
	}
	return account.Secret, nil
}

func validateBucketRequest(bucket string, protocols []*cosi.ObjectProtocol, parameters map[string]string) error {
	if err := validateBucketName(bucket); err != nil {
		return err
	}
	return validateBucketOptions(protocols, parameters)
}

func validateBucketOptions(protocols []*cosi.ObjectProtocol, parameters map[string]string) error {
	for _, protocol := range protocols {
		if err := validateProtocol(protocol); err != nil {
			return err
		}
	}
	return validateParameters(parameters)
}

func validateGrantOptions(protocol *cosi.ObjectProtocol, authentication *cosi.AuthenticationType, parameters map[string]string) error {
	if err := validateProtocol(protocol); err != nil {
		return err
	}
	if err := validateAuthenticationType(authentication); err != nil {
		return err
	}
	return validateParameters(parameters)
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

func validateParameters(parameters map[string]string) error {
	if len(parameters) != 0 {
		return status.Error(codes.InvalidArgument, "this driver does not accept parameters")
	}
	return nil
}

func bucketRPCError(err error, operation, bucket string) error {
	return status.Errorf(backendCode(err), "%s %q: %v", operation, bucket, err)
}

func adminRPCError(err error, operation string) error {
	// An Admin API error body may echo sensitive account data. Do not expose it in a status the sidecar logs.
	return status.Error(backendCode(err), operation+": VersityGW Admin API request failed")
}

func backendCode(err error) codes.Code {
	switch {
	case errors.Is(err, versitygw.ErrBucketAlreadyExists), errors.Is(err, auth.ErrUserExists):
		return codes.AlreadyExists
	case errors.Is(err, versitygw.ErrNoSuchBucket), errors.Is(err, auth.ErrNoSuchUser):
		return codes.NotFound
	case errors.Is(err, versitygw.ErrBucketNotEmpty):
		return codes.FailedPrecondition
	case errors.Is(err, versitygw.ErrBucketOwnerMismatch):
		return codes.InvalidArgument
	case errors.Is(err, versitygw.ErrPolicyTooLarge):
		return codes.ResourceExhausted
	case errors.Is(err, context.Canceled):
		return codes.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return codes.DeadlineExceeded
	}
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok && apiErr.ErrorCode() == "InvalidBucketName" {
		return codes.InvalidArgument
	}
	return codes.Internal
}
