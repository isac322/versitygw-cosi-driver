package driver_test

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/versity/versitygw/auth"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/klog/v2"
	"k8s.io/klog/v2/ktesting"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/internal/config"
	"github.com/isac322/versitygw-cosi-driver/internal/driver"
	"github.com/isac322/versitygw-cosi-driver/internal/state"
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
	key := &cosi.AuthenticationType{Type: cosi.AuthenticationType_KEY}
	unknownAuth := &cosi.AuthenticationType{Type: cosi.AuthenticationType_UNKNOWN}

	tests := make([]requestCheck, 0, 66)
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
			AccountId: "ba-revoke", Protocol: s3Protocol, AuthenticationType: key,
			Buckets: []*cosi.DriverRevokeBucketAccessRequest_AccessedBucket{{BucketId: bucket}, {}},
		}),
		checkRequest("revoke with missing protocol", revoke, &cosi.DriverRevokeBucketAccessRequest{
			AccountId: "ba-revoke", AuthenticationType: key,
			Buckets: []*cosi.DriverRevokeBucketAccessRequest_AccessedBucket{{BucketId: bucket}},
		}),
		checkRequest("revoke with non-S3 protocol", revoke, &cosi.DriverRevokeBucketAccessRequest{
			AccountId: "ba-revoke", Protocol: azure, AuthenticationType: key,
			Buckets: []*cosi.DriverRevokeBucketAccessRequest_AccessedBucket{{BucketId: bucket}},
		}),
		checkRequest("revoke with service account", revoke, &cosi.DriverRevokeBucketAccessRequest{
			AccountId: "ba-revoke", Protocol: s3Protocol, AuthenticationType: serviceAccount,
			Buckets: []*cosi.DriverRevokeBucketAccessRequest_AccessedBucket{{BucketId: bucket}},
		}),
		checkRequest("revoke with no buckets", revoke, &cosi.DriverRevokeBucketAccessRequest{
			AccountId: "ba-revoke", Protocol: s3Protocol, AuthenticationType: key,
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

func TestVirtualAddressingUsesSeparateManagementEndpoint(t *testing.T) {
	t.Parallel()

	const advertised, bucket = "https://bucket-api.example.com", "test-bucket"
	var stored atomic.Pointer[string]
	backend := newAccessBackend(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/"+bucket {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		serveStoredPolicy(w, r, &stored)
	}, nil)
	client := versitygw.NewClient(backend.endpoint, backend.endpoint, "admin", "admin-secret")
	server := driver.NewProvisionerServerWithAddressing(client, advertised, "", cosi.S3AddressingStyle_VIRTUAL)

	granted, err := server.DriverGrantBucketAccess(t.Context(), componentGrantRequest(bucket))
	require.NoError(t, err, "policy writes must use the management endpoint with the bucket in the path")
	fetched, err := server.DriverGetBucket(t.Context(), &cosi.DriverGetBucketRequest{BucketId: bucket})
	require.NoError(t, err)
	for _, info := range []*cosi.BucketInfo{granted.GetBuckets()[0].GetBucketInfo(), fetched.GetBucketInfo()} {
		require.Equal(t, advertised, info.GetS3().GetEndpoint())
		require.Equal(t, cosi.S3AddressingStyle_VIRTUAL, info.GetS3().GetAddressingStyle().GetStyle())
	}
}

func TestRevokeDeduplicatesBucketsInFirstSeenOrder(t *testing.T) {
	t.Parallel()

	const first, second = "first-bucket", "second-bucket"
	policyReads := make(chan string, 4)
	backend := newAccessBackend(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		policyReads <- strings.TrimPrefix(r.URL.Path, "/")
		writeMissingPolicy(w)
	}, nil)
	grant := componentGrantRequest(first, second)
	backend.account.Store(&auth.Account{Access: grant.GetAccountId(), Role: auth.RoleUser})

	_, err := componentServer(backend.endpoint).DriverRevokeBucketAccess(t.Context(),
		componentRevokeRequest(grant, first, first, second, first),
	)
	require.NoError(t, err)
	require.Nil(t, backend.account.Load())
	require.Len(t, policyReads, 2)
	require.Equal(t, first, <-policyReads)
	require.Equal(t, second, <-policyReads)
}

func TestGrantRollbackBeforePolicyWrite(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, policy string
		code         codes.Code
	}{
		{
			name: "foreign SID", code: codes.AlreadyExists,
			policy: `{"Statement":[{"Sid":"cosibatestaccount","Effect":"Allow","Principal":{"AWS":"ba-other"},"Action":"s3:GetObject","Resource":"arn:aws:s3:::test-bucket/*"}]}`,
		},
		{
			name: "oversize policy", code: codes.ResourceExhausted,
			policy: `{"Statement":[{"Sid":"foreign","Effect":"Allow","Principal":{"AWS":"ba-other"},"Action":"s3:GetObject","Resource":"arn:aws:s3:::test-bucket/` + strings.Repeat("x", 20480) + `"}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			backend := newAccessBackend(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				_, _ = io.WriteString(w, tc.policy)
			}, nil)
			_, err := componentServer(backend.endpoint).DriverGrantBucketAccess(t.Context(), componentGrantRequest("test-bucket"))
			require.Equal(t, tc.code, status.Code(err))
			require.Nil(t, backend.account.Load(), "grant must roll back the newly created account")
			require.EqualValues(t, 2, backend.writes.Load(), "grant must only create and roll back the account")
		})
	}
}

func TestGrantDoesNotLogSecret(t *testing.T) {
	t.Parallel()

	var stored atomic.Pointer[string]
	backend := newAccessBackend(t, func(w http.ResponseWriter, r *http.Request) {
		serveStoredPolicy(w, r, &stored)
	}, nil)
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

func TestGrantAndRevokeInvalidPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		policy  string
		anyOnly bool
	}{
		{name: "invalid_json", policy: `{"Statement":[`},
		{name: "malformed_statement", policy: `{"Statement":[null]}`},
		{name: "trailing_data", policy: `{"Statement":[]} true`},
		{name: "any_only", policy: `{"Statement":[`, anyOnly: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			const bucket = "test-bucket"
			backend := newAccessBackend(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				_, _ = io.WriteString(w, tt.policy)
			}, nil)
			server := componentServer(backend.endpoint)
			req := componentGrantRequest(bucket)
			if tt.anyOnly {
				req.GetBuckets()[0].ObjectDataAccessMode = &cosi.AccessMode{Mode: cosi.AccessMode_ANY}
			}

			_, err := server.DriverGrantBucketAccess(t.Context(), req)
			require.ErrorContains(t, err, versitygw.ErrInvalidPolicy.Error())
			require.Nil(t, backend.account.Load(), "grant must roll back the account it created")
			require.EqualValues(t, 2, backend.writes.Load(), "grant must only create and roll back the account")

			backend.account.Store(&auth.Account{Access: req.GetAccountId(), Role: auth.RoleUser})
			_, err = server.DriverRevokeBucketAccess(t.Context(), componentRevokeRequest(req, bucket))
			require.NoError(t, err)
			require.Nil(t, backend.account.Load(), "revoke must delete the account despite the invalid policy")
			require.EqualValues(t, 3, backend.writes.Load(), "revoke must leave the invalid policy untouched")
		})
	}
}

func TestGrantRetainsAccountWhenPolicyMayHavePersisted(t *testing.T) {
	t.Parallel()

	const (
		grantFields = `"Principal":{"AWS":["ba-test-account"]},"Action":["s3:GetObject"],"Resource":["arn:aws:s3:::failing-bucket/*"]}`
		withoutSID  = `{"Effect":"Allow",` + grantFields
		altered     = `{"Sid":"cosibatestaccount","Effect":"Deny",` + grantFields
	)
	tests := []struct {
		name           string
		readBackPolicy string
		persistEarlier bool
		wantCode       codes.Code
	}{
		{name: "earlier_bucket_persisted", persistEarlier: true, wantCode: codes.FailedPrecondition},
		{name: "invalid_read_back_policy", readBackPolicy: `{"Statement":`, wantCode: codes.Internal},
		{name: "invalid_read_back_statement", readBackPolicy: `{"Statement":["bad"]}`, wantCode: codes.Internal},
		{name: "missing_read_back_sid", readBackPolicy: `{"Statement":[` + withoutSID + `]}`, wantCode: codes.FailedPrecondition},
		{name: "altered_read_back_statement", readBackPolicy: `{"Statement":[` + altered + `]}`, wantCode: codes.FailedPrecondition},
		{name: "duplicate_read_back_statement", readBackPolicy: `{"Statement":[` + altered + `,` + altered + `]}`, wantCode: codes.FailedPrecondition},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			const first, failing = "first-bucket", "failing-bucket"
			var stored atomic.Pointer[string]
			var wroteFailing atomic.Bool
			backend := newAccessBackend(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/"+first:
					serveStoredPolicy(w, r, &stored)
				case r.Method == http.MethodPut:
					wroteFailing.Store(true)
					w.WriteHeader(http.StatusNoContent)
				case wroteFailing.Load() && tt.readBackPolicy != "":
					_, _ = io.WriteString(w, tt.readBackPolicy)
				default:
					writeMissingPolicy(w)
				}
			}, nil)
			server := componentServer(backend.endpoint)
			req := componentGrantRequest(failing)
			if tt.persistEarlier {
				req = componentGrantRequest(first, failing)
			}

			_, err := server.DriverGrantBucketAccess(t.Context(), req)
			require.Equal(t, tt.wantCode, status.Code(err))
			account := backend.account.Load()
			require.NotNil(t, account, "a policy may still refer to the account")
			require.Equal(t, req.GetAccountId(), account.Access)
			if tt.persistEarlier {
				require.NotNil(t, stored.Load(), "grant must retain the first bucket's persisted policy")
			} else {
				require.ErrorContains(t, err, versitygw.ErrPolicyVerification.Error())
			}
		})
	}
}

func TestGrantRollbackSerializesSameAccountOperations(t *testing.T) {
	t.Parallel()

	for _, operation := range []string{"retry", "revoke"} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()

			const firstBucket, followUpBucket = "first-bucket", "follow-up-bucket"
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			rollbackStarted := make(chan struct{})
			unblock := make(chan struct{})
			releaseRollback := sync.OnceFunc(func() { close(unblock) })
			defer releaseRollback()
			var deletes atomic.Int64
			var policy atomic.Pointer[string]
			backend := newAccessBackend(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/"+followUpBucket:
					serveStoredPolicy(w, r, &policy)
				case r.Method == http.MethodPut:
					w.WriteHeader(http.StatusNoContent)
				default:
					writeMissingPolicy(w)
				}
			}, func(ctx context.Context) {
				if deletes.Add(1) == 1 {
					close(rollbackStarted)
					select {
					case <-unblock:
					case <-ctx.Done():
					}
				}
			})
			server := componentServer(backend.endpoint)
			req := componentGrantRequest(firstBucket)
			failed := make(chan error, 1)
			go func() {
				_, err := server.DriverGrantBucketAccess(ctx, req)
				failed <- err
			}()
			select {
			case <-rollbackStarted:
			case err := <-failed:
				t.Fatalf("grant returned before attempting rollback: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}

			type result struct {
				secret string
				err    error
			}
			followUp := make(chan result, 1)
			go func() {
				if operation == "revoke" {
					_, err := server.DriverRevokeBucketAccess(ctx, componentRevokeRequest(req, followUpBucket))
					followUp <- result{err: err}
					return
				}
				resp, err := server.DriverGrantBucketAccess(ctx, componentGrantRequest(followUpBucket))
				followUp <- result{secret: resp.GetCredentials().GetS3().GetAccessSecretKey(), err: err}
			}()
			require.Eventually(t, func() bool {
				return driver.AccountLockUsersForTest(server, req.GetAccountId()) == 2
			}, 2*time.Second, time.Millisecond, "follow-up on another bucket must wait for the account lock")
			releaseRollback()

			require.Equal(t, codes.FailedPrecondition, status.Code(awaitAccessTestResult(ctx, t, failed)))
			got := awaitAccessTestResult(ctx, t, followUp)
			require.NoError(t, got.err)
			require.EqualValues(t, 1, deletes.Load())
			account := backend.account.Load()
			if operation == "revoke" {
				require.Nil(t, account)
			} else {
				require.NotNil(t, account, "rollback must not delete the successful retry's account")
				require.Equal(t, account.Secret, got.secret)
			}
		})
	}
}

func awaitAccessTestResult[T any](ctx context.Context, t *testing.T, completed <-chan T) T {
	t.Helper()

	select {
	case result := <-completed:
		return result
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		var zero T
		return zero
	}
}

func TestLegacyGrantStoreRejectsChangedIntent(t *testing.T) {
	t.Parallel()

	policies := map[string]*atomic.Pointer[string]{
		"/first-bucket":  new(atomic.Pointer[string]),
		"/second-bucket": new(atomic.Pointer[string]),
	}
	gateway := newAccessBackend(t, func(w http.ResponseWriter, r *http.Request) {
		if stored := policies[r.URL.Path]; stored != nil {
			if r.Method == http.MethodDelete {
				stored.Store(nil)
				w.WriteHeader(http.StatusNoContent)
				return
			}
			serveStoredPolicy(w, r, stored)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	}, nil)
	client := versitygw.NewClient(gateway.endpoint, gateway.endpoint, "admin", "test-secret")
	store := new(state.MemoryStore)
	server := driver.NewProvisionerServerWithIdentity(client, gateway.endpoint, "", cosi.S3AddressingStyle_PATH, nil, store)
	req := componentGrantRequest("second-bucket", "first-bucket")
	req.Parameters = map[string]string{"objectPrefix": "allowed/"}
	original, err := server.DriverGrantBucketAccess(t.Context(), req)
	require.NoError(t, err)
	req.Buckets[0], req.Buckets[1] = req.Buckets[1], req.Buckets[0]
	replayed, err := server.DriverGrantBucketAccess(t.Context(), req)
	require.NoError(t, err)
	require.Condition(t, func() bool {
		return original.GetCredentials().GetS3().GetAccessSecretKey() == replayed.GetCredentials().GetS3().GetAccessSecretKey()
	}, "legacy replay issued a different secret")

	requestCount := gateway.requests.Load()
	req.Parameters["objectPrefix"] = "different/"
	_, err = server.DriverGrantBucketAccess(t.Context(), req)
	require.Equal(t, codes.AlreadyExists, status.Code(err))
	req.Parameters["objectPrefix"] = "allowed/"
	req.Buckets[0].ObjectDataAccessMode.Mode = cosi.AccessMode_READ_WRITE
	_, err = server.DriverGrantBucketAccess(t.Context(), req)
	require.Equal(t, codes.AlreadyExists, status.Code(err))
	req.Buckets[0].ObjectDataAccessMode.Mode = cosi.AccessMode_READ_ONLY
	req.Buckets = req.Buckets[:1]
	_, err = server.DriverGrantBucketAccess(t.Context(), req)
	require.Equal(t, codes.AlreadyExists, status.Code(err))
	require.Equal(t, requestCount, gateway.requests.Load(), "conflicting replay reached the gateway")

	_, err = server.DriverRevokeBucketAccess(t.Context(), componentRevokeRequest(req, "first-bucket", "second-bucket"))
	require.NoError(t, err)
	_, err = store.Get(t.Context(), req.GetAccountId())
	require.ErrorIs(t, err, state.ErrNotFound)
}

func TestLegacyGrantRollsBackOnlyNewForeignAccountReservation(t *testing.T) {
	t.Parallel()

	var policy atomic.Pointer[string]
	gateway := newAccessBackend(t, func(w http.ResponseWriter, r *http.Request) {
		serveStoredPolicy(w, r, &policy)
	}, nil)
	req := componentGrantRequest("test-bucket")
	foreign := &auth.Account{Access: req.GetAccountId(), Secret: "operator-test-secret", Role: auth.RoleAdmin}
	gateway.account.Store(foreign)
	store := new(state.MemoryStore)
	client := versitygw.NewClient(gateway.endpoint, gateway.endpoint, "admin", "test-secret")
	server := driver.NewProvisionerServerWithIdentity(client, gateway.endpoint, "", cosi.S3AddressingStyle_PATH, nil, store)

	_, err := server.DriverGrantBucketAccess(t.Context(), req)
	require.Equal(t, codes.AlreadyExists, status.Code(err))
	_, err = store.Get(t.Context(), req.GetAccountId())
	require.ErrorIs(t, err, state.ErrNotFound, "foreign ownership must not leave a new reservation")
	require.Same(t, foreign, gateway.account.Load())
	require.Nil(t, policy.Load())

	gateway.account.Store(nil)
	_, err = server.DriverGrantBucketAccess(t.Context(), req)
	require.NoError(t, err)
	existing, err := store.Get(t.Context(), req.GetAccountId())
	require.NoError(t, err)
	gateway.account.Store(foreign)
	previousPolicy := policy.Load()

	_, err = server.DriverGrantBucketAccess(t.Context(), req)
	require.Equal(t, codes.AlreadyExists, status.Code(err))
	saved, err := store.Get(t.Context(), req.GetAccountId())
	require.NoError(t, err)
	require.Equal(t, existing, saved)
	require.Same(t, foreign, gateway.account.Load())
	require.Same(t, previousPolicy, policy.Load())
}

func TestLegacyRevokeRejectsStandaloneIAMGrant(t *testing.T) {
	t.Parallel()

	gateway := newBackendProbe(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	})
	req := componentGrantRequest("test-bucket")
	store := new(state.MemoryStore)
	record := &state.GrantRecord{AccountID: req.GetAccountId(), IdentityMode: config.IdentityModeStandaloneIAM, AccessKeyID: "iam-key"}
	require.NoError(t, store.Create(t.Context(), record))
	client := versitygw.NewClient(gateway.endpoint, gateway.endpoint, "admin", "test-secret")
	server := driver.NewProvisionerServerWithIdentity(client, gateway.endpoint, "", cosi.S3AddressingStyle_PATH, nil, store)

	_, err := server.DriverRevokeBucketAccess(t.Context(), componentRevokeRequest(req, "test-bucket"))
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	require.Zero(t, gateway.requests.Load())
	saved, err := store.Get(t.Context(), req.GetAccountId())
	require.NoError(t, err)
	require.Equal(t, record, saved)
}

type accessBackend struct {
	*backendProbe
	account atomic.Pointer[auth.Account]
}

func newAccessBackend(t *testing.T, policy http.HandlerFunc, beforeDelete func(context.Context)) *accessBackend {
	t.Helper()

	b := new(accessBackend)
	b.backendProbe = newBackendProbe(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPatch && r.URL.Path == "/create-user":
			var account auth.Account
			if err := xml.NewDecoder(r.Body).Decode(&account); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if !b.account.CompareAndSwap(nil, &account) {
				w.WriteHeader(http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPatch && r.URL.Path == "/list-users":
			var result auth.ListUserAccountsResult
			if account := b.account.Load(); account != nil {
				result.Accounts = []auth.Account{*account}
			}
			_ = xml.NewEncoder(w).Encode(result)
		case r.Method == http.MethodPatch && r.URL.Path == "/delete-user":
			if beforeDelete != nil {
				beforeDelete(r.Context())
			}
			if account := b.account.Load(); account != nil && account.Access == r.URL.Query().Get("access") {
				b.account.CompareAndSwap(account, nil)
			}
			w.WriteHeader(http.StatusOK)
		case r.URL.Query().Has("policy"):
			policy(w, r)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
	return b
}

func serveStoredPolicy(w http.ResponseWriter, r *http.Request, stored *atomic.Pointer[string]) {
	switch r.Method {
	case http.MethodGet:
		if policy := stored.Load(); policy != nil {
			_, _ = io.WriteString(w, *policy)
		} else {
			writeMissingPolicy(w)
		}
	case http.MethodPut:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		policy := string(body)
		stored.Store(&policy)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func writeMissingPolicy(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `<Error><Code>NoSuchBucketPolicy</Code><Message>No policy exists</Message></Error>`)
}

func componentRevokeRequest(grant *cosi.DriverGrantBucketAccessRequest, ids ...string) *cosi.DriverRevokeBucketAccessRequest {
	buckets := make([]*cosi.DriverRevokeBucketAccessRequest_AccessedBucket, 0, len(ids))
	for _, id := range ids {
		buckets = append(buckets, &cosi.DriverRevokeBucketAccessRequest_AccessedBucket{BucketId: id})
	}
	return &cosi.DriverRevokeBucketAccessRequest{
		AccountId:          grant.GetAccountId(),
		Protocol:           grant.GetProtocol(),
		AuthenticationType: grant.GetAuthenticationType(),
		Buckets:            buckets,
	}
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
