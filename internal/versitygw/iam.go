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
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

const (
	// IAMUserPath identifies users managed by the driver.
	IAMUserPath = "/versitygw-cosi-driver/"
	// MaxIAMInlinePolicyBytes is the IAM API's compacted user policy limit.
	MaxIAMInlinePolicyBytes = 2048
)

var (
	// ErrUserConflict indicates an existing IAM user outside the driver path.
	ErrUserConflict = errors.New("IAM user is not owned by the driver")
	// ErrIAMNoSuchEntity indicates an absent IAM entity.
	ErrIAMNoSuchEntity = errors.New("IAM entity does not exist")
	errIAMEntityExists = errors.New("IAM entity already exists")
)

// IAMClient calls the standalone VersityGW IAM Query API.
type IAMClient struct {
	endpoint    string
	credentials aws.Credentials
	signer      *v4.Signer
	httpClient  *http.Client
}

// IAMUser contains the identity attributes used to check ownership.
type IAMUser struct {
	Name string `xml:"UserName"`
	Path string `xml:"Path"`
	ARN  string `xml:"Arn"`
}

// NewIAMClient creates a client for the validated IAM endpoint.
func NewIAMClient(endpoint, accessKey, secretKey string) *IAMClient {
	return &IAMClient{
		endpoint: endpoint, credentials: aws.Credentials{AccessKeyID: accessKey, SecretAccessKey: secretKey},
		signer: v4.NewSigner(),
		httpClient: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
}

// EnsureIAMUser creates a user or verifies ownership of the existing user.
func (c *IAMClient) EnsureIAMUser(ctx context.Context, userName, path string) (IAMUser, error) {
	var result struct {
		User IAMUser `xml:"CreateUserResult>User"`
	}
	err := c.query(ctx, "CreateUser", url.Values{"UserName": {userName}, "Path": {path}}, &result)
	existing := errors.Is(err, errIAMEntityExists)
	if existing {
		result.User, err = c.GetIAMUser(ctx, userName)
	}
	if err != nil {
		return IAMUser{}, err
	}
	if result.User.Name != userName || result.User.Path == "" {
		return IAMUser{}, errors.New("IAM returned an unexpected user identity")
	}
	if result.User.Path != path {
		if existing {
			return IAMUser{}, ErrUserConflict
		}
		return IAMUser{}, errors.New("IAM created a user with an unexpected path")
	}
	return result.User, nil
}

// GetIAMUser returns the IAM identity without modifying it.
func (c *IAMClient) GetIAMUser(ctx context.Context, userName string) (IAMUser, error) {
	var result struct {
		User IAMUser `xml:"GetUserResult>User"`
	}
	err := c.query(ctx, "GetUser", url.Values{"UserName": {userName}}, &result)
	return result.User, err
}

func compactIAMPolicy(policy []byte) ([]byte, error) {
	var compact bytes.Buffer
	if err := json.Compact(&compact, policy); err != nil {
		return nil, ErrInvalidPolicy
	}
	if compact.Len() > MaxIAMInlinePolicyBytes {
		return nil, ErrPolicyTooLarge
	}
	return compact.Bytes(), nil
}

// PutIAMUserInlinePolicy replaces the named inline policy.
func (c *IAMClient) PutIAMUserInlinePolicy(ctx context.Context, userName, policyName string, policyDoc []byte) error {
	compact, err := compactIAMPolicy(policyDoc)
	if err != nil {
		return err
	}
	return c.query(ctx, "PutUserPolicy", url.Values{"UserName": {userName}, "PolicyName": {policyName}, "PolicyDocument": {string(compact)}}, nil)
}

// CreateIAMAccessKey mints a key pair once; IAM does not return the secret again.
func (c *IAMClient) CreateIAMAccessKey(ctx context.Context, userName string) (accessKeyID, secretAccessKey string, err error) {
	var result struct {
		Key struct {
			AccessKeyID     string `xml:"AccessKeyId"`
			SecretAccessKey string
		} `xml:"CreateAccessKeyResult>AccessKey"`
	}
	if err := c.query(ctx, "CreateAccessKey", url.Values{"UserName": {userName}}, &result); err != nil {
		return "", "", err
	}
	if result.Key.AccessKeyID == "" || result.Key.SecretAccessKey == "" {
		return "", "", errors.New("IAM returned an incomplete access key")
	}
	return result.Key.AccessKeyID, result.Key.SecretAccessKey, nil
}

// ListIAMAccessKeys returns the IDs of all access keys for the user.
func (c *IAMClient) ListIAMAccessKeys(ctx context.Context, userName string) ([]string, error) {
	values := url.Values{"UserName": {userName}}
	var keys []string
	for {
		var response struct {
			Result struct {
				Keys []struct {
					ID string `xml:"AccessKeyId"`
				} `xml:"AccessKeyMetadata>member"`
				IsTruncated bool
				Marker      string
			} `xml:"ListAccessKeysResult"`
		}
		if err := c.query(ctx, "ListAccessKeys", values, &response); err != nil {
			return nil, err
		}
		for _, key := range response.Result.Keys {
			keys = append(keys, key.ID)
		}
		if !response.Result.IsTruncated {
			return keys, nil
		}
		if response.Result.Marker == "" || response.Result.Marker == values.Get("Marker") {
			return nil, errors.New("IAM returned an invalid access key page marker")
		}
		values.Set("Marker", response.Result.Marker)
	}
}

// DeleteIAMAccessKey removes a key if it exists.
func (c *IAMClient) DeleteIAMAccessKey(ctx context.Context, userName, accessKeyID string) error {
	return c.delete(ctx, "DeleteAccessKey", url.Values{"UserName": {userName}, "AccessKeyId": {accessKeyID}})
}

// DeleteIAMUserInlinePolicy removes a policy if it exists.
func (c *IAMClient) DeleteIAMUserInlinePolicy(ctx context.Context, userName, policyName string) error {
	return c.delete(ctx, "DeleteUserPolicy", url.Values{"UserName": {userName}, "PolicyName": {policyName}})
}

// DeleteIAMUser removes an empty IAM user if it exists.
func (c *IAMClient) DeleteIAMUser(ctx context.Context, userName string) error {
	return c.delete(ctx, "DeleteUser", url.Values{"UserName": {userName}})
}

func (c *IAMClient) delete(ctx context.Context, action string, values url.Values) error {
	err := c.query(ctx, action, values, nil)
	if errors.Is(err, ErrIAMNoSuchEntity) {
		return nil
	}
	return err
}

func (c *IAMClient) query(ctx context.Context, action string, values url.Values, result any) error {
	values.Set("Action", action)
	values.Set("Version", "2010-05-08")
	body := values.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, strings.NewReader(body))
	if err != nil {
		return fmt.Errorf("build IAM request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	hash := sha256.Sum256([]byte(body))
	if err := c.signer.SignHTTP(ctx, c.credentials, req, hex.EncodeToString(hash[:]), "iam", defaultRegion, time.Now()); err != nil {
		return fmt.Errorf("sign IAM request: %w", err)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("send IAM request: %w", err)
	}
	defer resp.Body.Close()
	const maxResponseBytes = 1 << 20
	reader := io.LimitReader(resp.Body, maxResponseBytes)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var reply struct {
			Code string `xml:"Error>Code"`
		}
		_ = xml.NewDecoder(reader).Decode(&reply)
		switch reply.Code {
		case "EntityAlreadyExists":
			return errIAMEntityExists
		case "NoSuchEntity":
			return ErrIAMNoSuchEntity
		case "AccessDenied", "AccessDeniedException":
			return ErrPermissionDenied
		case "InvalidClientTokenId", "SignatureDoesNotMatch":
			return ErrGatewayAuth
		}
		if resp.StatusCode == http.StatusForbidden {
			return ErrPermissionDenied
		}
		// The response body may echo submitted credentials or policy contents.
		return fmt.Errorf("IAM %s returned HTTP %d", action, resp.StatusCode)
	}
	if result == nil {
		_, _ = io.Copy(io.Discard, reader)
		return nil
	}
	if err := xml.NewDecoder(reader).Decode(result); err != nil {
		return errors.New("invalid IAM response")
	}
	return nil
}
