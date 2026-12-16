package integration

import (
	"io"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/require"
	"github.com/versity/versitygw/auth"
)

func TestReplacementBucketAccessRotation(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	const bucket = "credential-rotation"
	createAlpha1Bucket(t, srv, bucket)

	oldGrant := grantAlpha1Access(t, srv, bucket, "ba-old-credentials")
	oldS3 := alpha1GrantS3(t, oldGrant)
	putAlpha1Object(t, oldS3, bucket, "before-rotation")

	newGrant := grantAlpha1Access(t, srv, bucket, "ba-new-credentials")
	newS3 := alpha1GrantS3(t, newGrant)
	require.NotEqual(t, oldGrant.GetAccountId(), newGrant.GetAccountId())
	require.NotEqual(t, alpha1Secrets(t, oldGrant)["accessSecretKey"], alpha1Secrets(t, newGrant)["accessSecretKey"])

	// Both grants work while the workload rolls over to the replacement Secret.
	requireAlpha1Object(t, newS3, bucket, "before-rotation")
	putAlpha1Object(t, newS3, bucket, "during-rotation")
	requireAlpha1Object(t, oldS3, bucket, "during-rotation")

	revokeAlpha1Access(t, srv, bucket, oldGrant.GetAccountId())
	requireAlpha1OnlyUser(t, gw, newGrant.GetAccountId(), alpha1Secrets(t, newGrant)["accessSecretKey"], auth.RoleUser)

	stale, err := oldS3.GetObject(t.Context(), &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String("during-rotation")})
	if err == nil {
		_ = stale.Body.Close()
	}
	requireAlpha1S3Code(t, err, "InvalidAccessKeyId")
	putAlpha1Object(t, newS3, bucket, "after-rotation")
	requireAlpha1Object(t, newS3, bucket, "after-rotation")
}

func requireAlpha1Object(t *testing.T, client *s3.Client, bucket, key string) {
	t.Helper()
	result, err := client.GetObject(t.Context(), &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	require.NoError(t, err)
	defer result.Body.Close()
	body, err := io.ReadAll(result.Body)
	require.NoError(t, err)
	require.Equal(t, "test object", string(body))
}
