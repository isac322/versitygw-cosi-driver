package driver

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"regexp"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"
)

var (
	uidShape        = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	bucketName      = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]+[a-z0-9]$`)
	ipv4Shape       = regexp.MustCompile(`^(?:\d{1,3}\.){3}\d{1,3}$`)
	accountIDFormat = regexp.MustCompile(`^(?:ba-|bah)[a-zA-Z0-9/._-]*$`)
	idEncoding      = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)
)

// DriverGenerateBucketId derives the bucket name without contacting the backend.
func (s *ProvisionerServer) DriverGenerateBucketId(_ context.Context, req *cosi.DriverGenerateBucketIdRequest) (*cosi.DriverGenerateBucketIdResponse, error) { //nolint:revive // name required by the generated COSI gRPC interface
	name := req.GetName()
	if name == "" {
		return nil, status.Error(codes.InvalidArgument, "name is required")
	}
	if _, err := parseBucketOptions(req.GetProtocols(), req.GetParameters()); err != nil {
		return nil, err
	}
	return &cosi.DriverGenerateBucketIdResponse{BucketId: deriveID(name, "bc-", "bch")}, nil
}

// DriverGenerateBucketAccessId derives the account ID without creating a user.
func (s *ProvisionerServer) DriverGenerateBucketAccessId(_ context.Context, req *cosi.DriverGenerateBucketAccessIdRequest) (*cosi.DriverGenerateBucketAccessIdResponse, error) { //nolint:revive // name required by the generated COSI gRPC interface
	name := req.GetAccountName()
	if name == "" {
		return nil, status.Error(codes.InvalidArgument, "account_name is required")
	}
	if protocol := req.GetProtocol(); protocol != nil {
		if err := validateProtocol(protocol); err != nil {
			return nil, err
		}
	}
	if authentication := req.GetAuthenticationType(); authentication != nil {
		if err := validateAuthenticationType(authentication); err != nil {
			return nil, err
		}
	}
	if _, err := parseAccessOptions(req.GetParameters()); err != nil {
		return nil, err
	}
	if err := validateAccessBuckets(req.GetBuckets()); err != nil {
		return nil, err
	}
	return &cosi.DriverGenerateBucketAccessIdResponse{AccountId: deriveID(name, "ba-", "bah")}, nil
}

func deriveID(name, uidPrefix, hashPrefix string) string {
	if uid, ok := strings.CutPrefix(name, uidPrefix); ok && uidShape.MatchString(uid) {
		return name
	}
	digest := sha256.Sum256([]byte(name))
	return hashPrefix + idEncoding.EncodeToString(digest[:])
}

func validateBucketName(name string) error {
	if name == "" {
		return status.Error(codes.InvalidArgument, "bucket_id is required")
	}
	if len(name) < 3 || len(name) > 63 {
		return status.Error(codes.InvalidArgument, "bucket_id must be between 3 and 63 bytes")
	}
	if !bucketName.MatchString(name) {
		return status.Error(codes.InvalidArgument, "bucket_id must contain only lowercase letters, numbers, dots, and hyphens, and start and end with a letter or number")
	}
	if ipv4Shape.MatchString(name) {
		return status.Error(codes.InvalidArgument, "bucket_id must not look like an IPv4 address")
	}
	return nil
}

func validateAccountID(id string) error {
	if id == "" {
		return status.Error(codes.InvalidArgument, "account_id is required")
	}
	if len(id) > 2048 || !accountIDFormat.MatchString(id) {
		return status.Error(codes.InvalidArgument, "account_id must be a valid COSI identifier beginning with ba- or bah")
	}
	return nil
}
