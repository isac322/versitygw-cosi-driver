package integration

import (
	"io"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/integration/testutil"
	"github.com/isac322/versitygw-cosi-driver/internal/driver"
	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

func newTestServer(t *testing.T) (*driver.ProvisionerServer, *testutil.VersityGWInstance) {
	t.Helper()

	gw := testutil.StartVersityGW(t)
	return serverForGateway(gw), gw
}

func serverForGateway(gw *testutil.VersityGWInstance) *driver.ProvisionerServer {
	return driver.NewProvisionerServer(adminClientFor(gw), gw.Endpoint, "")
}

func adminClientFor(gw *testutil.VersityGWInstance) *versitygw.Client {
	return versitygw.NewClient(gw.Endpoint, gw.AdminEndpoint, gw.AccessKey, gw.SecretKey)
}

func TestCreateBucketIdempotentAndCollision(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	root := gw.S3Client()
	const ownedBucket = "created-by-driver"
	created := createDriverBucket(t, srv, ownedBucket)
	requireBucketInfo(t, created, gw.Endpoint, ownedBucket)
	require.NoError(t, putDriverTestObject(t, root, ownedBucket, "preserved", "original data"))

	replay, err := serverForGateway(gw).DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{
		BucketId:  ownedBucket,
		Protocols: []*cosi.ObjectProtocol{{Type: cosi.ObjectProtocol_S3}},
	})
	require.NoError(t, err)
	requireBucketInfo(t, replay.GetBucketInfo(), gw.Endpoint, ownedBucket)
	requireDriverTestObject(t, root, ownedBucket, "preserved", "original data")

	const foreignBucket = "created-by-userplus"
	foreign := gw.CreateBucketAsUserPlus(t, foreignBucket, foreignBucketOwner, foreignBucketOwnerSecret)
	require.NoError(t, putDriverTestObject(t, foreign, foreignBucket, "preserved", "foreign data"))
	_, err = srv.DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{BucketId: foreignBucket})
	requireDriverCode(t, err, codes.AlreadyExists)
	requireForeignBucketOwner(t, root, foreignBucket)
	requireDriverTestObject(t, foreign, foreignBucket, "preserved", "foreign data")
}

func TestGetBucket(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	root := gw.S3Client()
	const bucket = "static.example"
	_, err := root.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: aws.String(bucket)})
	require.NoError(t, err)

	info, err := srv.DriverGetBucket(t.Context(), &cosi.DriverGetBucketRequest{BucketId: bucket})
	require.NoError(t, err)
	requireBucketInfo(t, info.GetBucketInfo(), gw.Endpoint, bucket)

	_, err = srv.DriverGetBucket(t.Context(), &cosi.DriverGetBucketRequest{BucketId: "missing.static.example"})
	requireDriverCode(t, err, codes.NotFound)
	listed, err := root.ListBuckets(t.Context(), &s3.ListBucketsInput{})
	require.NoError(t, err)
	require.Len(t, listed.Buckets, 1)
	require.Equal(t, bucket, aws.ToString(listed.Buckets[0].Name))
}

func TestGetBucketExpectedOwner(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	const bucket = "static-owner-test"
	owner := gw.CreateBucketAsUserPlus(t, bucket, foreignBucketOwner, foreignBucketOwnerSecret)
	req := &cosi.DriverGetBucketRequest{BucketId: bucket, Parameters: map[string]string{"expectedBucketOwner": foreignBucketOwner}}
	found, err := srv.DriverGetBucket(t.Context(), req)
	require.NoError(t, err)
	requireBucketInfo(t, found.GetBucketInfo(), gw.Endpoint, bucket)

	require.NoError(t, putDriverTestObject(t, owner, bucket, "sentinel", "preserved"))
	req.Parameters["expectedBucketOwner"] = gw.AccessKey
	_, err = srv.DriverGetBucket(t.Context(), req)
	requireDriverCode(t, err, codes.AlreadyExists)

	_, err = srv.DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{BucketId: bucket, Parameters: req.Parameters})
	requireDriverCode(t, err, codes.InvalidArgument)
	requireDriverTestObject(t, owner, bucket, "sentinel", "preserved")
}

func TestDeleteBucketOwnerAndEmptiness(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	root := gw.S3Client()
	const ownedBucket = "owned-bucket"
	createDriverBucket(t, srv, ownedBucket)
	require.NoError(t, putDriverTestObject(t, root, ownedBucket, "sentinel", "keep me"))

	req := &cosi.DriverDeleteBucketRequest{BucketId: ownedBucket, Parameters: map[string]string{"ignored": "old value"}}
	_, err := srv.DriverDeleteBucket(t.Context(), req)
	requireDriverCode(t, err, codes.FailedPrecondition)
	requireDriverTestObject(t, root, ownedBucket, "sentinel", "keep me")

	_, err = root.DeleteObject(t.Context(), &s3.DeleteObjectInput{Bucket: aws.String(ownedBucket), Key: aws.String("sentinel")})
	require.NoError(t, err)
	_, err = srv.DriverDeleteBucket(t.Context(), req)
	require.NoError(t, err)
	_, err = root.HeadBucket(t.Context(), &s3.HeadBucketInput{Bucket: aws.String(ownedBucket)})
	requireDriverS3Code(t, err, "NotFound")
	_, err = srv.DriverDeleteBucket(t.Context(), req)
	require.NoError(t, err)

	const foreignBucket = "foreign-empty-bucket"
	gw.CreateBucketAsUserPlus(t, foreignBucket, foreignBucketOwner, foreignBucketOwnerSecret)
	_, err = srv.DriverDeleteBucket(t.Context(), &cosi.DriverDeleteBucketRequest{BucketId: foreignBucket})
	requireDriverCode(t, err, codes.PermissionDenied)
	require.ErrorContains(t, err, "delete bucket: permission denied")
	requireForeignBucketOwner(t, root, foreignBucket)
}

func TestGrantAccessModes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		mode  cosi.AccessMode_Mode
		read  bool
		write bool
	}{
		{name: "read-only", mode: cosi.AccessMode_READ_ONLY, read: true},
		{name: "write-only", mode: cosi.AccessMode_WRITE_ONLY, write: true},
		{name: "read-write", mode: cosi.AccessMode_READ_WRITE, read: true, write: true},
		{name: "any", mode: cosi.AccessMode_ANY},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			srv, gw := newTestServer(t)
			root := gw.S3Client()
			const bucket, key = "mode-test", "seed"
			createDriverBucket(t, srv, bucket)
			require.NoError(t, putDriverTestObject(t, root, bucket, key, "seed data"))
			require.NoError(t, putDriverObjectTag(t, root, bucket, key, "original"))
			require.NoError(t, putDriverBucketTag(t, root, bucket, "original"))

			resp := grantDriverAccess(t, srv, driverGrantRequest("ba-mode-account", accessedBucket(bucket, tt.mode, tt.mode, tt.mode)))
			user := s3ForGrant(gw, resp)

			body, err := getDriverTestObject(t, user, bucket, key)
			requireS3Permission(t, err, tt.read)
			if tt.read {
				require.Equal(t, "seed data", body)
			}
			err = putDriverTestObject(t, user, bucket, "new-object", "from grantee")
			requireS3Permission(t, err, tt.write)

			objectTags, err := user.GetObjectTagging(t.Context(), &s3.GetObjectTaggingInput{Bucket: aws.String(bucket), Key: aws.String(key)})
			requireS3Permission(t, err, tt.read)
			if tt.read {
				require.Equal(t, testTagging("original").TagSet, objectTags.TagSet)
			}
			err = putDriverObjectTag(t, user, bucket, key, "updated")
			requireS3Permission(t, err, tt.write)

			bucketTags, err := user.GetBucketTagging(t.Context(), &s3.GetBucketTaggingInput{Bucket: aws.String(bucket)})
			requireS3Permission(t, err, tt.read)
			if tt.read {
				require.Equal(t, testTagging("original").TagSet, bucketTags.TagSet)
			}
			err = putDriverBucketTag(t, user, bucket, "updated")
			requireS3Permission(t, err, tt.write)

			if tt.mode == cosi.AccessMode_ANY {
				_, err = root.GetBucketPolicy(t.Context(), &s3.GetBucketPolicyInput{Bucket: aws.String(bucket)})
				requireDriverS3Code(t, err, "NoSuchBucketPolicy")
			}
		})
	}
}

func TestGrantMetadataOnlyRead(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	root := gw.S3Client()
	const bucket, key = "metadata-only", "seed"
	createDriverBucket(t, srv, bucket)
	require.NoError(t, putDriverTestObject(t, root, bucket, key, "private payload"))
	require.NoError(t, putDriverObjectTag(t, root, bucket, key, "public metadata"))
	resp := grantDriverAccess(t, srv, driverGrantRequest("ba-metadata-reader",
		accessedBucket(bucket, cosi.AccessMode_ANY, cosi.AccessMode_READ_ONLY, cosi.AccessMode_ANY)))
	user := s3ForGrant(gw, resp)

	tags, err := user.GetObjectTagging(t.Context(), &s3.GetObjectTaggingInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	require.NoError(t, err)
	require.Equal(t, testTagging("public metadata").TagSet, tags.TagSet)
	_, err = getDriverTestObject(t, user, bucket, key)
	requireDriverS3Code(t, err, "AccessDenied")
	_, err = user.GetObjectAttributes(t.Context(), &s3.GetObjectAttributesInput{
		Bucket:           aws.String(bucket),
		Key:              aws.String(key),
		ObjectAttributes: []types.ObjectAttributes{types.ObjectAttributesObjectSize},
	})
	requireDriverS3Code(t, err, "AccessDenied")
}

func createDriverBucket(t *testing.T, srv *driver.ProvisionerServer, bucket string) *cosi.BucketInfo {
	t.Helper()

	resp, err := srv.DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{BucketId: bucket})
	require.NoError(t, err)
	return resp.GetBucketInfo()
}

const (
	foreignBucketOwner       = "foreign-bucket-owner"
	foreignBucketOwnerSecret = "foreign-owner-test-secret"
)

func requireForeignBucketOwner(t *testing.T, root *s3.Client, bucket string) {
	t.Helper()

	acl, err := root.GetBucketAcl(t.Context(), &s3.GetBucketAclInput{Bucket: aws.String(bucket)})
	require.NoError(t, err)
	require.NotNil(t, acl.Owner)
	require.Equal(t, foreignBucketOwner, aws.ToString(acl.Owner.ID))
}

func requireBucketInfo(t *testing.T, info *cosi.BucketInfo, endpoint, bucket string) {
	t.Helper()

	s3Info := info.GetS3()
	require.NotNil(t, s3Info)
	require.Equal(t, bucket, s3Info.GetBucketName())
	require.Equal(t, endpoint, s3Info.GetEndpoint())
	require.Equal(t, "us-east-1", s3Info.GetRegion())
	require.Equal(t, cosi.S3AddressingStyle_PATH, s3Info.GetAddressingStyle().GetStyle())
	require.Nil(t, info.GetAzure())
	require.Nil(t, info.GetGcs())
}

func accessedBucket(bucket string, data, objectMetadata, bucketMetadata cosi.AccessMode_Mode) *cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket {
	return &cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket{
		BucketId:                 bucket,
		ObjectDataAccessMode:     &cosi.AccessMode{Mode: data},
		ObjectMetadataAccessMode: &cosi.AccessMode{Mode: objectMetadata},
		BucketMetadataAccessMode: &cosi.AccessMode{Mode: bucketMetadata},
	}
}

func driverGrantRequest(account string, buckets ...*cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket) *cosi.DriverGrantBucketAccessRequest {
	return &cosi.DriverGrantBucketAccessRequest{
		AccountId:          account,
		Protocol:           &cosi.ObjectProtocol{Type: cosi.ObjectProtocol_S3},
		AuthenticationType: &cosi.AuthenticationType{Type: cosi.AuthenticationType_KEY},
		Buckets:            buckets,
	}
}

func grantDriverAccess(t *testing.T, srv *driver.ProvisionerServer, req *cosi.DriverGrantBucketAccessRequest) *cosi.DriverGrantBucketAccessResponse {
	t.Helper()

	resp, err := srv.DriverGrantBucketAccess(t.Context(), req)
	require.NoError(t, err)
	creds := resp.GetCredentials().GetS3()
	require.Equal(t, req.GetAccountId(), creds.GetAccessKeyId())
	require.NotEmpty(t, creds.GetAccessSecretKey())
	return resp
}

func s3ForGrant(gw *testutil.VersityGWInstance, resp *cosi.DriverGrantBucketAccessResponse) *s3.Client {
	creds := resp.GetCredentials().GetS3()
	return gw.S3ClientForCredentials(creds.GetAccessKeyId(), creds.GetAccessSecretKey())
}

func putDriverTestObject(t *testing.T, client *s3.Client, bucket, key, data string) error {
	t.Helper()

	_, err := client.PutObject(t.Context(), &s3.PutObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
		Body:   strings.NewReader(data),
	})
	return err
}

func getDriverTestObject(t *testing.T, client *s3.Client, bucket, key string) (string, error) {
	t.Helper()

	out, err := client.GetObject(t.Context(), &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		return "", err
	}
	defer out.Body.Close()
	body, err := io.ReadAll(out.Body)
	return string(body), err
}

func requireDriverTestObject(t *testing.T, client *s3.Client, bucket, key, data string) {
	t.Helper()

	got, err := getDriverTestObject(t, client, bucket, key)
	require.NoError(t, err)
	require.Equal(t, data, got)
}

func testTagging(value string) *types.Tagging {
	return &types.Tagging{TagSet: []types.Tag{{Key: aws.String("test"), Value: aws.String(value)}}}
}

func putDriverObjectTag(t *testing.T, client *s3.Client, bucket, key, value string) error {
	t.Helper()

	_, err := client.PutObjectTagging(t.Context(), &s3.PutObjectTaggingInput{
		Bucket:  aws.String(bucket),
		Key:     aws.String(key),
		Tagging: testTagging(value),
	})
	return err
}

func putDriverBucketTag(t *testing.T, client *s3.Client, bucket, value string) error {
	t.Helper()

	_, err := client.PutBucketTagging(t.Context(), &s3.PutBucketTaggingInput{Bucket: aws.String(bucket), Tagging: testTagging(value)})
	return err
}

func requireS3Permission(t *testing.T, err error, allowed bool) {
	t.Helper()

	if allowed {
		require.NoError(t, err)
		return
	}
	requireDriverS3Code(t, err, "AccessDenied")
}

func requireDriverS3Code(t *testing.T, err error, code string) {
	t.Helper()

	var s3Err smithy.APIError
	require.ErrorAs(t, err, &s3Err)
	require.Equal(t, code, s3Err.ErrorCode())
}

func requireDriverCode(t *testing.T, err error, code codes.Code) {
	t.Helper()

	require.Error(t, err)
	require.Equal(t, code, status.Code(err), "%v", err)
}
