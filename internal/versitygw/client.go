// Package versitygw provides a client for the versitygw S3 and Admin APIs.
package versitygw

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithy "github.com/aws/smithy-go"
	"github.com/versity/versitygw/auth"
)

// Client communicates with versitygw via S3 API and Admin API.
type Client struct {
	s3Client      *s3.Client
	adminEndpoint string
	creds         aws.Credentials
	httpClient    *http.Client
	region        string
}

// BucketInfo holds bucket metadata returned by the Admin API.
type BucketInfo struct {
	Name  string `xml:"Name"`
	Owner string `xml:"Owner"`
}

// listBucketsResult is the XML response from the admin list-buckets endpoint.
type listBucketsResult struct {
	XMLName xml.Name     `xml:"ListBucketsResult"`
	Buckets []BucketInfo `xml:"Buckets"`
}

// apiErrorResponse represents an S3-style XML error response.
type apiErrorResponse struct {
	XMLName xml.Name `xml:"Error"`
	Code    string   `xml:"Code"`
	Message string   `xml:"Message"`
}

const driverPolicySID = "VersityGWCOSIDriver"

var errInvalidBucketPolicy = errors.New("invalid bucket policy JSON")

// ErrBucketPolicyNotPersisted means the gateway did not return the grant after a successful write.
var ErrBucketPolicyNotPersisted = errors.New("gateway did not persist the bucket policy; check for --nometa or an S3 proxy without a meta bucket")

// BucketPolicy describes a policy that uses the driver's statement shape.
type BucketPolicy struct {
	Version   string             `json:"Version"`
	Statement []BucketPolicyStmt `json:"Statement"`
}

// BucketPolicyStmt represents a single statement in an S3 bucket policy.
type BucketPolicyStmt struct {
	Effect    string          `json:"Effect"`
	Principal policyPrincipal `json:"Principal"`
	Action    string          `json:"Action"`
	Resource  []string        `json:"Resource"`
}

// policyPrincipal is a map of principal type to principal identifiers.
// S3 may represent a single principal as a string or multiple as an array;
// UnmarshalJSON normalizes both forms into []string.
type policyPrincipal map[string][]string

func (p *policyPrincipal) UnmarshalJSON(data []byte) error {
	var multi map[string][]string
	if json.Unmarshal(data, &multi) == nil {
		*p = multi
		return nil
	}
	var single map[string]string
	if json.Unmarshal(data, &single) == nil {
		result := make(policyPrincipal, len(single))
		for k, v := range single {
			result[k] = []string{v}
		}
		*p = result
		return nil
	}
	return fmt.Errorf("cannot unmarshal principal: %s", string(data))
}

// NewClient creates a new versitygw client.
// s3Endpoint is the S3 API endpoint, adminEndpoint is the Admin API endpoint.
func NewClient(s3Endpoint, adminEndpoint, accessKey, secretKey string) *Client {
	return NewClientWithRegion(s3Endpoint, adminEndpoint, accessKey, secretKey, "us-east-1")
}

// NewClientWithRegion creates a new versitygw client with a specified region.
func NewClientWithRegion(s3Endpoint, adminEndpoint, accessKey, secretKey, region string) *Client {
	creds := aws.Credentials{
		AccessKeyID:     accessKey,
		SecretAccessKey: secretKey,
	}

	cfg, _ := config.LoadDefaultConfig(context.Background(),
		config.WithRegion(region),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(accessKey, secretKey, "")),
	)

	s3Client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(s3Endpoint)
		o.UsePathStyle = true
	})

	return &Client{
		s3Client:      s3Client,
		adminEndpoint: strings.TrimRight(adminEndpoint, "/"),
		creds:         creds,
		httpClient:    &http.Client{Timeout: 30 * time.Second},
		region:        region,
	}
}

// CreateBucket creates a new S3 bucket.
func (c *Client) CreateBucket(ctx context.Context, name string) error {
	input := &s3.CreateBucketInput{
		Bucket: aws.String(name),
	}
	if c.region != "us-east-1" {
		input.CreateBucketConfiguration = &s3types.CreateBucketConfiguration{
			LocationConstraint: s3types.BucketLocationConstraint(c.region),
		}
	}

	_, err := c.s3Client.CreateBucket(ctx, input)
	if err != nil && s3ErrorCode(err) != "BucketAlreadyOwnedByYou" {
		return fmt.Errorf("create bucket %q: %w", name, err)
	}
	return nil
}

// DeleteBucket deletes an S3 bucket owned by the configured account.
func (c *Client) DeleteBucket(ctx context.Context, name string) error {
	_, err := c.s3Client.DeleteBucket(ctx, &s3.DeleteBucketInput{
		Bucket:              aws.String(name),
		ExpectedBucketOwner: aws.String(c.creds.AccessKeyID),
	})
	if err != nil {
		switch s3ErrorCode(err) {
		case "NoSuchBucket", "NotFound":
			return nil
		default:
			return fmt.Errorf("delete bucket %q: %w", name, err)
		}
	}
	return nil
}

func s3ErrorCode(err error) string {
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok {
		return apiErr.ErrorCode()
	}
	return ""
}

// GetBucketPolicy reads a policy that uses the driver's statement shape.
// Returns nil, nil if no policy exists.
func (c *Client) GetBucketPolicy(ctx context.Context, bucket string) (*BucketPolicy, error) {
	raw, err := c.getBucketPolicyJSON(ctx, bucket)
	if err != nil || raw == nil {
		return nil, err
	}
	var policy BucketPolicy
	if err := json.Unmarshal([]byte(*raw), &policy); err != nil {
		return nil, fmt.Errorf("unmarshal bucket policy for %q: %w", bucket, err)
	}
	return &policy, nil
}

func (c *Client) getBucketPolicyJSON(ctx context.Context, bucket string) (*string, error) {
	resp, err := c.s3Client.GetBucketPolicy(ctx, &s3.GetBucketPolicyInput{
		Bucket: aws.String(bucket),
	})
	if err != nil {
		if s3ErrorCode(err) == "NoSuchBucketPolicy" {
			return nil, nil
		}
		return nil, fmt.Errorf("get bucket policy for %q: %w", bucket, err)
	}
	if resp.Policy == nil {
		return nil, fmt.Errorf("%w for %q: empty response", errInvalidBucketPolicy, bucket)
	}
	return resp.Policy, nil
}

// PutBucketPolicy grants full S3 access to the principal and checks that the gateway stored the grant.
func (c *Client) PutBucketPolicy(ctx context.Context, bucket, principal string) error {
	policy, err := c.readBucketPolicy(ctx, bucket)
	if err != nil {
		return err
	}
	if policy == nil {
		policy = &rawBucketPolicy{
			fields: policyObject{"Version": json.RawMessage(`"2012-10-17"`)},
		}
	}

	resources := bucketResources(bucket)
	index, stmt, present, err := policy.findGrant(resources, principal)
	if err != nil || present {
		return err
	}
	if index < 0 {
		raw, err := json.Marshal(struct {
			Sid string `json:"Sid"`
			BucketPolicyStmt
		}{
			Sid:       driverPolicySID,
			Effect:    "Allow",
			Action:    "s3:*",
			Resource:  resources,
			Principal: policyPrincipal{"AWS": {principal}},
		})
		if err != nil {
			return fmt.Errorf("marshal new bucket policy statement: %w", err)
		}
		policy.statements = append(policy.statements, raw)
	} else {
		stmt.aws = append(stmt.aws, principal)
		raw, err := stmt.marshal()
		if err != nil {
			return err
		}
		policy.statements[index] = raw
	}

	if err := c.writeBucketPolicy(ctx, bucket, policy); err != nil {
		return err
	}
	return c.checkPolicyGrant(ctx, bucket, resources, principal)
}

func (c *Client) checkPolicyGrant(ctx context.Context, bucket string, resources []string, principal string) error {
	policy, err := c.readBucketPolicy(ctx, bucket)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBucketPolicyNotPersisted, err)
	}
	if policy != nil {
		_, _, present, err := policy.findGrant(resources, principal)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrBucketPolicyNotPersisted, err)
		}
		if present {
			return nil
		}
	}
	return ErrBucketPolicyNotPersisted
}

// DeleteBucketPolicy removes the bucket policy.
func (c *Client) DeleteBucketPolicy(ctx context.Context, bucket string) error {
	_, err := c.s3Client.DeleteBucketPolicy(ctx, &s3.DeleteBucketPolicyInput{
		Bucket: aws.String(bucket),
	})
	if err != nil {
		return fmt.Errorf("delete bucket policy for %q: %w", bucket, err)
	}
	return nil
}

// RemoveBucketPolicyPrincipal removes an account from the driver's statements.
// A missing bucket or policy needs no update. An invalid policy is left untouched
// so the caller can still revoke the user's credentials.
func (c *Client) RemoveBucketPolicyPrincipal(ctx context.Context, bucket, principal string) error {
	err := c.removeBucketPolicyPrincipal(ctx, bucket, principal)
	switch s3ErrorCode(err) {
	case "NoSuchBucket", "NoSuchBucketPolicy":
		return nil
	}
	if errors.Is(err, errInvalidBucketPolicy) {
		return nil
	}
	return err
}

func (c *Client) removeBucketPolicyPrincipal(ctx context.Context, bucket, principal string) error {
	policy, err := c.readBucketPolicy(ctx, bucket)
	if err != nil || policy == nil {
		return err
	}

	changed, err := policy.removePrincipal(bucketResources(bucket), principal)
	if err != nil || !changed {
		return err
	}
	if len(policy.statements) == 0 {
		return c.DeleteBucketPolicy(ctx, bucket)
	}
	return c.writeBucketPolicy(ctx, bucket, policy)
}

type policyObject map[string]json.RawMessage

type rawBucketPolicy struct {
	fields     policyObject
	statements []json.RawMessage
}

type driverPolicyStatement struct {
	fields     policyObject
	principals policyObject
	aws        []string
}

func (c *Client) readBucketPolicy(ctx context.Context, bucket string) (*rawBucketPolicy, error) {
	raw, err := c.getBucketPolicyJSON(ctx, bucket)
	if err != nil || raw == nil {
		return nil, err
	}

	var policy rawBucketPolicy
	if err := json.Unmarshal([]byte(*raw), &policy.fields); err != nil {
		return nil, fmt.Errorf("%w for %q: %w", errInvalidBucketPolicy, bucket, err)
	}

	statements := policy.fields["Statement"]
	switch {
	case len(statements) != 0 && statements[0] == '{':
		policy.statements = []json.RawMessage{statements}
	case len(statements) != 0 && statements[0] == '[':
		if err := json.Unmarshal(statements, &policy.statements); err != nil {
			return nil, fmt.Errorf("%w for %q: %w", errInvalidBucketPolicy, bucket, err)
		}
	default:
		return nil, fmt.Errorf("%w for %q: Statement must be an object or array", errInvalidBucketPolicy, bucket)
	}
	return &policy, nil
}

func (c *Client) writeBucketPolicy(ctx context.Context, bucket string, policy *rawBucketPolicy) error {
	current := policy.fields["Statement"]
	if len(policy.statements) == 1 && len(current) != 0 && current[0] == '{' {
		policy.fields["Statement"] = policy.statements[0]
	} else {
		statements, err := json.Marshal(policy.statements)
		if err != nil {
			return fmt.Errorf("marshal bucket policy statements for %q: %w", bucket, err)
		}
		policy.fields["Statement"] = statements
	}
	data, err := json.Marshal(policy.fields)
	if err != nil {
		return fmt.Errorf("marshal bucket policy for %q: %w", bucket, err)
	}

	_, err = c.s3Client.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{
		Bucket: aws.String(bucket),
		Policy: aws.String(string(data)),
	})
	if err != nil {
		return fmt.Errorf("put bucket policy for %q: %w", bucket, err)
	}
	return nil
}

func (p *rawBucketPolicy) findGrant(resources []string, principal string) (index int, target driverPolicyStatement, present bool, err error) {
	index = -1
	for i, raw := range p.statements {
		stmt, err := readDriverPolicyStatement(raw, resources)
		if err != nil {
			return -1, driverPolicyStatement{}, false, err
		}
		if stmt.fields == nil {
			continue
		}
		if slices.Contains(stmt.aws, principal) {
			return i, stmt, true, nil
		}
		if index < 0 {
			index, target = i, stmt
		}
	}
	return index, target, false, nil
}

func (p *rawBucketPolicy) removePrincipal(resources []string, principal string) (bool, error) {
	remaining := p.statements[:0]
	changed := false
	for _, raw := range p.statements {
		stmt, err := readDriverPolicyStatement(raw, resources)
		if err != nil {
			return false, err
		}
		if stmt.fields != nil {
			filtered := slices.DeleteFunc(stmt.aws, func(id string) bool { return id == principal })
			if len(filtered) == 0 {
				changed = true
				continue
			}
			if len(filtered) != len(stmt.aws) {
				changed = true
				stmt.aws = filtered
				raw, err = stmt.marshal()
				if err != nil {
					return false, err
				}
			}
		}
		remaining = append(remaining, raw)
	}
	p.statements = remaining
	return changed, nil
}

func readDriverPolicyStatement(raw json.RawMessage, resources []string) (driverPolicyStatement, error) {
	var stmt driverPolicyStatement
	if len(raw) == 0 || raw[0] != '{' {
		return driverPolicyStatement{}, nil
	}
	if err := json.Unmarshal(raw, &stmt.fields); err != nil {
		return driverPolicyStatement{}, fmt.Errorf("%w: %w", errInvalidBucketPolicy, err)
	}
	fixedSID := matchesJSONString(stmt.fields["Sid"], driverPolicySID)
	if !fixedSID && !isLegacyPolicyStatement(stmt.fields, resources) {
		return driverPolicyStatement{}, nil
	}
	if !stmt.readAWSPrincipals(fixedSID) {
		if fixedSID {
			return driverPolicyStatement{}, fmt.Errorf("%w: invalid AWS principal in statement %q", errInvalidBucketPolicy, driverPolicySID)
		}
		return driverPolicyStatement{}, nil
	}
	return stmt, nil
}

func isLegacyPolicyStatement(fields policyObject, resources []string) bool {
	// Release 0.7.0 wrote only these four fields, with no Sid or restrictions.
	if len(fields) != 4 || len(fields["Principal"]) == 0 ||
		!matchesJSONString(fields["Effect"], "Allow") || !matchesJSONString(fields["Action"], "s3:*") {
		return false
	}
	var actual []string
	return json.Unmarshal(fields["Resource"], &actual) == nil && slices.Equal(actual, resources)
}

func matchesJSONString(raw json.RawMessage, want string) bool {
	var got string
	return len(raw) != 0 && raw[0] == '"' && json.Unmarshal(raw, &got) == nil && got == want
}

func (s *driverPolicyStatement) readAWSPrincipals(fixedSID bool) bool {
	if json.Unmarshal(s.fields["Principal"], &s.principals) != nil || (!fixedSID && len(s.principals) != 1) {
		return false
	}
	raw := s.principals["AWS"]
	if len(raw) == 0 {
		return false
	}
	if raw[0] == '[' {
		return json.Unmarshal(raw, &s.aws) == nil
	}
	if fixedSID && raw[0] == '"' {
		var principal string
		if json.Unmarshal(raw, &principal) == nil {
			s.aws = []string{principal}
			return true
		}
	}
	return false
}

func (s *driverPolicyStatement) marshal() (json.RawMessage, error) {
	awsPrincipals, err := json.Marshal(s.aws)
	if err != nil {
		return nil, fmt.Errorf("marshal bucket policy principals: %w", err)
	}
	s.principals["AWS"] = awsPrincipals
	principals, err := json.Marshal(s.principals)
	if err != nil {
		return nil, fmt.Errorf("marshal bucket policy principal: %w", err)
	}
	s.fields["Principal"] = principals
	raw, err := json.Marshal(s.fields)
	if err != nil {
		return nil, fmt.Errorf("marshal bucket policy statement: %w", err)
	}
	return raw, nil
}

func bucketResources(bucket string) []string {
	arn := "arn:aws:s3:::" + bucket
	return []string{arn, arn + "/*"}
}

// CreateUser creates a new user via the versitygw Admin API.
func (c *Client) CreateUser(ctx context.Context, access, secret, role string) error {
	account := auth.Account{
		Access: access,
		Secret: secret,
		Role:   auth.Role(role),
	}

	body, err := xml.Marshal(account)
	if err != nil {
		return fmt.Errorf("marshal account: %w", err)
	}

	resp, err := c.adminRequest(ctx, "/create-user", nil, body)
	if err != nil {
		return fmt.Errorf("create user %q: %w", access, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusConflict {
		return auth.ErrUserExists
	}
	if resp.StatusCode != http.StatusCreated {
		return c.parseAdminError(resp, "create user")
	}
	return nil
}

// DeleteUser deletes a user via the versitygw Admin API.
// Returns nil if the user does not exist (idempotent).
func (c *Client) DeleteUser(ctx context.Context, access string) error {
	params := map[string]string{"access": access}

	resp, err := c.adminRequest(ctx, "/delete-user", params, nil)
	if err != nil {
		return fmt.Errorf("delete user %q: %w", access, err)
	}
	defer resp.Body.Close()

	// versitygw returns 200 OK even for non-existent users (idempotent behavior).
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusOK {
		return nil
	}
	return c.parseAdminError(resp, "delete user")
}

// ListUsers lists all users via the versitygw Admin API.
func (c *Client) ListUsers(ctx context.Context) ([]auth.Account, error) {
	resp, err := c.adminRequest(ctx, "/list-users", nil, nil)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, c.parseAdminError(resp, "list users")
	}

	var result auth.ListUserAccountsResult
	if err := xml.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode list users response: %w", err)
	}
	return result.Accounts, nil
}

// ChangeBucketOwner changes the owner of a bucket via the versitygw Admin API.
func (c *Client) ChangeBucketOwner(ctx context.Context, bucket, owner string) error {
	params := map[string]string{
		"bucket": bucket,
		"owner":  owner,
	}

	resp, err := c.adminRequest(ctx, "/change-bucket-owner", params, nil)
	if err != nil {
		return fmt.Errorf("change bucket owner: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return c.parseAdminError(resp, "change bucket owner")
	}
	return nil
}

// ListBuckets lists all buckets with owner info via the versitygw Admin API.
func (c *Client) ListBuckets(ctx context.Context) ([]BucketInfo, error) {
	resp, err := c.adminRequest(ctx, "/list-buckets", nil, nil)
	if err != nil {
		return nil, fmt.Errorf("list buckets: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, c.parseAdminError(resp, "list buckets")
	}

	var result listBucketsResult
	if err := xml.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode list buckets response: %w", err)
	}
	return result.Buckets, nil
}

// adminRequest sends a PATCH request to the versitygw Admin API with SigV4 signing.
func (c *Client) adminRequest(ctx context.Context, path string, queryParams map[string]string, body []byte) (*http.Response, error) {
	endpoint := c.adminEndpoint + path
	if len(queryParams) > 0 {
		query := make(url.Values, len(queryParams))
		for k, v := range queryParams {
			query.Set(k, v)
		}
		endpoint += "?" + query.Encode()
	}

	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, endpoint, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	if body != nil {
		req.Header.Set("Content-Type", "application/xml")
	}

	// Compute payload hash
	var payloadHash string
	if body != nil {
		h := sha256.Sum256(body)
		payloadHash = hex.EncodeToString(h[:])
	} else {
		h := sha256.Sum256([]byte{})
		payloadHash = hex.EncodeToString(h[:])
	}
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	// Sign with SigV4
	signer := v4.NewSigner()
	if err := signer.SignHTTP(ctx, c.creds, req, payloadHash, "s3", c.region, time.Now()); err != nil {
		return nil, fmt.Errorf("sign request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("execute request: %w", err)
	}
	return resp, nil
}

// parseAdminError reads an XML error response from the Admin API.
func (c *Client) parseAdminError(resp *http.Response, operation string) error {
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("%s: status %d, failed to read body: %w", operation, resp.StatusCode, err)
	}

	var apiErr apiErrorResponse
	if xml.Unmarshal(body, &apiErr) == nil && apiErr.Code != "" {
		return fmt.Errorf("%s: %s: %s", operation, apiErr.Code, apiErr.Message)
	}

	return fmt.Errorf("%s: unexpected status %d: %s", operation, resp.StatusCode, string(body))
}
