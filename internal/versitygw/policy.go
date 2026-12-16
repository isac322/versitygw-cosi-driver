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
	Action    []string         `json:"Action"`
	Resource  []string         `json:"Resource"`
	Condition *prefixCondition `json:"Condition,omitempty"`
}

type prefixCondition struct {
	StringLike prefixMatch
}

type prefixMatch struct {
	Prefix [1]string `json:"s3:prefix"`
}

// AccessPolicy describes the unconditioned actions and optional prefix-scoped listing actions.
type AccessPolicy struct {
	Actions      []string
	Resources    []string
	ObjectPrefix string
	ListObjects  bool
}

// ValidObjectPrefix reports whether prefix is a literal directory prefix.
func ValidObjectPrefix(prefix string) bool {
	if !strings.HasSuffix(prefix, "/") || strings.HasPrefix(prefix, "/") ||
		strings.ContainsAny(prefix, "*?$\\%") || strings.Contains(prefix, "//") {
		return false
	}
	for segment := range strings.SplitSeq(strings.TrimSuffix(prefix, "/"), "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

type statementGroup struct {
	sid, listSID string
	principal    string
	bucket       string
	replacements [2]json.RawMessage
}

func newStatementGroup(bucket, principal string) statementGroup {
	sid := StatementSID(principal)
	return statementGroup{sid: sid, listSID: sid + "List", bucket: bucket, principal: principal}
}

func (g *statementGroup) index(sid string) int {
	switch sid {
	case g.sid:
		return 0
	case g.listSID:
		return 1
	default:
		return -1
	}
}

func (g *statementGroup) empty() bool {
	return g.replacements[0] == nil && g.replacements[1] == nil
}

// SetAccessPolicy replaces the principal's driver-owned statement group. No actions removes it.
func (c *Client) SetAccessPolicy(ctx context.Context, bucket, principal string, policy AccessPolicy) error {
	group := newStatementGroup(bucket, principal)
	if len(policy.Actions) != 0 {
		if policy.Resources == nil {
			policy.Resources = []string{}
		}
		statement := accessStatement{SID: group.sid, Effect: "Allow", Action: policy.Actions, Resource: policy.Resources}
		statement.Principal.AWS[0] = principal
		encoded, err := json.Marshal(statement)
		if err != nil {
			return fmt.Errorf("encode access statement for bucket %q: %w", bucket, err)
		}
		group.replacements[0] = encoded
	}
	if policy.ListObjects {
		statement := accessStatement{
			SID:       group.listSID,
			Effect:    "Allow",
			Action:    []string{auth.ListBucketAction.String(), auth.ListBucketVersionsAction.String()},
			Resource:  []string{"arn:aws:s3:::" + bucket},
			Condition: &prefixCondition{StringLike: prefixMatch{Prefix: [1]string{policy.ObjectPrefix + "*"}}},
		}
		statement.Principal.AWS[0] = principal
		encoded, err := json.Marshal(statement)
		if err != nil {
			return fmt.Errorf("encode listing statement for bucket %q: %w", bucket, err)
		}
		group.replacements[1] = encoded
	}
	return c.updateAccessPolicy(ctx, &group, false)
}

// RemoveAccessPolicy removes only the principal's driver-owned statement group.
// It leaves malformed policies untouched so account revocation can proceed.
func (c *Client) RemoveAccessPolicy(ctx context.Context, bucket, principal string) error {
	group := newStatementGroup(bucket, principal)
	return c.updateAccessPolicy(ctx, &group, true)
}

func (c *Client) updateAccessPolicy(ctx context.Context, group *statementGroup, suppressInvalidPolicy bool) error {
	bucket := group.bucket
	key := bucketPolicyKey{endpoint: c.s3Endpoint, bucket: bucket}
	lock := lockBucketPolicy(key)
	defer unlockBucketPolicy(key, lock)

	policy, err := c.getBucketPolicy(ctx, bucket)
	var changed bool
	if err == nil {
		changed, err = policy.replaceStatementGroup(group)
		if err != nil {
			err = fmt.Errorf("read policy statements for bucket %q: %w", bucket, err)
		}
	}
	if err != nil {
		if group.empty() && (errors.Is(err, ErrNoSuchBucket) || suppressInvalidPolicy && errors.Is(err, ErrInvalidPolicy)) {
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
		if group.empty() && errors.Is(err, ErrNoSuchBucket) {
			return nil
		}
		return err
	}
	if group.empty() {
		return nil
	}

	persisted, err := c.getBucketPolicy(ctx, bucket)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPolicyVerification, err)
	}
	matches, err := persisted.matchesStatementGroup(group)
	if err != nil {
		return fmt.Errorf("verify policy for bucket %q: %w: %w", bucket, ErrPolicyVerification, err)
	}
	if matches {
		return nil
	}
	// A gateway can drop a SID without dropping the account reference.
	referenced, err := persisted.referencesPrincipal(group.principal)
	if err != nil {
		return fmt.Errorf("verify policy for bucket %q: %w: %w", bucket, ErrPolicyVerification, err)
	}
	if !referenced {
		return fmt.Errorf("verify policy for bucket %q: %w", bucket, ErrPolicyNotPersisted)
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

func (p *policyDocument) replaceStatementGroup(group *statementGroup) (bool, error) {
	updated := p.statements[:0]
	var found [2]bool
	changed := false
	for _, statement := range p.statements {
		sid, err := decodeStatementSID(statement)
		if err != nil {
			return false, err
		}
		index := group.index(sid)
		if index < 0 {
			updated = append(updated, statement)
			continue
		}
		replacement := group.replacements[index]
		if !group.ownsStatement(statement, index) {
			if replacement != nil {
				return false, ErrPolicyStatementConflict
			}
			updated = append(updated, statement)
			continue
		}
		if !found[index] && replacement != nil {
			updated = append(updated, replacement)
			changed = changed || !bytes.Equal(statement, replacement)
		} else {
			changed = true
		}
		found[index] = true
	}
	for index, replacement := range group.replacements {
		if !found[index] && replacement != nil {
			updated = append(updated, replacement)
			changed = true
		}
	}
	p.statements = updated
	return changed, nil
}

func (g *statementGroup) ownsStatement(statement json.RawMessage, index int) bool {
	fields := uniqueObjectFields(statement)
	// Reject ambiguous aliases as well as exact matches for unsupported fields.
	for field := range fields {
		switch strings.ToLower(field) {
		case "condition":
			if field != "Condition" || index != 1 {
				return false
			}
		case "notprincipal", "notaction", "notresource":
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
	if json.Unmarshal(principals["AWS"], &single) != nil {
		var list []string
		if json.Unmarshal(principals["AWS"], &list) != nil || len(list) != 1 {
			return false
		}
		single = list[0]
	}
	return single == g.principal && (index == 0 || g.ownsListing(fields))
}

func (g *statementGroup) ownsListing(fields map[string]json.RawMessage) bool {
	// A List SID alone does not establish ownership. Match the form the driver writes.
	var actions, resources, patterns []string
	condition := uniqueObjectFields(fields["Condition"])
	like := uniqueObjectFields(condition["StringLike"])
	if len(condition) != 1 || len(like) != 1 ||
		json.Unmarshal(like["s3:prefix"], &patterns) != nil || len(patterns) != 1 {
		return false
	}
	prefix, ok := strings.CutSuffix(patterns[0], "*")
	if !ok || !ValidObjectPrefix(prefix) {
		return false
	}
	if json.Unmarshal(fields["Resource"], &resources) != nil || len(resources) != 1 ||
		resources[0] != "arn:aws:s3:::"+g.bucket {
		return false
	}
	if json.Unmarshal(fields["Action"], &actions) != nil || len(actions) != 2 {
		return false
	}
	bucket, versions := auth.ListBucketAction.String(), auth.ListBucketVersionsAction.String()
	return actions[0] == bucket && actions[1] == versions || actions[0] == versions && actions[1] == bucket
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

func (p *policyDocument) matchesStatementGroup(group *statementGroup) (bool, error) {
	var found [2]bool
	for _, statement := range p.statements {
		sid, err := decodeStatementSID(statement)
		if err != nil {
			return false, err
		}
		index := group.index(sid)
		if index < 0 {
			continue
		}
		want := group.replacements[index]
		if want == nil && !group.ownsStatement(statement, index) {
			continue
		}
		if want == nil || found[index] || !equalPolicyStatements(statement, want) {
			return false, nil
		}
		found[index] = true
	}
	return found[0] == (group.replacements[0] != nil) &&
		found[1] == (group.replacements[1] != nil), nil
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
