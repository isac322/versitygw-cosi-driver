package integration

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithy "github.com/aws/smithy-go"
	"github.com/stretchr/testify/require"
	"github.com/versity/versitygw/auth"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/integration/testutil"
	"github.com/isac322/versitygw-cosi-driver/internal/driver"
	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

const s3TestAccountID = "ba-03f48837-60c9-4f6f-81e7-ab79294dcfb2"

func grantS3TestObjectAccess(t *testing.T, gw *testutil.VersityGWInstance, bucket string) (*driver.ProvisionerServer, *s3.Client) {
	t.Helper()

	client := versitygw.NewClient(gw.Endpoint, gw.AdminEndpoint, gw.AccessKey, gw.SecretKey)
	srv := driver.NewProvisionerServer(client, gw.Endpoint, "us-east-1")
	_, err := srv.DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{BucketId: bucket})
	require.NoError(t, err)

	grant, err := srv.DriverGrantBucketAccess(t.Context(), &cosi.DriverGrantBucketAccessRequest{
		AccountId:          s3TestAccountID,
		Protocol:           &cosi.ObjectProtocol{Type: cosi.ObjectProtocol_S3},
		AuthenticationType: &cosi.AuthenticationType{Type: cosi.AuthenticationType_KEY},
		Buckets: []*cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket{
			{
				BucketId:                 bucket,
				ObjectDataAccessMode:     &cosi.AccessMode{Mode: cosi.AccessMode_READ_WRITE},
				ObjectMetadataAccessMode: &cosi.AccessMode{Mode: cosi.AccessMode_ANY},
				BucketMetadataAccessMode: &cosi.AccessMode{Mode: cosi.AccessMode_ANY},
			},
		},
	})
	require.NoError(t, err)
	creds := grant.GetCredentials().GetS3()
	require.NotNil(t, creds)
	return srv, gw.S3ClientForCredentials(creds.GetAccessKeyId(), creds.GetAccessSecretKey())
}

func TestObjectCRUD(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	_, userS3 := grantS3TestObjectAccess(t, gw, "crud-test")
	ctx := t.Context()

	// TC-I-020: Granted credentials allow PutObject
	t.Run("TC-I-020_granted_credentials_allow_put_object", func(t *testing.T) {
		t.Parallel()
		_, err := userS3.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String("crud-test"),
			Key:    aws.String("hello.txt"),
			Body:   strings.NewReader("world"),
		})
		require.NoError(t, err, "PutObject should succeed with granted credentials")
	})

	// TC-I-021: Granted credentials allow GetObject
	t.Run("TC-I-021_granted_credentials_allow_get_object", func(t *testing.T) {
		t.Parallel()
		// Seed the object independently of the granted credentials.
		adminS3 := gw.S3Client()
		_, err := adminS3.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String("crud-test"),
			Key:    aws.String("admin-written.txt"),
			Body:   strings.NewReader("admin-data"),
		})
		require.NoError(t, err)

		out, err := userS3.GetObject(ctx, &s3.GetObjectInput{
			Bucket: aws.String("crud-test"),
			Key:    aws.String("admin-written.txt"),
		})
		require.NoError(t, err, "GetObject should succeed with granted credentials")
		body, err := io.ReadAll(out.Body)
		out.Body.Close()
		require.NoError(t, err)
		require.Equal(t, "admin-data", string(body))
	})

	// TC-I-023: Granted credentials allow DeleteObject
	t.Run("TC-I-023_granted_credentials_allow_delete_object", func(t *testing.T) {
		t.Parallel()
		// Write then delete
		_, err := userS3.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String("crud-test"),
			Key:    aws.String("to-delete.txt"),
			Body:   strings.NewReader("temp"),
		})
		require.NoError(t, err)

		_, err = userS3.DeleteObject(ctx, &s3.DeleteObjectInput{
			Bucket: aws.String("crud-test"),
			Key:    aws.String("to-delete.txt"),
		})
		require.NoError(t, err, "DeleteObject should succeed with granted credentials")
	})
}

func TestObjectOverwrite(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	_, userS3 := grantS3TestObjectAccess(t, gw, "overwrite-test")
	ctx := t.Context()

	// Write v1
	_, err := userS3.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("overwrite-test"),
		Key:    aws.String("data.txt"),
		Body:   strings.NewReader("version1"),
	})
	require.NoError(t, err)

	// Overwrite with v2
	_, err = userS3.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("overwrite-test"),
		Key:    aws.String("data.txt"),
		Body:   strings.NewReader("version2"),
	})
	require.NoError(t, err)

	// Verify v2
	out, err := userS3.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String("overwrite-test"),
		Key:    aws.String("data.txt"),
	})
	require.NoError(t, err)
	defer out.Body.Close()
	body, err := io.ReadAll(out.Body)
	require.NoError(t, err)
	require.Equal(t, "version2", string(body))
}

func TestObjectLargeFile(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	_, userS3 := grantS3TestObjectAccess(t, gw, "large-test")
	ctx := t.Context()

	largeData := strings.Repeat("x", 1024*1024)
	_, err := userS3.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("large-test"),
		Key:    aws.String("large.bin"),
		Body:   strings.NewReader(largeData),
	})
	require.NoError(t, err)

	out, err := userS3.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String("large-test"),
		Key:    aws.String("large.bin"),
	})
	require.NoError(t, err)
	defer out.Body.Close()
	body, err := io.ReadAll(out.Body)
	require.NoError(t, err)
	require.Equal(t, largeData, string(body))
}

// TC-I-022: Granted credentials allow ListBucket
func TestObjectListAfterCRUD(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	_, userS3 := grantS3TestObjectAccess(t, gw, "list-test")
	ctx := t.Context()

	t.Run("TC-I-022_granted_credentials_allow_list_bucket", func(t *testing.T) {
		t.Parallel()
		// Create objects
		for _, key := range []string{"a.txt", "b.txt", "c.txt"} {
			_, err := userS3.PutObject(ctx, &s3.PutObjectInput{
				Bucket: aws.String("list-test"),
				Key:    aws.String(key),
				Body:   strings.NewReader("content"),
			})
			require.NoError(t, err)
		}

		// ListObjectsV2 should succeed and return expected keys
		listResp, err := userS3.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket: aws.String("list-test"),
		})
		require.NoError(t, err, "ListObjectsV2 should succeed with granted credentials")
		require.Equal(t, int32(3), *listResp.KeyCount)

		keys := make([]string, len(listResp.Contents))
		for i, obj := range listResp.Contents {
			keys[i] = *obj.Key
		}
		require.Contains(t, keys, "a.txt")
		require.Contains(t, keys, "b.txt")
		require.Contains(t, keys, "c.txt")
	})
}

func TestRevokedAccessDenied(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	const bucket = "revoke-s3-test"
	srv, userS3 := grantS3TestObjectAccess(t, gw, bucket)
	ctx := t.Context()

	_, err := userS3.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String("test.txt"),
		Body:   strings.NewReader("data"),
	})
	require.NoError(t, err)

	_, err = srv.DriverRevokeBucketAccess(ctx, &cosi.DriverRevokeBucketAccessRequest{
		AccountId:          s3TestAccountID,
		Protocol:           &cosi.ObjectProtocol{Type: cosi.ObjectProtocol_S3},
		AuthenticationType: &cosi.AuthenticationType{Type: cosi.AuthenticationType_KEY},
		Buckets:            []*cosi.DriverRevokeBucketAccessRequest_AccessedBucket{{BucketId: bucket}},
	})
	require.NoError(t, err)

	// TC-I-030: Revoked credentials fail for S3 PutObject
	t.Run("TC-I-030_revoked_credentials_fail_put_object", func(t *testing.T) {
		t.Parallel()
		_, err := userS3.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String(bucket),
			Key:    aws.String("after-revoke.txt"),
			Body:   strings.NewReader("denied"),
		})
		requireS3TestErrorCode(t, err, "InvalidAccessKeyId")
	})

	// TC-I-031: Revoked credentials fail for S3 GetObject
	t.Run("TC-I-031_revoked_credentials_fail_get_object", func(t *testing.T) {
		t.Parallel()
		_, err := userS3.GetObject(ctx, &s3.GetObjectInput{
			Bucket: aws.String(bucket),
			Key:    aws.String("test.txt"),
		})
		requireS3TestErrorCode(t, err, "InvalidAccessKeyId")
	})

	// TC-I-032: Revoke removes principal from bucket policy
	t.Run("TC-I-032_revoke_removes_principal_from_policy", func(t *testing.T) {
		t.Parallel()
		_, err := gw.S3Client().GetBucketPolicy(ctx, &s3.GetBucketPolicyInput{Bucket: aws.String(bucket)})
		requireS3TestErrorCode(t, err, "NoSuchBucketPolicy")
	})
}

func TestClientPolicyPreservesUnmanaged(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	client := versitygw.NewClient(gw.Endpoint, gw.AdminEndpoint, gw.AccessKey, gw.SecretKey)
	admin := gw.S3Client()
	const (
		bucket         = "operator-policy"
		principal      = "ba-policy-user"
		secret         = "policy-test-secret123"
		operator       = "operator-user"
		operatorSecret = "operator-secret123"
		foreign        = `{ "Sid" : "operatorList", "Effect" : "Allow", "Principal" : { "AWS" : ["operator-user"] }, "Action" : "s3:ListBucket", "Resource" : "arn:aws:s3:::operator-policy", "Condition" : { "StringLike" : { "s3:prefix" : "team/*" } } }`
		initial        = `{"Version" : "2012-10-17", "Id" : "operator <policy>", "Statement" : [` + foreign + `], "Extra" : { "n" : 1e+04 }}`
	)
	require.NoError(t, client.CreateBucket(t.Context(), bucket))
	require.NoError(t, client.CreateUser(t.Context(), principal, secret, auth.RoleUser))
	require.NoError(t, client.CreateUser(t.Context(), operator, operatorSecret, auth.RoleUser))

	_, err := admin.PutBucketPolicy(t.Context(), &s3.PutBucketPolicyInput{Bucket: aws.String(bucket), Policy: aws.String(initial)})
	require.NoError(t, err)
	require.Equal(t, initial, getClientTestPolicy(t, admin, bucket)) //nolint:testifylint // byte-for-byte preservation is the property under test

	require.NoError(t, client.SetAccessPolicy(t.Context(), bucket, principal, versitygw.AccessPolicy{
		Actions: []string{"s3:PutObject"}, Resources: []string{"arn:aws:s3:::operator-policy/*"},
	}))
	var policy struct {
		Statement []json.RawMessage
	}
	require.NoError(t, json.Unmarshal([]byte(getClientTestPolicy(t, admin, bucket)), &policy))
	require.Len(t, policy.Statement, 2)
	require.Equal(t, foreign, string(policy.Statement[0])) //nolint:testifylint // byte-for-byte preservation is the property under test

	user := gw.S3ClientForCredentials(principal, secret)
	input := s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String("probe.txt"), Body: strings.NewReader("granted")}
	_, err = user.PutObject(t.Context(), &input)
	require.NoError(t, err)

	require.NoError(t, client.RemoveAccessPolicy(t.Context(), bucket, principal))
	require.Equal(t, initial, getClientTestPolicy(t, admin, bucket)) //nolint:testifylint // byte-for-byte preservation is the property under test
	input.Body = strings.NewReader("revoked")
	_, err = user.PutObject(t.Context(), &input)
	requireS3TestErrorCode(t, err, "AccessDenied")

	operatorS3 := gw.S3ClientForCredentials(operator, operatorSecret)
	_, err = operatorS3.ListObjectsV2(t.Context(), &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String("team/shared/")})
	require.NoError(t, err)
	_, err = operatorS3.ListObjectsV2(t.Context(), &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String("outside/")})
	requireS3TestErrorCode(t, err, "AccessDenied")
}

func requireS3TestErrorCode(t *testing.T, err error, code string) {
	t.Helper()

	var apiErr smithy.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, code, apiErr.ErrorCode())
}
