package integration

import (
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/require"
)

func TestScopedBucketAccess(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		mode    string
		canRead bool
		canPut  bool
	}{
		{mode: "read-only", canRead: true},
		{mode: "write-only", canPut: true},
		{mode: "read-write", canRead: true, canPut: true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			srv, gw := newTestServer(t)
			const bucket = "scoped-access"
			createAlpha1Bucket(t, srv, bucket)
			req := alpha1GrantRequest(bucket, "ba-"+tc.mode)
			req.Parameters = map[string]string{"accessMode": tc.mode}
			grant, err := srv.DriverGrantBucketAccess(t.Context(), req)
			require.NoError(t, err)
			client := alpha1GrantS3(t, grant)
			admin := alpha1AdminS3(t, gw)

			// Use a valid policy and an empty bucket so authorization is what prevents both operations.
			policy, err := admin.GetBucketPolicy(t.Context(), &s3.GetBucketPolicyInput{Bucket: aws.String(bucket)})
			require.NoError(t, err)
			_, err = client.PutBucketPolicy(t.Context(), &s3.PutBucketPolicyInput{Bucket: aws.String(bucket), Policy: policy.Policy})
			requireAlpha1S3Code(t, err, "AccessDenied")
			_, err = client.DeleteBucket(t.Context(), &s3.DeleteBucketInput{Bucket: aws.String(bucket)})
			requireAlpha1S3Code(t, err, "AccessDenied")

			const key = "example"
			if tc.canPut {
				putAlpha1Object(t, client, bucket, key)
			} else {
				_, err = client.PutObject(t.Context(), &s3.PutObjectInput{
					Bucket: aws.String(bucket), Key: aws.String(key), Body: strings.NewReader("denied"),
				})
				requireAlpha1S3Code(t, err, "AccessDenied")
				putAlpha1Object(t, admin, bucket, key)
			}
			if tc.canRead {
				requireAlpha1Object(t, client, bucket, key)
			} else {
				requireAlpha1ReadDenied(t, client, bucket, key)
			}

			revokeAlpha1Access(t, srv, bucket, grant.GetAccountId())
			requireAlpha1PolicyError(t, admin, bucket, "NoSuchBucketPolicy")
		})
	}
}
