package integration

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/integration/testutil"
	"github.com/isac322/versitygw-cosi-driver/internal/driver"
	"github.com/isac322/versitygw-cosi-driver/internal/state"
	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

func TestStandaloneIAM(t *testing.T) {
	t.Parallel()

	gw, endpoint := testutil.StartStandaloneIAM(t)
	iam := versitygw.NewIAMClient(endpoint, gw.AccessKey, gw.SecretKey)
	store := new(state.MemoryStore)
	newServer := func() *driver.ProvisionerServer {
		return driver.NewProvisionerServerWithIdentity(adminClientFor(gw), gw.Endpoint, "", cosi.S3AddressingStyle_PATH, iam, store)
	}
	srv := newServer()
	const first, second, account = "iam-first-bucket", "iam-second-bucket", "ba-standalone"
	createDriverBucket(t, srv, first)
	createDriverBucket(t, srv, second)
	root := gw.S3Client()
	require.NoError(t, putDriverTestObject(t, root, second, "team-a/read", "allowed"))
	require.NoError(t, putDriverTestObject(t, root, second, "team-b/read", "forbidden"))
	req := driverGrantRequest(account,
		accessedBucket(first, cosi.AccessMode_WRITE_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY),
		accessedBucket(second, cosi.AccessMode_READ_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY),
	)
	req.Parameters = map[string]string{"objectPrefix": "team-a/"}
	grant, err := srv.DriverGrantBucketAccess(t.Context(), req)
	require.NoError(t, err)
	require.Len(t, grant.GetBuckets(), 2)
	require.NotEmpty(t, grant.GetCredentials().GetS3().GetAccessKeyId())
	work := s3ForGrant(gw, grant)
	require.NoError(t, putDriverTestObject(t, work, first, "team-a/written", "written"))
	requireDriverTestObject(t, work, second, "team-a/read", "allowed")
	_, err = work.GetObject(t.Context(), &s3.GetObjectInput{Bucket: aws.String(second), Key: aws.String("team-b/read")})
	requireDriverS3Code(t, err, "AccessDenied")
	_, err = work.ListObjectsV2(t.Context(), &s3.ListObjectsV2Input{Bucket: aws.String(second), Prefix: aws.String("team-a/")})
	require.NoError(t, err)
	_, err = work.ListObjectsV2(t.Context(), &s3.ListObjectsV2Input{Bucket: aws.String(second), Prefix: aws.String("team-b/")})
	requireDriverS3Code(t, err, "AccessDenied")

	// A new driver instance can replay the one-time secret from the store.
	srv = newServer()
	req.Buckets[0], req.Buckets[1] = req.Buckets[1], req.Buckets[0]
	replay, err := srv.DriverGrantBucketAccess(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, grant.GetCredentials().GetS3().GetAccessKeyId(), replay.GetCredentials().GetS3().GetAccessKeyId())
	require.Condition(t, func() bool {
		return grant.GetCredentials().GetS3().GetAccessSecretKey() == replay.GetCredentials().GetS3().GetAccessSecretKey()
	}, "replayed secret changed")
	req.Parameters["objectPrefix"] = "team-b/"
	_, err = srv.DriverGrantBucketAccess(t.Context(), req)
	requireDriverCode(t, err, codes.AlreadyExists)
	requireDriverTestObject(t, work, second, "team-a/read", "allowed")

	revoke := &cosi.DriverRevokeBucketAccessRequest{
		AccountId: account, Protocol: req.Protocol, AuthenticationType: req.AuthenticationType,
		Buckets: []*cosi.DriverRevokeBucketAccessRequest_AccessedBucket{{BucketId: first}, {BucketId: second}},
	}
	_, err = srv.DriverRevokeBucketAccess(t.Context(), revoke)
	require.NoError(t, err)
	_, err = srv.DriverRevokeBucketAccess(t.Context(), revoke)
	require.NoError(t, err)
	_, err = store.Get(t.Context(), account)
	require.ErrorIs(t, err, state.ErrNotFound)
	_, err = work.GetObject(t.Context(), &s3.GetObjectInput{Bucket: aws.String(second), Key: aws.String("team-a/read")})
	requireDriverS3Code(t, err, "InvalidAccessKeyId")
}
