package integration

import (
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/require"
	"github.com/versity/versitygw/auth"

	"github.com/isac322/versitygw-cosi-driver/integration/testutil"
	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

func TestGetUserReturnsStoredSecret(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	client := versitygw.NewClient(gw.Endpoint, gw.AdminEndpoint, gw.AccessKey, gw.SecretKey)
	const access, secret = "testuser", "testsecret123456"

	require.NoError(t, client.CreateUser(t.Context(), access, secret, auth.RoleUser))
	account, err := client.GetUser(t.Context(), access)
	require.NoError(t, err)
	require.Equal(t, access, account.Access)
	require.Equal(t, auth.RoleUser, account.Role)
	require.Equal(t, secret, account.Secret, "GetUser did not return the stored secret")

	_, err = client.GetUser(t.Context(), "missinguser")
	require.ErrorIs(t, err, auth.ErrNoSuchUser)
}

func TestCreateUserAlreadyExists(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	client := versitygw.NewClient(gw.Endpoint, gw.AdminEndpoint, gw.AccessKey, gw.SecretKey)
	require.NoError(t, client.CreateUser(t.Context(), "dupuser", "secret12345678", auth.RoleUser))
	err := client.CreateUser(t.Context(), "dupuser", "secret12345678", auth.RoleUser)
	require.ErrorIs(t, err, auth.ErrUserExists)
}

func TestDeleteUser(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	client := versitygw.NewClient(gw.Endpoint, gw.AdminEndpoint, gw.AccessKey, gw.SecretKey)
	require.NoError(t, client.CreateUser(t.Context(), "deluser", "secret12345678", auth.RoleUser))
	require.NoError(t, client.DeleteUser(t.Context(), "deluser"))

	_, err := client.GetUser(t.Context(), "deluser")
	require.ErrorIs(t, err, auth.ErrNoSuchUser)
}

func TestDeleteUserNotFound(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	client := versitygw.NewClient(gw.Endpoint, gw.AdminEndpoint, gw.AccessKey, gw.SecretKey)
	require.NoError(t, client.DeleteUser(t.Context(), "nonexistent"))
}

func TestListUsers(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	client := versitygw.NewClient(gw.Endpoint, gw.AdminEndpoint, gw.AccessKey, gw.SecretKey)
	names := []string{"user1", "user2", "user3"}
	for _, name := range names {
		require.NoError(t, client.CreateUser(t.Context(), name, "secret12345678", auth.RoleUser))
	}

	users, err := client.ListUsers(t.Context())
	require.NoError(t, err)
	for _, name := range names {
		require.True(t, containsUser(users, name), "expected user %q in list", name)
	}
}

func TestClientCreateBucketIdempotentAndCollision(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	client := versitygw.NewClient(gw.Endpoint, gw.AdminEndpoint, gw.AccessKey, gw.SecretKey)
	require.NoError(t, client.CreateBucket(t.Context(), "same-owner"))
	require.NoError(t, client.CreateBucket(t.Context(), "same-owner"))

	const bucket = "foreign-collision"
	foreign := gw.CreateBucketAsUserPlus(t, bucket, clientTestForeignOwner, clientTestForeignSecret)
	err := client.CreateBucket(t.Context(), bucket)
	require.ErrorIs(t, err, versitygw.ErrBucketAlreadyExists)

	acl, err := foreign.GetBucketAcl(t.Context(), &s3.GetBucketAclInput{Bucket: aws.String(bucket)})
	require.NoError(t, err)
	require.NotNil(t, acl.Owner)
	require.Equal(t, clientTestForeignOwner, aws.ToString(acl.Owner.ID))
}

func TestClientHeadBucket(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	client := versitygw.NewClient(gw.Endpoint, gw.AdminEndpoint, gw.AccessKey, gw.SecretKey)
	admin := gw.S3Client()
	for _, bucket := range []string{"existing-bucket", "static.example"} {
		_, err := admin.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: aws.String(bucket)})
		require.NoError(t, err)
		require.NoError(t, client.HeadBucket(t.Context(), bucket))
	}

	const missing = "missing.example"
	require.ErrorIs(t, client.HeadBucket(t.Context(), missing), versitygw.ErrNoSuchBucket)
	buckets, err := admin.ListBuckets(t.Context(), &s3.ListBucketsInput{})
	require.NoError(t, err)
	for _, bucket := range buckets.Buckets {
		require.NotEqual(t, missing, aws.ToString(bucket.Name))
	}
}

func TestClientDeleteBucket(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	client := versitygw.NewClient(gw.Endpoint, gw.AdminEndpoint, gw.AccessKey, gw.SecretKey)
	require.NoError(t, client.DeleteBucket(t.Context(), "missing-bucket"))

	const empty = "empty-bucket"
	require.NoError(t, client.CreateBucket(t.Context(), empty))
	require.NoError(t, client.DeleteBucket(t.Context(), empty))
	require.ErrorIs(t, client.HeadBucket(t.Context(), empty), versitygw.ErrNoSuchBucket)

	const nonempty, key, contents = "nonempty-bucket", "keep.txt", "must survive"
	require.NoError(t, client.CreateBucket(t.Context(), nonempty))
	admin := gw.S3Client()
	_, err := admin.PutObject(t.Context(), &s3.PutObjectInput{
		Bucket: aws.String(nonempty),
		Key:    aws.String(key),
		Body:   strings.NewReader(contents),
	})
	require.NoError(t, err)
	require.ErrorIs(t, client.DeleteBucket(t.Context(), nonempty), versitygw.ErrBucketNotEmpty)
	obj, err := admin.GetObject(t.Context(), &s3.GetObjectInput{Bucket: aws.String(nonempty), Key: aws.String(key)})
	require.NoError(t, err)
	defer obj.Body.Close()
	data, err := io.ReadAll(obj.Body)
	require.NoError(t, err)
	require.Equal(t, contents, string(data))

	const foreignBucket = "foreign-owned"
	foreign := gw.CreateBucketAsUserPlus(t, foreignBucket, clientTestForeignOwner, clientTestForeignSecret)
	require.ErrorIs(t, client.DeleteBucket(t.Context(), foreignBucket), versitygw.ErrPermissionDenied)
	_, err = foreign.HeadBucket(t.Context(), &s3.HeadBucketInput{Bucket: aws.String(foreignBucket)})
	require.NoError(t, err)
}

const (
	clientTestForeignOwner  = "foreign-owner"
	clientTestForeignSecret = "foreign-secret123"
)

func TestListBuckets(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	client := versitygw.NewClient(gw.Endpoint, gw.AdminEndpoint, gw.AccessKey, gw.SecretKey)
	for _, name := range []string{"list-b1", "list-b2"} {
		require.NoError(t, client.CreateBucket(t.Context(), name))
	}

	buckets, err := client.ListBuckets(t.Context())
	require.NoError(t, err)
	names := make([]string, len(buckets))
	for i, b := range buckets {
		names[i] = b.Name
	}
	require.Contains(t, names, "list-b1")
	require.Contains(t, names, "list-b2")
}

func TestClientPolicyTooLarge(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t)
	client := versitygw.NewClient(gw.Endpoint, gw.AdminEndpoint, gw.AccessKey, gw.SecretKey)
	admin := gw.S3Client()
	const (
		bucket    = "policy-size-test"
		principal = "policy-user"
		initial   = `{"Version": "2012-10-17", "Statement": [{ "Sid": "existing", "Effect": "Allow", "Principal": {"AWS": ["policy-user"]}, "Action": "s3:GetObject", "Resource": "arn:aws:s3:::policy-size-test/*" }]}`
	)
	require.NoError(t, client.CreateBucket(t.Context(), bucket))
	require.NoError(t, client.CreateUser(t.Context(), principal, "policy-secret123", auth.RoleUser))
	_, err := admin.PutBucketPolicy(t.Context(), &s3.PutBucketPolicyInput{Bucket: aws.String(bucket), Policy: aws.String(initial)})
	require.NoError(t, err)
	before := getClientTestPolicy(t, admin, bucket)
	require.Equal(t, initial, before) //nolint:testifylint // byte-for-byte preservation is the property under test

	// The update exceeds the API limit without storing a large POSIX xattr first.
	resources := make([]string, 512)
	for i := range resources {
		resources[i] = fmt.Sprintf("arn:aws:s3:::%s/prefix-%03d/*", bucket, i)
	}
	err = client.SetAccessPolicy(t.Context(), bucket, principal, versitygw.AccessPolicy{
		Actions: []string{"s3:GetObject"}, Resources: resources,
	})
	require.ErrorIs(t, err, versitygw.ErrPolicyTooLarge)
	require.Equal(t, before, getClientTestPolicy(t, admin, bucket))
}

func getClientTestPolicy(t *testing.T, admin *s3.Client, bucket string) string {
	t.Helper()

	out, err := admin.GetBucketPolicy(t.Context(), &s3.GetBucketPolicyInput{Bucket: aws.String(bucket)})
	require.NoError(t, err)
	return aws.ToString(out.Policy)
}

func containsUser(users []auth.Account, access string) bool {
	for i := range users {
		u := &users[i]
		if u.Access == access {
			return true
		}
	}
	return false
}
