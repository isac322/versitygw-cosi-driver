package driver_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/klog/v2"
	"k8s.io/klog/v2/ktesting"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/internal/driver"
	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

type backendProbe struct {
	endpoint string
	requests atomic.Int64
	writes   atomic.Int64
}

func newBackendProbe(t *testing.T, handle http.HandlerFunc) *backendProbe {
	t.Helper()

	probe := new(backendProbe)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probe.requests.Add(1)
		if r.Method != http.MethodHead && r.Method != http.MethodGet && r.URL.Path != "/list-users" {
			probe.writes.Add(1)
		}
		if handle != nil {
			handle(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(backend.Close)
	probe.endpoint = backend.URL
	return probe
}

func componentServer(endpoint string) *driver.ProvisionerServer {
	client := versitygw.NewClient(endpoint, endpoint, "test-admin", "test-admin-secret")
	return driver.NewProvisionerServer(client, "https://s3.example.com", "eu-west-1")
}

func TestGenerateIDsWithoutBackendRequests(t *testing.T) {
	t.Parallel()

	backend := newBackendProbe(t, nil)
	name := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61)
	const (
		uid        = "12345678-1234-4321-8765-123456789abc"
		digest     = "l7hqmxnvtqjx5otncp53l5dcpptwwdte5pj2hteikn2nnmym5l5q"
		bucketHash = "bch" + digest
		accessHash = "bah" + digest
	)
	preview := componentGrantRequest("preview-bucket")
	for range 2 {
		server := componentServer(backend.endpoint)
		bucket, err := server.DriverGenerateBucketId(t.Context(), &cosi.DriverGenerateBucketIdRequest{
			Name:      "bc-" + uid,
			Protocols: []*cosi.ObjectProtocol{preview.GetProtocol()},
		})
		require.NoError(t, err)
		require.Equal(t, "bc-"+uid, bucket.GetBucketId())
		access, err := server.DriverGenerateBucketAccessId(t.Context(), &cosi.DriverGenerateBucketAccessIdRequest{
			AccountName:        "ba-" + uid,
			Protocol:           preview.GetProtocol(),
			AuthenticationType: preview.GetAuthenticationType(),
			Buckets:            preview.GetBuckets(),
		})
		require.NoError(t, err)
		require.Equal(t, "ba-"+uid, access.GetAccountId())

		bucket, err = server.DriverGenerateBucketId(t.Context(), &cosi.DriverGenerateBucketIdRequest{Name: name})
		require.NoError(t, err)
		require.Equal(t, bucketHash, bucket.GetBucketId())
		access, err = server.DriverGenerateBucketAccessId(t.Context(), &cosi.DriverGenerateBucketAccessIdRequest{AccountName: name})
		require.NoError(t, err)
		require.Equal(t, accessHash, access.GetAccountId())

		bucket, err = server.DriverGenerateBucketId(t.Context(), &cosi.DriverGenerateBucketIdRequest{Name: bucketHash})
		require.NoError(t, err)
		require.NotEqual(t, bucketHash, bucket.GetBucketId())
		access, err = server.DriverGenerateBucketAccessId(t.Context(), &cosi.DriverGenerateBucketAccessIdRequest{AccountName: accessHash})
		require.NoError(t, err)
		require.NotEqual(t, accessHash, access.GetAccountId())
	}
	require.Zero(t, backend.requests.Load())
}

type requestCheck struct {
	name   string
	invoke func(*driver.ProvisionerServer, context.Context) error
}

func checkRequest[Req, Resp any](name string, call func(*driver.ProvisionerServer, context.Context, *Req) (*Resp, error), req *Req) requestCheck {
	return requestCheck{name: name, invoke: func(server *driver.ProvisionerServer, ctx context.Context) error {
		_, err := call(server, ctx, req)
		return err
	}}
}

func TestV1Alpha2RequestValidation(t *testing.T) {
	t.Parallel()

	backend := newBackendProbe(t, nil)
	server := componentServer(backend.endpoint)
	t.Cleanup(func() {
		require.Zero(t, backend.writes.Load(), "invalid requests must not write to VersityGW")
		require.Zero(t, backend.requests.Load(), "validation must finish before calling VersityGW")
	})

	generateBucket := (*driver.ProvisionerServer).DriverGenerateBucketId
	generateAccess := (*driver.ProvisionerServer).DriverGenerateBucketAccessId
	create := (*driver.ProvisionerServer).DriverCreateBucket
	get := (*driver.ProvisionerServer).DriverGetBucket
	remove := (*driver.ProvisionerServer).DriverDeleteBucket
	grant := (*driver.ProvisionerServer).DriverGrantBucketAccess
	revoke := (*driver.ProvisionerServer).DriverRevokeBucketAccess
	const bucket = "example-bucket"
	params := map[string]string{"unsupported": "value"}
	s3Protocol := &cosi.ObjectProtocol{Type: cosi.ObjectProtocol_S3}
	azure := &cosi.ObjectProtocol{Type: cosi.ObjectProtocol_AZURE}
	unknownProtocol := &cosi.ObjectProtocol{Type: cosi.ObjectProtocol_UNKNOWN}
	serviceAccount := &cosi.AuthenticationType{Type: cosi.AuthenticationType_SERVICE_ACCOUNT}
	unknownAuth := &cosi.AuthenticationType{Type: cosi.AuthenticationType_UNKNOWN}

	tests := make([]requestCheck, 0, 62)
	tests = append(tests,
		checkRequest("generate bucket with no name", generateBucket, &cosi.DriverGenerateBucketIdRequest{}),
		checkRequest("generate bucket with parameters", generateBucket, &cosi.DriverGenerateBucketIdRequest{Name: bucket, Parameters: params}),
		checkRequest("generate bucket with non-S3 protocol", generateBucket, &cosi.DriverGenerateBucketIdRequest{Name: bucket, Protocols: []*cosi.ObjectProtocol{s3Protocol, azure}}),
		checkRequest("generate bucket with unknown protocol", generateBucket, &cosi.DriverGenerateBucketIdRequest{Name: bucket, Protocols: []*cosi.ObjectProtocol{unknownProtocol}}),
		checkRequest("generate access with no account name", generateAccess, &cosi.DriverGenerateBucketAccessIdRequest{}),
		checkRequest("generate access with non-S3 protocol", generateAccess, &cosi.DriverGenerateBucketAccessIdRequest{AccountName: "request", Protocol: azure}),
		checkRequest("generate access with unknown protocol", generateAccess, &cosi.DriverGenerateBucketAccessIdRequest{AccountName: "request", Protocol: unknownProtocol}),
		checkRequest("generate access with service account", generateAccess, &cosi.DriverGenerateBucketAccessIdRequest{AccountName: "request", AuthenticationType: serviceAccount}),
		checkRequest("generate access with unknown authentication", generateAccess, &cosi.DriverGenerateBucketAccessIdRequest{AccountName: "request", AuthenticationType: unknownAuth}),
		checkRequest("generate access with parameters", generateAccess, &cosi.DriverGenerateBucketAccessIdRequest{AccountName: "request", Parameters: params}),
		checkRequest("generate access with invalid bucket preview", generateAccess, &cosi.DriverGenerateBucketAccessIdRequest{AccountName: "request", Buckets: []*cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket{{BucketId: bucket}}}),
		checkRequest("create with parameters", create, &cosi.DriverCreateBucketRequest{BucketId: bucket, Parameters: params}),
		checkRequest("create with non-S3 protocol", create, &cosi.DriverCreateBucketRequest{BucketId: bucket, Protocols: []*cosi.ObjectProtocol{azure}}),
		checkRequest("create with missing protocol entry", create, &cosi.DriverCreateBucketRequest{BucketId: bucket, Protocols: []*cosi.ObjectProtocol{nil}}),
		checkRequest("get with parameters", get, &cosi.DriverGetBucketRequest{BucketId: bucket, Parameters: params}),
		checkRequest("get with non-S3 protocol", get, &cosi.DriverGetBucketRequest{BucketId: bucket, Protocols: []*cosi.ObjectProtocol{azure}}),
		checkRequest("revoke with no account ID", revoke, &cosi.DriverRevokeBucketAccessRequest{}),
		checkRequest("revoke with an ID outside its namespace", revoke, &cosi.DriverRevokeBucketAccessRequest{AccountId: "backup-user"}),
		checkRequest("revoke with an empty bucket ID", revoke, &cosi.DriverRevokeBucketAccessRequest{
			AccountId: "ba-revoke", Buckets: []*cosi.DriverRevokeBucketAccessRequest_AccessedBucket{{}},
		}),
	)
	for _, tc := range []struct {
		name string
		id   string
	}{
		{"empty", ""},
		{"too short", "ab"},
		{"too long", strings.Repeat("x", 64)},
		{"uppercase", "Static.example"},
		{"leading dot", ".example"},
		{"trailing hyphen", "example-"},
		{"IP-shaped", "192.001.0.1"},
		{"slash", "static/example"},
	} {
		tests = append(tests,
			checkRequest("create with "+tc.name+" bucket ID", create, &cosi.DriverCreateBucketRequest{BucketId: tc.id}),
			checkRequest("get with "+tc.name+" bucket ID", get, &cosi.DriverGetBucketRequest{BucketId: tc.id}),
			checkRequest("delete with "+tc.name+" bucket ID", remove, &cosi.DriverDeleteBucketRequest{BucketId: tc.id}),
		)
	}

	for _, tc := range []struct {
		name   string
		change func(*cosi.DriverGrantBucketAccessRequest)
	}{
		{"no account ID", func(req *cosi.DriverGrantBucketAccessRequest) { req.AccountId = "" }},
		{"an ID outside its namespace", func(req *cosi.DriverGrantBucketAccessRequest) { req.AccountId = "backup-user" }},
		{"a malformed account ID", func(req *cosi.DriverGrantBucketAccessRequest) { req.AccountId = "ba-test & other" }},
		{"no protocol", func(req *cosi.DriverGrantBucketAccessRequest) { req.Protocol = nil }},
		{"unknown protocol", func(req *cosi.DriverGrantBucketAccessRequest) { req.Protocol = unknownProtocol }},
		{"non-S3 protocol", func(req *cosi.DriverGrantBucketAccessRequest) { req.Protocol = azure }},
		{"no authentication", func(req *cosi.DriverGrantBucketAccessRequest) { req.AuthenticationType = nil }},
		{"unknown authentication", func(req *cosi.DriverGrantBucketAccessRequest) { req.AuthenticationType = unknownAuth }},
		{"service account", func(req *cosi.DriverGrantBucketAccessRequest) { req.AuthenticationType = serviceAccount }},
		{"parameters", func(req *cosi.DriverGrantBucketAccessRequest) { req.Parameters = params }},
		{"no buckets", func(req *cosi.DriverGrantBucketAccessRequest) { req.Buckets = nil }},
		{"nil bucket entry", func(req *cosi.DriverGrantBucketAccessRequest) { req.Buckets[1] = nil }},
		{"invalid second bucket name", func(req *cosi.DriverGrantBucketAccessRequest) { req.Buckets[1].BucketId = "-invalid" }},
		{"duplicate bucket", func(req *cosi.DriverGrantBucketAccessRequest) { req.Buckets[1].BucketId = req.Buckets[0].BucketId }},
		{"no data mode for second bucket", func(req *cosi.DriverGrantBucketAccessRequest) { req.Buckets[1].ObjectDataAccessMode = nil }},
		{"no object metadata mode for second bucket", func(req *cosi.DriverGrantBucketAccessRequest) { req.Buckets[1].ObjectMetadataAccessMode = nil }},
		{"no bucket metadata mode for second bucket", func(req *cosi.DriverGrantBucketAccessRequest) { req.Buckets[1].BucketMetadataAccessMode = nil }},
		{"unknown data mode for second bucket", func(req *cosi.DriverGrantBucketAccessRequest) {
			req.Buckets[1].ObjectDataAccessMode.Mode = cosi.AccessMode_UNKNOWN
		}},
		{"unsupported metadata mode for second bucket", func(req *cosi.DriverGrantBucketAccessRequest) { req.Buckets[1].ObjectMetadataAccessMode.Mode = 99 }},
	} {
		req := componentGrantRequest(bucket, "second-bucket")
		tc.change(req)
		tests = append(tests, checkRequest("grant with "+tc.name, grant, req))
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := test.invoke(server, t.Context())
			require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
		})
	}
}

func TestBucketInfoUsesConfiguredRegion(t *testing.T) {
	t.Parallel()

	backend := newBackendProbe(t, nil)
	server := componentServer(backend.endpoint)
	const id = "my.bucket"
	created, err := server.DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{BucketId: id})
	require.NoError(t, err)
	fetched, err := server.DriverGetBucket(t.Context(), &cosi.DriverGetBucketRequest{BucketId: id})
	require.NoError(t, err)
	for _, info := range []*cosi.BucketInfo{created.GetBucketInfo(), fetched.GetBucketInfo()} {
		s3 := info.GetS3()
		require.Equal(t, "eu-west-1", s3.GetRegion())
		require.Equal(t, "https://s3.example.com", s3.GetEndpoint())
		require.Equal(t, id, s3.GetBucketName())
		require.Equal(t, cosi.S3AddressingStyle_PATH, s3.GetAddressingStyle().GetStyle())
	}
}

func TestGrantDoesNotLogSecret(t *testing.T) {
	t.Parallel()

	backend := newBackendProbe(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead, r.Method == http.MethodPut && r.URL.Query().Has("policy"):
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Query().Has("policy"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `<Error><Code>NoSuchBucketPolicy</Code><Message>No policy exists</Message></Error>`)
		case r.Method == http.MethodPatch && r.URL.Path == "/create-user":
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotImplemented)
		}
	})
	server := componentServer(backend.endpoint)
	logs := new(ktesting.BufferTL)
	logger := ktesting.NewLogger(logs, ktesting.NewConfig(ktesting.Verbosity(10)))
	ctx := klog.NewContext(t.Context(), logger)
	resp, err := server.DriverGrantBucketAccess(ctx, componentGrantRequest("log-test"))
	require.NoError(t, err)

	secret := resp.GetCredentials().GetS3().GetAccessSecretKey()
	validSecret := regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(secret)
	require.True(t, validSecret, "expected a 40-digit hex secret")
	output := logs.String()
	require.Contains(t, output, "DriverGrantBucketAccess", "grant log was not captured")
	require.NotContains(t, output, secret, "grant logs must not contain the secret")
}

func componentGrantRequest(ids ...string) *cosi.DriverGrantBucketAccessRequest {
	buckets := make([]*cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket, 0, len(ids))
	for _, id := range ids {
		buckets = append(buckets, &cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket{
			BucketId:                 id,
			ObjectDataAccessMode:     &cosi.AccessMode{Mode: cosi.AccessMode_READ_ONLY},
			ObjectMetadataAccessMode: &cosi.AccessMode{Mode: cosi.AccessMode_ANY},
			BucketMetadataAccessMode: &cosi.AccessMode{Mode: cosi.AccessMode_ANY},
		})
	}
	return &cosi.DriverGrantBucketAccessRequest{
		AccountId:          "ba-test-account",
		Protocol:           &cosi.ObjectProtocol{Type: cosi.ObjectProtocol_S3},
		AuthenticationType: &cosi.AuthenticationType{Type: cosi.AuthenticationType_KEY},
		Buckets:            buckets,
	}
}
