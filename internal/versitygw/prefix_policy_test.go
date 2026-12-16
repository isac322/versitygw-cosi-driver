package versitygw

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidObjectPrefix(t *testing.T) {
	t.Parallel()

	for _, prefix := range []string{"team/", "Team-a/reports.v2/", "team one/", "한/"} {
		require.True(t, ValidObjectPrefix(prefix), "%q", prefix)
	}
	for _, prefix := range []string{"", "/", "/team/", "team", "team*/", "team?/", "${team}/", `team\x/`, "team%20/", "team//", "./", "../", "team/./nested/", "team/../nested/"} {
		require.False(t, ValidObjectPrefix(prefix), "%q", prefix)
	}
}

func TestPrefixPolicyReplacesAndRemovesWholeGroup(t *testing.T) {
	t.Parallel()

	const bucket, account = "test-bucket", "target"
	const root = `{"Version":"2012-10-17","Statement":[{"Sid":"Keep","Effect":"Deny","Principal":"*","Action":["s3:DeleteObject"],"Resource":["arn:aws:s3:::test-bucket/protected/*"]}]}`
	client, store := newTestPolicyStore(t, root)
	ctx := t.Context()
	require.NoError(t, client.PutPrefixedBucketPolicy(ctx, bucket, account, AccessReadWrite, "team-a/"))
	require.NoError(t, client.PutPrefixedBucketPolicy(ctx, bucket, account, AccessReadWrite, "team-a/"))
	require.ErrorIs(t, client.PutBucketPolicy(ctx, bucket, account, AccessFull), ErrPolicyStatementConflict)

	document, writes := store.snapshot()
	require.Equal(t, []string{http.MethodPut}, writes)
	var policy struct{ Statement []json.RawMessage }
	require.NoError(t, json.Unmarshal([]byte(document), &policy))
	require.Len(t, policy.Statement, 3)
	sid := scopedStatementSID(account)
	require.JSONEq(t, `{"Sid":"`+sid+`","Effect":"Allow","Principal":{"AWS":["target"]},`+
		`"Action":["s3:GetObject","s3:GetObjectVersion","s3:GetBucketLocation","s3:PutObject","s3:DeleteObject","s3:AbortMultipartUpload","s3:ListMultipartUploadParts"],`+
		`"Resource":["arn:aws:s3:::test-bucket","arn:aws:s3:::test-bucket/team-a/*"]}`, string(policy.Statement[1]))
	require.JSONEq(t, `{"Sid":"`+sid+`-List","Effect":"Allow","Principal":{"AWS":["target"]},`+
		`"Action":["s3:ListBucket","s3:ListBucketVersions"],"Resource":["arn:aws:s3:::test-bucket"],`+
		`"Condition":{"StringLike":{"s3:prefix":["team-a/*"]}}}`, string(policy.Statement[2]))

	require.NoError(t, client.PutPrefixedBucketPolicy(ctx, bucket, account, AccessWriteOnly, "team-b/"))
	require.ErrorIs(t, client.PutBucketPolicy(ctx, bucket, account, AccessFull), ErrPolicyStatementConflict)
	document, writes = store.snapshot()
	require.Equal(t, []string{http.MethodPut, http.MethodPut}, writes)
	require.NoError(t, json.Unmarshal([]byte(document), &policy))
	require.Len(t, policy.Statement, 2)
	require.JSONEq(t, `{"Sid":"`+sid+`","Effect":"Allow","Principal":{"AWS":["target"]},`+
		`"Action":["s3:PutObject","s3:DeleteObject","s3:AbortMultipartUpload","s3:ListMultipartUploadParts"],`+
		`"Resource":["arn:aws:s3:::test-bucket/team-b/*"]}`, string(policy.Statement[1]))

	require.NoError(t, client.PutPrefixedBucketPolicy(ctx, bucket, account, AccessReadOnly, "team-b/"))
	require.NoError(t, client.RemoveBucketPolicyPrincipal(ctx, bucket, account))
	document, writes = store.snapshot()
	require.JSONEq(t, root, document)
	require.Equal(t, []string{http.MethodPut, http.MethodPut, http.MethodPut, http.MethodPut}, writes)
}

func TestPrefixGroupReadBackRequiresBothStatements(t *testing.T) {
	t.Parallel()

	const bucket, account = "test-bucket", "target"
	const prefix = "team/"
	// Simulate a gateway which returns only the data statement and discards writes.
	body := `{"Statement":[{"Sid":"` + scopedStatementSID(account) + `","Effect":"Allow",` +
		`"Principal":{"AWS":["target"]},"Action":["s3:GetObject","s3:GetObjectVersion","s3:GetBucketLocation"],` +
		`"Resource":["arn:aws:s3:::test-bucket","arn:aws:s3:::test-bucket/team/*"]}]}`
	client, store := newTestPolicyStore(t, body)
	store.mu.Lock()
	store.discardWrites = true
	store.mu.Unlock()

	ctx := t.Context()
	require.ErrorIs(t, client.PutPrefixedBucketPolicy(ctx, bucket, account, AccessReadOnly, prefix), ErrBucketPolicyNotPersisted)
	require.ErrorIs(t, client.RemoveBucketPolicyPrincipal(ctx, bucket, account), ErrBucketPolicyNotPersisted)
	document, writes := store.snapshot()
	require.Equal(t, []string{http.MethodPut, http.MethodDelete}, writes)
	require.JSONEq(t, body, document)
}

func TestPrefixRevocationSurfacesMalformedReadBack(t *testing.T) {
	t.Parallel()

	const bucket, account = "test-bucket", "target"
	body := `{"Statement":[{"Sid":"` + scopedStatementSID(account) + `","Effect":"Allow",` +
		`"Principal":{"AWS":["target"]},"Action":["s3:PutObject","s3:DeleteObject","s3:AbortMultipartUpload","s3:ListMultipartUploadParts"],` +
		`"Resource":["arn:aws:s3:::test-bucket/team/*"]}]}`
	client, store := newTestPolicyStore(t, body)
	store.mu.Lock()
	store.readBackOverride = `{"Statement":null}`
	store.mu.Unlock()

	err := client.RemoveBucketPolicyPrincipal(t.Context(), bucket, account)
	require.ErrorIs(t, err, ErrBucketPolicyNotPersisted)
	require.ErrorIs(t, err, errInvalidBucketPolicy)
}

func TestPrefixRevocationRequiresUnambiguousSIDs(t *testing.T) {
	t.Parallel()

	const bucket, account = "test-bucket", "target"
	sid := scopedStatementSID(account)
	data := `{"Sid":"` + sid + `","Effect":"Allow","Principal":{"AWS":["target"]},` +
		`"Action":["s3:GetObject","s3:GetObjectVersion","s3:GetBucketLocation"],` +
		`"Resource":["arn:aws:s3:::test-bucket","arn:aws:s3:::test-bucket/team/*"]}`
	list := `{"Sid":"` + sid + `-List","Effect":"Allow","Principal":{"AWS":["target"]},` +
		`"Action":["s3:ListBucket","s3:ListBucketVersions"],"Resource":["arn:aws:s3:::test-bucket"],` +
		`"Condition":{"StringLike":{"s3:prefix":["team/*"]}}}`
	foreignList := `{"Sid":"` + sid + `-List","Effect":"Deny","Principal":{"AWS":["target"]},` +
		`"Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::test-bucket"]}`
	for _, tc := range []struct {
		name       string
		statements string
		ambiguous  bool
	}{
		{name: "duplicate-data", statements: data + "," + list + "," + data, ambiguous: true},
		{name: "duplicate-list", statements: foreignList + "," + data + "," + list, ambiguous: true},
		{name: "data-only", statements: data},
		{name: "list-only", statements: list},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body := `{"Statement":[` + tc.statements + `]}`
			client, store := newTestPolicyStore(t, body)
			err := client.RemoveBucketPolicyPrincipal(t.Context(), bucket, account)
			document, writes := store.snapshot()
			if tc.ambiguous {
				require.ErrorIs(t, err, ErrPolicyStatementConflict)
				require.Empty(t, writes)
				require.Equal(t, body, document)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []string{http.MethodDelete}, writes)
			require.Empty(t, document)
		})
	}
}

func TestPrefixListSIDConflictPreservesUnownedStatement(t *testing.T) {
	t.Parallel()

	const bucket, account = "test-bucket", "target"
	body := `{"Statement":[{"Sid":"` + scopedStatementSID(account) + `-List","Effect":"Deny",` +
		`"Principal":{"AWS":["target"]},"Action":["s3:ListBucket"],` +
		`"Resource":["arn:aws:s3:::test-bucket"],"Condition":{"StringLike":{"s3:prefix":["team/*"]}}}]}`
	client, store := newTestPolicyStore(t, body)

	require.ErrorIs(t, client.PutPrefixedBucketPolicy(t.Context(), bucket, account, AccessReadOnly, "team/"), ErrPolicyStatementConflict)
	require.NoError(t, client.RemoveBucketPolicyPrincipal(t.Context(), bucket, account))
	document, writes := store.snapshot()
	require.Empty(t, writes)
	require.Equal(t, body, document)
}
