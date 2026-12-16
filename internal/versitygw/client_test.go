package versitygw

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/stretchr/testify/require"
	"github.com/versity/versitygw/auth"
)

func TestNewClient(t *testing.T) {
	t.Parallel()

	c := NewClient("http://localhost:7070", "http://localhost:7071", "access", "secret")

	require.NotNil(t, c)
	require.Equal(t, "http://localhost:7071", c.adminEndpoint)
	require.Equal(t, "us-east-1", c.region)
	require.Equal(t, "access", c.creds.AccessKeyID)
	require.Equal(t, "secret", c.creds.SecretAccessKey)
	require.NotNil(t, c.s3Client)
	require.NotNil(t, c.httpClient)
}

func TestNewClientWithRegion(t *testing.T) {
	t.Parallel()

	c := NewClientWithRegion("http://localhost:7070", "http://localhost:7071", "access", "secret", "ap-northeast-2")

	require.NotNil(t, c)
	require.Equal(t, "ap-northeast-2", c.region)
	require.Equal(t, "http://localhost:7071", c.adminEndpoint)
	require.Equal(t, "access", c.creds.AccessKeyID)
	require.Equal(t, "secret", c.creds.SecretAccessKey)
}

func TestCreateBucketRegionRequest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		region         string
		wantBody       bool
		wantConstraint string
	}{
		{
			name:     "us-east-1_omits_location_constraint",
			region:   "us-east-1",
			wantBody: false,
		},
		{
			name:           "non_default_region_includes_location_constraint",
			region:         "ap-northeast-2",
			wantBody:       true,
			wantConstraint: "ap-northeast-2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var (
				gotBody    []byte
				gotBodyErr error
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotBody, gotBodyErr = io.ReadAll(r.Body)
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(srv.Close)

			c := NewClientWithRegion(srv.URL, srv.URL, "access", "secret", tt.region)
			require.NoError(t, c.CreateBucket(t.Context(), "test-bucket"))
			require.NoError(t, gotBodyErr)

			if !tt.wantBody {
				require.Empty(t, gotBody)
				return
			}

			var configuration struct {
				LocationConstraint string `xml:"LocationConstraint"`
			}
			require.NoError(t, xml.Unmarshal(gotBody, &configuration))
			require.Equal(t, tt.wantConstraint, configuration.LocationConstraint)
		})
	}
}

func TestNewClientWithRegion_TrimsTrailingSlash(t *testing.T) {
	t.Parallel()

	c := NewClientWithRegion("http://localhost:7070", "http://localhost:7071/", "access", "secret", "us-east-1")

	require.Equal(t, "http://localhost:7071", c.adminEndpoint)
}

func TestPolicyPrincipalUnmarshalJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    policyPrincipal
		wantErr bool
	}{
		{
			name:  "array_single",
			input: `{"AWS": ["user1"]}`,
			want:  policyPrincipal{"AWS": {"user1"}},
		},
		{
			name:  "array_multiple",
			input: `{"AWS": ["user1", "user2", "user3"]}`,
			want:  policyPrincipal{"AWS": {"user1", "user2", "user3"}},
		},
		{
			name:  "string_single",
			input: `{"AWS": "user1"}`,
			want:  policyPrincipal{"AWS": {"user1"}},
		},
		{
			name:  "string_arn",
			input: `{"AWS": "arn:aws:iam::123456789012:user/Alice"}`,
			want:  policyPrincipal{"AWS": {"arn:aws:iam::123456789012:user/Alice"}},
		},
		{
			name:  "multiple_types_array",
			input: `{"AWS": ["user1"], "Service": ["s3.amazonaws.com"]}`,
			want:  policyPrincipal{"AWS": {"user1"}, "Service": {"s3.amazonaws.com"}},
		},
		{
			name:  "multiple_types_string",
			input: `{"AWS": "user1", "Service": "s3.amazonaws.com"}`,
			want:  policyPrincipal{"AWS": {"user1"}, "Service": {"s3.amazonaws.com"}},
		},
		{
			name:  "empty_object",
			input: `{}`,
			want:  policyPrincipal{},
		},
		{
			name:  "empty_array",
			input: `{"AWS": []}`,
			want:  policyPrincipal{"AWS": {}},
		},
		{
			name:    "plain_string",
			input:   `"*"`,
			wantErr: true,
		},
		{
			name:    "number",
			input:   `123`,
			wantErr: true,
		},
		{
			name:    "array_of_numbers",
			input:   `[1, 2, 3]`,
			wantErr: true,
		},
		{
			name:    "nested_object",
			input:   `{"AWS": {"nested": "value"}}`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var p policyPrincipal
			err := json.Unmarshal([]byte(tt.input), &p)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, p)
		})
	}
}

func TestPolicyPrincipalMarshalJSON(t *testing.T) {
	t.Parallel()

	p := policyPrincipal{"AWS": {"user1", "user2"}}
	data, err := json.Marshal(p)
	require.NoError(t, err)

	var roundtrip policyPrincipal
	err = json.Unmarshal(data, &roundtrip)
	require.NoError(t, err)
	require.Equal(t, p, roundtrip)
}

func TestBucketPolicyStmtRoundtrip(t *testing.T) {
	t.Parallel()

	stmt := BucketPolicyStmt{
		Effect:    "Allow",
		Principal: policyPrincipal{"AWS": {"user1", "user2"}},
		Action:    "s3:*",
		Resource:  []string{"arn:aws:s3:::bucket", "arn:aws:s3:::bucket/*"},
	}

	data, err := json.Marshal(stmt)
	require.NoError(t, err)

	var decoded BucketPolicyStmt
	err = json.Unmarshal(data, &decoded)
	require.NoError(t, err)
	require.Equal(t, stmt, decoded)
}

func TestBucketPolicyStmtUnmarshalSinglePrincipal(t *testing.T) {
	t.Parallel()

	// S3 may return a single principal as a string instead of an array
	input := `{"Effect":"Allow","Principal":{"AWS":"user1"},"Action":"s3:*","Resource":["arn:aws:s3:::bucket"]}`

	var stmt BucketPolicyStmt
	err := json.Unmarshal([]byte(input), &stmt)
	require.NoError(t, err)
	require.Equal(t, policyPrincipal{"AWS": {"user1"}}, stmt.Principal)
}

func TestBucketPolicyEditsPreserveForeignStatements(t *testing.T) {
	t.Parallel()

	const foreign = `{
		"Sid":"ConditionalPublicRead","Effect":"Allow","Principal":"*","Action":["s3:GetObject"],
		"Resource":"arn:aws:s3:::test-bucket/*","Condition":{"IpAddress":{"aws:SourceIp":"192.0.2.23/32"}}
	},{
		"Sid":"ForeignFullAccess","Effect":"Allow","Principal":{"AWS":["new-user"]},"Action":"s3:*",
		"Resource":["arn:aws:s3:::test-bucket","arn:aws:s3:::test-bucket/*"]
	},{
		"Effect":"Allow","Principal":{"AWS":["new-user"]},"Action":"s3:*",
		"Resource":["arn:aws:s3:::test-bucket","arn:aws:s3:::test-bucket/*"],
		"Condition":{"Bool":{"aws:SecureTransport":"true"}}
	},{
		"Effect":"Allow","Principal":{"AWS":"new-user"},"Action":"s3:*",
		"Resource":["arn:aws:s3:::test-bucket","arn:aws:s3:::test-bucket/*"]
	},{
		"Effect":"Deny","NotPrincipal":{"AWS":"other-user"},"Action":"s3:DeleteObject",
		"Resource":"arn:aws:s3:::test-bucket/*"
	}`
	const driverGrant = `{
		"Sid":"VersityGWCOSIDriver","Effect":"Allow","Principal":{"AWS":["new-user"]},"Action":"s3:*",
		"Resource":["arn:aws:s3:::test-bucket","arn:aws:s3:::test-bucket/*"]
	}`
	const prefix = `{"Version":"2012-10-17","Id":"existing-policy","Extension":{"retain":true},"Statement":[`
	const original = prefix + foreign + `]}`
	client, store := newTestPolicyStore(t, original)

	require.NoError(t, client.PutBucketPolicy(t.Context(), "test-bucket", "new-user", AccessFull))
	require.NoError(t, client.PutBucketPolicy(t.Context(), "test-bucket", "new-user", AccessFull))

	policy, writes := store.snapshot()
	require.JSONEq(t, prefix+foreign+`,`+driverGrant+`]}`, policy)
	require.Equal(t, []string{http.MethodPut}, writes, "replaying an existing grant must not rewrite the policy")

	require.NoError(t, client.RemoveBucketPolicyPrincipal(t.Context(), "test-bucket", "new-user"))
	require.NoError(t, client.RemoveBucketPolicyPrincipal(t.Context(), "test-bucket", "new-user"))

	policy, writes = store.snapshot()
	require.JSONEq(t, original, policy)
	require.Equal(t, []string{http.MethodPut, http.MethodPut}, writes)
}

func TestRemoveBucketPolicyPrincipalFromLegacyAndFixedSID(t *testing.T) {
	t.Parallel()

	const legacy = `{"Effect":"Allow","Action":"s3:*",
		"Resource":["arn:aws:s3:::test-bucket","arn:aws:s3:::test-bucket/*"],"Principal":{"AWS":["ba-a1b2c3d4","keep-user"]}}`
	const fixed = `{"Sid":"VersityGWCOSIDriver","Effect":"Allow","Action":"s3:*",
		"Resource":["arn:aws:s3:::test-bucket","arn:aws:s3:::test-bucket/*"],"Principal":{"AWS":["ba-a1b2c3d4"]}}`
	const expected = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:*",
		"Resource":["arn:aws:s3:::test-bucket","arn:aws:s3:::test-bucket/*"],"Principal":{"AWS":["keep-user"]}}]}`
	client, store := newTestPolicyStore(t, `{"Version":"2012-10-17","Statement":[`+legacy+`,`+fixed+`]}`)

	require.NoError(t, client.RemoveBucketPolicyPrincipal(t.Context(), "test-bucket", "ba-a1b2c3d4"))

	policy, writes := store.snapshot()
	require.JSONEq(t, expected, policy)
	require.Equal(t, []string{http.MethodPut}, writes)
}

func TestRemoveLastBucketPolicyPrincipalDeletesPolicy(t *testing.T) {
	t.Parallel()

	const original = `{"Version":"2012-10-17","Statement":[{"Sid":"VersityGWCOSIDriver","Effect":"Allow","Action":"s3:*",
		"Resource":["arn:aws:s3:::test-bucket","arn:aws:s3:::test-bucket/*"],"Principal":{"AWS":["last-user"]}}]}`
	client, store := newTestPolicyStore(t, original)

	require.NoError(t, client.RemoveBucketPolicyPrincipal(t.Context(), "test-bucket", "last-user"))
	require.NoError(t, client.RemoveBucketPolicyPrincipal(t.Context(), "test-bucket", "last-user"))

	policy, writes := store.snapshot()
	require.Empty(t, policy)
	require.Equal(t, []string{http.MethodDelete}, writes)
}

func TestFixedPolicySIDConflictLeavesStatementUntouched(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		effect string
		action string
		bucket string
		extra  string
	}{
		{name: "condition", effect: "Allow", action: "s3:*", bucket: "test-bucket", extra: `,"Condition":{"Bool":{"aws:SecureTransport":"true"}}`},
		{name: "action", effect: "Allow", action: "s3:GetObject", bucket: "test-bucket"},
		{name: "effect", effect: "Deny", action: "s3:*", bucket: "test-bucket"},
		{name: "resource", effect: "Allow", action: "s3:*", bucket: "other-bucket"},
		{name: "not_principal", effect: "Allow", action: "s3:*", bucket: "test-bucket", extra: `,"NotPrincipal":{"AWS":"another"}`},
		{name: "not_action", effect: "Allow", action: "s3:*", bucket: "test-bucket", extra: `,"NotAction":"s3:GetObject"`},
		{name: "not_resource", effect: "Allow", action: "s3:*", bucket: "test-bucket", extra: `,"NotResource":"arn:aws:s3:::another/*"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			document := fmt.Sprintf(`{"Statement":[{"Sid":"VersityGWCOSIDriver","Effect":%q,"Action":%q,`+
				`"Resource":["arn:aws:s3:::%s","arn:aws:s3:::%s/*"],"Principal":{"AWS":["target"]}%s}]}`,
				tc.effect, tc.action, tc.bucket, tc.bucket, tc.extra)
			client, store := newTestPolicyStore(t, document)

			require.ErrorIs(t, client.PutBucketPolicy(t.Context(), "test-bucket", "target", AccessFull), ErrPolicyStatementConflict)
			require.NoError(t, client.RemoveBucketPolicyPrincipal(t.Context(), "test-bucket", "target"))
			policy, writes := store.snapshot()
			require.Equal(t, document, policy)
			require.Empty(t, writes)
		})
	}
}

func TestScopedGrantConflictsWithExistingWildcardGrant(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		sidPrefix string
	}{
		{name: "fixed SID", sidPrefix: `"Sid":"VersityGWCOSIDriver",`},
		{name: "legacy shared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy := `{"Statement":[{` + tc.sidPrefix + `"Effect":"Allow","Action":"s3:*",` +
				`"Resource":["arn:aws:s3:::test-bucket","arn:aws:s3:::test-bucket/*"],"Principal":{"AWS":["target","keeper"]}}]}`
			client, store := newTestPolicyStore(t, policy)

			require.ErrorIs(t, client.PutBucketPolicy(t.Context(), "test-bucket", "target", AccessReadOnly), ErrPolicyStatementConflict)
			actual, writes := store.snapshot()
			require.Equal(t, policy, actual)
			require.Empty(t, writes)
		})
	}
}

func TestWildcardGrantConflictsWithExistingScopedGrant(t *testing.T) {
	t.Parallel()

	client, store := newTestPolicyStore(t, "")
	ctx := t.Context()
	require.NoError(t, client.PutBucketPolicy(ctx, "test-bucket", "keeper", AccessFull))
	require.NoError(t, client.PutBucketPolicy(ctx, "test-bucket", "target", AccessWriteOnly))
	original, _ := store.snapshot()
	require.Contains(t, original, `"Action":["s3:PutObject","s3:DeleteObject","s3:AbortMultipartUpload","s3:ListMultipartUploadParts","s3:ListBucketMultipartUploads"]`)

	require.NoError(t, client.PutBucketPolicy(ctx, "test-bucket", "target", AccessWriteOnly))
	require.ErrorIs(t, client.PutBucketPolicy(ctx, "test-bucket", "target", AccessReadOnly), ErrPolicyStatementConflict)
	require.ErrorIs(t, client.PutBucketPolicy(ctx, "test-bucket", "target", AccessFull), ErrPolicyStatementConflict)

	policy, writes := store.snapshot()
	require.Equal(t, original, policy)
	require.Len(t, writes, 2, "a scoped replay or conflicting grant must not write")
}

func TestRevokeRemovesSharedAndScopedGrant(t *testing.T) {
	t.Parallel()

	const resources = `"Resource":["arn:aws:s3:::test-bucket","arn:aws:s3:::test-bucket/*"]`
	const wildcard = `{"Sid":"VersityGWCOSIDriver","Effect":"Allow","Action":"s3:*",` + resources
	scoped := `{"Sid":` + strconv.Quote(scopedStatementSID("target")) + `,"Effect":"Allow",` + resources +
		`,"Action":["s3:GetObject","s3:ListBucket","s3:ListBucketVersions","s3:GetObjectVersion","s3:GetBucketLocation"],` +
		`"Principal":{"AWS":["target"]}}`
	client, store := newTestPolicyStore(t, `{"Statement":[`+wildcard+`,"Principal":{"AWS":["target","keeper"]}},`+scoped+`]}`)

	require.NoError(t, client.RemoveBucketPolicyPrincipal(t.Context(), "test-bucket", "target"))
	policy, writes := store.snapshot()
	require.JSONEq(t, `{"Statement":[`+wildcard+`,"Principal":{"AWS":["keeper"]}}]}`, policy)
	require.Equal(t, []string{http.MethodPut}, writes)
}

func TestBucketPolicyCompactedSizeLimit(t *testing.T) {
	t.Parallel()

	const basePolicy = `{"Id":"","Statement":[]}`
	client, store := newTestPolicyStore(t, basePolicy)
	require.NoError(t, client.PutBucketPolicy(t.Context(), "test-bucket", "target", AccessFull))
	base, _ := store.snapshot()

	for _, extra := range []int{0, 1} {
		t.Run(strconv.Itoa(extra), func(t *testing.T) {
			t.Parallel()
			const limit = 20_480
			initial := strings.Replace(basePolicy, `""`, `"`+strings.Repeat("x", limit-len(base)+extra)+`"`, 1)
			// Whitespace in the upstream document does not count against the limit.
			initial = strings.Replace(initial, `"Statement"`, strings.Repeat(" ", 200)+`"Statement"`, 1)
			client, store := newTestPolicyStore(t, initial)
			err := client.PutBucketPolicy(t.Context(), "test-bucket", "target", AccessFull)
			policy, writes := store.snapshot()
			if extra == 0 {
				require.NoError(t, err)
				require.Len(t, policy, limit)
				require.Equal(t, []string{http.MethodPut}, writes)
			} else {
				require.ErrorIs(t, err, ErrPolicyTooLarge)
				require.Equal(t, initial, policy)
				require.Empty(t, writes)
			}
		})
	}
}

func TestDeleteBucketClassifiesForbidden(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		code string
		want error
	}{
		{code: "AccessDenied", want: ErrPermissionDenied},
		{code: "", want: ErrPermissionDenied},
		{code: "InvalidAccessKeyId", want: ErrGatewayAuth},
		{code: "SignatureDoesNotMatch", want: ErrGatewayAuth},
		{code: "InvalidToken", want: ErrGatewayAuth},
		{code: "ExpiredToken", want: ErrGatewayAuth},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			requests := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case requests <- r.Header.Get("X-Amz-Expected-Bucket-Owner"):
				default:
				}
				w.WriteHeader(http.StatusForbidden)
				if tc.code != "" {
					_, _ = fmt.Fprintf(w, `<Error><Code>%s</Code><Message>upstream secret</Message></Error>`, tc.code)
				}
			}))
			t.Cleanup(server.Close)

			client := NewClient(server.URL, server.URL, "admin", "secret")
			require.ErrorIs(t, client.DeleteBucket(t.Context(), "test-bucket"), tc.want)
			select {
			case owner := <-requests:
				require.Equal(t, "admin", owner)
			default:
				t.Fatal("expected a signed DeleteBucket request")
			}
		})
	}
}

type testPolicyStore struct {
	mu               sync.Mutex
	document         string
	writes           []string
	discardWrites    bool
	readBackOverride string
}

func newTestPolicyStore(t *testing.T, document string) (*Client, *testPolicyStore) {
	t.Helper()

	store := &testPolicyStore{document: document}
	srv := httptest.NewServer(store)
	t.Cleanup(srv.Close)

	return NewClient(srv.URL, srv.URL, "access", "secret"), store
}

func (s *testPolicyStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch r.Method {
	case http.MethodGet:
		if len(s.writes) != 0 && s.readBackOverride != "" {
			_, _ = io.WriteString(w, s.readBackOverride)
			return
		}
		if s.document == "" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `<Error><Code>NoSuchBucketPolicy</Code></Error>`)
			return
		}
		_, _ = io.WriteString(w, s.document)
	case http.MethodPut:
		data, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !s.discardWrites {
			s.document = string(data)
		}
		s.writes = append(s.writes, r.Method)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodDelete:
		if !s.discardWrites {
			s.document = ""
		}
		s.writes = append(s.writes, r.Method)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *testPolicyStore) snapshot() (document string, writes []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.document, slices.Clone(s.writes)
}

func TestParseAdminError(t *testing.T) {
	t.Parallel()

	c := &Client{}

	tests := []struct {
		name       string
		statusCode int
		body       string
		operation  string
	}{
		{
			name:       "xml_error_with_code_and_message",
			statusCode: http.StatusBadRequest,
			body:       `<Error><Code>InvalidBucketName</Code><Message>bucket name is invalid</Message></Error>`,
			operation:  "create bucket",
		},
		{
			name:       "xml_error_includes_operation",
			statusCode: http.StatusConflict,
			body:       `<Error><Code>BucketAlreadyExists</Code><Message>exists</Message></Error>`,
			operation:  "create bucket",
		},
		{
			name:       "non_xml_body_shows_status",
			statusCode: http.StatusInternalServerError,
			body:       "internal server error",
			operation:  "list users",
		},
		{
			name:       "json_body_is_redacted",
			statusCode: http.StatusInternalServerError,
			body:       `{"message":"upstream credential"}`,
			operation:  "list users",
		},
		{
			name:       "empty_body",
			statusCode: http.StatusForbidden,
			body:       "",
			operation:  "delete user",
		},
		{
			name:       "xml_without_code_falls_back",
			statusCode: http.StatusBadGateway,
			body:       `<Error><Message>no code field</Message></Error>`,
			operation:  "test op",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			resp := &http.Response{
				StatusCode: tt.statusCode,
				Body:       io.NopCloser(strings.NewReader(tt.body)),
			}
			err := c.parseAdminError(resp, tt.operation)
			require.Error(t, err)
			require.EqualError(t, err, tt.operation+": unexpected admin status "+strconv.Itoa(tt.statusCode))
		})
	}
}

// TestAdminRequestConstruction tests Admin API request building.
func TestAdminRequestConstruction(t *testing.T) {
	t.Parallel()

	// TC-U-050: Create user request XML structure
	t.Run("TC-U-050_create_user_request_xml_structure", func(t *testing.T) {
		t.Parallel()

		account := auth.Account{
			Access: "NEWAKID",
			Secret: "NEWSECRET",
			Role:   "user",
		}
		body, err := xml.Marshal(account)
		require.NoError(t, err)

		xmlStr := string(body)
		require.Contains(t, xmlStr, "NEWAKID")
		require.Contains(t, xmlStr, "NEWSECRET")
		require.Contains(t, xmlStr, "user")
	})

	// TC-U-051: Create user request includes all required fields
	t.Run("TC-U-051_create_user_request_includes_required_fields", func(t *testing.T) {
		t.Parallel()

		account := auth.Account{
			Access: "AKID",
			Secret: "SECRET",
			Role:   "admin",
		}
		body, err := xml.Marshal(account)
		require.NoError(t, err)

		xmlStr := string(body)
		require.Contains(t, xmlStr, "AKID")
		require.Contains(t, xmlStr, "SECRET")
		require.Contains(t, xmlStr, "admin")
	})

	// TC-U-052: Delete user URL construction
	t.Run("TC-U-052_delete_user_url_construction", func(t *testing.T) {
		t.Parallel()

		var gotPath string
		var gotQuery string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotQuery = r.URL.RawQuery
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		c := newTestAdminClient(srv)
		resp, err := c.adminRequest(t.Context(), "/delete-user", map[string]string{"access": "AKID_TO_DELETE"}, nil)
		require.NoError(t, err)
		defer resp.Body.Close()

		require.Equal(t, "/delete-user", gotPath)
		require.Contains(t, gotQuery, "access=AKID_TO_DELETE")
	})

	// TC-U-053: Parse list users XML response
	t.Run("TC-U-053_parse_list_users_xml_response", func(t *testing.T) {
		t.Parallel()

		xmlBody := `<ListUserAccountsResult>
			<Accounts>
				<Access>user1-key</Access>
				<Secret>user1-secret</Secret>
				<Role>user</Role>
			</Accounts>
			<Accounts>
				<Access>user2-key</Access>
				<Secret>user2-secret</Secret>
				<Role>admin</Role>
			</Accounts>
		</ListUserAccountsResult>`

		var result auth.ListUserAccountsResult
		err := xml.Unmarshal([]byte(xmlBody), &result)
		require.NoError(t, err)
		require.Len(t, result.Accounts, 2)
		require.Equal(t, "user1-key", result.Accounts[0].Access)
		require.Equal(t, "user1-secret", result.Accounts[0].Secret)
		require.Equal(t, auth.Role("user"), result.Accounts[0].Role)
		require.Equal(t, "user2-key", result.Accounts[1].Access)
		require.Equal(t, "user2-secret", result.Accounts[1].Secret)
		require.Equal(t, auth.Role("admin"), result.Accounts[1].Role)
	})
}

func TestAdminRequest(t *testing.T) {
	t.Parallel()

	t.Run("sends_patch_with_sigv4_headers", func(t *testing.T) {
		t.Parallel()
		var gotMethod string
		var gotHeaders http.Header
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotHeaders = r.Header.Clone()
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		c := newTestAdminClient(srv)
		resp, err := c.adminRequest(t.Context(), "/list-users", nil, nil)
		require.NoError(t, err)
		defer resp.Body.Close()

		require.Equal(t, http.MethodPatch, gotMethod)
		require.NotEmpty(t, gotHeaders.Get("Authorization"))
		require.NotEmpty(t, gotHeaders.Get("X-Amz-Content-Sha256"))
		require.NotEmpty(t, gotHeaders.Get("X-Amz-Date"))
	})

	t.Run("includes_query_params", func(t *testing.T) {
		t.Parallel()
		var gotRawQuery string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotRawQuery = r.URL.RawQuery
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		c := newTestAdminClient(srv)
		resp, err := c.adminRequest(t.Context(), "/delete-user", map[string]string{"access": "testuser"}, nil)
		require.NoError(t, err)
		defer resp.Body.Close()

		require.Contains(t, gotRawQuery, "access=testuser")
	})

	t.Run("sends_body_with_content_type", func(t *testing.T) {
		t.Parallel()
		var gotContentType string
		var gotBody []byte
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotContentType = r.Header.Get("Content-Type")
			gotBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		body := []byte("<Account><Access>test</Access></Account>")
		c := newTestAdminClient(srv)
		resp, err := c.adminRequest(t.Context(), "/create-user", nil, body)
		require.NoError(t, err)
		defer resp.Body.Close()

		require.Equal(t, "application/xml", gotContentType)
		require.Equal(t, body, gotBody)
	})

	t.Run("nil_body_omits_content_type", func(t *testing.T) {
		t.Parallel()
		var gotContentType string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotContentType = r.Header.Get("Content-Type")
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		c := newTestAdminClient(srv)
		resp, err := c.adminRequest(t.Context(), "/list-buckets", nil, nil)
		require.NoError(t, err)
		defer resp.Body.Close()

		require.Empty(t, gotContentType)
	})
}

func newTestAdminClient(srv *httptest.Server) *Client {
	return &Client{
		adminEndpoint: srv.URL,
		creds:         aws.Credentials{AccessKeyID: "test", SecretAccessKey: "secret"},
		httpClient:    srv.Client(),
		region:        "us-east-1",
	}
}
