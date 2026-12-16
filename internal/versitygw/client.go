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
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/versity/versitygw/auth"
	"github.com/versity/versitygw/s3err"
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
}

const (
	driverPolicySID = "VersityGWCOSIDriver"
	maxPolicyBytes  = 20_480
)

var errInvalidBucketPolicy = errors.New("invalid bucket policy JSON")

// ErrBucketPolicyNotPersisted means the gateway did not return the expected policy after a successful write.
var ErrBucketPolicyNotPersisted = errors.New("gateway did not persist the bucket policy; check for --nometa or an S3 proxy without a meta bucket")

// ErrGatewayAuth indicates that the gateway rejected the driver's credentials.
var ErrGatewayAuth = errors.New("gateway rejected the driver's credentials")

// ErrPermissionDenied indicates that the gateway denied the operation.
var ErrPermissionDenied = errors.New("gateway denied the operation")

// ErrPolicyTooLarge indicates that the compacted policy exceeds the S3 size limit.
var ErrPolicyTooLarge = errors.New("bucket policy exceeds 20,480 bytes")

// ErrPolicyStatementConflict indicates that a reserved SID has an unexpected statement.
var ErrPolicyStatementConflict = errors.New("bucket policy contains a conflicting driver statement SID")

// BucketPolicy describes a policy that uses the full-access statement shape.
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
		return fmt.Errorf("create bucket %q: %w", name, classifyS3Error(err))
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
		case "AccessDenied":
			return ErrPermissionDenied
		}
		if classified := classifyS3Error(err); errors.Is(classified, ErrGatewayAuth) {
			return classified
		}
		if response, ok := errors.AsType[*smithyhttp.ResponseError](err); ok && response.HTTPStatusCode() == http.StatusForbidden {
			return ErrPermissionDenied
		}
		return fmt.Errorf("delete bucket %q: %w", name, err)
	}
	return nil
}

func s3ErrorCode(err error) string {
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok {
		return apiErr.ErrorCode()
	}
	return ""
}

func isGatewayAuthCode(code string) bool {
	switch code {
	case "InvalidAccessKeyId", "SignatureDoesNotMatch", "InvalidToken", "ExpiredToken":
		return true
	default:
		return false
	}
}

func classifyS3Error(err error) error {
	if isGatewayAuthCode(s3ErrorCode(err)) {
		return ErrGatewayAuth
	}
	return err
}

// GetBucketPolicy reads policies that use the full-access statement shape.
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
		return nil, fmt.Errorf("get bucket policy for %q: %w", bucket, classifyS3Error(err))
	}
	if resp.Policy == nil {
		return nil, fmt.Errorf("%w for %q: empty response", errInvalidBucketPolicy, bucket)
	}
	return resp.Policy, nil
}

// PutBucketPolicy grants the requested access and checks that the gateway stored it.
func (c *Client) PutBucketPolicy(ctx context.Context, bucket, principal string, mode AccessMode) error {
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
	scopedSID := scopedStatementSID(principal)
	index, stmt, present, err := policy.findGrant(resources, principal, scopedSID, mode)
	if err != nil || present {
		return err
	}
	if index < 0 {
		sid := driverPolicySID
		var action any = "s3:*"
		if mode != AccessFull {
			sid = scopedSID
			action = mode.scopedActions()
		}
		raw, err := json.Marshal(struct {
			Sid       string          `json:"Sid"`
			Effect    string          `json:"Effect"`
			Action    any             `json:"Action"`
			Resource  []string        `json:"Resource"`
			Principal policyPrincipal `json:"Principal"`
		}{
			Sid:       sid,
			Effect:    "Allow",
			Action:    action,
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

	if err := c.writeBucketPolicy(ctx, bucket, policy, true); err != nil {
		return err
	}
	return c.checkPolicyGrant(ctx, bucket, resources, principal, scopedSID, mode)
}

func (c *Client) checkPolicyGrant(ctx context.Context, bucket string, resources []string, principal, scopedSID string, mode AccessMode) error {
	policy, err := c.readBucketPolicy(ctx, bucket)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBucketPolicyNotPersisted, err)
	}
	if policy != nil {
		_, _, present, err := policy.findGrant(resources, principal, scopedSID, mode)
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
		return fmt.Errorf("delete bucket policy for %q: %w", bucket, classifyS3Error(err))
	}
	return nil
}

// RemoveBucketPolicyPrincipal removes an account from the driver's statements.
// A missing bucket or policy needs no update. An invalid policy is left untouched
// so the caller can still revoke the user's credentials.
func (c *Client) RemoveBucketPolicyPrincipal(ctx context.Context, bucket, principal string) error {
	err := c.removeBucketPolicyPrincipal(ctx, bucket, principal)
	if errors.Is(err, ErrBucketPolicyNotPersisted) {
		return err
	}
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

	changed, prefixRemoved, err := policy.removePrincipal(bucketResources(bucket), principal)
	if err != nil || !changed {
		return err
	}
	if len(policy.statements) == 0 {
		err = c.DeleteBucketPolicy(ctx, bucket)
	} else {
		// Revocation can shrink a legacy policy even if it is still over the current limit.
		err = c.writeBucketPolicy(ctx, bucket, policy, false)
	}
	if err != nil || !prefixRemoved {
		return err
	}
	return c.checkPrefixRevocation(ctx, bucket, principal)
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

func (c *Client) writeBucketPolicy(ctx context.Context, bucket string, policy *rawBucketPolicy, preflightSize bool) error {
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

	if preflightSize {
		var compact bytes.Buffer
		if err := json.Compact(&compact, data); err != nil {
			return fmt.Errorf("compact bucket policy: %w", err)
		}
		if compact.Len() > maxPolicyBytes {
			return ErrPolicyTooLarge
		}
		data = compact.Bytes()
	}
	_, err = c.s3Client.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{
		Bucket: aws.String(bucket),
		Policy: aws.String(string(data)),
	})
	if err != nil {
		if isGatewayPolicyTooLarge(err) {
			return ErrPolicyTooLarge
		}
		return fmt.Errorf("put bucket policy for %q: %w", bucket, classifyS3Error(err))
	}
	return nil
}

func isGatewayPolicyTooLarge(err error) bool {
	apiErr, ok := errors.AsType[smithy.APIError](err)
	if !ok {
		return false
	}
	// VersityGW reports oversized bucket policies as MalformedPolicy. Other
	// MalformedPolicy errors must not trigger credential deletion on revoke.
	tooLarge, ok := errors.AsType[s3err.APIError](auth.ErrPolicyTooLarge)
	return ok && apiErr.ErrorCode() == tooLarge.Code && apiErr.ErrorMessage() == tooLarge.Description
}

func (p *rawBucketPolicy) findGrant(resources []string, principal, scopedSID string, mode AccessMode) (index int, target driverPolicyStatement, present bool, err error) {
	index = -1
	for i, raw := range p.statements {
		stmt, err := readPolicyStatement(raw)
		if err != nil {
			return -1, driverPolicyStatement{}, false, err
		}
		if matchesJSONString(stmt.fields["Sid"], scopedSID+prefixListSIDSuffix) {
			return -1, driverPolicyStatement{}, false, ErrPolicyStatementConflict
		}
		if matchesJSONString(stmt.fields["Sid"], scopedSID) {
			if mode == AccessFull {
				grant := prefixGrant{bucketARN: resources[0], principal: principal, sid: scopedSID}
				if stmt.matchesAnyScopedGrant(resources, principal) || grant.owns(&stmt, false) {
					return -1, driverPolicyStatement{}, false, ErrPolicyStatementConflict
				}
				continue
			}
			if !stmt.matchesScopedGrant(resources, principal, mode) {
				return -1, driverPolicyStatement{}, false, ErrPolicyStatementConflict
			}
			present = true
			continue
		}

		fixedSID := matchesJSONString(stmt.fields["Sid"], driverPolicySID)
		if !stmt.matchesShape(resources, AccessFull, fixedSID) {
			if fixedSID {
				return -1, driverPolicyStatement{}, false, ErrPolicyStatementConflict
			}
			continue
		}
		containsPrincipal := slices.Contains(stmt.aws, principal)
		if mode != AccessFull {
			if containsPrincipal {
				return -1, driverPolicyStatement{}, false, ErrPolicyStatementConflict
			}
			continue
		}
		present = present || containsPrincipal
		if index < 0 {
			index, target = i, stmt
		}
	}
	return index, target, present, nil
}

func (p *rawBucketPolicy) removePrincipal(resources []string, principal string) (changed, prefixRemoved bool, err error) {
	remaining := p.statements[:0]
	scopedSID := scopedStatementSID(principal)
	grant := prefixGrant{bucketARN: resources[0], principal: principal, sid: scopedSID}
	listSID := scopedSID + prefixListSIDSuffix
	var scopedCount, listCount int
	for _, raw := range p.statements {
		stmt, err := readPolicyStatement(raw)
		if err != nil {
			return false, false, err
		}
		switch {
		case matchesJSONString(stmt.fields["Sid"], scopedSID):
			scopedCount++
			if grant.owns(&stmt, false) {
				changed, prefixRemoved = true, true
				continue
			}
			if stmt.matchesAnyScopedGrant(resources, principal) {
				changed = true
				continue
			}
		case matchesJSONString(stmt.fields["Sid"], listSID):
			listCount++
			if grant.owns(&stmt, true) {
				changed, prefixRemoved = true, true
				continue
			}
		case stmt.matchesShape(resources, AccessFull, matchesJSONString(stmt.fields["Sid"], driverPolicySID)):
			filtered := slices.DeleteFunc(stmt.aws, func(id string) bool { return id == principal })
			if len(filtered) != len(stmt.aws) {
				changed = true
				if len(filtered) == 0 {
					continue
				}
				stmt.aws = filtered
				raw, err = stmt.marshal()
				if err != nil {
					return false, false, err
				}
			}
		}
		remaining = append(remaining, raw)
	}
	if prefixRemoved && (scopedCount > 1 || listCount > 1) {
		return false, false, ErrPolicyStatementConflict
	}
	p.statements = remaining
	return changed, prefixRemoved, nil
}

func readPolicyStatement(raw json.RawMessage) (driverPolicyStatement, error) {
	var stmt driverPolicyStatement
	if len(raw) != 0 && raw[0] == '{' {
		if err := json.Unmarshal(raw, &stmt.fields); err != nil {
			return driverPolicyStatement{}, fmt.Errorf("%w: %w", errInvalidBucketPolicy, err)
		}
	}
	return stmt, nil
}

func (s *driverPolicyStatement) matchesShape(resources []string, mode AccessMode, hasSID bool) bool {
	// The legacy shape had only four fields. All driver statements with a SID
	// have five. In particular, none can have Condition or a Not* field.
	wantFields := 4
	if hasSID {
		wantFields++
	} else if _, ok := s.fields["Sid"]; ok {
		return false
	}
	if len(s.fields) != wantFields || !matchesJSONString(s.fields["Effect"], "Allow") {
		return false
	}
	var actual []string
	if json.Unmarshal(s.fields["Resource"], &actual) != nil || !sameStrings(actual, resources) {
		return false
	}
	if mode == AccessFull {
		action := s.fields["Action"]
		if !matchesJSONString(action, "s3:*") &&
			(!hasSID || json.Unmarshal(action, &actual) != nil || len(actual) != 1 || actual[0] != "s3:*") {
			return false
		}
	} else if json.Unmarshal(s.fields["Action"], &actual) != nil || !sameStrings(actual, mode.scopedActions()) {
		return false
	}
	return s.readAWSPrincipals(hasSID)
}

func (s *driverPolicyStatement) matchesScopedGrant(resources []string, principal string, mode AccessMode) bool {
	return s.matchesShape(resources, mode, true) && len(s.aws) == 1 && s.aws[0] == principal
}

func (s *driverPolicyStatement) matchesAnyScopedGrant(resources []string, principal string) bool {
	return s.matchesScopedGrant(resources, principal, AccessReadOnly) ||
		s.matchesScopedGrant(resources, principal, AccessWriteOnly) ||
		s.matchesScopedGrant(resources, principal, AccessReadWrite)
}

// sameStrings compares sets of unique strings without changing their order.
func sameStrings(actual, want []string) bool {
	if len(actual) != len(want) {
		return false
	}
	for _, value := range want {
		if !slices.Contains(actual, value) {
			return false
		}
	}
	return true
}

func matchesJSONString(raw json.RawMessage, want string) bool {
	var got string
	return len(raw) != 0 && raw[0] == '"' && json.Unmarshal(raw, &got) == nil && got == want
}

func (s *driverPolicyStatement) readAWSPrincipals(fixedSID bool) bool {
	if json.Unmarshal(s.fields["Principal"], &s.principals) != nil || len(s.principals) != 1 {
		return false
	}
	raw := s.principals["AWS"]
	if len(raw) == 0 {
		return false
	}
	if raw[0] == '[' {
		return json.Unmarshal(raw, &s.aws) == nil && len(s.aws) > 0
	}
	if fixedSID && raw[0] == '"' {
		var principal string
		if json.Unmarshal(raw, &principal) == nil && principal != "" {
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
	var apiErr apiErrorResponse
	if xml.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&apiErr) == nil && isGatewayAuthCode(apiErr.Code) {
		return ErrGatewayAuth
	}
	return fmt.Errorf("%s: unexpected admin status %d", operation, resp.StatusCode)
}
