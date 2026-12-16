package integration

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/require"
	"github.com/versity/versitygw/auth"
	"google.golang.org/grpc/codes"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/integration/testutil"
)

func TestAlpha2_GrantFailsOnNoMeta(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t, "--nometa")
	srv := serverForGateway(gw)
	const bucket, account = "nometa-bucket", "ba-nometa"
	createDriverBucket(t, srv, bucket)

	_, err := srv.DriverGrantBucketAccess(t.Context(), driverGrantRequest(account,
		accessedBucket(bucket, cosi.AccessMode_READ_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY),
	))
	requireDriverCode(t, err, codes.FailedPrecondition)

	_, err = adminClientFor(gw).GetUser(t.Context(), account)
	require.ErrorIs(t, err, auth.ErrNoSuchUser)
}

func TestAlpha2_GrantFailsOnNoMetaPreservesExistingUser(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t, "--nometa")
	srv := serverForGateway(gw)
	const bucket, account, secret = "nometa-bucket", "ba-nometa-existing", "nometa-existing-test-secret"
	createDriverBucket(t, srv, bucket)
	gw.CreateUser(t, account, secret, auth.RoleUser)

	_, err := srv.DriverGrantBucketAccess(t.Context(), driverGrantRequest(account,
		accessedBucket(bucket, cosi.AccessMode_READ_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY),
	))
	requireDriverCode(t, err, codes.FailedPrecondition)

	user, err := adminClientFor(gw).GetUser(t.Context(), account)
	require.NoError(t, err)
	require.Equal(t, auth.RoleUser, user.Role)
	validateSameSecret(t, secret, user.Secret)
}

func TestAlpha2_GrantFailsOnNoMetaAfterAnyOnlyBucket(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t, "--nometa")
	srv := serverForGateway(gw)
	const anyBucket, readBucket, account = "nometa-any-bucket", "nometa-read-bucket", "ba-nometa-multi"
	createDriverBucket(t, srv, anyBucket)
	createDriverBucket(t, srv, readBucket)

	_, err := srv.DriverGrantBucketAccess(t.Context(), driverGrantRequest(account,
		accessedBucket(anyBucket, cosi.AccessMode_ANY, cosi.AccessMode_ANY, cosi.AccessMode_ANY),
		accessedBucket(readBucket, cosi.AccessMode_READ_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY),
	))
	requireDriverCode(t, err, codes.FailedPrecondition)
	require.ErrorContains(t, err, "set access statement: gateway did not persist bucket policy")

	_, err = adminClientFor(gw).GetUser(t.Context(), account)
	require.ErrorIs(t, err, auth.ErrNoSuchUser)
}

func TestAlpha2_GrantPersistsPolicyOnPOSIX(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	root := gw.S3Client()
	const bucket, account, key, data = "posix-grant-bucket", "ba-posix-grant", "seed", "seed data"
	createDriverBucket(t, srv, bucket)
	require.NoError(t, putDriverTestObject(t, root, bucket, key, data))

	resp := grantDriverAccess(t, srv, driverGrantRequest(account,
		accessedBucket(bucket, cosi.AccessMode_READ_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY),
	))
	_, err := root.GetBucketPolicy(t.Context(), &s3.GetBucketPolicyInput{Bucket: aws.String(bucket)})
	require.NoError(t, err)
	requireDriverTestObject(t, s3ForGrant(gw, resp), bucket, key, data)
}
