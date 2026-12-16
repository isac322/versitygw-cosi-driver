package integration

import (
	"encoding/json"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/require"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

func TestPrefixGrantIsolatesObjectsAndListings(t *testing.T) {
	t.Parallel()

	server, gw := newTestServer(t)
	root := gw.S3Client()
	const bucket, account = "prefix-grant-bucket", "ba-prefix-account"
	createDriverBucket(t, server, bucket)
	require.NoError(t, putDriverTestObject(t, root, bucket, "team-b/obj", "outside"))

	request := driverGrantRequest(account, accessedBucket(bucket, cosi.AccessMode_READ_WRITE, cosi.AccessMode_ANY, cosi.AccessMode_ANY))
	request.Parameters = map[string]string{"objectPrefix": "team-a/"}
	granted := grantDriverAccess(t, server, request)
	user := s3ForGrant(gw, granted)
	require.NoError(t, putDriverTestObject(t, user, bucket, "team-a/obj", "inside"))
	requireDriverTestObject(t, user, bucket, "team-a/obj", "inside")
	requireDriverS3Code(t, putDriverTestObject(t, user, bucket, "team-b/obj", "forbidden"), "AccessDenied")
	_, err := getDriverTestObject(t, user, bucket, "team-b/obj")
	requireDriverS3Code(t, err, "AccessDenied")

	list := &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String("team-a/")}
	out, err := user.ListObjectsV2(t.Context(), list)
	require.NoError(t, err)
	require.Len(t, out.Contents, 1)
	require.Equal(t, "team-a/obj", aws.ToString(out.Contents[0].Key))
	for _, prefix := range []*string{nil, aws.String("team-a"), aws.String("team-b/")} {
		list.Prefix = prefix
		_, err = user.ListObjectsV2(t.Context(), list)
		requireDriverS3Code(t, err, "AccessDenied")
		_, err = user.ListObjectVersions(t.Context(), &s3.ListObjectVersionsInput{Bucket: list.Bucket, Prefix: prefix})
		requireDriverS3Code(t, err, "AccessDenied")
	}
	_, err = user.ListMultipartUploads(t.Context(), &s3.ListMultipartUploadsInput{
		Bucket: list.Bucket, Prefix: aws.String("team-a/"),
	})
	requireDriverS3Code(t, err, "AccessDenied")

	sid := versitygw.StatementSID(account)
	require.ElementsMatch(t, []string{sid, sid + "List"}, prefixGrantPolicySIDs(t, root, bucket))

	// A write-only grant replaces the previous group and drops the listing statement.
	request.Buckets[0].ObjectDataAccessMode.Mode = cosi.AccessMode_WRITE_ONLY
	retry := grantDriverAccess(t, server, request)
	require.Equal(t, granted.GetCredentials().GetS3(), retry.GetCredentials().GetS3())
	require.Equal(t, []string{sid}, prefixGrantPolicySIDs(t, root, bucket))
	list.Prefix = aws.String("team-a/")
	_, err = user.ListObjectsV2(t.Context(), list)
	requireDriverS3Code(t, err, "AccessDenied")
	require.NoError(t, putDriverTestObject(t, user, bucket, "team-a/obj", "still writable"))

	request.Buckets[0].ObjectDataAccessMode.Mode = cosi.AccessMode_READ_WRITE
	grantDriverAccess(t, server, request)
	const unrelated = "ba-unrelated"
	grantDriverAccess(t, server, driverGrantRequest(unrelated, accessedBucket(bucket, cosi.AccessMode_READ_ONLY, cosi.AccessMode_ANY, cosi.AccessMode_ANY)))
	_, err = server.DriverRevokeBucketAccess(t.Context(), &cosi.DriverRevokeBucketAccessRequest{
		AccountId:          account,
		Protocol:           request.GetProtocol(),
		AuthenticationType: request.GetAuthenticationType(),
		Buckets:            []*cosi.DriverRevokeBucketAccessRequest_AccessedBucket{{BucketId: bucket}},
		Parameters:         request.GetParameters(),
	})
	require.NoError(t, err)
	require.Equal(t, []string{versitygw.StatementSID(unrelated)}, prefixGrantPolicySIDs(t, root, bucket))
}

func prefixGrantPolicySIDs(t *testing.T, client *s3.Client, bucket string) []string {
	t.Helper()

	var document struct {
		Statement []struct{ Sid string }
	}
	require.NoError(t, json.Unmarshal([]byte(getClientTestPolicy(t, client, bucket)), &document))
	sids := make([]string, 0, len(document.Statement))
	for _, statement := range document.Statement {
		sids = append(sids, statement.Sid)
	}
	return sids
}
