package versitygw

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const prefixListSIDSuffix = "-List"

var (
	prefixListActions      = []string{"s3:ListBucket", "s3:ListBucketVersions"}
	prefixReadActions      = prefixDataActions(readActions)
	prefixWriteActions     = prefixDataActions(writeActions)
	prefixReadWriteActions = slices.Concat(prefixReadActions, prefixWriteActions)
)

func prefixDataActions(actions []string) []string {
	return slices.DeleteFunc(slices.Clone(actions), func(action string) bool {
		return action == "s3:ListBucketMultipartUploads" || slices.Contains(prefixListActions, action)
	})
}

// ValidObjectPrefix reports whether prefix can safely be used as a literal directory in an S3 policy.
func ValidObjectPrefix(prefix string) bool {
	if !strings.HasSuffix(prefix, "/") || strings.HasPrefix(prefix, "/") ||
		strings.ContainsAny(prefix, "*?$\\%") || strings.Contains(prefix, "//") {
		return false
	}
	for part := range strings.SplitSeq(strings.TrimSuffix(prefix, "/"), "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

// PutPrefixedBucketPolicy replaces the account's scoped statements in a single
// policy write and verifies that the gateway stored the complete group.
func (c *Client) PutPrefixedBucketPolicy(ctx context.Context, bucket, principal string, mode AccessMode, prefix string) error {
	policy, err := c.readBucketPolicy(ctx, bucket)
	if err != nil {
		return err
	}
	if policy == nil {
		policy = &rawBucketPolicy{fields: policyObject{"Version": json.RawMessage(`"2012-10-17"`)}}
	}

	grant := prefixGrant{bucketARN: "arn:aws:s3:::" + bucket, principal: principal, sid: scopedStatementSID(principal)}
	data := grant.dataStatement(mode, prefix)
	var list prefixStatement
	if mode != AccessWriteOnly {
		list = grant.listStatement(prefix)
	}
	group, present, err := grant.findGroup(policy, &data, &list)
	if err != nil || present {
		return err
	}

	policy.statements = group.removeFrom(policy.statements)
	for _, stmt := range []*prefixStatement{&data, &list} {
		if stmt.Sid == "" {
			continue
		}
		raw, err := json.Marshal(stmt)
		if err != nil {
			return fmt.Errorf("marshal prefix grant statement: %w", err)
		}
		policy.statements = append(policy.statements, raw)
	}
	if err := c.writeBucketPolicy(ctx, bucket, policy, true); err != nil {
		return err
	}

	stored, err := c.readBucketPolicy(ctx, bucket)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBucketPolicyNotPersisted, err)
	}
	if stored != nil {
		_, present, err := grant.findGroup(stored, &data, &list)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrBucketPolicyNotPersisted, err)
		}
		if present {
			return nil
		}
	}
	return ErrBucketPolicyNotPersisted
}

type prefixGrant struct {
	bucketARN string
	principal string
	sid       string
}

type prefixStatement struct {
	Sid       string                         `json:"Sid"`
	Effect    string                         `json:"Effect"`
	Action    []string                       `json:"Action"`
	Resource  []string                       `json:"Resource"`
	Principal policyPrincipal                `json:"Principal"`
	Condition map[string]map[string][]string `json:"Condition,omitempty"`
}

func (g prefixGrant) dataStatement(mode AccessMode, prefix string) prefixStatement {
	objectARN := g.bucketARN + "/" + prefix + "*"
	stmt := prefixStatement{Sid: g.sid, Effect: "Allow", Principal: policyPrincipal{"AWS": {g.principal}}}
	switch mode {
	case AccessReadOnly:
		stmt.Action, stmt.Resource = prefixReadActions, []string{g.bucketARN, objectARN}
	case AccessWriteOnly:
		stmt.Action, stmt.Resource = prefixWriteActions, []string{objectARN}
	case AccessReadWrite:
		stmt.Action, stmt.Resource = prefixReadWriteActions, []string{g.bucketARN, objectARN}
	case AccessFull:
		// Full access is rejected before constructing a prefix grant.
	}
	return stmt
}

func (g prefixGrant) listStatement(prefix string) prefixStatement {
	return prefixStatement{
		Sid:       g.sid + prefixListSIDSuffix,
		Effect:    "Allow",
		Action:    prefixListActions,
		Resource:  []string{g.bucketARN},
		Principal: policyPrincipal{"AWS": {g.principal}},
		Condition: map[string]map[string][]string{"StringLike": {"s3:prefix": {prefix + "*"}}},
	}
}

// Keep at most one statement at either reserved SID. Duplicates do not prove
// ownership and must not be modified.
type prefixGroup struct {
	dataIndex int
	listIndex int
}

func (g prefixGroup) removeFrom(statements []json.RawMessage) []json.RawMessage {
	first, second := min(g.dataIndex, g.listIndex), max(g.dataIndex, g.listIndex)
	if second >= 0 {
		statements = slices.Delete(statements, second, second+1)
	}
	if first >= 0 {
		statements = slices.Delete(statements, first, first+1)
	}
	return statements
}

func (g prefixGrant) findGroup(policy *rawBucketPolicy, data, list *prefixStatement) (prefixGroup, bool, error) {
	group := prefixGroup{dataIndex: -1, listIndex: -1}
	var dataMatches, listMatches bool
	resources := []string{g.bucketARN, g.bucketARN + "/*"}
	for i, raw := range policy.statements {
		stmt, err := readPolicyStatement(raw)
		if err != nil {
			return group, false, err
		}
		switch {
		case matchesJSONString(stmt.fields["Sid"], data.Sid):
			if group.dataIndex >= 0 || (!g.owns(&stmt, false) && !stmt.matchesAnyScopedGrant(resources, g.principal)) {
				return group, false, ErrPolicyStatementConflict
			}
			group.dataIndex, dataMatches = i, data.matches(&stmt, g.principal)
		case matchesJSONString(stmt.fields["Sid"], g.sid+prefixListSIDSuffix):
			if group.listIndex >= 0 || !g.owns(&stmt, true) {
				return group, false, ErrPolicyStatementConflict
			}
			group.listIndex = i
			listMatches = list.Sid != "" && list.matches(&stmt, g.principal)
		default:
			fixedSID := matchesJSONString(stmt.fields["Sid"], driverPolicySID)
			if stmt.matchesShape(resources, AccessFull, fixedSID) {
				if slices.Contains(stmt.aws, g.principal) {
					return group, false, ErrPolicyStatementConflict
				}
			} else if fixedSID {
				return group, false, ErrPolicyStatementConflict
			}
		}
	}
	return group, dataMatches && (listMatches || (list.Sid == "" && group.listIndex < 0)), nil
}

// owns checks the whole driver statement, not only its reserved SID. Either
// statement can be recognized on its own so revoke can clean up partial grants.
func (g prefixGrant) owns(stmt *driverPolicyStatement, list bool) bool {
	if list {
		pattern := statementPrefixPattern(stmt)
		prefix, ok := strings.CutSuffix(pattern, "*")
		if !ok || !ValidObjectPrefix(prefix) {
			return false
		}
		want := g.listStatement(prefix)
		return want.matches(stmt, g.principal)
	}
	var resources []string
	if json.Unmarshal(stmt.fields["Resource"], &resources) != nil {
		return false
	}
	for _, resource := range resources {
		pattern, ok := strings.CutPrefix(resource, g.bucketARN+"/")
		if !ok {
			continue
		}
		prefix, ok := strings.CutSuffix(pattern, "*")
		if !ok || !ValidObjectPrefix(prefix) {
			return false
		}
		for _, mode := range []AccessMode{AccessReadOnly, AccessWriteOnly, AccessReadWrite} {
			want := g.dataStatement(mode, prefix)
			if want.matches(stmt, g.principal) {
				return true
			}
		}
	}
	return false
}

func (p *prefixStatement) matches(stmt *driverPolicyStatement, principal string) bool {
	wantFields := 5
	if p.Condition != nil {
		wantFields++
		if statementPrefixPattern(stmt) != p.Condition["StringLike"]["s3:prefix"][0] {
			return false
		}
	}
	if len(stmt.fields) != wantFields || !matchesJSONString(stmt.fields["Sid"], p.Sid) ||
		!matchesJSONString(stmt.fields["Effect"], p.Effect) ||
		!stmt.readAWSPrincipals(true) || len(stmt.aws) != 1 || stmt.aws[0] != principal {
		return false
	}
	var actual []string
	return json.Unmarshal(stmt.fields["Resource"], &actual) == nil && sameStrings(actual, p.Resource) &&
		json.Unmarshal(stmt.fields["Action"], &actual) == nil && sameStrings(actual, p.Action)
}

func statementPrefixPattern(stmt *driverPolicyStatement) string {
	var condition map[string]map[string][]string
	if json.Unmarshal(stmt.fields["Condition"], &condition) != nil || len(condition) != 1 || len(condition["StringLike"]) != 1 {
		return ""
	}
	prefixes := condition["StringLike"]["s3:prefix"]
	if len(prefixes) != 1 {
		return ""
	}
	return prefixes[0]
}

func (g prefixGrant) ownsEither(stmt *driverPolicyStatement) bool {
	sid := stmt.fields["Sid"]
	return (matchesJSONString(sid, g.sid) && g.owns(stmt, false)) ||
		(matchesJSONString(sid, g.sid+prefixListSIDSuffix) && g.owns(stmt, true))
}

func (c *Client) checkPrefixRevocation(ctx context.Context, bucket, principal string) error {
	policy, err := c.readBucketPolicy(ctx, bucket)
	if s3ErrorCode(err) == "NoSuchBucket" {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBucketPolicyNotPersisted, err)
	}
	if policy == nil {
		return nil
	}
	grant := prefixGrant{bucketARN: "arn:aws:s3:::" + bucket, principal: principal, sid: scopedStatementSID(principal)}
	for _, raw := range policy.statements {
		stmt, err := readPolicyStatement(raw)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrBucketPolicyNotPersisted, err)
		}
		if grant.ownsEither(&stmt) {
			return ErrBucketPolicyNotPersisted
		}
	}
	return nil
}
