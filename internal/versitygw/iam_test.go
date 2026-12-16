package versitygw

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIAMQueryOwnership(t *testing.T) {
	t.Parallel()
	for _, path := range []string{IAMUserPath, "/operator/"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if err := r.ParseForm(); err != nil {
					t.Errorf("parse IAM form: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if r.Method != http.MethodPost || r.Form.Get("Version") != "2010-05-08" || r.Form.Get("UserName") != "ba-test" ||
					!strings.Contains(r.Header.Get("Authorization"), "/us-east-1/iam/aws4_request") {
					t.Error("IAM request did not use the expected Query form and SigV4 credential scope")
				}
				switch r.Form.Get("Action") {
				case "CreateUser":
					if r.Form.Get("Path") != IAMUserPath {
						t.Error("CreateUser did not set the driver ownership path")
					}
					w.WriteHeader(http.StatusConflict)
					_, _ = io.WriteString(w, "<ErrorResponse><Error><Code>EntityAlreadyExists</Code></Error></ErrorResponse>")
				case "GetUser":
					_, _ = fmt.Fprintf(w, "<GetUserResponse><GetUserResult><User><UserName>ba-test</UserName><Path>%s</Path><Arn>arn:aws:iam::000000000000:user%sba-test</Arn></User></GetUserResult></GetUserResponse>", path, path)
				default:
					t.Error("unexpected IAM operation")
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(backend.Close)
			client := NewIAMClient(backend.URL, "iam-admin", "test-iam-secret")
			user, err := client.EnsureIAMUser(t.Context(), "ba-test", IAMUserPath)
			if path == IAMUserPath {
				require.NoError(t, err)
				require.Equal(t, "arn:aws:iam::000000000000:user/versitygw-cosi-driver/ba-test", user.ARN)
			} else {
				require.ErrorIs(t, err, ErrUserConflict)
			}
			require.EqualValues(t, 2, requests.Load())
		})
	}
}

func TestIAMInlinePolicyCompactedByteLimit(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse IAM form: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Form.Get("Action") != "PutUserPolicy" || len(r.Form.Get("PolicyDocument")) != 2048 || strings.Contains(r.Form.Get("PolicyDocument"), "\n") {
			t.Error("IAM did not receive the compacted 2048-byte policy")
		}
	}))
	t.Cleanup(backend.Close)
	client := NewIAMClient(backend.URL, "key", "test-secret")
	policy := func(size int) []byte { return []byte("{\n \"x\": \"" + strings.Repeat("a", size-8) + "\"\n}") }
	require.ErrorIs(t, client.PutIAMUserInlinePolicy(t.Context(), "ba-test", "driver", policy(2049)), ErrPolicyTooLarge)
	require.Zero(t, requests.Load())
	require.NoError(t, client.PutIAMUserInlinePolicy(t.Context(), "ba-test", "driver", policy(2048)))
	require.EqualValues(t, 1, requests.Load())
}

func TestIAMCreateAccessKeyDoesNotFollowRedirect(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/retry", http.StatusTemporaryRedirect)
			return
		}
		t.Error("non-idempotent IAM request was replayed")
	}))
	t.Cleanup(backend.Close)
	client := NewIAMClient(backend.URL, "key", "test-secret")
	_, _, err := client.CreateIAMAccessKey(t.Context(), "ba-test")
	require.Error(t, err)
	require.EqualValues(t, 1, requests.Load())
}
