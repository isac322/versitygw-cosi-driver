package integration

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/stretchr/testify/require"
	"github.com/versity/versitygw/auth"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/integration/testutil"
	"github.com/isac322/versitygw-cosi-driver/internal/driver"
	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

// C1: Retrying a grant keeps one user, one principal, and the original secret.
func TestAlpha1_QA01_GrantReplayKeepsCredentials(t *testing.T) {
	t.Parallel()
	srv, gw := newTestServer(t)
	const bucket = "qa-grant-replay"
	const name = "ba-cca7e3b5-af46-4cf4-9c1c-ec04fb531b3a"
	createAlpha1Bucket(t, srv, bucket)

	first := grantAlpha1Access(t, srv, bucket, name)
	second := grantAlpha1Access(t, srv, bucket, name)
	require.Equal(t, name, first.GetAccountId())
	require.Equal(t, first.GetAccountId(), second.GetAccountId())
	firstSecret := alpha1Secrets(t, first)["accessSecretKey"]
	require.Equal(t, firstSecret, alpha1Secrets(t, second)["accessSecretKey"])
	requireAlpha1OnlyUser(t, gw, name, firstSecret, auth.RoleUser)

	policy := readAlpha1Policy(t, alpha1AdminS3(t, gw), bucket)
	require.Equal(t, 1, alpha1PrincipalCount(policy, name))
	putAlpha1Object(t, alpha1GrantS3(t, first), bucket, "first.txt")
	putAlpha1Object(t, alpha1GrantS3(t, second), bucket, "second.txt")
}

// C1: A pre-existing user supplies the secret for a grant with the same name.
func TestAlpha1_QA02_GrantReusesExistingUser(t *testing.T) {
	t.Parallel()
	srv, gw := newTestServer(t)
	const bucket = "qa-existing-user"
	const name = "ba-existing-user"
	createAlpha1Bucket(t, srv, bucket)
	createAlpha1User(t, gw, name, auth.RoleUser)

	grant := grantAlpha1Access(t, srv, bucket, name)
	require.Equal(t, name, grant.GetAccountId())
	require.Equal(t, alpha1SeedSecret, alpha1Secrets(t, grant)["accessSecretKey"])
	requireAlpha1OnlyUser(t, gw, name, alpha1SeedSecret, auth.RoleUser)
	putAlpha1Object(t, alpha1GrantS3(t, grant), bucket, "existing.txt")
}

// C1: A conflicting userplus account and the existing bucket policy stay unchanged.
func TestAlpha1_QA03_GrantRejectsPrivilegedAccount(t *testing.T) {
	t.Parallel()
	srv, gw := newTestServer(t)
	const bucket = "qa-privileged-user"
	const name = "ba-privileged-user"
	createAlpha1Bucket(t, srv, bucket)
	createAlpha1User(t, gw, name, auth.RoleUserPlus)
	admin := alpha1AdminS3(t, gw)
	policy := alpha1ConditionalPolicy(bucket, map[string]any{"AWS": name})
	putAlpha1Policy(t, admin, bucket, policy)

	_, err := srv.DriverGrantBucketAccess(t.Context(), alpha1GrantRequest(bucket, name))
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
	requireAlpha1OnlyUser(t, gw, name, alpha1SeedSecret, auth.RoleUserPlus)
	require.Equal(t, policy, readAlpha1Policy(t, admin, bucket))
}

// C2: A bucket deleted outside the driver does not prevent account cleanup.
func TestAlpha1_QA05_RevokeAfterBucketDeletion(t *testing.T) {
	t.Parallel()
	srv, gw := newTestServer(t)
	const bucket = "qa-deleted-bucket"
	createAlpha1Bucket(t, srv, bucket)
	grant := grantAlpha1Access(t, srv, bucket, "ba-deleted-bucket")

	_, err := alpha1AdminS3(t, gw).DeleteBucket(t.Context(), &s3.DeleteBucketInput{Bucket: aws.String(bucket)})
	require.NoError(t, err)
	require.True(t, containsUser(listAlpha1Users(t, gw), grant.GetAccountId()))

	revokeAlpha1Access(t, srv, bucket, grant.GetAccountId())
	require.Empty(t, listAlpha1Users(t, gw))
}

// Regression: Revoking an already-removed account and principal succeeds.
func TestAlpha1_QA06_RevokeReplaySucceeds(t *testing.T) {
	t.Parallel()
	srv, gw := newTestServer(t)
	const bucket = "qa-revoke-replay"
	createAlpha1Bucket(t, srv, bucket)
	grant := grantAlpha1Access(t, srv, bucket, "ba-revoke-replay")

	revokeAlpha1Access(t, srv, bucket, grant.GetAccountId())
	revokeAlpha1Access(t, srv, bucket, grant.GetAccountId())
	require.Empty(t, listAlpha1Users(t, gw))
	requireAlpha1PolicyError(t, alpha1AdminS3(t, gw), bucket, "NoSuchBucketPolicy")
}

// C3: Grant preserves a foreign policy's JSON and its source IP restriction.
func TestAlpha1_QA07_GrantPreservesConditionalPolicy(t *testing.T) {
	t.Parallel()
	checkAlpha1GrantPreservesPolicy(t, map[string]any{"AWS": alpha1Reader})
}

// C3: Grant preserves a foreign policy with a bare wildcard Principal.
func TestAlpha1_QA07_GrantPreservesWildcardPrincipal(t *testing.T) {
	t.Parallel()
	checkAlpha1GrantPreservesPolicy(t, "*")
}

// C3: Revoke removes the driver's grant but leaves a foreign reference to the same user intact.
func TestAlpha1_QA08_RevokePreservesForeignStatement(t *testing.T) {
	t.Parallel()
	srv, gw := newTestServer(t)
	const bucket = "qa-revoke-foreign-policy"
	createAlpha1Bucket(t, srv, bucket)
	grant := grantAlpha1Access(t, srv, bucket, "ba-revoke-foreign-policy")
	admin := alpha1AdminS3(t, gw)

	foreign := alpha1ConditionalPolicy(bucket, map[string]any{"AWS": grant.GetAccountId()})
	statements := readAlpha1Policy(t, admin, bucket).Statements
	statements = append(statements, foreign.Statements...)
	combined := foreign
	combined.Statements = statements
	putAlpha1Policy(t, admin, bucket, combined)

	revokeAlpha1Access(t, srv, bucket, grant.GetAccountId())
	require.Equal(t, foreign, readAlpha1Policy(t, admin, bucket))
	require.Empty(t, listAlpha1Users(t, gw))
}

// Regression: Revoke still removes individual principals from a 0.7.0 policy.
func TestAlpha1_QA09_RevokeLegacySharedPolicy(t *testing.T) {
	t.Parallel()
	srv, gw := newTestServer(t)
	const bucket = "qa-legacy-policy"
	const first = "ba-0123abcd"
	const second = "ba-4567efab"
	createAlpha1Bucket(t, srv, bucket)
	createAlpha1User(t, gw, first, auth.RoleUser)
	createAlpha1User(t, gw, second, auth.RoleUser)
	admin := alpha1AdminS3(t, gw)

	statement := map[string]any{
		"Effect":    "Allow",
		"Principal": map[string]any{"AWS": []any{first, second}},
		"Action":    "s3:*",
		"Resource":  []any{"arn:aws:s3:::" + bucket, "arn:aws:s3:::" + bucket + "/*"},
	}
	policy := alpha1Policy{Version: "2012-10-17", Statements: []map[string]any{statement}}
	putAlpha1Policy(t, admin, bucket, policy)

	revokeAlpha1Access(t, srv, bucket, first)
	statement["Principal"] = map[string]any{"AWS": []any{second}}
	require.Equal(t, policy, readAlpha1Policy(t, admin, bucket))
	requireAlpha1OnlyUser(t, gw, second, alpha1SeedSecret, auth.RoleUser)
	putAlpha1Object(t, newUserS3Client(t, gw.Endpoint, second, alpha1SeedSecret), bucket, "remaining.txt")

	revokeAlpha1Access(t, srv, bucket, second)
	requireAlpha1PolicyError(t, admin, bucket, "NoSuchBucketPolicy")
	require.Empty(t, listAlpha1Users(t, gw))
}

// C3: Concurrent grants on the same bucket leave all returned credentials usable.
func TestAlpha1_QA10_ConcurrentGrantsKeepEveryPrincipal(t *testing.T) {
	t.Parallel()
	srv, _ := newTestServer(t)
	const bucket = "qa-concurrent-grants"
	createAlpha1Bucket(t, srv, bucket)

	const count = 8
	type result struct {
		grant *cosi.DriverGrantBucketAccessResponse
		err   error
	}
	var results [count]result
	var ready, finished sync.WaitGroup
	start := make(chan struct{})
	ready.Add(count)
	ctx := t.Context()
	for i := range results {
		finished.Go(func() {
			ready.Done()
			<-start
			results[i].grant, results[i].err = srv.DriverGrantBucketAccess(ctx, alpha1GrantRequest(bucket, "ba-concurrent-"+strconv.Itoa(i)))
		})
	}
	ready.Wait()
	close(start)
	finished.Wait()

	for i, result := range results {
		require.NoError(t, result.err, "grant %d", i)
		putAlpha1Object(t, alpha1GrantS3(t, result.grant), bucket, "object-"+strconv.Itoa(i))
	}
}

// C5: Create reports a foreign bucket name as taken, without breaking owned replays.
func TestAlpha1_QA12_CreateRejectsForeignBucket(t *testing.T) {
	t.Parallel()
	srv, gw := newTestServer(t)
	const bucket = "qa-foreign-create"
	foreign := createAlpha1ForeignBucket(t, gw, bucket)

	_, err := srv.DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{Name: bucket})
	require.Equal(t, codes.AlreadyExists, status.Code(err), "%v", err)
	requireAlpha1BucketOwner(t, foreign, bucket, alpha1ForeignOwner)

	first := createAlpha1Bucket(t, srv, "qa-owned-create")
	require.Equal(t, first, createAlpha1Bucket(t, srv, "qa-owned-create"))
}

// C5: Delete leaves a foreign bucket intact and succeeds for owned or missing buckets.
func TestAlpha1_QA13_DeleteRejectsForeignBucket(t *testing.T) {
	t.Parallel()
	srv, gw := newTestServer(t)
	const bucket = "qa-foreign-delete"
	foreign := createAlpha1ForeignBucket(t, gw, bucket)

	_, err := srv.DriverDeleteBucket(t.Context(), &cosi.DriverDeleteBucketRequest{BucketId: bucket})
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
	requireAlpha1BucketOwner(t, foreign, bucket, alpha1ForeignOwner)

	owned := createAlpha1Bucket(t, srv, "qa-owned-delete")
	req := &cosi.DriverDeleteBucketRequest{BucketId: owned}
	_, err = srv.DriverDeleteBucket(t.Context(), req)
	require.NoError(t, err)
	requireAlpha1PolicyError(t, alpha1AdminS3(t, gw), owned, "NoSuchBucket")
	_, err = srv.DriverDeleteBucket(t.Context(), req)
	require.NoError(t, err)
}

// C7: Grant fails when the gateway discards the policy and removes the newly created user.
func TestAlpha1_QA14_GrantRollsBackWhenPolicyIsNotStored(t *testing.T) {
	t.Parallel()
	srv, gw := newAlpha1NoMetaServer(t)
	const bucket = "qa-nometa-grant"
	createAlpha1Bucket(t, srv, bucket)

	_, err := srv.DriverGrantBucketAccess(t.Context(), alpha1GrantRequest(bucket, "ba-nometa-grant"))
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
	require.Empty(t, listAlpha1Users(t, gw))
	requireAlpha1PolicyError(t, alpha1AdminS3(t, gw), bucket, "NoSuchBucketPolicy")
}

// Regression: A normal POSIX grant succeeds and authorizes writes.
func TestAlpha1_QA15_GrantWorksWithPolicyStorage(t *testing.T) {
	t.Parallel()
	srv, _ := newTestServer(t)
	const bucket = "qa-persisted-grant"
	createAlpha1Bucket(t, srv, bucket)

	grant := grantAlpha1Access(t, srv, bucket, "ba-persisted-grant")
	putAlpha1Object(t, alpha1GrantS3(t, grant), bucket, "persisted.txt")
}

// C1/C7: A failed policy read-back leaves the pre-existing user and secret intact.
func TestAlpha1_QA18_FailedGrantKeepsExistingUser(t *testing.T) {
	t.Parallel()
	srv, gw := newAlpha1NoMetaServer(t)
	const bucket = "qa-nometa-existing-user"
	const name = "ba-nometa-existing-user"
	createAlpha1Bucket(t, srv, bucket)
	createAlpha1User(t, gw, name, auth.RoleUser)

	_, err := srv.DriverGrantBucketAccess(t.Context(), alpha1GrantRequest(bucket, name))
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
	requireAlpha1OnlyUser(t, gw, name, alpha1SeedSecret, auth.RoleUser)
	requireAlpha1PolicyError(t, alpha1AdminS3(t, gw), bucket, "NoSuchBucketPolicy")
}

// Regression: Revoking one grant stops its writes without affecting a second grant.
func TestAlpha1_QA19_RevokeKeepsOtherGrantWorking(t *testing.T) {
	t.Parallel()
	srv, gw := newTestServer(t)
	const bucket = "qa-second-grant"
	createAlpha1Bucket(t, srv, bucket)
	first := grantAlpha1Access(t, srv, bucket, "ba-first-grant")
	second := grantAlpha1Access(t, srv, bucket, "ba-second-grant")
	firstS3 := alpha1GrantS3(t, first)
	secondS3 := alpha1GrantS3(t, second)
	putAlpha1Object(t, firstS3, bucket, "first.txt")
	putAlpha1Object(t, secondS3, bucket, "second.txt")

	revokeAlpha1Access(t, srv, bucket, first.GetAccountId())
	requireAlpha1OnlyUser(t, gw, second.GetAccountId(), alpha1Secrets(t, second)["accessSecretKey"], auth.RoleUser)
	putAlpha1Object(t, secondS3, bucket, "remaining.txt")
	_, err := firstS3.PutObject(t.Context(), &s3.PutObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String("revoked.txt"),
		Body:   strings.NewReader("denied"),
	})
	require.Error(t, err)
}

// C3: Revoking the last principal deletes the policy, even when Action is an array.
func TestAlpha1_QA21_RevokeDeletesEmptyPolicy(t *testing.T) {
	t.Parallel()
	srv, gw := newTestServer(t)
	const bucket = "qa-last-principal"
	const name = "ba-last-principal"
	createAlpha1Bucket(t, srv, bucket)
	createAlpha1User(t, gw, name, auth.RoleUser)
	admin := alpha1AdminS3(t, gw)
	putAlpha1Policy(t, admin, bucket, alpha1Policy{
		Version: "2012-10-17",
		Statements: []map[string]any{{
			"Sid":       "VersityGWCOSIDriver",
			"Effect":    "Allow",
			"Principal": map[string]any{"AWS": []any{name}},
			"Action":    []any{"s3:*"},
			"Resource":  []any{"arn:aws:s3:::" + bucket, "arn:aws:s3:::" + bucket + "/*"},
		}},
	})

	revokeAlpha1Access(t, srv, bucket, name)
	requireAlpha1PolicyError(t, admin, bucket, "NoSuchBucketPolicy")
	require.Empty(t, listAlpha1Users(t, gw))
}

// Regression: A grant for a missing bucket returns NotFound and leaves no user.
func TestAlpha1_QA22_GrantMissingBucketLeavesNoUser(t *testing.T) {
	t.Parallel()
	srv, gw := newTestServer(t)

	_, err := srv.DriverGrantBucketAccess(t.Context(), alpha1GrantRequest("qa-missing-bucket", "ba-missing-bucket"))
	require.Equal(t, codes.NotFound, status.Code(err), "%v", err)
	require.Empty(t, listAlpha1Users(t, gw))
}

// Regression: Replaying CreateBucket for an owned bucket returns the same ID.
func TestAlpha1_QA23_CreateOwnedBucketReplayKeepsID(t *testing.T) {
	t.Parallel()
	srv, gw := newTestServer(t)
	const bucket = "qa-create-replay"
	first := createAlpha1Bucket(t, srv, bucket)
	second := createAlpha1Bucket(t, srv, bucket)

	require.Equal(t, first, second)
	requireAlpha1BucketOwner(t, alpha1AdminS3(t, gw), second, gw.AccessKey)
}

const (
	alpha1SeedSecret   = "alpha1-fixture-secret"
	alpha1Reader       = "qa-foreign-reader"
	alpha1ForeignOwner = "qa-foreign-owner"
)

func newAlpha1NoMetaServer(t *testing.T) (*driver.ProvisionerServer, *testutil.VersityGWInstance) {
	t.Helper()
	gw := testutil.StartVersityGW(t, "--nometa")
	return driver.NewProvisionerServer(alpha1GatewayClient(gw), gw.Endpoint, "us-east-1"), gw
}

func createAlpha1Bucket(t *testing.T, srv *driver.ProvisionerServer, name string) string {
	t.Helper()
	out, err := srv.DriverCreateBucket(t.Context(), &cosi.DriverCreateBucketRequest{Name: name})
	require.NoError(t, err)
	require.NotEmpty(t, out.GetBucketId())
	return out.GetBucketId()
}

func alpha1GrantRequest(bucket, name string) *cosi.DriverGrantBucketAccessRequest {
	return &cosi.DriverGrantBucketAccessRequest{
		BucketId:           bucket,
		Name:               name,
		AuthenticationType: cosi.AuthenticationType_Key,
	}
}

func grantAlpha1Access(t *testing.T, srv *driver.ProvisionerServer, bucket, name string) *cosi.DriverGrantBucketAccessResponse {
	t.Helper()
	out, err := srv.DriverGrantBucketAccess(t.Context(), alpha1GrantRequest(bucket, name))
	require.NoError(t, err)
	require.NotEmpty(t, out.GetAccountId())
	return out
}

func revokeAlpha1Access(t *testing.T, srv *driver.ProvisionerServer, bucket, name string) {
	t.Helper()
	_, err := srv.DriverRevokeBucketAccess(t.Context(), &cosi.DriverRevokeBucketAccessRequest{
		BucketId:  bucket,
		AccountId: name,
	})
	require.NoError(t, err)
}

func alpha1GatewayClient(gw *testutil.VersityGWInstance) *versitygw.Client {
	return versitygw.NewClient(gw.Endpoint, gw.AdminEndpoint, gw.AccessKey, gw.SecretKey)
}

func createAlpha1User(t *testing.T, gw *testutil.VersityGWInstance, name string, role auth.Role) {
	t.Helper()
	require.NoError(t, alpha1GatewayClient(gw).CreateUser(t.Context(), name, alpha1SeedSecret, string(role)))
}

func listAlpha1Users(t *testing.T, gw *testutil.VersityGWInstance) []auth.Account {
	t.Helper()
	users, err := alpha1GatewayClient(gw).ListUsers(t.Context())
	require.NoError(t, err)
	return users
}

func requireAlpha1OnlyUser(t *testing.T, gw *testutil.VersityGWInstance, name, secret string, role auth.Role) {
	t.Helper()
	users := listAlpha1Users(t, gw)
	require.Len(t, users, 1)
	require.Equal(t, name, users[0].Access)
	require.Equal(t, secret, users[0].Secret)
	require.Equal(t, role, users[0].Role)
}

func alpha1Secrets(t *testing.T, grant *cosi.DriverGrantBucketAccessResponse) map[string]string {
	t.Helper()
	secrets := grant.GetCredentials()["s3"].GetSecrets()
	require.NotEmpty(t, grant.GetAccountId())
	require.Equal(t, grant.GetAccountId(), secrets["accessKeyID"])
	require.NotEmpty(t, secrets["accessSecretKey"])
	return secrets
}

func alpha1GrantS3(t *testing.T, grant *cosi.DriverGrantBucketAccessResponse) *s3.Client {
	t.Helper()
	secrets := alpha1Secrets(t, grant)
	return newUserS3Client(t, secrets["endpoint"], secrets["accessKeyID"], secrets["accessSecretKey"])
}

func alpha1AdminS3(t *testing.T, gw *testutil.VersityGWInstance) *s3.Client {
	t.Helper()
	return newUserS3Client(t, gw.Endpoint, gw.AccessKey, gw.SecretKey)
}

func putAlpha1Object(t *testing.T, client *s3.Client, bucket, key string) {
	t.Helper()
	_, err := client.PutObject(t.Context(), &s3.PutObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
		Body:   strings.NewReader("test object"),
	})
	require.NoError(t, err, "put %s/%s", bucket, key)
}

func createAlpha1ForeignBucket(t *testing.T, gw *testutil.VersityGWInstance, bucket string) *s3.Client {
	t.Helper()
	createAlpha1User(t, gw, alpha1ForeignOwner, auth.RoleUserPlus)
	foreign := newUserS3Client(t, gw.Endpoint, alpha1ForeignOwner, alpha1SeedSecret)
	_, err := foreign.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: aws.String(bucket)})
	require.NoError(t, err)
	return foreign
}

func requireAlpha1BucketOwner(t *testing.T, client *s3.Client, bucket, owner string) {
	t.Helper()
	_, err := client.HeadBucket(t.Context(), &s3.HeadBucketInput{
		Bucket:              aws.String(bucket),
		ExpectedBucketOwner: aws.String(owner),
	})
	require.NoError(t, err)
}

type alpha1Policy struct {
	Version    string           `json:"Version"`
	ID         string           `json:"Id,omitempty"`
	Statements []map[string]any `json:"Statement"`
}

func alpha1ConditionalPolicy(bucket string, principal any) alpha1Policy {
	return alpha1Policy{
		Version: "2012-10-17",
		ID:      "ForeignReadPolicy",
		Statements: []map[string]any{{
			"Sid":       "ForeignRead",
			"Effect":    "Allow",
			"Principal": principal,
			"Action":    []any{"s3:GetObject"},
			"Resource":  "arn:aws:s3:::" + bucket + "/*",
			"Condition": map[string]any{"IpAddress": map[string]any{"aws:SourceIp": "192.0.2.19/32"}},
		}},
	}
}

func checkAlpha1GrantPreservesPolicy(t *testing.T, principal any) {
	t.Helper()
	srv, gw := newTestServer(t)
	const bucket = "qa-grant-foreign-policy"
	const key = "private.txt"
	createAlpha1Bucket(t, srv, bucket)
	createAlpha1User(t, gw, alpha1Reader, auth.RoleUser)
	admin := alpha1AdminS3(t, gw)
	putAlpha1Object(t, admin, bucket, key)
	want := alpha1ConditionalPolicy(bucket, principal)
	putAlpha1Policy(t, admin, bucket, want)

	reader := newUserS3Client(t, gw.Endpoint, alpha1Reader, alpha1SeedSecret)
	requireAlpha1ReadDenied(t, reader, bucket, key)
	grant := grantAlpha1Access(t, srv, bucket, "ba-grant-foreign-policy")
	requireAlpha1ReadDenied(t, reader, bucket, key)

	got := readAlpha1Policy(t, admin, bucket)
	require.Equal(t, want.Version, got.Version)
	require.Equal(t, want.ID, got.ID)
	require.Contains(t, got.Statements, want.Statements[0])
	putAlpha1Object(t, alpha1GrantS3(t, grant), bucket, "granted.txt")
}

func putAlpha1Policy(t *testing.T, client *s3.Client, bucket string, policy alpha1Policy) {
	t.Helper()
	body, err := json.Marshal(policy)
	require.NoError(t, err)
	_, err = client.PutBucketPolicy(t.Context(), &s3.PutBucketPolicyInput{
		Bucket: aws.String(bucket),
		Policy: aws.String(string(body)),
	})
	require.NoError(t, err)
}

func readAlpha1Policy(t *testing.T, client *s3.Client, bucket string) alpha1Policy {
	t.Helper()
	out, err := client.GetBucketPolicy(t.Context(), &s3.GetBucketPolicyInput{Bucket: aws.String(bucket)})
	require.NoError(t, err)
	var policy alpha1Policy
	require.NoError(t, json.Unmarshal([]byte(aws.ToString(out.Policy)), &policy))
	return policy
}

func alpha1PrincipalCount(policy alpha1Policy, name string) int {
	count := 0
	for _, stmt := range policy.Statements {
		principal := stmt["Principal"]
		if typed, ok := principal.(map[string]any); ok {
			principal = typed["AWS"]
		}
		switch accounts := principal.(type) {
		case string:
			if accounts == name {
				count++
			}
		case []any:
			for _, account := range accounts {
				if account == name {
					count++
				}
			}
		}
	}
	return count
}

func requireAlpha1PolicyError(t *testing.T, client *s3.Client, bucket, code string) {
	t.Helper()
	_, err := client.GetBucketPolicy(t.Context(), &s3.GetBucketPolicyInput{Bucket: aws.String(bucket)})
	requireAlpha1S3Code(t, err, code)
}

func requireAlpha1ReadDenied(t *testing.T, client *s3.Client, bucket, key string) {
	t.Helper()
	out, err := client.GetObject(t.Context(), &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err == nil {
		out.Body.Close()
	}
	requireAlpha1S3Code(t, err, "AccessDenied")
}

func requireAlpha1S3Code(t *testing.T, err error, code string) {
	t.Helper()
	var apiErr smithy.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, code, apiErr.ErrorCode())
}
