package integration

import (
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/integration/testutil"
)

func TestBucketConfigurationVersioning(t *testing.T) {
	t.Parallel()

	gw := testutil.StartVersityGW(t, "--versioning-dir", t.TempDir())
	server := serverForGateway(gw)
	root := gw.S3Client()
	create := &cosi.DriverCreateBucketRequest{
		BucketId:   "versioned-bucket",
		Parameters: map[string]string{"versioning": "Enabled"},
	}
	_, err := server.DriverCreateBucket(t.Context(), create)
	require.NoError(t, err)

	input := &s3.PutObjectInput{Bucket: aws.String(create.GetBucketId()), Key: aws.String("object")}
	input.Body = strings.NewReader("first")
	first, err := root.PutObject(t.Context(), input)
	require.NoError(t, err)
	require.NotEmpty(t, aws.ToString(first.VersionId))
	input.Body = strings.NewReader("second")
	second, err := root.PutObject(t.Context(), input)
	require.NoError(t, err)
	require.NotEmpty(t, aws.ToString(second.VersionId))
	require.NotEqual(t, aws.ToString(first.VersionId), aws.ToString(second.VersionId))

	versions, err := root.ListObjectVersions(t.Context(), &s3.ListObjectVersionsInput{Bucket: input.Bucket})
	require.NoError(t, err)
	require.Len(t, versions.Versions, 2)
	_, err = server.DriverGetBucket(t.Context(), &cosi.DriverGetBucketRequest{
		BucketId: create.GetBucketId(), Parameters: create.GetParameters(),
	})
	require.NoError(t, err)
}

func TestBucketConfigurationVersioningUnavailable(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)
	create := &cosi.DriverCreateBucketRequest{
		BucketId:   "unversioned-bucket",
		Parameters: map[string]string{"versioning": "Enabled"},
	}
	_, err := server.DriverCreateBucket(t.Context(), create)
	requireDriverCode(t, err, codes.FailedPrecondition)
	_, err = server.DriverGetBucket(t.Context(), &cosi.DriverGetBucketRequest{
		BucketId: create.GetBucketId(), Parameters: create.GetParameters(),
	})
	requireDriverCode(t, err, codes.AlreadyExists)
}

func TestBucketConfigurationTagsAndCORS(t *testing.T) {
	t.Parallel()

	server, gw := newTestServer(t)
	root := gw.S3Client()
	const readRule = `{"id":"read","allowedOrigins":["https://read.example.com"],"allowedMethods":["GET","HEAD"],"exposeHeaders":["ETag"],"maxAgeSeconds":0}`
	const writeRule = `{"id":"write","allowedOrigins":["https://write.example.com"],"allowedMethods":["PUT"],"allowedHeaders":["Content-Type"],"maxAgeSeconds":120}`
	create := &cosi.DriverCreateBucketRequest{
		BucketId: "configured-bucket",
		Parameters: map[string]string{
			"tag.team.name": "analytics",
			"tag.empty":     "",
			"corsRules":     "[" + readRule + "," + writeRule + "]",
		},
	}
	_, err := server.DriverCreateBucket(t.Context(), create)
	require.NoError(t, err)

	bucket := aws.String(create.GetBucketId())
	tags, err := root.GetBucketTagging(t.Context(), &s3.GetBucketTaggingInput{Bucket: bucket})
	require.NoError(t, err)
	require.ElementsMatch(t, []types.Tag{
		{Key: aws.String("team.name"), Value: aws.String("analytics")},
		{Key: aws.String("empty"), Value: aws.String("")},
	}, tags.TagSet)

	cors, err := root.GetBucketCors(t.Context(), &s3.GetBucketCorsInput{Bucket: bucket})
	require.NoError(t, err)
	require.Len(t, cors.CORSRules, 2)
	require.Equal(t, "read", aws.ToString(cors.CORSRules[0].ID))
	require.Equal(t, []string{"GET", "HEAD"}, cors.CORSRules[0].AllowedMethods)
	require.Equal(t, "write", aws.ToString(cors.CORSRules[1].ID))
	require.Equal(t, []string{"Content-Type"}, cors.CORSRules[1].AllowedHeaders)

	// Replay restores requested tags without removing unrelated tags.
	operatorTag := types.Tag{Key: aws.String("operator"), Value: aws.String("keep")}
	_, err = root.PutBucketTagging(t.Context(), &s3.PutBucketTaggingInput{
		Bucket: bucket,
		Tagging: &types.Tagging{TagSet: []types.Tag{
			operatorTag,
			{Key: aws.String("team.name"), Value: aws.String("drifted")},
		}},
	})
	require.NoError(t, err)
	_, err = server.DriverCreateBucket(t.Context(), create)
	require.NoError(t, err)
	_, err = server.DriverCreateBucket(t.Context(), create)
	require.NoError(t, err)

	// Static imports accept extra tags, but not a different CORS rule order.
	_, err = server.DriverGetBucket(t.Context(), &cosi.DriverGetBucketRequest{
		BucketId: create.GetBucketId(), Parameters: create.GetParameters(),
	})
	require.NoError(t, err)
	_, err = server.DriverGetBucket(t.Context(), &cosi.DriverGetBucketRequest{
		BucketId:   create.GetBucketId(),
		Parameters: map[string]string{"corsRules": "[" + writeRule + "," + readRule + "]"},
	})
	requireDriverCode(t, err, codes.AlreadyExists)

	cors, err = root.GetBucketCors(t.Context(), &s3.GetBucketCorsInput{Bucket: bucket})
	require.NoError(t, err)
	require.Equal(t, "read", aws.ToString(cors.CORSRules[0].ID))
	tags, err = root.GetBucketTagging(t.Context(), &s3.GetBucketTaggingInput{Bucket: bucket})
	require.NoError(t, err)
	require.ElementsMatch(t, []types.Tag{
		operatorTag,
		{Key: aws.String("team.name"), Value: aws.String("analytics")},
		{Key: aws.String("empty"), Value: aws.String("")},
	}, tags.TagSet)
}
