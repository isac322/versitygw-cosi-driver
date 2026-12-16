package driver

import (
	"github.com/versity/versitygw/auth"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

var (
	objectDataRead = []auth.Action{
		auth.GetObjectAction,
		auth.GetObjectVersionAction,
		auth.GetIncompleteUploadAction,
		auth.ListBucketAction,
		auth.ListBucketVersionsAction,
		auth.ListBucketMultipartUploadsAction,
		auth.ListMultipartUploadPartsAction,
	}
	objectDataWrite = []auth.Action{
		auth.PutObjectAction,
		auth.DeleteObjectAction,
		auth.DeleteObjectVersionAction,
		auth.AbortMultipartUploadAction,
	}
	objectMetadataRead = []auth.Action{
		auth.GetObjectTaggingAction,
		auth.GetObjectVersionTaggingAction,
		auth.GetObjectRetentionAction,
		auth.GetObjectLegalHoldAction,
	}
	objectAttributesRead = []auth.Action{
		auth.GetObjectAttributesAction,
		auth.GetObjectVersionAttributesAction,
	}
	objectMetadataWrite = []auth.Action{
		auth.PutObjectTaggingAction,
		auth.PutObjectVersionTaggingAction,
		auth.DeleteObjectTaggingAction,
		auth.DeleteObjectVersionTaggingAction,
		auth.PutObjectRetentionAction,
		auth.PutObjectLegalHoldAction,
	}
	bucketMetadataRead = []auth.Action{
		auth.GetBucketTaggingAction,
		auth.GetBucketVersioningAction,
		auth.GetBucketCorsAction,
		auth.GetBucketObjectLockConfigurationAction,
		auth.GetBucketOwnershipControlsAction,
		auth.GetBucketAclAction,
		auth.GetBucketLocationAction,
	}
	bucketMetadataWrite = []auth.Action{
		auth.PutBucketTaggingAction,
		auth.PutBucketVersioningAction,
		auth.PutBucketCorsAction,
		auth.PutBucketObjectLockConfigurationAction,
	}
)

func validateAccessBuckets(buckets []*cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket) error {
	seen := make(map[string]struct{}, len(buckets))
	for _, bucket := range buckets {
		id := bucket.GetBucketId()
		if err := validateBucketName(id); err != nil {
			return err
		}
		if _, exists := seen[id]; exists {
			return status.Errorf(codes.InvalidArgument, "bucket_id %q is listed more than once", id)
		}
		seen[id] = struct{}{}

		for _, mode := range [...]struct {
			field string
			value cosi.AccessMode_Mode
		}{
			{"object_data_access_mode", bucket.GetObjectDataAccessMode().GetMode()},
			{"object_metadata_access_mode", bucket.GetObjectMetadataAccessMode().GetMode()},
			{"bucket_metadata_access_mode", bucket.GetBucketMetadataAccessMode().GetMode()},
		} {
			switch mode.value {
			case cosi.AccessMode_ANY, cosi.AccessMode_READ_ONLY, cosi.AccessMode_WRITE_ONLY, cosi.AccessMode_READ_WRITE:
			default:
				return status.Errorf(codes.InvalidArgument, "bucket %q: %s must be ANY, READ_ONLY, WRITE_ONLY, or READ_WRITE", id, mode.field)
			}
		}
	}
	return nil
}

func policyForModes(bucket *cosi.DriverGrantBucketAccessRequest_AccessRequestedBucket, prefix string) versitygw.AccessPolicy {
	data := bucket.GetObjectDataAccessMode().GetMode()
	objectMetadata := bucket.GetObjectMetadataAccessMode().GetMode()
	bucketMetadata := bucket.GetBucketMetadataAccessMode().GetMode()

	grants := [...]struct {
		enabled bool
		actions []auth.Action
	}{
		{canRead(data), objectDataRead},
		{canWrite(data), objectDataWrite},
		{canRead(objectMetadata), objectMetadataRead},
		// VersityGW requires both object data and attribute permissions for GetObjectAttributes.
		{canRead(data) && canRead(objectMetadata), objectAttributesRead},
		{canWrite(objectMetadata), objectMetadataWrite},
		{canRead(bucketMetadata), bucketMetadataRead},
		{canWrite(bucketMetadata), bucketMetadataWrite},
	}
	var count int
	for _, grant := range grants {
		if grant.enabled {
			count += len(grant.actions)
		}
	}
	if count == 0 {
		return versitygw.AccessPolicy{}
	}

	policy := versitygw.AccessPolicy{Actions: make([]string, 0, count), ObjectPrefix: prefix}
	var needsBucketARN, needsObjectARN bool
	for _, grant := range grants {
		if !grant.enabled {
			continue
		}
		for _, action := range grant.actions {
			if prefix != "" {
				switch action {
				case auth.ListBucketAction, auth.ListBucketVersionsAction:
					policy.ListObjects = true
					continue
				case auth.ListBucketMultipartUploadsAction:
					continue
				default:
				}
			}
			policy.Actions = append(policy.Actions, action.String())
			if !needsBucketARN || !needsObjectARN {
				// All entries are explicit actions; IsObjectAction returns nil only for s3:*.
				if *action.IsObjectAction() {
					needsObjectARN = true
				} else {
					needsBucketARN = true
				}
			}
		}
	}

	arn := "arn:aws:s3:::" + bucket.GetBucketId()
	switch {
	case needsBucketARN && needsObjectARN:
		policy.Resources = []string{arn, arn + "/" + prefix + "*"}
	case needsObjectARN:
		policy.Resources = []string{arn + "/" + prefix + "*"}
	case needsBucketARN:
		policy.Resources = []string{arn}
	}
	return policy
}

func canRead(mode cosi.AccessMode_Mode) bool {
	return mode == cosi.AccessMode_READ_ONLY || mode == cosi.AccessMode_READ_WRITE
}

func canWrite(mode cosi.AccessMode_Mode) bool {
	return mode == cosi.AccessMode_WRITE_ONLY || mode == cosi.AccessMode_READ_WRITE
}
