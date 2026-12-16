package versitygw

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithy "github.com/aws/smithy-go"
	"github.com/versity/versitygw/auth"
)

// VersityGW uses MalformedPolicy for both size and validation errors.
const policySizeLimitMessage = "Normalized policy document exceeds the maximum allowed size of 20480 bytes"

const maxPolicySize = 20480

// ErrPolicyStatementConflict reports that a matching SID belongs to a foreign policy statement.
var ErrPolicyStatementConflict = errors.New("bucket policy statement with matching SID is not owned by the driver")

type bucketPolicyKey struct {
	endpoint string
	bucket   string
}

type bucketPolicyLock struct {
	sync.Mutex
	users int
}

var bucketPolicyLocks = struct {
	sync.Mutex
	byBucket map[bucketPolicyKey]*bucketPolicyLock
}{byBucket: make(map[bucketPolicyKey]*bucketPolicyLock)}

func lockBucketPolicy(key bucketPolicyKey) *bucketPolicyLock {
	bucketPolicyLocks.Lock()
	lock := bucketPolicyLocks.byBucket[key]
	if lock == nil {
		lock = &bucketPolicyLock{}
		bucketPolicyLocks.byBucket[key] = lock
	}
	lock.users++
	bucketPolicyLocks.Unlock()
	lock.Lock()
	return lock
}

func unlockBucketPolicy(key bucketPolicyKey, lock *bucketPolicyLock) {
	lock.Unlock()
	bucketPolicyLocks.Lock()
	lock.users--
	if lock.users == 0 {
		delete(bucketPolicyLocks.byBucket, key)
	}
	bucketPolicyLocks.Unlock()
}

// StatementSID returns the driver-owned policy statement ID for a principal.
func StatementSID(principal string) string {
	const prefix = "cosi"
	var sid strings.Builder
	sid.Grow(len(prefix) + len(principal))
	sid.WriteString(prefix)
	for i := range len(principal) {
		b := principal[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') {
			sid.WriteByte(b)
		}
	}
	return sid.String()
}

type accessStatement struct {
	SID       string `json:"Sid"`
	Effect    string `json:"Effect"`
	Principal struct {
		AWS [1]string `json:"AWS"`
	} `json:"Principal"`
	Action   []string `json:"Action"`
	Resource []string `json:"Resource"`
}

// SetAccessStatement replaces the principal's driver-owned statement. No actions removes it.
func (c *Client) SetAccessStatement(ctx context.Context, bucket, principal string, actions, resources []string) error {
	sid := StatementSID(principal)
	if len(actions) == 0 {
		return c.updateAccessStatement(ctx, bucket, principal, sid, nil, false)
	}
	if resources == nil {
		resources = []string{}
	}
	statement := accessStatement{SID: sid, Effect: "Allow", Action: actions, Resource: resources}
	statement.Principal.AWS[0] = principal
	encoded, err := json.Marshal(statement)
	if err != nil {
		return fmt.Errorf("encode access statement for bucket %q: %w", bucket, err)
	}
	return c.updateAccessStatement(ctx, bucket, principal, sid, encoded, false)
}

// RemoveAccessStatement removes only the principal's driver-owned statement.
// It leaves malformed policies untouched so account revocation can proceed.
func (c *Client) RemoveAccessStatement(ctx context.Context, bucket, principal string) error {
	return c.updateAccessStatement(ctx, bucket, principal, StatementSID(principal), nil, true)
}

func (c *Client) updateAccessStatement(ctx context.Context, bucket, principal, sid string, replacement json.RawMessage, suppressInvalidPolicy bool) error {
	key := bucketPolicyKey{endpoint: c.s3Endpoint, bucket: bucket}
	lock := lockBucketPolicy(key)
	defer unlockBucketPolicy(key, lock)

	policy, err := c.getBucketPolicy(ctx, bucket)
	var changed bool
	if err == nil {
		changed, err = policy.replaceStatement(sid, principal, replacement)
		if err != nil {
			err = fmt.Errorf("read policy statements for bucket %q: %w", bucket, err)
		}
	}
	if err != nil {
		if replacement == nil && (errors.Is(err, ErrNoSuchBucket) || suppressInvalidPolicy && errors.Is(err, ErrInvalidPolicy)) {
			return nil
		}
		return err
	}
	if !changed {
		return nil
	}
	if len(policy.statements) == 0 {
		return c.deleteBucketPolicy(ctx, bucket)
	}
	encoded := policy.encode()
	if !suppressInvalidPolicy {
		var compact bytes.Buffer
		if err := json.Compact(&compact, []byte(encoded)); err != nil {
			return fmt.Errorf("compact policy for bucket %q: %w: %w", bucket, ErrInvalidPolicy, err)
		}
		if compact.Len() > maxPolicySize {
			return fmt.Errorf("put policy for bucket %q: %w", bucket, ErrPolicyTooLarge)
		}
	}
	// Send the original formatting so existing statements are preserved byte-for-byte.
	if err := c.putBucketPolicy(ctx, bucket, encoded); err != nil {
		if replacement == nil && errors.Is(err, ErrNoSuchBucket) {
			return nil
		}
		return err
	}
	if replacement == nil {
		return nil
	}

	persisted, err := c.getBucketPolicy(ctx, bucket)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPolicyVerification, err)
	}
	matched, count, err := persisted.matchingStatements(sid)
	if err != nil {
		return fmt.Errorf("verify policy for bucket %q: %w: %w", bucket, ErrPolicyVerification, err)
	}
	if count == 1 && equalPolicyStatements(matched, replacement) {
		return nil
	}
	if count == 0 {
		// A gateway can drop the SID without dropping the account reference.
		referenced, err := persisted.referencesPrincipal(principal)
		if err != nil {
			return fmt.Errorf("verify policy for bucket %q: %w: %w", bucket, ErrPolicyVerification, err)
		}
		if !referenced {
			return fmt.Errorf("verify policy for bucket %q: %w", bucket, ErrPolicyNotPersisted)
		}
	}
	return fmt.Errorf("verify policy for bucket %q: %w: %w", bucket, ErrPolicyNotPersisted, ErrPolicyVerification)
}

func (c *Client) getBucketPolicy(ctx context.Context, bucket string) (policyDocument, error) {
	resp, err := c.s3Client.GetBucketPolicy(ctx, &s3.GetBucketPolicyInput{Bucket: aws.String(bucket)})
	if err != nil {
		switch s3ErrorCode(err) {
		case "NoSuchBucketPolicy":
			return policyDocument{before: `{"Version":"2012-10-17","Statement":`, after: `}`}, nil
		case "NoSuchBucket":
			return policyDocument{}, fmt.Errorf("get policy for bucket %q: %w: %w", bucket, ErrNoSuchBucket, err)
		default:
			return policyDocument{}, fmt.Errorf("get policy for bucket %q: %w", bucket, classifyS3Error(err))
		}
	}
	policy, err := decodeBucketPolicy(aws.ToString(resp.Policy))
	if err != nil {
		return policyDocument{}, fmt.Errorf("decode policy for bucket %q: %w: %w", bucket, ErrInvalidPolicy, err)
	}
	return policy, nil
}

func (c *Client) putBucketPolicy(ctx context.Context, bucket, policy string) error {
	_, err := c.s3Client.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: aws.String(bucket), Policy: &policy})
	if err == nil {
		return nil
	}
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok {
		switch apiErr.ErrorCode() {
		case "NoSuchBucket":
			return fmt.Errorf("put policy for bucket %q: %w: %w", bucket, ErrNoSuchBucket, err)
		case "MalformedPolicy":
			if apiErr.ErrorMessage() == policySizeLimitMessage {
				return fmt.Errorf("put policy for bucket %q: %w: %w", bucket, ErrPolicyTooLarge, err)
			}
		}
	}
	return fmt.Errorf("put policy for bucket %q: %w", bucket, classifyS3Error(err))
}

func (c *Client) deleteBucketPolicy(ctx context.Context, bucket string) error {
	_, err := c.s3Client.DeleteBucketPolicy(ctx, &s3.DeleteBucketPolicyInput{Bucket: aws.String(bucket)})
	if err != nil {
		switch s3ErrorCode(err) {
		case "NoSuchBucket", "NoSuchBucketPolicy":
			return nil
		default:
			return fmt.Errorf("delete policy for bucket %q: %w", bucket, classifyS3Error(err))
		}
	}
	return nil
}

// Splice just the Statement array. json.Marshal compacts even json.RawMessage values.
type policyDocument struct {
	before     string
	after      string
	statements []json.RawMessage
}

func decodeBucketPolicy(body string) (policyDocument, error) {
	var policy policyDocument
	decoder := json.NewDecoder(strings.NewReader(body))
	// VersityGW matches the top-level Statement field case-insensitively.
	span, err := decodeJSONField(decoder, "Statement", true, &policy.statements)
	if err != nil {
		return policyDocument{}, err
	}
	if strings.Trim(body[decoder.InputOffset():], " \t\r\n") != "" {
		return policyDocument{}, errors.New("unexpected data after bucket policy object")
	}
	if policy.statements == nil {
		return policyDocument{}, errors.New("bucket policy has no Statement array")
	}
	start := span.start + strings.IndexByte(body[span.start:span.end], '[')
	policy.before, policy.after = body[:start], body[span.end:]
	return policy, nil
}

func (p *policyDocument) replaceStatement(sid, principal string, replacement json.RawMessage) (bool, error) {
	updated := p.statements[:0]
	found, changed := false, false
	for _, statement := range p.statements {
		currentSID, err := decodeStatementSID(statement)
		if err != nil {
			return false, err
		}
		if currentSID != sid {
			updated = append(updated, statement)
			continue
		}
		if !ownsStatement(statement, principal) {
			if replacement != nil {
				return false, ErrPolicyStatementConflict
			}
			updated = append(updated, statement)
			continue
		}
		if !found && replacement != nil {
			updated = append(updated, replacement)
			changed = !bytes.Equal(statement, replacement)
		} else {
			changed = true
		}
		found = true
	}
	if !found && replacement != nil {
		updated = append(updated, replacement)
		changed = true
	}
	p.statements = updated
	return changed, nil
}

func ownsStatement(statement json.RawMessage, principal string) bool {
	fields := uniqueObjectFields(statement)
	// Reject ambiguous aliases as well as exact matches for unsupported fields.
	for field := range fields {
		switch strings.ToLower(field) {
		case "condition", "notprincipal", "notaction", "notresource":
			return false
		case "sid", "effect", "principal", "action", "resource":
			switch field {
			case "Sid", "Effect", "Principal", "Action", "Resource":
			default:
				return false
			}
		}
	}

	var effect string
	if fields["Action"] == nil || fields["Resource"] == nil ||
		json.Unmarshal(fields["Effect"], &effect) != nil || effect != "Allow" {
		return false
	}
	principals := uniqueObjectFields(fields["Principal"])
	if len(principals) != 1 || principals["AWS"] == nil {
		return false
	}
	var single string
	if json.Unmarshal(principals["AWS"], &single) == nil && single == principal {
		return true
	}
	var list []string
	return json.Unmarshal(principals["AWS"], &list) == nil && len(list) == 1 && list[0] == principal
}

// uniqueObjectFields returns nil for non-objects or duplicate keys; neither can prove ownership.
func uniqueObjectFields(raw json.RawMessage) map[string]json.RawMessage {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return nil
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || fields[key] != nil {
			return nil
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil
		}
		fields[key] = value
	}
	return fields
}

func (p *policyDocument) matchingStatements(sid string) (matched json.RawMessage, count int, err error) {
	for _, statement := range p.statements {
		currentSID, err := decodeStatementSID(statement)
		if err != nil {
			return nil, 0, err
		}
		if currentSID == sid {
			matched = statement
			count++
		}
	}
	return matched, count, nil
}

func (p *policyDocument) referencesPrincipal(principal string) (bool, error) {
	for _, statement := range p.statements {
		var fields struct {
			Principal auth.Principals
		}
		if err := json.Unmarshal(statement, &fields); err != nil {
			return false, fmt.Errorf("decode policy statement principal: %w: %w", ErrInvalidPolicy, err)
		}
		if _, found := fields.Principal[principal]; found {
			return true, nil
		}
	}
	return false, nil
}

func decodeStatementSID(statement json.RawMessage) (string, error) {
	var rawSID json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(statement))
	if _, err := decodeJSONField(decoder, "Sid", false, &rawSID); err != nil {
		return "", fmt.Errorf("decode policy statement: %w: %w", ErrInvalidPolicy, err)
	}
	// VersityGW ignores Sid. Only strings can identify a driver-owned statement.
	if len(rawSID) == 0 || rawSID[0] != '"' {
		return "", nil
	}
	var sid string
	if err := json.Unmarshal(rawSID, &sid); err != nil {
		return "", fmt.Errorf("decode policy statement Sid: %w: %w", ErrInvalidPolicy, err)
	}
	return sid, nil
}

func equalPolicyStatements(got, want json.RawMessage) bool {
	if bytes.Equal(got, want) {
		return true
	}
	var decodedGot, decodedWant any
	return json.Unmarshal(got, &decodedGot) == nil &&
		json.Unmarshal(want, &decodedWant) == nil &&
		reflect.DeepEqual(decodedGot, decodedWant)
}

func (p *policyDocument) encode() string {
	size := len(p.before) + len(p.after) + 2 + max(0, len(p.statements)-1)
	for _, statement := range p.statements {
		size += len(statement)
	}
	var out strings.Builder
	out.Grow(size)
	out.WriteString(p.before)
	out.WriteByte('[')
	for i, statement := range p.statements {
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(statement)
	}
	out.WriteByte(']')
	out.WriteString(p.after)
	return out.String()
}

type jsonFieldSpan struct {
	start int // offset before the colon
	end   int // offset after the value
}

type discardedJSON struct{}

func (*discardedJSON) UnmarshalJSON([]byte) error { return nil }

// decodeJSONField decodes only the requested field, retaining its last value and offsets.
func decodeJSONField(decoder *json.Decoder, field string, fold bool, value any) (jsonFieldSpan, error) {
	opening, err := decoder.Token()
	if err != nil {
		return jsonFieldSpan{}, fmt.Errorf("read JSON object: %w", err)
	}
	if opening != json.Delim('{') {
		return jsonFieldSpan{}, errors.New("expected JSON object")
	}
	var span jsonFieldSpan
	var ignored discardedJSON
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return jsonFieldSpan{}, fmt.Errorf("read JSON field name: %w", err)
		}
		key, ok := token.(string)
		if !ok {
			return jsonFieldSpan{}, errors.New("expected JSON field name")
		}
		if key == field || (fold && strings.EqualFold(key, field)) {
			span.start = int(decoder.InputOffset())
			if err := decoder.Decode(value); err != nil {
				return jsonFieldSpan{}, fmt.Errorf("decode JSON field %q: %w", key, err)
			}
			span.end = int(decoder.InputOffset())
		} else if err := decoder.Decode(&ignored); err != nil {
			return jsonFieldSpan{}, fmt.Errorf("read JSON field %q: %w", key, err)
		}
	}
	if _, err := decoder.Token(); err != nil {
		return jsonFieldSpan{}, fmt.Errorf("close JSON object: %w", err)
	}
	return span, nil
}
