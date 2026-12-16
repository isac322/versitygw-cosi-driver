package driver

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

func TestBucketParameters(t *testing.T) {
	t.Parallel()

	maxKey, maxValue := strings.Repeat("k", 128), strings.Repeat("x", 256)
	config, err := parseBucketOptions(nil, map[string]string{
		"versioning":    "Enabled",
		"tag.tag.name":  "",
		"tag." + maxKey: maxValue,
	})
	require.NoError(t, err)
	require.True(t, config.Versioning)
	require.Len(t, config.Tags, 2)
	require.Equal(t, maxKey, *config.Tags[0].Key)
	require.Equal(t, maxValue, *config.Tags[0].Value)
	require.Equal(t, "tag.name", *config.Tags[1].Key)
	require.NotNil(t, config.Tags[1].Value)
	require.Empty(t, *config.Tags[1].Value)

	for _, tt := range []struct{ key, value string }{
		{"unknown", "ignored"},
		{"versioning", ""},
		{"versioning", "Suspended"},
		{"versioning", "Disabled"},
		{"tag.", "value"},
		{"tag." + maxKey + "k", ""},
		{"tag.name", maxValue + "x"},
		{"tag.AwS:owner", ""},
		{"tag.COSI:owner", ""},
		{"tag.key!", ""},
		{"tag.name", "*"},
		{"tag." + strings.Repeat("🦊", 65), ""},
		{"tag.name", strings.Repeat("🦊", 129)},
		{"tag.café", ""},
		{"tag.name", "é"},
	} {
		_, err := parseBucketOptions(nil, map[string]string{tt.key: tt.value})
		require.Equal(t, codes.InvalidArgument, status.Code(err), "invalid parameter %q", tt.key)
	}

	tags := make(map[string]string, 51)
	for i := range 50 {
		tags[fmt.Sprintf("tag.%02d", i)] = ""
	}
	_, err = parseBucketOptions(nil, tags)
	require.NoError(t, err)
	tags["tag.extra"] = ""
	_, err = parseBucketOptions(nil, tags)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestCORSParameters(t *testing.T) {
	t.Parallel()

	const rule = `{"allowedOrigins":["*"],"allowedMethods":["GET"]}`
	const second = `{"allowedOrigins":["https://example.com"],"allowedMethods":["PUT","HEAD"],"allowedHeaders":["x-demo"],"exposeHeaders":["ETag"],"id":"write","maxAgeSeconds":0}`
	rules, err := parseCORSRules("[" + rule + "," + second + "]")
	require.NoError(t, err)
	require.Len(t, rules, 2)
	require.Equal(t, []string{"*"}, rules[0].AllowedOrigins)
	require.Equal(t, []string{"PUT", "HEAD"}, rules[1].AllowedMethods)
	require.Equal(t, []string{"x-demo"}, rules[1].AllowedHeaders)
	require.Equal(t, []string{"ETag"}, rules[1].ExposeHeaders)
	require.Equal(t, "write", *rules[1].ID)
	require.Zero(t, *rules[1].MaxAgeSeconds)

	maxRules := "[" + strings.Repeat(rule+",", 99) + rule + "]"
	_, err = parseCORSRules(maxRules)
	require.NoError(t, err)
	_, err = parseBucketOptions(nil, map[string]string{"corsRules": maxRules})
	require.ErrorContains(t, err, "4096 bytes")
	for _, value := range []string{
		"", "null", "{}", "[]", "[null]", "[{}]", "[" + rule + "] []", "[" + strings.Repeat(rule+",", 100) + rule + "]",
		`[{"allowedOrigins":["*"],"allowedMethods":["PATCH"]}]`,
		`[{"allowedOrigins":["*"],"allowedMethods":["GET"],"maxAgeSeconds":-1}]`,
		`[{"allowedOrigins":["*"],"allowedMethods":["GET"],"maxAgeSeconds":2147483648}]`,
		`[{"allowedOrigins":["*"],"allowedMethods":["GET"],"unknown":true}]`,
		`[{"allowedOrigins":["*"],"allowedMethods":["GET"],"allowedHeaders":[]}]`,
		`[{"allowedOrigins":[],"allowedMethods":["GET"]}]`,
		`[{"allowedOrigins":[null],"allowedMethods":["GET"]}]`,
		`[{"allowedOrigins":["*"],"allowedMethods":[]}]`,
	} {
		_, err := parseCORSRules(value)
		require.Equal(t, codes.InvalidArgument, status.Code(err), "invalid CORS rules: %.100s", value)
	}
}

func TestAccessParameters(t *testing.T) {
	t.Parallel()

	prefix, err := parseAccessOptions(nil)
	require.NoError(t, err)
	require.Empty(t, prefix)

	for _, want := range []string{"team-a/", "Team A/year.1/", "café/"} {
		prefix, err := parseAccessOptions(map[string]string{"objectPrefix": want})
		require.NoError(t, err)
		require.Equal(t, want, prefix)
	}
	for _, invalid := range []string{"", "/", "/a/", "a", "a//b/", "./", "a/../b/", "a/./", "*/", "?/", "$/", `a\b/`, "a%2fb/"} {
		_, err := parseAccessOptions(map[string]string{"objectPrefix": invalid})
		require.Equal(t, codes.InvalidArgument, status.Code(err), "invalid prefix %q", invalid)
	}
	_, err = parseAccessOptions(map[string]string{"objectPrefix": "team-a/", "unknown": "value"})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestCreateBucketRequiresConfigurationReadBack(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		parameter, value, query, response string
		httpStatus                        int
	}{
		{"versioning", "Enabled", "versioning", `<VersioningConfiguration/>`, http.StatusOK},
		{"tag.empty", "", "tagging", `<Tagging><TagSet/></Tagging>`, http.StatusOK},
		{"tag.key", "value", "tagging", `<Error><Code>AccessDenied</Code></Error>`, http.StatusForbidden},
		{"corsRules", `[{"allowedOrigins":["*"],"allowedMethods":["GET"]}]`, "cors", `<Error><Code>NoSuchCORSConfiguration</Code></Error>`, http.StatusNotFound},
	} {
		t.Run(tt.parameter, func(t *testing.T) {
			t.Parallel()

			var wrote atomic.Bool
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPut:
					if r.URL.Query().Has(tt.query) {
						wrote.Store(true)
					}
					w.WriteHeader(http.StatusOK)
				case r.Method == http.MethodGet && r.URL.Query().Has(tt.query) && wrote.Load():
					w.WriteHeader(tt.httpStatus)
					_, _ = io.WriteString(w, tt.response)
				case r.Method == http.MethodGet && tt.query == "tagging" && r.URL.Query().Has("tagging"):
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `<Error><Code>NoSuchTagSet</Code></Error>`)
				default:
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(backend.Close)
			client := versitygw.NewClient(backend.URL, backend.URL, "test-admin", "test-admin-secret")
			server := NewProvisionerServer(client, backend.URL, "us-east-1")
			_, err := server.DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{
				BucketId:   "test-bucket",
				Parameters: map[string]string{tt.parameter: tt.value},
			})
			require.Equal(t, codes.FailedPrecondition, status.Code(err))
			require.True(t, wrote.Load())
		})
	}
}

func TestCreateBucketDoesNotRewriteMatchingOrOverLimitTags(t *testing.T) {
	t.Parallel()

	var tagSet strings.Builder
	tagSet.WriteString("<Tagging><TagSet>")
	for i := range 50 {
		_, _ = fmt.Fprintf(&tagSet, "<Tag><Key>operator.%d</Key><Value>keep</Value></Tag>", i)
	}
	tagSet.WriteString("</TagSet></Tagging>")
	existing := tagSet.String()

	for _, tt := range []struct {
		name, key string
		code      codes.Code
	}{
		{"matching tag", "tag.operator.0", codes.OK},
		{"new tag exceeds limit", "tag.extra", codes.FailedPrecondition},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var writes atomic.Int32
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Query().Has("tagging"):
					_, _ = io.WriteString(w, existing)
				case r.Method == http.MethodPut && r.URL.Query().Has("tagging"):
					writes.Add(1)
					w.WriteHeader(http.StatusBadRequest)
				case r.Method == http.MethodPut:
					w.WriteHeader(http.StatusOK)
				default:
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(backend.Close)
			client := versitygw.NewClient(backend.URL, backend.URL, "test-admin", "test-admin-secret")
			server := NewProvisionerServer(client, backend.URL, "us-east-1")
			_, err := server.DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{
				BucketId:   "test-bucket",
				Parameters: map[string]string{tt.key: "keep"},
			})
			require.Equal(t, tt.code, status.Code(err))
			require.Zero(t, writes.Load())
		})
	}
}

func TestImportBucketConfigurationMismatchDoesNotWrite(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		parameter string
		value     string
		query     string
		response  string
	}{
		{"versioning", "Enabled", "versioning", `<VersioningConfiguration><Status>Suspended</Status></VersioningConfiguration>`},
		{"tag.empty", "", "tagging", `<Tagging><TagSet><Tag><Key>other</Key><Value></Value></Tag></TagSet></Tagging>`},
		{"tag.owned", "yes", "tagging", `<Tagging><TagSet><Tag><Key>owned</Key><Value>no</Value></Tag></TagSet></Tagging>`},
		{"corsRules", `[{"allowedOrigins":["*"],"allowedMethods":["GET"]}]`, "cors", `<CORSConfiguration><CORSRule><AllowedOrigin>*</AllowedOrigin><AllowedMethod>PUT</AllowedMethod></CORSRule></CORSConfiguration>`},
	} {
		t.Run(tt.parameter, func(t *testing.T) {
			t.Parallel()

			var writes atomic.Int32
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodHead:
					w.WriteHeader(http.StatusOK)
				case r.Method == http.MethodGet && r.URL.Query().Has(tt.query):
					_, _ = io.WriteString(w, tt.response)
				default:
					writes.Add(1)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(backend.Close)
			client := versitygw.NewClient(backend.URL, backend.URL, "test-admin", "test-admin-secret")
			server := NewProvisionerServer(client, backend.URL, "us-east-1")
			_, err := server.DriverGetBucket(t.Context(), &cosi.DriverGetBucketRequest{
				BucketId:   "test-bucket",
				Parameters: map[string]string{tt.parameter: tt.value},
			})
			require.Equal(t, codes.AlreadyExists, status.Code(err))
			require.Zero(t, writes.Load())
		})
	}
}

func TestPolicyForPrefixScopedModes(t *testing.T) {
	t.Parallel()

	bucket := &cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket{
		BucketId:                 "test-bucket",
		ObjectDataAccessMode:     &cosi.AccessMode{Mode: cosi.AccessMode_READ_WRITE},
		BucketMetadataAccessMode: &cosi.AccessMode{Mode: cosi.AccessMode_READ_ONLY},
	}
	policy := policyForModes(bucket, "team-a/")
	require.True(t, policy.ListObjects)
	require.NotContains(t, policy.Actions, "s3:ListBucket")
	require.NotContains(t, policy.Actions, "s3:ListBucketVersions")
	require.NotContains(t, policy.Actions, "s3:ListBucketMultipartUploads")
	require.Subset(t, policy.Actions, []string{"s3:PutObject", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts", "s3:GetBucketTagging"})
	require.Equal(t, []string{"arn:aws:s3:::test-bucket", "arn:aws:s3:::test-bucket/team-a/*"}, policy.Resources)
}
