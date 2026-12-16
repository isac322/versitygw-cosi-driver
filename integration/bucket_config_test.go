package integration

import (
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/integration/testutil"
	"github.com/isac322/versitygw-cosi-driver/internal/driver"
)

func TestBucketConfigurationVersionedOverwrite(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t, "--versioning-dir", t.TempDir())
	srv := driver.NewProvisionerServer(alpha1GatewayClient(gw), gw.Endpoint, "us-east-1")
	ctx := t.Context()
	out, err := srv.DriverCreateBucket(ctx, &cosi.DriverCreateBucketRequest{
		Name: "qa-versioned-overwrite", Parameters: map[string]string{"versioning": "Enabled"},
	})
	require.NoError(t, err)
	bucket := aws.String(out.GetBucketId())
	admin := alpha1AdminS3(t, gw)
	first, err := admin.PutObject(ctx, &s3.PutObjectInput{Bucket: bucket, Key: aws.String("key"), Body: strings.NewReader("first")})
	require.NoError(t, err)
	second, err := admin.PutObject(ctx, &s3.PutObjectInput{Bucket: bucket, Key: aws.String("key"), Body: strings.NewReader("second")})
	require.NoError(t, err)
	require.NotEmpty(t, aws.ToString(first.VersionId))
	require.NotEmpty(t, aws.ToString(second.VersionId))
	require.NotEqual(t, aws.ToString(first.VersionId), aws.ToString(second.VersionId))
	versions, err := admin.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: bucket})
	require.NoError(t, err)
	require.Len(t, versions.Versions, 2)
}

func TestBucketConfigurationVersioningUnavailable(t *testing.T) {
	t.Parallel()

	srv, _ := newTestServer(t)
	_, err := srv.DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{
		Name: "qa-versioning-unavailable", Parameters: map[string]string{"versioning": "Enabled"},
	})
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
}

func TestBucketTagReplayPreservesOperatorTags(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	ctx := t.Context()
	request := &cosi.DriverCreateBucketRequest{
		Name:       "qa-tag-replay",
		Parameters: map[string]string{"tag.team": "platform", "tag.billing": ""},
	}
	created, err := srv.DriverCreateBucket(ctx, request)
	require.NoError(t, err)
	bucket := aws.String(created.GetBucketId())
	admin := alpha1AdminS3(t, gw)
	_, err = admin.PutBucketTagging(ctx, &s3.PutBucketTaggingInput{
		Bucket: bucket,
		Tagging: &s3types.Tagging{TagSet: []s3types.Tag{
			{Key: aws.String("operator"), Value: aws.String("kept")},
			{Key: aws.String("team"), Value: aws.String("stale")},
		}},
	})
	require.NoError(t, err)

	_, err = srv.DriverCreateBucket(ctx, request)
	require.NoError(t, err)
	tags, err := admin.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{Bucket: bucket})
	require.NoError(t, err)
	tagValues := make(map[string]string, len(tags.TagSet))
	for _, tag := range tags.TagSet {
		require.NotNil(t, tag.Value)
		tagValues[aws.ToString(tag.Key)] = *tag.Value
	}
	require.Equal(t, map[string]string{"operator": "kept", "team": "platform", "billing": ""}, tagValues)
}

func TestBucketConfigurationTagsAndCORS(t *testing.T) {
	t.Parallel()

	srv, gw := newTestServer(t)
	ctx := t.Context()
	out, err := srv.DriverCreateBucket(ctx, &cosi.DriverCreateBucketRequest{
		Name: "qa-tags-and-cors",
		Parameters: map[string]string{
			"tag.team.name": "platform",
			"tag.billing":   "",
			"corsRules": `[
				{"id":"specific","allowedOrigins":["https://one.test"],"allowedMethods":["GET","HEAD"],"maxAgeSeconds":0},
				{"id":"general","allowedOrigins":["*"],"allowedMethods":["PUT"],"allowedHeaders":["*"],"exposeHeaders":["ETag"],"maxAgeSeconds":600}
			]`,
		},
	})
	require.NoError(t, err)
	bucket := aws.String(out.GetBucketId())
	admin := alpha1AdminS3(t, gw)
	tags, err := admin.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{Bucket: bucket})
	require.NoError(t, err)
	tagValues := make(map[string]string, len(tags.TagSet))
	for _, tag := range tags.TagSet {
		require.NotNil(t, tag.Value)
		tagValues[aws.ToString(tag.Key)] = *tag.Value
	}
	require.Equal(t, map[string]string{"team.name": "platform", "billing": ""}, tagValues)

	cors, err := admin.GetBucketCors(ctx, &s3.GetBucketCorsInput{Bucket: bucket})
	require.NoError(t, err)
	require.Len(t, cors.CORSRules, 2)
	first, second := &cors.CORSRules[0], &cors.CORSRules[1]
	require.Equal(t, "specific", aws.ToString(first.ID))
	require.Equal(t, []string{"https://one.test"}, first.AllowedOrigins)
	require.Equal(t, []string{"GET", "HEAD"}, first.AllowedMethods)
	require.NotNil(t, first.MaxAgeSeconds)
	require.Zero(t, *first.MaxAgeSeconds)
	require.Equal(t, "general", aws.ToString(second.ID))
	require.Equal(t, []string{"*"}, second.AllowedOrigins)
	require.Equal(t, []string{"PUT"}, second.AllowedMethods)
	require.Equal(t, []string{"*"}, second.AllowedHeaders)
	require.Equal(t, []string{"ETag"}, second.ExposeHeaders)
	require.Equal(t, int32(600), aws.ToInt32(second.MaxAgeSeconds))
}
