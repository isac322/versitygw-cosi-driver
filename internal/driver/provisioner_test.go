package driver

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/aws/smithy-go"
	"github.com/stretchr/testify/require"
	"github.com/versity/versitygw/auth"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

func TestPolicyStatementForModes(t *testing.T) {
	t.Parallel()

	dataRead := []string{
		"s3:GetObject", "s3:GetObjectVersion", "s3:GetIncompleteUpload", "s3:ListBucket", "s3:ListBucketVersions",
		"s3:ListBucketMultipartUploads", "s3:ListMultipartUploadParts",
	}
	dataWrite := []string{"s3:PutObject", "s3:DeleteObject", "s3:DeleteObjectVersion", "s3:AbortMultipartUpload"}
	objectMetadataRead := []string{
		"s3:GetObjectTagging", "s3:GetObjectVersionTagging", "s3:GetObjectRetention", "s3:GetObjectLegalHold",
	}
	objectMetadataWrite := []string{
		"s3:PutObjectTagging", "s3:PutObjectVersionTagging", "s3:DeleteObjectTagging", "s3:DeleteObjectVersionTagging",
		"s3:PutObjectRetention", "s3:PutObjectLegalHold",
	}
	attributesRead := []string{"s3:GetObjectAttributes", "s3:GetObjectVersionAttributes"}
	bucketMetadataRead := []string{
		"s3:GetBucketTagging", "s3:GetBucketVersioning", "s3:GetBucketCORS", "s3:GetBucketObjectLockConfiguration",
		"s3:GetBucketOwnershipControls", "s3:GetBucketAcl", "s3:GetBucketLocation",
	}
	bucketMetadataWrite := []string{
		"s3:PutBucketTagging", "s3:PutBucketVersioning", "s3:PutBucketCORS", "s3:PutBucketObjectLockConfiguration",
	}
	const bucketARN = "arn:aws:s3:::example-bucket"
	const objectARN = bucketARN + "/*"
	const (
		anyMode = cosi.AccessMode_ANY
		read    = cosi.AccessMode_READ_ONLY
		write   = cosi.AccessMode_WRITE_ONLY
		both    = cosi.AccessMode_READ_WRITE
	)

	tests := []struct {
		name          string
		dataMode      cosi.AccessMode_Mode
		objectMode    cosi.AccessMode_Mode
		bucketMode    cosi.AccessMode_Mode
		wantActions   []string
		wantResources []string
	}{
		{"any grants nothing", anyMode, anyMode, anyMode, nil, nil},
		{"data-read needs both ARN kinds", read, anyMode, anyMode, dataRead, []string{bucketARN, objectARN}},
		{"data-write uses object ARN", write, anyMode, anyMode, dataWrite, []string{objectARN}},
		{"metadata-only read excludes attributes", anyMode, read, anyMode, objectMetadataRead, []string{objectARN}},
		{"data-write with metadata-read excludes attributes", write, read, anyMode, slices.Concat(dataWrite, objectMetadataRead), []string{objectARN}},
		{"data-read plus metadata-read includes attributes", read, read, anyMode, slices.Concat(dataRead, objectMetadataRead, attributesRead), []string{bucketARN, objectARN}},
		{"bucket metadata uses bucket ARN", anyMode, anyMode, both, slices.Concat(bucketMetadataRead, bucketMetadataWrite), []string{bucketARN}},
		{
			"all read-write permissions", both, both, both,
			slices.Concat(dataRead, dataWrite, objectMetadataRead, objectMetadataWrite, attributesRead, bucketMetadataRead, bucketMetadataWrite),
			[]string{bucketARN, objectARN},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			actions, resources := policyStatementForModes(&cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket{
				BucketId:                 "example-bucket",
				ObjectDataAccessMode:     &cosi.AccessMode{Mode: tt.dataMode},
				ObjectMetadataAccessMode: &cosi.AccessMode{Mode: tt.objectMode},
				BucketMetadataAccessMode: &cosi.AccessMode{Mode: tt.bucketMode},
			})
			require.ElementsMatch(t, tt.wantActions, actions)
			require.ElementsMatch(t, tt.wantResources, resources)
		})
	}
}

func TestBackendErrorMapping(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		code codes.Code
	}{
		{"bucket collision", versitygw.ErrBucketAlreadyExists, codes.AlreadyExists},
		{"missing bucket", versitygw.ErrNoSuchBucket, codes.NotFound},
		{"non-empty bucket", versitygw.ErrBucketNotEmpty, codes.FailedPrecondition},
		{"foreign bucket owner", versitygw.ErrBucketOwnerMismatch, codes.InvalidArgument},
		{"policy too large", versitygw.ErrPolicyTooLarge, codes.ResourceExhausted},
		{"invalid policy ARN", &smithy.GenericAPIError{Code: "MalformedPolicy", Message: "Action does not apply to any resource(s) in statement"}, codes.Internal},
		{"existing IAM account", auth.ErrUserExists, codes.AlreadyExists},
		{"missing IAM account", auth.ErrNoSuchUser, codes.NotFound},
		{"canceled", context.Canceled, codes.Canceled},
		{"timed out", context.DeadlineExceeded, codes.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := bucketRPCError(fmt.Errorf("gateway operation failed: %w", tt.err), "test bucket operation on", "sample")
			require.Equal(t, tt.code, status.Code(err))
		})
	}
}
