package integration

import (
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/require"
)

func TestPrefixGrantLimitsObjectAndListAccess(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	const bucket = "qa-prefixed-grant"
	const account = "ba-prefixed-grant"
	ctx := t.Context()
	createAlpha1Bucket(t, srv, bucket)
	admin := alpha1AdminS3(t, gw)
	putAlpha1Object(t, admin, bucket, "team-b/obj")

	request := alpha1GrantRequest(bucket, account)
	request.Parameters = map[string]string{"objectPrefix": "team-a/", "accessMode": "read-write"}
	grant, err := srv.DriverGrantBucketAccess(ctx, request)
	require.NoError(t, err)
	user := alpha1GrantS3(t, grant)
	bucketName := aws.String(bucket)

	putAlpha1Object(t, user, bucket, "team-a/obj")
	object, err := user.GetObject(ctx, &s3.GetObjectInput{Bucket: bucketName, Key: aws.String("team-a/obj")})
	require.NoError(t, err)
	require.NoError(t, object.Body.Close())
	requireAlpha1ReadDenied(t, user, bucket, "team-b/obj")
	_, err = user.PutObject(ctx, &s3.PutObjectInput{Bucket: bucketName, Key: aws.String("team-b/obj"), Body: strings.NewReader("denied")})
	requireAlpha1S3Code(t, err, "AccessDenied")

	for _, prefix := range []*string{nil, aws.String("team-b/"), aws.String("team-a"), aws.String("Team-a/")} {
		_, err := user.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: bucketName, Prefix: prefix})
		requireAlpha1S3Code(t, err, "AccessDenied")
	}
	listed, err := user.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: bucketName, Prefix: aws.String("team-a/")})
	require.NoError(t, err)
	require.Len(t, listed.Contents, 1)
	require.Equal(t, "team-a/obj", aws.ToString(listed.Contents[0].Key))
	_, err = user.ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{Bucket: bucketName, Prefix: aws.String("team-a/")})
	requireAlpha1S3Code(t, err, "AccessDenied")
	multipart, err := user.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: bucketName, Key: aws.String("team-a/multi")})
	require.NoError(t, err)
	_, err = user.ListParts(ctx, &s3.ListPartsInput{Bucket: bucketName, Key: aws.String("team-a/multi"), UploadId: multipart.UploadId})
	require.NoError(t, err)
	_, err = user.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: bucketName, Key: aws.String("team-a/multi"), UploadId: multipart.UploadId})
	require.NoError(t, err)

	policy := readAlpha1Policy(t, admin, bucket)
	require.Len(t, policy.Statements, 2)
	require.Equal(t, 2, alpha1PrincipalCount(policy, account))

	request.Parameters["objectPrefix"] = "team-b/"
	updated, err := srv.DriverGrantBucketAccess(ctx, request)
	require.NoError(t, err)
	//nolint:testifylint // Keep credentials out of assertion failure output.
	require.True(t, alpha1Secrets(t, grant)["accessSecretKey"] == alpha1Secrets(t, updated)["accessSecretKey"], "grant replay must keep the existing credential")
	requireAlpha1ReadDenied(t, user, bucket, "team-a/obj")
	_, err = user.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: bucketName, Prefix: aws.String("team-a/")})
	requireAlpha1S3Code(t, err, "AccessDenied")
	listed, err = user.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: bucketName, Prefix: aws.String("team-b/")})
	require.NoError(t, err)
	require.Len(t, listed.Contents, 1)
	require.Equal(t, "team-b/obj", aws.ToString(listed.Contents[0].Key))
	require.Equal(t, 2, alpha1PrincipalCount(readAlpha1Policy(t, admin, bucket), account))

	revokeAlpha1Access(t, srv, bucket, account)
	requireAlpha1PolicyError(t, admin, bucket, "NoSuchBucketPolicy")
}
