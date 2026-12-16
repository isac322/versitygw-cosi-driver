package driver

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/smithy-go"
	"github.com/stretchr/testify/require"
	"github.com/versity/versitygw/auth"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"k8s.io/klog/v2"
	"k8s.io/klog/v2/ktesting"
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

			policy := policyForModes(&cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket{
				BucketId:                 "example-bucket",
				ObjectDataAccessMode:     &cosi.AccessMode{Mode: tt.dataMode},
				ObjectMetadataAccessMode: &cosi.AccessMode{Mode: tt.objectMode},
				BucketMetadataAccessMode: &cosi.AccessMode{Mode: tt.bucketMode},
			}, "")
			require.ElementsMatch(t, tt.wantActions, policy.Actions)
			require.ElementsMatch(t, tt.wantResources, policy.Resources)
		})
	}
}

// AccountLockUsersForTest returns the number of holders and waiters for an account lock.
func AccountLockUsersForTest(s *ProvisionerServer, accountID string) int {
	s.accountLocksMu.Lock()
	defer s.accountLocksMu.Unlock()

	if lock := s.accountLocks[accountID]; lock != nil {
		return lock.users
	}
	return 0
}

func TestRollbackAccessAccountAfterCancellation(t *testing.T) {
	t.Parallel()

	const accountID = "ba-test-account"
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("delete_fails_%t", fail), func(t *testing.T) {
			t.Parallel()

			const sensitiveBody = "unredacted-admin-response"
			deleted := make(chan string, 1)
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPatch || r.URL.Path != "/delete-user" {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				deleted <- r.URL.Query().Get("access")
				if fail {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `<Error><Code>InvalidRequest</Code><Message>`+sensitiveBody+`</Message></Error>`)
				}
			}))
			t.Cleanup(backend.Close)
			client := versitygw.NewClient(backend.URL, backend.URL, "test-admin", "test-admin-secret")
			server := NewProvisionerServer(client, backend.URL, "us-east-1")
			logs := new(ktesting.BufferTL)
			logger := ktesting.NewLogger(logs, ktesting.NewConfig(ktesting.Verbosity(10)))
			ctx, cancel := context.WithCancel(klog.NewContext(t.Context(), logger))
			cancel()

			server.rollbackAccessAccount(ctx, accountID)

			require.Len(t, deleted, 1, "rollback must reach VersityGW even after cancellation")
			require.Equal(t, accountID, <-deleted)
			if fail {
				require.Contains(t, logs.String(), "Grant rollback failed")
				require.NotContains(t, logs.String(), sensitiveBody)
			}
		})
	}
}

func TestParametersSizeMatchesProtobuf(t *testing.T) {
	t.Parallel()

	for _, wantSize := range []int{4095, 4096, 4097} {
		t.Run(strconv.Itoa(wantSize), func(t *testing.T) {
			t.Parallel()

			params := map[string]string{"": "", "é": "", strings.Repeat("z", 128): ""}
			baseline := proto.Size(&cosi.DriverCreateBucketRequest{Parameters: params})
			// Growing the empty value adds two varint bytes: one for its length
			// and one for the enclosing entry length.
			params["é"] = strings.Repeat("x", wantSize-baseline-2)
			require.Equal(t, wantSize, proto.Size(&cosi.DriverCreateBucketRequest{Parameters: params}))
			err := validateParametersSize(params)
			if wantSize <= 4096 {
				require.NoError(t, err)
			} else {
				require.Equal(t, codes.InvalidArgument, status.Code(err))
				_, err := parseBucketOptions(nil, params)
				require.ErrorContains(t, err, "4096 bytes")
			}
		})
	}
}

func TestDeleteAndRevokeParameterSize(t *testing.T) {
	t.Parallel()

	for _, size := range []int{4096, 4097} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			t.Parallel()

			const bucket = "test-bucket"
			// Three tag bytes, five length bytes, and a six-byte key.
			params := map[string]string{"legacy": strings.Repeat("x", size-14)}
			deleteReq := &cosi.DriverDeleteBucketRequest{BucketId: bucket, Parameters: params}
			revokeReq := &cosi.DriverRevokeBucketAccessRequest{
				AccountId:          "ba-test-account",
				Protocol:           &cosi.ObjectProtocol{Type: cosi.ObjectProtocol_S3},
				AuthenticationType: &cosi.AuthenticationType{Type: cosi.AuthenticationType_KEY},
				Buckets:            []*cosi.DriverRevokeBucketAccessRequest_AccessedBucket{{BucketId: bucket}},
				Parameters:         params,
			}
			require.Equal(t, size, proto.Size(deleteReq)-proto.Size(&cosi.DriverDeleteBucketRequest{BucketId: bucket}))

			var requests atomic.Int32
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				switch {
				case r.Method == http.MethodDelete && r.URL.Path == "/"+bucket:
					w.WriteHeader(http.StatusNoContent)
				case r.Method == http.MethodPatch && r.URL.Path == "/list-users":
					_, _ = io.WriteString(w, `<ListUserAccountsResult></ListUserAccountsResult>`)
				case r.Method == http.MethodGet && r.URL.Query().Has("policy"):
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `<Error><Code>NoSuchBucketPolicy</Code></Error>`)
				default:
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			}))
			t.Cleanup(backend.Close)
			client := versitygw.NewClient(backend.URL, backend.URL, "test-admin", "test-admin-secret")
			server := NewProvisionerServer(client, backend.URL, "us-east-1")

			_, deleteErr := server.DriverDeleteBucket(t.Context(), deleteReq)
			_, revokeErr := server.DriverRevokeBucketAccess(t.Context(), revokeReq)
			if size > 4096 {
				require.Equal(t, codes.InvalidArgument, status.Code(deleteErr))
				require.Equal(t, codes.InvalidArgument, status.Code(revokeErr))
				require.Zero(t, requests.Load(), "oversize cleanup requests must not reach the gateway")
				return
			}
			require.NoError(t, deleteErr)
			require.NoError(t, revokeErr)
			require.EqualValues(t, 3, requests.Load())
		})
	}
}

func TestGetBucketExpectedOwnerHeader(t *testing.T) {
	t.Parallel()

	var requests atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodHead || r.URL.Path != "/test-bucket" {
			t.Error("static import performed an unexpected request")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("X-Amz-Expected-Bucket-Owner") != "bucket-owner" {
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	t.Cleanup(backend.Close)
	client := versitygw.NewClient(backend.URL, backend.URL, "admin", "test-secret")
	server := NewProvisionerServer(client, backend.URL, "")
	req := &cosi.DriverGetBucketRequest{BucketId: "test-bucket", Parameters: map[string]string{"expectedBucketOwner": "bucket-owner"}}
	_, err := server.DriverGetBucket(t.Context(), req)
	require.NoError(t, err)
	req.Parameters["expectedBucketOwner"] = "wrong-owner"
	_, err = server.DriverGetBucket(t.Context(), req)
	require.Equal(t, codes.AlreadyExists, status.Code(err))
	_, err = server.DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{BucketId: req.GetBucketId(), Parameters: req.Parameters})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	for _, invalid := range []string{"", " ", strings.Repeat("x", 4096)} {
		req.Parameters["expectedBucketOwner"] = invalid
		_, err = server.DriverGetBucket(t.Context(), req)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	}
	require.EqualValues(t, 2, requests.Load())
}

func TestAdminRPCErrorRedactsAccountData(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		backend error
		want    codes.Code
	}{
		{auth.ErrUserExists, codes.AlreadyExists},
		{auth.ErrNoSuchUser, codes.NotFound},
	} {
		err := adminRPCError(fmt.Errorf("credential body: %w", tt.backend), "manage access account")
		require.Equal(t, tt.want, status.Code(err))
		require.NotContains(t, err.Error(), "credential body")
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
		{"policy not persisted", versitygw.ErrPolicyNotPersisted, codes.FailedPrecondition},
		{"access denied", versitygw.ErrPermissionDenied, codes.PermissionDenied},
		{"gateway credentials", versitygw.ErrGatewayAuth, codes.FailedPrecondition},
		{"foreign policy SID", versitygw.ErrPolicyStatementConflict, codes.AlreadyExists},
		{"policy too large", versitygw.ErrPolicyTooLarge, codes.ResourceExhausted},
		{"invalid policy ARN", &smithy.GenericAPIError{Code: "MalformedPolicy", Message: "Action does not apply to any resource(s) in statement"}, codes.Internal},
		{"canceled", context.Canceled, codes.Canceled},
		{"timed out", context.DeadlineExceeded, codes.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			backendErr := fmt.Errorf("private endpoint at https://gateway.invalid: %w", tt.err)
			logs := new(ktesting.BufferTL)
			logger := ktesting.NewLogger(logs, ktesting.NewConfig(ktesting.Verbosity(4)))
			err := bucketRPCError(klog.NewContext(t.Context(), logger), backendErr, "test operation", "sample")
			require.Equal(t, tt.code, status.Code(err))
			require.NotContains(t, err.Error(), "https://gateway.invalid")
			require.Contains(t, logs.String(), "S3 operation failed")
			require.NotContains(t, logs.String(), "https://gateway.invalid")
		})
	}
}
