package driver_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"
)

func TestInvalidBucketConfigurationHasNoSideEffects(t *testing.T) {
	t.Parallel()

	for _, parameters := range []map[string]string{
		{"versioning": ""},
		{"versioning": "Suspended"},
		{"versioning": "Disabled"},
		{"versioning": "enabled"},
		{"versioning": "Enabled", "tag.aws:team": ""},
		{"versioning": "Enabled", "corsRules": `[]`},
	} {
		env := setupComponentTest(t, &mockS3Handler{}, &mockAdminHandler{})
		_, err := env.srv.DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{
			Name: "configuration-test", Parameters: parameters,
		})
		requireGRPCCode(t, err, codes.InvalidArgument)
		require.Empty(t, env.s3Mock.getCalls(), "parameters: %v", parameters)
	}
}

func TestBucketConfigurationMustPersist(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		parameters map[string]string
		status     int
		readBack   string
	}{
		{
			name: "versioning-unconfigured", parameters: map[string]string{"versioning": "Enabled"}, status: http.StatusOK,
			readBack: `<VersioningConfiguration/>`,
		},
		{
			name: "empty-tag-missing", parameters: map[string]string{"tag.empty": ""}, status: http.StatusOK,
			readBack: `<Tagging><TagSet><Tag><Key>other</Key><Value></Value></Tag></TagSet></Tagging>`,
		},
		{
			name: "tag-read-failed", parameters: map[string]string{"tag.empty": ""}, status: http.StatusNotFound,
			readBack: s3Error("NoSuchTagSet", "no tags found"),
		},
		{
			name: "cors-different-method", parameters: map[string]string{"corsRules": `[{"allowedOrigins":["*"],"allowedMethods":["GET"]}]`},
			status: http.StatusOK, readBack: `<CORSConfiguration><CORSRule><AllowedOrigin>*</AllowedOrigin><AllowedMethod>PUT</AllowedMethod></CORSRule></CORSConfiguration>`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mock := &mockS3Handler{onBucketConfig: func(method, _ string) (int, string) {
				if method == http.MethodPut {
					return http.StatusOK, ""
				}
				return tc.status, tc.readBack
			}}
			env := setupComponentTest(t, mock, &mockAdminHandler{})
			_, err := env.srv.DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{
				Name: "configuration-test", Parameters: tc.parameters,
			})
			requireGRPCCode(t, err, codes.FailedPrecondition)
			methods := []string{http.MethodPut, http.MethodPut, http.MethodGet}
			if _, hasTags := tc.parameters["tag.empty"]; hasTags {
				methods = []string{http.MethodPut, http.MethodGet, http.MethodPut, http.MethodGet}
			}
			require.Equal(t, methods, mock.getMethods())
		})
	}
}

func TestBucketTagReplaySkipsUnnecessaryWrites(t *testing.T) {
	t.Parallel()

	mock := &mockS3Handler{onBucketConfig: func(_, _ string) (int, string) {
		return http.StatusOK, `<Tagging><TagSet><Tag><Key>billing</Key><Value></Value></Tag>` +
			`<Tag><Key>operator</Key><Value>kept</Value></Tag></TagSet></Tagging>`
	}}
	env := setupComponentTest(t, mock, &mockAdminHandler{})
	_, err := env.srv.DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{
		Name:       "tag-replay",
		Parameters: map[string]string{"tag.billing": ""},
	})
	require.NoError(t, err)
	require.Equal(t, []string{http.MethodPut, http.MethodGet}, mock.getMethods())
}

func TestBucketTagReplayRejectsAnOversizedMerge(t *testing.T) {
	t.Parallel()

	var body strings.Builder
	body.WriteString(`<Tagging><TagSet>`)
	for i := range 50 {
		body.WriteString(`<Tag><Key>existing-`)
		body.WriteString(strconv.Itoa(i))
		body.WriteString(`</Key><Value>kept</Value></Tag>`)
	}
	body.WriteString(`</TagSet></Tagging>`)
	tagging := body.String()
	mock := &mockS3Handler{onBucketConfig: func(_, _ string) (int, string) {
		return http.StatusOK, tagging
	}}
	env := setupComponentTest(t, mock, &mockAdminHandler{})
	_, err := env.srv.DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{
		Name:       "tag-replay",
		Parameters: map[string]string{"tag.billing": ""},
	})
	requireGRPCCode(t, err, codes.FailedPrecondition)
	require.Equal(t, []string{http.MethodPut, http.MethodGet}, mock.getMethods())
}

func TestInvalidPrefixGrantHasNoSideEffects(t *testing.T) {
	t.Parallel()

	env := setupComponentTest(t, &mockS3Handler{}, &mockAdminHandler{})
	for _, parameters := range []map[string]string{
		{"objectPrefix": "team/"},
		{"objectPrefix": "team/", "accessMode": "full"},
		{"objectPrefix": "", "accessMode": "read-only"},
		{"objectPrefix": "team*/", "accessMode": "read-write"},
	} {
		_, err := env.srv.DriverGrantBucketAccess(t.Context(), &cosi.DriverGrantBucketAccessRequest{
			Name: "ba-prefix-test", BucketId: "prefix-test", AuthenticationType: cosi.AuthenticationType_Key,
			Parameters: parameters,
		})
		requireGRPCCode(t, err, codes.InvalidArgument)
	}
	require.Empty(t, env.s3Mock.getCalls())
	require.Empty(t, env.adminMock.getCalls())
}
