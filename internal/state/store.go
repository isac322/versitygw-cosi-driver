// Package state persists grant intent and one-time IAM credentials.
package state

import (
	"context"
	"errors"
	"maps"
	"slices"
)

var (
	// ErrNotFound indicates an absent grant record.
	ErrNotFound = errors.New("grant record not found")
	// ErrAlreadyExists indicates that Create collided with an existing grant.
	ErrAlreadyExists = errors.New("grant record already exists")
	// ErrConflict indicates an update with a stale resource version.
	ErrConflict = errors.New("grant record version conflict")
)

// Bucket records the requested access modes for one bucket.
type Bucket struct {
	BucketID       string `json:"bucketId"`
	ObjectData     int32  `json:"objectData"`
	ObjectMetadata int32  `json:"objectMetadata"`
	BucketMetadata int32  `json:"bucketMetadata"`
}

// GrantRecord holds canonical intent, ownership metadata, and issued credentials.
type GrantRecord struct {
	AccountID       string            `json:"accountId"`
	IdentityMode    string            `json:"identityMode"`
	Protocol        int32             `json:"protocol"`
	AuthType        int32             `json:"authType"`
	IntentHash      string            `json:"intentHash"`
	Buckets         []Bucket          `json:"buckets"`
	Parameters      map[string]string `json:"parameters,omitempty"`
	IAMUserName     string            `json:"iamUserName,omitempty"`
	IAMUserPath     string            `json:"iamUserPath,omitempty"`
	IAMUserARN      string            `json:"iamUserArn,omitempty"`
	AccessKeyID     string            `json:"-"`
	SecretAccessKey string            `json:"-"`
	ResourceVersion string            `json:"-"`
}

// Store reserves grant intent before backend writes. A successful Create or
// Update sets record.ResourceVersion to the version persisted by the store.
type Store interface {
	Get(ctx context.Context, accountID string) (*GrantRecord, error)
	Create(ctx context.Context, record *GrantRecord) error
	Update(ctx context.Context, record *GrantRecord) error
	Delete(ctx context.Context, accountID string) error
}

func clone(record *GrantRecord) *GrantRecord {
	copyRecord := *record
	copyRecord.Buckets = slices.Clone(record.Buckets)
	copyRecord.Parameters = maps.Clone(record.Parameters)
	return &copyRecord
}
