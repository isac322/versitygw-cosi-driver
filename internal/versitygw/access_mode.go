package versitygw

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
)

// AccessMode selects the S3 actions granted to a COSI account.
type AccessMode string

// Access mode presets supported by BucketAccessClass.
const (
	AccessFull      AccessMode = "full"
	AccessReadOnly  AccessMode = "read-only"
	AccessWriteOnly AccessMode = "write-only"
	AccessReadWrite AccessMode = "read-write"
)

var (
	readActions = []string{
		"s3:GetObject", "s3:ListBucket", "s3:ListBucketVersions", "s3:GetObjectVersion", "s3:GetBucketLocation",
	}
	writeActions = []string{
		"s3:PutObject", "s3:DeleteObject", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts", "s3:ListBucketMultipartUploads",
	}
	readWriteActions = slices.Concat(readActions, writeActions)
)

// Valid reports whether this mode is a supported preset.
func (m AccessMode) Valid() bool {
	return m == AccessFull || m.scopedActions() != nil
}

func (m AccessMode) scopedActions() []string {
	switch m {
	case AccessReadOnly:
		return readActions
	case AccessWriteOnly:
		return writeActions
	case AccessReadWrite:
		return readWriteActions
	default:
		return nil
	}
}

func (m AccessMode) statementSID(principal string) string {
	if m == AccessFull {
		return driverPolicySID
	}
	return scopedStatementSID(principal)
}

func scopedStatementSID(principal string) string {
	// Hash the account rather than replacing punctuation, which could alias two IDs.
	hash := sha256.Sum256([]byte(principal))
	return driverPolicySID + "-" + hex.EncodeToString(hash[:])
}
