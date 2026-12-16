// Package versitygw provides a client for the versitygw S3 and Admin APIs.
package versitygw

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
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

const defaultRegion = "us-east-1"

var (
	// ErrBucketAlreadyExists reports that the bucket already exists.
	ErrBucketAlreadyExists = errors.New("bucket already exists")
	// ErrNoSuchBucket reports that the bucket does not exist.
	ErrNoSuchBucket = errors.New("bucket does not exist")
	// ErrBucketNotEmpty reports that the bucket still contains objects.
	ErrBucketNotEmpty = errors.New("bucket is not empty")
	// ErrGatewayAuth reports invalid configured S3 credentials.
	ErrGatewayAuth = errors.New("versitygw rejected the configured driver credentials")
	// ErrPermissionDenied reports a denied S3 operation, including failed owner checks.
	ErrPermissionDenied = errors.New("versitygw denied the requested operation")
	// ErrPolicyTooLarge reports that a bucket policy exceeds the API size limit.
	ErrPolicyTooLarge = errors.New("bucket policy exceeds the size limit")
	// ErrInvalidPolicy reports that the stored bucket policy could not be decoded.
	ErrInvalidPolicy = errors.New("invalid bucket policy")
	// ErrPolicyNotPersisted reports that read-back did not confirm the requested statement.
	ErrPolicyNotPersisted = errors.New("bucket policy statement was not persisted")
	// ErrPolicyVerification reports an inconclusive read-back after a successful policy write.
	ErrPolicyVerification = errors.New("could not verify bucket policy after writing it")
)

// Client communicates with versitygw via S3 API and Admin API.
type Client struct {
	s3Client      *s3.Client
	s3Endpoint    string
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

// NewClient creates a new versitygw client.
// s3Endpoint is the S3 API endpoint, adminEndpoint is the Admin API endpoint.
func NewClient(s3Endpoint, adminEndpoint, accessKey, secretKey string) *Client {
	return NewClientWithRegion(s3Endpoint, adminEndpoint, accessKey, secretKey, defaultRegion)
}

// NewClientWithRegion creates a new versitygw client with a specified region.
func NewClientWithRegion(s3Endpoint, adminEndpoint, accessKey, secretKey, region string) *Client {
	if region == "" {
		region = defaultRegion
	}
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
		s3Endpoint:    strings.TrimRight(s3Endpoint, "/"),
		adminEndpoint: strings.TrimRight(adminEndpoint, "/"),
		creds:         creds,
		httpClient:    &http.Client{Timeout: 30 * time.Second},
		region:        region,
	}
}

// CreateBucket creates a bucket or succeeds if the admin already owns it.
func (c *Client) CreateBucket(ctx context.Context, name string) error {
	input := &s3.CreateBucketInput{Bucket: aws.String(name)}
	if c.region != "" && c.region != defaultRegion {
		input.CreateBucketConfiguration = &s3types.CreateBucketConfiguration{
			LocationConstraint: s3types.BucketLocationConstraint(c.region),
		}
	}

	_, err := c.s3Client.CreateBucket(ctx, input)
	if err == nil {
		return nil
	}
	switch s3ErrorCode(err) {
	case "BucketAlreadyOwnedByYou":
		return nil
	case "BucketAlreadyExists":
		return fmt.Errorf("create bucket %q: %w: %w", name, ErrBucketAlreadyExists, err)
	default:
		return fmt.Errorf("create bucket %q: %w", name, classifyS3Error(err))
	}
}

// HeadBucket checks whether a bucket exists without changing it.
func (c *Client) HeadBucket(ctx context.Context, name string) error {
	return c.HeadBucketWithOwner(ctx, name, "")
}

// HeadBucketWithOwner optionally asserts the bucket's expected owner.
func (c *Client) HeadBucketWithOwner(ctx context.Context, name, owner string) error {
	input := &s3.HeadBucketInput{Bucket: aws.String(name)}
	if owner != "" {
		input.ExpectedBucketOwner = aws.String(owner)
	}
	_, err := c.s3Client.HeadBucket(ctx, input)
	if err == nil {
		return nil
	}
	code := s3ErrorCode(err)
	if code == "NotFound" || code == "NoSuchBucket" || s3StatusCode(err) == http.StatusNotFound {
		return fmt.Errorf("head bucket %q: %w: %w", name, ErrNoSuchBucket, err)
	}
	return fmt.Errorf("head bucket %q: %w", name, classifyS3Error(err))
}

// DeleteBucket deletes an empty bucket owned by the admin. A missing bucket is a no-op.
func (c *Client) DeleteBucket(ctx context.Context, name string) error {
	_, err := c.s3Client.DeleteBucket(ctx, &s3.DeleteBucketInput{
		Bucket:              aws.String(name),
		ExpectedBucketOwner: aws.String(c.creds.AccessKeyID),
	})
	if err == nil {
		return nil
	}
	switch s3ErrorCode(err) {
	case "NoSuchBucket", "NotFound":
		return nil
	case "BucketNotEmpty":
		return fmt.Errorf("delete bucket %q: %w: %w", name, ErrBucketNotEmpty, err)
	}
	if s3StatusCode(err) == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("delete bucket %q: %w", name, classifyS3Error(err))
}

func classifyS3Error(err error) error {
	switch s3ErrorCode(err) {
	case "InvalidAccessKeyId", "SignatureDoesNotMatch", "InvalidToken", "ExpiredToken":
		return fmt.Errorf("%w: %w", ErrGatewayAuth, err)
	case "AccessDenied":
		return fmt.Errorf("%w: %w", ErrPermissionDenied, err)
	}
	if s3StatusCode(err) == http.StatusForbidden {
		return fmt.Errorf("%w: %w", ErrPermissionDenied, err)
	}
	return err
}

func s3ErrorCode(err error) string {
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok {
		return apiErr.ErrorCode()
	}
	return ""
}

func s3StatusCode(err error) int {
	type httpError interface {
		error
		HTTPStatusCode() int
	}
	if respErr, ok := errors.AsType[httpError](err); ok {
		return respErr.HTTPStatusCode()
	}
	return 0
}

// CreateUser creates a new user via the versitygw Admin API.
func (c *Client) CreateUser(ctx context.Context, access, secret string, role auth.Role) error {
	account := auth.Account{
		Access: access,
		Secret: secret,
		Role:   role,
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

// GetUser retrieves an account and its stored secret from the Admin API.
func (c *Client) GetUser(ctx context.Context, access string) (auth.Account, error) {
	accounts, err := c.ListUsers(ctx)
	if err != nil {
		return auth.Account{}, fmt.Errorf("get user %q: %w", access, err)
	}
	for i := range accounts {
		if accounts[i].Access == access {
			return accounts[i], nil
		}
	}
	return auth.Account{}, fmt.Errorf("get user %q: %w", access, auth.ErrNoSuchUser)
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
	url := c.adminEndpoint + path
	if len(queryParams) > 0 {
		parts := make([]string, 0, len(queryParams))
		for k, v := range queryParams {
			parts = append(parts, k+"="+v)
		}
		url += "?" + strings.Join(parts, "&")
	}

	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, url, bodyReader)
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
