package integration

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/versity/versitygw/auth"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"
)

func TestAlpha2_CredentialRotationWorkflow(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	const bucket, seed, data = "rotation-bucket", "seed", "before rotation"
	createDriverBucket(t, srv, bucket)
	require.NoError(t, putDriverTestObject(t, gw.S3Client(), bucket, seed, data))

	grant := func(name string) *cosi.DriverGrantBucketAccessResponse {
		t.Helper()

		req := driverGrantRequest("", accessedBucket(bucket, cosi.AccessMode_READ_WRITE, cosi.AccessMode_ANY, cosi.AccessMode_ANY))
		id, err := srv.DriverGenerateBucketAccessId(t.Context(), &cosi.DriverGenerateBucketAccessIdRequest{
			AccountName: name, Protocol: req.GetProtocol(), AuthenticationType: req.GetAuthenticationType(), Buckets: req.GetBuckets(),
		})
		require.NoError(t, err)
		req.AccountId = id.GetAccountId()
		return grantDriverAccess(t, srv, req)
	}
	oldGrant := grant("ba-rotation-old")
	oldClient := s3ForGrant(gw, oldGrant)
	requireDriverTestObject(t, oldClient, bucket, seed, data)

	newGrant := grant("ba-rotation-new")
	newClient := s3ForGrant(gw, newGrant)
	oldID := oldGrant.GetCredentials().GetS3().GetAccessKeyId()
	require.NotEqual(t, oldID, newGrant.GetCredentials().GetS3().GetAccessKeyId())
	requireDriverTestObject(t, oldClient, bucket, seed, data)
	requireDriverTestObject(t, newClient, bucket, seed, data)

	// Switch the workload to the replacement credential before revoking the old one.
	const rolloutKey, rolloutData = "rollout", "written with the replacement credential"
	require.NoError(t, putDriverTestObject(t, newClient, bucket, rolloutKey, rolloutData))

	_, err := srv.DriverRevokeBucketAccess(t.Context(), driverRevokeRequest(oldID, bucket))
	require.NoError(t, err)
	_, err = getDriverTestObject(t, oldClient, bucket, seed)
	requireDriverS3Code(t, err, "InvalidAccessKeyId")
	_, err = adminClientFor(gw).GetUser(t.Context(), oldID)
	require.ErrorIs(t, err, auth.ErrNoSuchUser)
	requireDriverTestObject(t, newClient, bucket, seed, data)
	requireDriverTestObject(t, newClient, bucket, rolloutKey, rolloutData)
}
