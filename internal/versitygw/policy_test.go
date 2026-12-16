package versitygw

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPrefixPolicyGroupPersistence(t *testing.T) {
	t.Parallel()

	const (
		bucket    = "test-bucket"
		principal = "ba-alice"
		object    = `{"Sid":"cosibaalice","Effect":"Allow","Principal":{"AWS":["ba-alice"]},"Action":["s3:GetObject"],"Resource":["arn:aws:s3:::test-bucket/team-a/*"]}`
		list      = `{"Sid":"cosibaaliceList","Effect":"Allow","Principal":{"AWS":["ba-alice"]},"Action":["s3:ListBucket","s3:ListBucketVersions"],"Resource":["arn:aws:s3:::test-bucket"],"Condition":{"StringLike":{"s3:prefix":["team-a/*"]}}}`
	)
	for _, tt := range []struct {
		name, readBack string
		partial        bool
	}{
		{"both persisted", object + "," + list, false},
		{"object only", object, true},
		{"listing only", list, true},
		{"wrong listing scope", object + "," + strings.ReplaceAll(list, "team-a/", "team-b/"), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var pending atomic.Bool
			writes := make(chan string, 1)
			client := newTestS3Client(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodGet:
					if !pending.Load() {
						writeS3Error(w, http.StatusNotFound, "NoSuchBucketPolicy", "Missing policy")
						return
					}
					_, _ = io.WriteString(w, `{"Statement":[`+tt.readBack+`]}`)
				case http.MethodPut:
					body, err := io.ReadAll(r.Body)
					if err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					select {
					case writes <- string(body):
					default:
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					pending.Store(true)
					w.WriteHeader(http.StatusNoContent)
				default:
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			})
			err := client.SetAccessPolicy(t.Context(), bucket, principal, AccessPolicy{
				Actions:      []string{"s3:GetObject"},
				Resources:    []string{"arn:aws:s3:::test-bucket/team-a/*"},
				ObjectPrefix: "team-a/",
				ListObjects:  true,
			})
			if tt.partial {
				require.ErrorIs(t, err, ErrPolicyNotPersisted)
				require.ErrorIs(t, err, ErrPolicyVerification, "partial persistence must prevent account rollback")
			} else {
				require.NoError(t, err)
			}
			require.Len(t, writes, 1)
			require.JSONEq(t, `{"Version":"2012-10-17","Statement":[`+object+`,`+list+`]}`, <-writes)
		})
	}
}

func TestMatchingSIDDoesNotOverrideForeignPolicy(t *testing.T) {
	t.Parallel()

	const (
		bucket    = "test-bucket"
		principal = "ba-alice"
		owned     = `{"Sid":"cosibaalice","Effect":"Allow","Principal":{"AWS":"ba-alice"},"Action":"s3:ListBucket","Resource":"arn:aws:s3:::test-bucket"}`
		ownedList = `{"Sid":"cosibaalice","Effect":"Allow","Principal":{"AWS":["ba-alice"]},"Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::test-bucket"]}`
		listSID   = `{"Sid":"cosibaaliceList","Effect":"Allow","Principal":{"AWS":["ba-alice"]},"Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::test-bucket"],"Condition":{"StringLike":{"s3:prefix":["team-a/*"]}}}`
	)
	for name, foreign := range map[string]string{
		"deny":                       strings.Replace(owned, `"Allow"`, `"Deny"`, 1),
		"different principal":        strings.Replace(owned, `"ba-alice"`, `"ba-bob"`, 1),
		"another AWS principal":      strings.Replace(owned, `"ba-alice"`, `["ba-alice","ba-bob"]`, 1),
		"service principal":          strings.Replace(owned, `"AWS":"ba-alice"`, `"AWS":"ba-alice","Service":"custom.example"`, 1),
		"duplicate principal":        strings.Replace(owned, `"AWS":"ba-alice"`, `"AWS":"ba-bob","AWS":"ba-alice"`, 1),
		"condition":                  strings.TrimSuffix(owned, "}") + `, "Condition": null}`,
		"not-principal":              strings.TrimSuffix(owned, "}") + `, "NotPrincipal": null}`,
		"not-action":                 strings.TrimSuffix(owned, "}") + `, "NotAction": null}`,
		"not-resource":               strings.TrimSuffix(owned, "}") + `, "notresource": null}`,
		"missing action":             strings.Replace(owned, `"Action":"s3:ListBucket",`, "", 1),
		"missing resource":           strings.Replace(owned, `,"Resource":"arn:aws:s3:::test-bucket"`, "", 1),
		"list SID action subset":     listSID,
		"list SID duplicate actions": strings.Replace(listSID, `["s3:ListBucket"]`, `["s3:ListBucket","s3:ListBucket"]`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			const prefix = `{"Statement":[`
			policy := prefix + owned + "," + foreign + "," + ownedList + `]}`
			var stored atomic.Pointer[string]
			var writes atomic.Int32
			stored.Store(&policy)
			client := newTestS3Client(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodGet:
					_, _ = io.WriteString(w, *stored.Load())
				case http.MethodPut:
					writes.Add(1)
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

			err := client.SetAccessPolicy(t.Context(), bucket, principal, AccessPolicy{
				Actions:      []string{"s3:GetObject"},
				Resources:    []string{"arn:aws:s3:::test-bucket/team-a/*"},
				ObjectPrefix: "team-a/",
				ListObjects:  true,
			})
			require.ErrorIs(t, err, ErrPolicyStatementConflict)
			require.Zero(t, writes.Load(), "grant must not write any part of the conflicting policy")

			require.NoError(t, client.RemoveAccessPolicy(t.Context(), bucket, principal))
			require.Equal(t, prefix+foreign+`]}`, *stored.Load()) //nolint:testifylint // exact preservation of the foreign statement
			require.EqualValues(t, 1, writes.Load())
		})
	}
}

func TestOversizePolicyWhenRemovingStatement(t *testing.T) {
	t.Parallel()

	const (
		owned     = `{"Sid":"cosibaalice","Effect":"Allow","Principal":{"AWS":"ba-alice"},"Action":"s3:ListBucket","Resource":"arn:aws:s3:::test-bucket"}`
		prefix    = `{"Statement":[`
		bucket    = "test-bucket"
		principal = "ba-alice"
	)
	foreign := `{"Sid":"foreign","Effect":"Allow","Principal":{"AWS":"ba-other"},"Action":"s3:GetObject","Resource":"arn:aws:s3:::test-bucket/` + strings.Repeat("x", maxPolicySize) + `"}`

	for _, grant := range []bool{false, true} {
		name := "revoke"
		if grant {
			name = "all ANY grant"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			updated := make(chan string, 1)
			client := newTestS3Client(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodGet:
					_, _ = io.WriteString(w, prefix+owned+","+foreign+`]}`)
				case http.MethodPut:
					body, err := io.ReadAll(r.Body)
					if err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					updated <- string(body)
					w.WriteHeader(http.StatusNoContent)
				default:
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			})

			if grant {
				require.ErrorIs(t, client.SetAccessPolicy(t.Context(), bucket, principal, AccessPolicy{}), ErrPolicyTooLarge)
				require.Empty(t, updated, "grant must not PUT an oversized policy")
				return
			}

			require.NoError(t, client.RemoveAccessPolicy(t.Context(), bucket, principal))
			require.Len(t, updated, 1)
			require.Equal(t, prefix+foreign+`]}`, <-updated) //nolint:testifylint // exact preservation of the foreign statement
		})
	}
}

func TestPolicySizePreflightUsesCompactBytes(t *testing.T) {
	t.Parallel()

	const (
		bucket    = "test-bucket"
		principal = "ba-alice"
		statement = `{"Sid":"cosibaalice","Effect":"Allow","Principal":{"AWS":["ba-alice"]},"Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::test-bucket"]}`
		template  = `{"Padding":"%s","Statement":[%s]}`
	)
	for _, size := range []int{20480, 20481} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			t.Parallel()

			padding := strings.Repeat("x", size-len(fmt.Sprintf(template, "", statement)))
			policy := strings.Repeat(" ", 512) + fmt.Sprintf(template, padding, "")
			var stored atomic.Pointer[string]
			var writes atomic.Int32
			stored.Store(&policy)
			client := newTestS3Client(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodGet:
					_, _ = io.WriteString(w, *stored.Load())
				case http.MethodPut:
					writes.Add(1)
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

			err := client.SetAccessPolicy(t.Context(), bucket, principal, AccessPolicy{
				Actions: []string{"s3:ListBucket"}, Resources: []string{"arn:aws:s3:::test-bucket"},
			})
			if size > maxPolicySize {
				require.ErrorIs(t, err, ErrPolicyTooLarge)
				require.Zero(t, writes.Load())
				return
			}
			require.NoError(t, err)
			require.EqualValues(t, 1, writes.Load())
			require.Greater(t, len(*stored.Load()), maxPolicySize, "the original policy's whitespace must be preserved")
		})
	}
}
