package driver

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/internal/config"
	"github.com/isac322/versitygw-cosi-driver/internal/state"
	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

const iamTestAccount = "ba-iam-test"

func TestStandaloneIAMRecoversInterruptedMint(t *testing.T) {
	t.Parallel()

	mock := &iamTestGateway{loseFirstSecret: true}
	store := new(state.MemoryStore)
	srv := iamTestServer(t, mock, store)
	req := stateTestGrant("example-bucket")
	_, err := srv.DriverGrantBucketAccess(t.Context(), req)
	require.Equal(t, codes.Internal, status.Code(err))
	record, err := store.Get(t.Context(), iamTestAccount)
	require.NoError(t, err)
	require.Empty(t, record.SecretAccessKey)
	require.Equal(t, "test-key-1", mock.liveKey())

	grant, err := srv.DriverGrantBucketAccess(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, "test-key-2", grant.GetCredentials().GetS3().GetAccessKeyId())
	record, err = store.Get(t.Context(), iamTestAccount)
	require.NoError(t, err)
	require.Equal(t, versitygw.IAMUserPath, record.IAMUserPath)
	require.NotEmpty(t, record.IAMUserARN)
	require.Condition(t, func() bool { return record.SecretAccessKey == grant.GetCredentials().GetS3().GetAccessSecretKey() }, "issued secret was not persisted")

	replay, err := srv.DriverGrantBucketAccess(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, "test-key-2", replay.GetCredentials().GetS3().GetAccessKeyId())
	require.Condition(t, func() bool { return replay.GetCredentials().GetS3().GetAccessSecretKey() == record.SecretAccessKey }, "replayed secret changed")
	_, err = srv.DriverRevokeBucketAccess(t.Context(), stateTestRevoke(req))
	require.NoError(t, err)
	require.Empty(t, mock.liveKey())
	_, err = store.Get(t.Context(), iamTestAccount)
	require.ErrorIs(t, err, state.ErrNotFound)
}

func TestStandaloneIAMRollsBackKeyWhenStateSaveFails(t *testing.T) {
	t.Parallel()

	mock := new(iamTestGateway)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store := failedIAMSave{Store: new(state.MemoryStore), cancel: cancel}
	srv := iamTestServer(t, mock, store)
	_, err := srv.DriverGrantBucketAccess(ctx, stateTestGrant("example-bucket"))
	require.Equal(t, codes.Canceled, status.Code(err))
	require.Empty(t, mock.liveKey(), "the newly minted key must be deleted even after request cancellation")
	record, err := store.Get(t.Context(), iamTestAccount)
	require.NoError(t, err)
	require.Empty(t, record.AccessKeyID)
}

func TestStandaloneIAMNeverModifiesForeignUser(t *testing.T) {
	t.Parallel()

	mock := &iamTestGateway{path: "/operator/", key: "operator-key"}
	store := new(state.MemoryStore)
	srv := iamTestServer(t, mock, store)
	req := stateTestGrant("example-bucket")
	_, err := srv.DriverGrantBucketAccess(t.Context(), req)
	require.Equal(t, codes.AlreadyExists, status.Code(err))
	_, err = store.Get(t.Context(), iamTestAccount)
	require.ErrorIs(t, err, state.ErrNotFound, "foreign ownership must not leave a new reservation")
	_, err = srv.DriverRevokeBucketAccess(t.Context(), stateTestRevoke(req))
	require.NoError(t, err)
	require.Equal(t, "operator-key", mock.liveKey())

	record, needsCreate, err := srv.grantRecord(t.Context(), req)
	require.NoError(t, err)
	require.True(t, needsCreate)
	record.AccessKeyID = "prior-key"
	record.SecretAccessKey = "prior-test-secret"
	require.NoError(t, store.Create(t.Context(), record))

	_, err = srv.DriverGrantBucketAccess(t.Context(), req)
	require.Equal(t, codes.AlreadyExists, status.Code(err))
	saved, err := store.Get(t.Context(), iamTestAccount)
	require.NoError(t, err)
	require.Equal(t, "prior-key", saved.AccessKeyID)
	require.Equal(t, record.ResourceVersion, saved.ResourceVersion)
	require.Equal(t, "operator-key", mock.liveKey())
}

func TestStandaloneIAMKeepsReservationAfterIncompleteCreateUserResponse(t *testing.T) {
	t.Parallel()

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			return
		}
		_, _ = io.WriteString(w, "<CreateUserResponse/>")
	}))
	t.Cleanup(backend.Close)
	client := versitygw.NewClient(backend.URL, backend.URL, "key", "test-secret")
	iam := versitygw.NewIAMClient(backend.URL, "key", "test-secret")
	store := new(state.MemoryStore)
	server := NewProvisionerServerWithIdentity(client, backend.URL, "", cosi.S3AddressingStyle_PATH, iam, store)

	_, err := server.DriverGrantBucketAccess(t.Context(), stateTestGrant("example-bucket"))
	require.Equal(t, codes.Internal, status.Code(err))
	saved, err := store.Get(t.Context(), iamTestAccount)
	require.NoError(t, err)
	require.Empty(t, saved.AccessKeyID)
}

func TestStandaloneIAMRevokeRejectsLegacyGrant(t *testing.T) {
	t.Parallel()

	mock := &iamTestGateway{path: versitygw.IAMUserPath, key: "iam-key"}
	store := new(state.MemoryStore)
	record := &state.GrantRecord{AccountID: iamTestAccount, IdentityMode: config.IdentityModeLegacyAdmin, AccessKeyID: "legacy-key"}
	require.NoError(t, store.Create(t.Context(), record))
	srv := iamTestServer(t, mock, store)

	_, err := srv.DriverRevokeBucketAccess(t.Context(), stateTestRevoke(stateTestGrant("example-bucket")))
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	saved, err := store.Get(t.Context(), iamTestAccount)
	require.NoError(t, err)
	require.Equal(t, record, saved)
	require.Equal(t, "iam-key", mock.liveKey())
}

func TestStandaloneIAMPreflightsPolicyBeforeBackendWrites(t *testing.T) {
	t.Parallel()

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("oversized combined policy reached gateway")
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(backend.Close)
	s3 := versitygw.NewClient(backend.URL, backend.URL, "key", "test-secret")
	store := new(state.MemoryStore)
	srv := NewProvisionerServerWithIdentity(s3, backend.URL, "", cosi.S3AddressingStyle_PATH, versitygw.NewIAMClient(backend.URL, "key", "test-secret"), store)
	req := stateTestGrant("first-bucket", "second-bucket", "third-bucket", "fourth-bucket")
	for _, bucket := range req.Buckets {
		bucket.ObjectDataAccessMode.Mode = cosi.AccessMode_READ_WRITE
		bucket.ObjectMetadataAccessMode.Mode = cosi.AccessMode_READ_WRITE
		bucket.BucketMetadataAccessMode.Mode = cosi.AccessMode_READ_WRITE
	}
	_, err := srv.DriverGrantBucketAccess(t.Context(), req)
	require.Equal(t, codes.ResourceExhausted, status.Code(err))
	_, err = store.Get(t.Context(), iamTestAccount)
	require.ErrorIs(t, err, state.ErrNotFound)
}

type failedIAMSave struct {
	state.Store
	cancel context.CancelFunc
}

func (s failedIAMSave) Update(ctx context.Context, _ *state.GrantRecord) error {
	s.cancel()
	return ctx.Err()
}

type iamTestGateway struct {
	mu              sync.Mutex
	path, key       string
	mints           int
	loseFirstSecret bool
}

func (g *iamTestGateway) liveKey() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.key
}

func (g *iamTestGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	action := r.Form.Get("Action")
	if g.path != versitygw.IAMUserPath && action != "CreateUser" && action != "GetUser" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	switch action {
	case "CreateUser":
		if g.path != "" {
			iamTestError(w, http.StatusConflict, "EntityAlreadyExists")
			return
		}
		g.path = r.Form.Get("Path")
		g.writeUser(w, action)
	case "GetUser":
		if g.path == "" {
			iamTestError(w, http.StatusNotFound, "NoSuchEntity")
			return
		}
		g.writeUser(w, action)
	case "CreateAccessKey":
		if g.key != "" {
			w.WriteHeader(http.StatusConflict)
			return
		}
		g.mints++
		g.key = fmt.Sprintf("test-key-%d", g.mints)
		if g.loseFirstSecret && g.mints == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprintf(w, "<CreateAccessKeyResponse><CreateAccessKeyResult><AccessKey><AccessKeyId>%s</AccessKeyId><SecretAccessKey>test-secret-%d</SecretAccessKey></AccessKey></CreateAccessKeyResult></CreateAccessKeyResponse>", g.key, g.mints)
	case "ListAccessKeys":
		var entry string
		if g.key != "" {
			entry = "<member><AccessKeyId>" + g.key + "</AccessKeyId></member>"
		}
		_, _ = io.WriteString(w, "<ListAccessKeysResponse><ListAccessKeysResult><AccessKeyMetadata>"+entry+"</AccessKeyMetadata></ListAccessKeysResult></ListAccessKeysResponse>")
	case "DeleteAccessKey":
		if r.Form.Get("AccessKeyId") != g.key {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		g.key = ""
	case "DeleteUser":
		if g.key != "" {
			w.WriteHeader(http.StatusConflict)
			return
		}
		g.path = ""
	case "PutUserPolicy":
		if !strings.Contains(r.Form.Get("PolicyDocument"), "arn:aws:s3:::example-bucket/*") {
			w.WriteHeader(http.StatusBadRequest)
		}
	case "DeleteUserPolicy":
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (g *iamTestGateway) writeUser(w io.Writer, action string) {
	_, _ = fmt.Fprintf(w, "<%[1]sResponse><%[1]sResult><User><UserName>%[2]s</UserName><Path>%[3]s</Path><Arn>arn:aws:iam::000000000000:user%[3]s%[2]s</Arn></User></%[1]sResult></%[1]sResponse>", action, iamTestAccount, g.path)
}

func iamTestError(w http.ResponseWriter, code int, name string) {
	w.WriteHeader(code)
	_, _ = fmt.Fprintf(w, "<ErrorResponse><Error><Code>%s</Code></Error></ErrorResponse>", name)
}

func iamTestServer(t *testing.T, mock *iamTestGateway, store state.Store) *ProvisionerServer {
	t.Helper()

	backend := httptest.NewServer(mock)
	t.Cleanup(backend.Close)
	client := versitygw.NewClient(backend.URL, backend.URL, "key", "test-secret")
	iam := versitygw.NewIAMClient(backend.URL, "key", "test-secret")
	return NewProvisionerServerWithIdentity(client, backend.URL, "", cosi.S3AddressingStyle_PATH, iam, store)
}

func stateTestGrant(buckets ...string) *cosi.DriverGrantBucketAccessRequest {
	req := &cosi.DriverGrantBucketAccessRequest{
		AccountId:          iamTestAccount,
		Protocol:           &cosi.ObjectProtocol{Type: cosi.ObjectProtocol_S3},
		AuthenticationType: &cosi.AuthenticationType{Type: cosi.AuthenticationType_KEY},
		Buckets:            make([]*cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket, 0, len(buckets)),
	}
	for _, bucket := range buckets {
		req.Buckets = append(req.Buckets, &cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket{
			BucketId:                 bucket,
			ObjectDataAccessMode:     &cosi.AccessMode{Mode: cosi.AccessMode_WRITE_ONLY},
			ObjectMetadataAccessMode: &cosi.AccessMode{Mode: cosi.AccessMode_ANY},
			BucketMetadataAccessMode: &cosi.AccessMode{Mode: cosi.AccessMode_ANY},
		})
	}
	return req
}

func stateTestRevoke(grant *cosi.DriverGrantBucketAccessRequest) *cosi.DriverRevokeBucketAccessRequest {
	req := &cosi.DriverRevokeBucketAccessRequest{
		AccountId: grant.AccountId, Protocol: grant.Protocol, AuthenticationType: grant.AuthenticationType,
		Buckets: make([]*cosi.DriverRevokeBucketAccessRequest_AccessedBucket, 0, len(grant.Buckets)),
	}
	for _, bucket := range grant.Buckets {
		req.Buckets = append(req.Buckets, &cosi.DriverRevokeBucketAccessRequest_AccessedBucket{BucketId: bucket.BucketId})
	}
	return req
}
