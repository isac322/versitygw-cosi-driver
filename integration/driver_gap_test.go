package integration

import (
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/require"
	"github.com/versity/versitygw/auth"
	"google.golang.org/grpc/codes"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"
)

func TestGrantMultiBucket(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	root := gw.S3Client()
	const readBucket, writeBucket, otherBucket = "read-bucket", "write-bucket", "ungranted-bucket"
	for _, bucket := range []string{readBucket, writeBucket, otherBucket} {
		createDriverBucket(t, srv, bucket)
		require.NoError(t, putDriverTestObject(t, root, bucket, "seed", bucket))
	}

	resp := grantDriverAccess(t, srv, driverGrantRequest("ba-multi-bucket",
		accessedBucket(readBucket, cosi.AccessMode_READ_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY),
		accessedBucket(writeBucket, cosi.AccessMode_WRITE_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY),
	))
	require.Len(t, resp.GetBuckets(), 2)
	grantedIDs := make([]string, 0, len(resp.GetBuckets()))
	for _, granted := range resp.GetBuckets() {
		id := granted.GetBucketId()
		grantedIDs = append(grantedIDs, id)
		requireBucketInfo(t, granted.GetBucketInfo(), gw.Endpoint, id)
	}
	require.ElementsMatch(t, []string{readBucket, writeBucket}, grantedIDs)

	key := s3ForGrant(gw, resp)
	requireDriverTestObject(t, key, readBucket, "seed", readBucket)
	requireDriverS3Code(t, putDriverTestObject(t, key, readBucket, "denied", "denied"), "AccessDenied")
	require.NoError(t, putDriverTestObject(t, key, writeBucket, "new", "written with shared key"))
	requireDriverTestObject(t, root, writeBucket, "new", "written with shared key")
	_, err := getDriverTestObject(t, key, writeBucket, "seed")
	requireDriverS3Code(t, err, "AccessDenied")
	_, err = getDriverTestObject(t, key, otherBucket, "seed")
	requireDriverS3Code(t, err, "AccessDenied")
}

func TestGrantMissingBucketDoesNotCreateAccount(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	createDriverBucket(t, srv, "existing-bucket")
	req := driverGrantRequest("ba-missing-bucket",
		accessedBucket("existing-bucket", cosi.AccessMode_READ_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY),
		accessedBucket("missing-bucket", cosi.AccessMode_READ_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY),
	)
	_, err := srv.DriverGrantBucketAccess(t.Context(), req)
	requireDriverCode(t, err, codes.NotFound)

	_, err = adminClientFor(gw).GetUser(t.Context(), req.GetAccountId())
	require.ErrorIs(t, err, auth.ErrNoSuchUser)
	_, err = gw.S3Client().GetBucketPolicy(t.Context(), &s3.GetBucketPolicyInput{Bucket: aws.String("existing-bucket")})
	requireDriverS3Code(t, err, "NoSuchBucketPolicy")
}

func TestGrantReplay(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	root := gw.S3Client()
	const first, second = "replay-first-bucket", "replay-second-bucket"
	for _, bucket := range []string{first, second} {
		createDriverBucket(t, srv, bucket)
		require.NoError(t, putDriverTestObject(t, root, bucket, "seed", bucket))
	}
	req := driverGrantRequest("ba-replay-account",
		accessedBucket(first, cosi.AccessMode_READ_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY),
		accessedBucket(second, cosi.AccessMode_READ_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY),
	)
	original := grantDriverAccess(t, srv, req)
	slices.Reverse(req.Buckets)
	replay := grantDriverAccess(t, serverForGateway(gw), req)

	validateSameSecret(t, original.GetCredentials().GetS3().GetAccessSecretKey(), replay.GetCredentials().GetS3().GetAccessSecretKey())
	for _, resp := range []*cosi.DriverGrantBucketAccessResponse{original, replay} {
		user := s3ForGrant(gw, resp)
		requireDriverTestObject(t, user, first, "seed", first)
		requireDriverTestObject(t, user, second, "seed", second)
	}
	accounts, err := adminClientFor(gw).ListUsers(t.Context())
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	require.Equal(t, req.GetAccountId(), accounts[0].Access)
	require.Equal(t, auth.RoleUser, accounts[0].Role)
}

func TestGrantRecoversPartial(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	const bucket, account, originalSecret = "partial-grant", "ba-partial-account", "secret-from-first-attempt"
	createDriverBucket(t, srv, bucket)
	gw.CreateUser(t, account, originalSecret, auth.RoleUser)
	root := gw.S3Client()
	_, err := root.GetBucketPolicy(t.Context(), &s3.GetBucketPolicyInput{Bucket: aws.String(bucket)})
	requireDriverS3Code(t, err, "NoSuchBucketPolicy")
	require.NoError(t, putDriverTestObject(t, root, bucket, "seed", "original data"))

	resp := grantDriverAccess(t, srv, driverGrantRequest(account,
		accessedBucket(bucket, cosi.AccessMode_READ_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY)))
	validateSameSecret(t, originalSecret, resp.GetCredentials().GetS3().GetAccessSecretKey())
	requireDriverTestObject(t, s3ForGrant(gw, resp), bucket, "seed", "original data")
}

func TestGrantAndRevokeLeaveForeignAccountUnchanged(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	const bucket, account, originalSecret = "foreign-account", "ba-foreign-admin", "original-admin-test-secret"
	createDriverBucket(t, srv, bucket)
	gw.CreateUser(t, account, originalSecret, auth.RoleAdmin)

	// Use the same Sid that a grant would manage to catch unintended policy changes during cleanup.
	const policy = `{"Version":"2012-10-17","Statement":[{"Sid":"cosibaforeignadmin","Effect":"Allow","Principal":{"AWS":["ba-foreign-admin"]},"Action":["s3:GetObject"],"Resource":["arn:aws:s3:::foreign-account/*"]}]}`
	root := gw.S3Client()
	_, err := root.PutBucketPolicy(t.Context(), &s3.PutBucketPolicyInput{Bucket: aws.String(bucket), Policy: aws.String(policy)})
	require.NoError(t, err)
	before, err := root.GetBucketPolicy(t.Context(), &s3.GetBucketPolicyInput{Bucket: aws.String(bucket)})
	require.NoError(t, err)

	_, err = srv.DriverGrantBucketAccess(t.Context(), driverGrantRequest(account,
		accessedBucket(bucket, cosi.AccessMode_READ_WRITE, cosi.AccessMode_ANY, cosi.AccessMode_ANY)))
	requireDriverCode(t, err, codes.AlreadyExists)
	_, err = srv.DriverRevokeBucketAccess(t.Context(), driverRevokeRequest(account, bucket))
	require.NoError(t, err)

	after, err := root.GetBucketPolicy(t.Context(), &s3.GetBucketPolicyInput{Bucket: aws.String(bucket)})
	require.NoError(t, err)
	require.Equal(t, aws.ToString(before.Policy), aws.ToString(after.Policy))
	user, err := adminClientFor(gw).GetUser(t.Context(), account)
	require.NoError(t, err)
	require.Equal(t, auth.RoleAdmin, user.Role)
	validateSameSecret(t, originalSecret, user.Secret)
}

func TestRevokeIsIdempotentAndPreservesOtherAccess(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	root := gw.S3Client()
	const sharedBucket, removedBucket = "shared-bucket", "removed-bucket"
	createDriverBucket(t, srv, sharedBucket)
	createDriverBucket(t, srv, removedBucket)
	require.NoError(t, putDriverTestObject(t, root, sharedBucket, "seed", "shared data"))

	const revoked, other = "ba-to-revoke", "ba-to-keep"
	sharedRead := accessedBucket(sharedBucket, cosi.AccessMode_READ_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY)
	revokedGrant := grantDriverAccess(t, srv, driverGrantRequest(revoked,
		accessedBucket(removedBucket, cosi.AccessMode_READ_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY), sharedRead))
	otherGrant := grantDriverAccess(t, srv, driverGrantRequest(other, sharedRead))
	revokedClient := s3ForGrant(gw, revokedGrant)
	requireDriverTestObject(t, revokedClient, sharedBucket, "seed", "shared data")

	_, err := srv.DriverDeleteBucket(t.Context(), &cosi.DriverDeleteBucketRequest{BucketId: removedBucket})
	require.NoError(t, err)
	req := driverRevokeRequest(revoked, removedBucket, sharedBucket)
	req.Parameters = map[string]string{"ignored": "old value"}
	for range 2 {
		_, err = srv.DriverRevokeBucketAccess(t.Context(), req)
		require.NoError(t, err)
	}

	_, err = getDriverTestObject(t, revokedClient, sharedBucket, "seed")
	requireDriverS3Code(t, err, "InvalidAccessKeyId")
	requireDriverTestObject(t, s3ForGrant(gw, otherGrant), sharedBucket, "seed", "shared data")
	out, err := root.GetBucketPolicy(t.Context(), &s3.GetBucketPolicyInput{Bucket: aws.String(sharedBucket)})
	require.NoError(t, err)
	require.NotContains(t, aws.ToString(out.Policy), revoked)
}

func driverRevokeRequest(account string, buckets ...string) *cosi.DriverRevokeBucketAccessRequest {
	req := &cosi.DriverRevokeBucketAccessRequest{
		AccountId:          account,
		Protocol:           &cosi.ObjectProtocol{Type: cosi.ObjectProtocol_S3},
		AuthenticationType: &cosi.AuthenticationType{Type: cosi.AuthenticationType_KEY},
		Buckets:            make([]*cosi.DriverRevokeBucketAccessRequest_AccessedBucket, 0, len(buckets)),
	}
	for _, bucket := range buckets {
		req.Buckets = append(req.Buckets, &cosi.DriverRevokeBucketAccessRequest_AccessedBucket{BucketId: bucket})
	}
	return req
}

func validateSameSecret(t *testing.T, want, got string) {
	t.Helper()

	same := want == got
	require.True(t, same, "the account secret changed")
}
