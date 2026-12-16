package versitygw

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	smithy "github.com/aws/smithy-go"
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
			name: "empty_region_omits_location_constraint",
		},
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

func TestBucketErrorMapping(t *testing.T) {
	t.Parallel()

	const bucket = "test-bucket"
	tests := []struct {
		name    string
		call    func(*Client, context.Context, string) error
		status  int
		code    string
		want    error
		wantErr bool
	}{
		{name: "create_owned", call: (*Client).CreateBucket, status: http.StatusConflict, code: "BucketAlreadyOwnedByYou"},
		{name: "create_foreign", call: (*Client).CreateBucket, status: http.StatusConflict, code: "BucketAlreadyExists", want: ErrBucketAlreadyExists},
		{name: "create_invalid", call: (*Client).CreateBucket, status: http.StatusBadRequest, code: "InvalidBucketName", wantErr: true},
		{name: "head_missing", call: (*Client).HeadBucket, status: http.StatusNotFound, want: ErrNoSuchBucket},
		{name: "head_forbidden", call: (*Client).HeadBucket, status: http.StatusForbidden, want: ErrPermissionDenied},
		{name: "delete_missing", call: (*Client).DeleteBucket, status: http.StatusNotFound, code: "NoSuchBucket"},
		{name: "delete_not_found", call: (*Client).DeleteBucket, status: http.StatusNotFound, code: "NotFound"},
		{name: "delete_bare_404", call: (*Client).DeleteBucket, status: http.StatusNotFound},
		{name: "delete_nonempty", call: (*Client).DeleteBucket, status: http.StatusConflict, code: "BucketNotEmpty", want: ErrBucketNotEmpty},
		{name: "delete_owner_mismatch", call: (*Client).DeleteBucket, status: http.StatusForbidden, code: "AccessDenied", want: ErrPermissionDenied},
		{name: "delete_bare_403", call: (*Client).DeleteBucket, status: http.StatusForbidden, want: ErrPermissionDenied},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			wantOwner := ""
			if strings.HasPrefix(tt.name, "delete_") {
				wantOwner = "test-admin"
			}
			owners := make(chan string, 1)
			c := newTestS3Client(t, func(w http.ResponseWriter, r *http.Request) {
				select {
				case owners <- r.Header.Get("X-Amz-Expected-Bucket-Owner"):
				default:
				}
				writeS3Error(w, tt.status, tt.code, tt.code)
			})

			err := tt.call(c, t.Context(), bucket)
			switch {
			case tt.want != nil:
				require.ErrorIs(t, err, tt.want)
			case tt.wantErr:
				require.Error(t, err)
				require.NotErrorIs(t, err, ErrNoSuchBucket)
				require.NotErrorIs(t, err, ErrBucketAlreadyExists)
				if tt.code != "" {
					var apiErr smithy.APIError
					require.ErrorAs(t, err, &apiErr)
					require.Equal(t, tt.code, apiErr.ErrorCode())
				}
			default:
				require.NoError(t, err)
			}
			require.Len(t, owners, 1)
			require.Equal(t, wantOwner, <-owners)
		})
	}
}

func TestS3CredentialAndPermissionErrors(t *testing.T) {
	t.Parallel()

	const bucket = "test-bucket"
	for name, call := range map[string]func(*Client, context.Context) error{
		"create": func(c *Client, ctx context.Context) error { return c.CreateBucket(ctx, bucket) },
		"delete": func(c *Client, ctx context.Context) error { return c.DeleteBucket(ctx, bucket) },
		"get policy": func(c *Client, ctx context.Context) error {
			_, err := c.getBucketPolicy(ctx, bucket)
			return err
		},
		"put policy":    func(c *Client, ctx context.Context) error { return c.putBucketPolicy(ctx, bucket, "{}") },
		"delete policy": func(c *Client, ctx context.Context) error { return c.deleteBucketPolicy(ctx, bucket) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for _, tt := range []struct {
				name, code string
				status     int
				want       error
			}{
				{"unknown key", "InvalidAccessKeyId", http.StatusForbidden, ErrGatewayAuth},
				{"invalid signature", "SignatureDoesNotMatch", http.StatusForbidden, ErrGatewayAuth},
				{"invalid token", "InvalidToken", http.StatusBadRequest, ErrGatewayAuth},
				{"expired token", "ExpiredToken", http.StatusBadRequest, ErrGatewayAuth},
				{"access denied", "AccessDenied", http.StatusForbidden, ErrPermissionDenied},
				{"bare forbidden", "", http.StatusForbidden, ErrPermissionDenied},
			} {
				t.Run(tt.name, func(t *testing.T) {
					t.Parallel()

					client := newTestS3Client(t, func(w http.ResponseWriter, _ *http.Request) {
						writeS3Error(w, tt.status, tt.code, "gateway response")
					})
					require.ErrorIs(t, call(client, t.Context()), tt.want)
				})
			}
		})
	}
}

func TestStatementSID(t *testing.T) {
	t.Parallel()

	require.Equal(t, "cosibaAz09", StatementSID("ba-A.z_0/9 ñ中🙂"))
	require.Equal(t, "cosi", StatementSID("+- /"))
}

func TestSetAccessPolicyPreservesPolicy(t *testing.T) {
	t.Parallel()

	const (
		bucket    = "test-bucket"
		principal = "ba-alice"
		before    = "{\n \"\\u0049d\" : \"ops <team>\", \"Version\" : \"2012-10-17\", \"Statement\" : "
		after     = ",\n \"Extensions\" : { \"weight\" : 1e+04, \"unicode\" : \"\\u0041\" }\n}"
		foreign   = `{ "Sid" : "operator", "Effect" : "Allow", "Principal" : {"AWS":"ba-alice"}, "Action" : "s3:ListBucket", "Resource" : "arn:aws:s3:::test-bucket", "Condition" : { "StringLike" : { "s3:prefix" : "team/<raw>/*" } } }`
		old       = `{"Sid":"cosibaalice","Effect":"Allow","Principal":{"AWS":["ba-alice"]},"Action":["s3:GetObject"],"Resource":["arn:aws:s3:::test-bucket/*"]}`
		other     = `{"sid":"cosibaalice", "Effect":"Deny","Principal":"*","Action":"s3:DeleteObject","Resource":"arn:aws:s3:::test-bucket/*"}`
		numeric   = `{ "Sid" : 123, "Effect" : "Allow", "Principal" : {"AWS":"ba-alice"}, "Action" : "s3:ListBucket", "Resource" : "arn:aws:s3:::test-bucket" }`
		nullSID   = `{ "Sid" : null, "Effect" : "Allow", "Principal" : {"AWS":"ba-alice"}, "Action" : "s3:GetObject", "Resource" : "arn:aws:s3:::test-bucket/*" }`
	)
	initial := before + "[" + foreign + "," + old + "," + other + "," + numeric + "," + nullSID + "," + old + "]" + after
	var stored atomic.Pointer[string]
	var putCount atomic.Int32
	stored.Store(&initial)
	c := newTestS3Client(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_, _ = io.WriteString(w, *stored.Load())
		case http.MethodPut:
			putCount.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			updated := string(body)
			stored.Store(&updated)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	require.NoError(t, c.SetAccessPolicy(t.Context(), bucket, principal, AccessPolicy{
		Actions: []string{"s3:PutObject"}, Resources: []string{"arn:aws:s3:::test-bucket/*"},
	}))
	require.EqualValues(t, 1, putCount.Load())
	updated := *stored.Load()
	require.Contains(t, updated, before+"[")
	require.Contains(t, updated, "]"+after)

	var policy struct {
		Statement []json.RawMessage
	}
	require.NoError(t, json.Unmarshal([]byte(updated), &policy))
	require.Len(t, policy.Statement, 5)
	require.Equal(t, foreign, string(policy.Statement[0])) //nolint:testifylint // byte-for-byte preservation is the property under test
	require.JSONEq(t, `{"Sid":"cosibaalice","Effect":"Allow","Principal":{"AWS":["ba-alice"]},"Action":["s3:PutObject"],"Resource":["arn:aws:s3:::test-bucket/*"]}`, string(policy.Statement[1]))
	require.Equal(t, other, string(policy.Statement[2]))   //nolint:testifylint // byte-for-byte preservation is the property under test
	require.Equal(t, numeric, string(policy.Statement[3])) //nolint:testifylint // byte-for-byte preservation is the property under test
	require.Equal(t, nullSID, string(policy.Statement[4])) //nolint:testifylint // byte-for-byte preservation is the property under test
}

func TestSetAccessPolicyVerifiesPersistence(t *testing.T) {
	t.Parallel()

	const (
		bucket    = "test-bucket"
		principal = "ba-alice"
		statement = `{"Sid":"cosibaalice","Effect":"Allow","Principal":{"AWS":["ba-alice"]},"Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::test-bucket"]}`
		foreign   = `{"Sid":"operator","Effect":"Allow","Principal":{"AWS":["ba-other"]},"Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::test-bucket"]}`
		exact     = `{"Statement":[` + statement + `]}`
	)
	tests := []struct {
		name         string
		readBack     string
		code         string
		status       int
		replay       bool
		notPersisted bool
		unverified   bool
	}{
		{name: "changed_grant", readBack: exact},
		{name: "reformatted_statement", readBack: `{"Statement":[{ "Action" : ["s3:ListBucket"], "Sid" : "cosibaalice", "Resource" : ["arn:aws:s3:::test-bucket"], "Principal" : {"AWS":["ba-alice"]}, "Effect" : "Allow" }]}`},
		{name: "exact_replay", replay: true},
		{name: "no_policy", status: http.StatusNotFound, code: "NoSuchBucketPolicy", notPersisted: true},
		{name: "missing_statement", readBack: `{"Statement":[]}`, notPersisted: true},
		{name: "foreign_principal_only", readBack: `{"Statement":[` + foreign + `]}`, notPersisted: true},
		{name: "missing_sid", readBack: `{"Statement":[` + foreign + `,` + strings.Replace(statement, `"Sid":"cosibaalice",`, "", 1) + `]}`, notPersisted: true, unverified: true},
		{name: "altered_sid", readBack: `{"Statement":[{"Sid":"changed","Effect":"Allow","principal":{"aws":"ba-alice"},"Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::test-bucket"]}]}`, notPersisted: true, unverified: true},
		{name: "malformed_principal", readBack: `{"Statement":[{"Principal":{"AWS":42}}]}`, unverified: true},
		{name: "changed_statement", readBack: strings.Replace(exact, "s3:ListBucket", "s3:GetBucketLocation", 1), notPersisted: true, unverified: true},
		{name: "added_condition", readBack: strings.Replace(exact, `"Effect":"Allow"`, `"Effect":"Allow","Condition":{"StringEquals":{"s3:prefix":"example"}}`, 1), notPersisted: true, unverified: true},
		{name: "duplicate_statement", readBack: `{"Statement":[` + statement + `,` + statement + `]}`, notPersisted: true, unverified: true},
		{name: "malformed_statement", readBack: `{"Statement":[` + statement + `,"bad"]}`, unverified: true},
		{name: "read_back_error", status: http.StatusForbidden, code: "AccessDenied", unverified: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			methods := make(chan string, 4)
			var firstRead atomic.Bool
			c := newTestS3Client(t, func(w http.ResponseWriter, r *http.Request) {
				select {
				case methods <- r.Method:
				default:
					t.Error("unexpected extra policy request", r.Method)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch r.Method {
				case http.MethodGet:
					if !firstRead.Swap(true) {
						if tt.replay {
							_, _ = io.WriteString(w, exact)
						} else {
							writeS3Error(w, http.StatusNotFound, "NoSuchBucketPolicy", "Missing policy")
						}
						return
					}
					if tt.code != "" {
						writeS3Error(w, tt.status, tt.code, tt.code)
						return
					}
					_, _ = io.WriteString(w, tt.readBack)
				case http.MethodPut:
					w.WriteHeader(http.StatusNoContent)
				default:
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			})

			err := c.SetAccessPolicy(t.Context(), bucket, principal, AccessPolicy{
				Actions: []string{"s3:ListBucket"}, Resources: []string{"arn:aws:s3:::test-bucket"},
			})
			switch {
			case tt.notPersisted:
				require.ErrorIs(t, err, ErrPolicyNotPersisted)
			case tt.unverified:
				require.NotErrorIs(t, err, ErrPolicyNotPersisted)
			default:
				require.NoError(t, err)
			}
			if tt.unverified {
				require.ErrorIs(t, err, ErrPolicyVerification)
			} else {
				require.NotErrorIs(t, err, ErrPolicyVerification)
			}
			if tt.status == http.StatusForbidden {
				var apiErr smithy.APIError
				require.ErrorAs(t, err, &apiErr)
				require.Equal(t, tt.code, apiErr.ErrorCode())
			}

			wantMethods := []string{http.MethodGet, http.MethodPut, http.MethodGet}
			if tt.replay {
				wantMethods = wantMethods[:1]
			}
			require.Len(t, methods, len(wantMethods))
			for _, method := range wantMethods {
				require.Equal(t, method, <-methods)
			}
		})
	}
}

func TestAccessStatementRejectsInvalidPolicyOnGrantOnly(t *testing.T) {
	t.Parallel()

	const bucket, principal = "test-bucket", "ba-alice"
	tests := []struct {
		name string
		body string
	}{
		{name: "invalid_json", body: `{"Statement":[`},
		{name: "malformed_statement", body: `{"Statement":["bad"]}`},
		{name: "missing_statement_array", body: `{"Version":"2012-10-17"}`},
		{name: "trailing_data", body: `{"Statement":[]} true`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var writes atomic.Int64
			c := newTestS3Client(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					writes.Add(1)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				_, _ = io.WriteString(w, tt.body)
			})

			require.ErrorIs(t, c.SetAccessPolicy(t.Context(), bucket, principal, AccessPolicy{
				Actions: []string{"s3:ListBucket"}, Resources: []string{"arn:aws:s3:::test-bucket"},
			}), ErrInvalidPolicy)
			require.ErrorIs(t, c.SetAccessPolicy(t.Context(), bucket, principal, AccessPolicy{}), ErrInvalidPolicy)
			require.NoError(t, c.RemoveAccessPolicy(t.Context(), bucket, principal))
			require.Zero(t, writes.Load(), "invalid policies must remain unchanged")
		})
	}
}

func TestRemoveAccessPolicyDeletesEmptyPolicy(t *testing.T) {
	t.Parallel()

	for _, setWithoutActions := range []bool{false, true} {
		t.Run(fmt.Sprintf("set_without_actions_%t", setWithoutActions), func(t *testing.T) {
			t.Parallel()

			methods := make(chan string, 3)
			c := newTestS3Client(t, func(w http.ResponseWriter, r *http.Request) {
				methods <- r.Method
				switch r.Method {
				case http.MethodGet:
					_, _ = io.WriteString(w, `{"Version":"2012-10-17","Statement":[{"Sid":"cosibaalice","Effect":"Allow","Principal":{"AWS":["ba-alice"]},"Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::test-bucket"]}]}`)
				case http.MethodDelete:
					w.WriteHeader(http.StatusNoContent)
				default:
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			})

			if setWithoutActions {
				require.NoError(t, c.SetAccessPolicy(t.Context(), "test-bucket", "ba-alice", AccessPolicy{}))
			} else {
				require.NoError(t, c.RemoveAccessPolicy(t.Context(), "test-bucket", "ba-alice"))
			}
			require.Len(t, methods, 2)
			require.Equal(t, http.MethodGet, <-methods)
			require.Equal(t, http.MethodDelete, <-methods)
		})
	}
}

func TestAccessStatementMissingBucketAndPolicy(t *testing.T) {
	t.Parallel()

	for _, code := range []string{"NoSuchBucket", "NoSuchBucketPolicy", "missing_statement"} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()

			c := newTestS3Client(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				if code == "missing_statement" {
					_, _ = io.WriteString(w, `{"Version":"2012-10-17","Statement":[{"Sid":"other","Effect":"Allow","Principal":{"AWS":["ba-alice"]},"Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::test-bucket"]}]}`)
					return
				}
				writeS3Error(w, http.StatusNotFound, code, code)
			})

			require.NoError(t, c.RemoveAccessPolicy(t.Context(), "test-bucket", "ba-alice"))
			if code == "NoSuchBucket" {
				err := c.SetAccessPolicy(t.Context(), "test-bucket", "ba-alice", AccessPolicy{
					Actions: []string{"s3:ListBucket"}, Resources: []string{"arn:aws:s3:::test-bucket"},
				})
				require.ErrorIs(t, err, ErrNoSuchBucket)
			}
		})
	}
}

func TestSetAccessPolicyTooLarge(t *testing.T) {
	t.Parallel()

	const sizeMessage = "Normalized policy document exceeds the maximum allowed size of 20480 bytes"
	tests := []struct {
		name, code, message string
		tooLarge            bool
	}{
		{name: "size_limit", code: "MalformedPolicy", message: sizeMessage, tooLarge: true},
		{name: "other_malformed_policy", code: "MalformedPolicy", message: "Policy has invalid action"},
		{name: "unrelated_code", code: "InvalidRequest", message: sizeMessage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := newTestS3Client(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodGet:
					writeS3Error(w, http.StatusNotFound, "NoSuchBucketPolicy", "The bucket policy does not exist")
				case http.MethodPut:
					writeS3Error(w, http.StatusBadRequest, tt.code, tt.message)
				default:
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			})

			err := c.SetAccessPolicy(t.Context(), "test-bucket", "ba-alice", AccessPolicy{
				Actions: []string{"s3:ListBucket"}, Resources: []string{"arn:aws:s3:::test-bucket"},
			})
			if tt.tooLarge {
				require.ErrorIs(t, err, ErrPolicyTooLarge)
			} else {
				require.Error(t, err)
				require.NotErrorIs(t, err, ErrPolicyTooLarge)
			}
			var apiErr smithy.APIError
			require.ErrorAs(t, err, &apiErr)
			require.Equal(t, tt.message, apiErr.ErrorMessage())
		})
	}
}

func newTestS3Client(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return NewClient(srv.URL, srv.URL, "test-admin", "test-secret")
}

func writeS3Error(w http.ResponseWriter, status int, code, message string) {
	if code != "" {
		w.Header().Set("Content-Type", "application/xml")
	}
	w.WriteHeader(status)
	if code != "" {
		_ = xml.NewEncoder(w).Encode(apiErrorResponse{Code: code, Message: message})
	}
}

func TestParseAdminError(t *testing.T) {
	t.Parallel()

	c := &Client{}

	tests := []struct {
		name       string
		statusCode int
		body       string
		operation  string
		wantSub    string
	}{
		{
			name:       "xml_error_with_code_and_message",
			statusCode: http.StatusBadRequest,
			body:       `<Error><Code>InvalidBucketName</Code><Message>bucket name is invalid</Message></Error>`,
			operation:  "create bucket",
			wantSub:    "InvalidBucketName: bucket name is invalid",
		},
		{
			name:       "xml_error_includes_operation",
			statusCode: http.StatusConflict,
			body:       `<Error><Code>BucketAlreadyExists</Code><Message>exists</Message></Error>`,
			operation:  "create bucket",
			wantSub:    "create bucket: BucketAlreadyExists",
		},
		{
			name:       "non_xml_body_shows_status",
			statusCode: http.StatusInternalServerError,
			body:       "internal server error",
			operation:  "list users",
			wantSub:    "unexpected status 500",
		},
		{
			name:       "non_xml_body_includes_raw_body",
			statusCode: http.StatusInternalServerError,
			body:       "something went wrong",
			operation:  "list users",
			wantSub:    "something went wrong",
		},
		{
			name:       "empty_body",
			statusCode: http.StatusForbidden,
			body:       "",
			operation:  "delete user",
			wantSub:    "unexpected status 403",
		},
		{
			name:       "xml_without_code_falls_back",
			statusCode: http.StatusBadGateway,
			body:       `<Error><Message>no code field</Message></Error>`,
			operation:  "test op",
			wantSub:    "unexpected status 502",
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
			require.Contains(t, err.Error(), tt.wantSub)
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
