package versitygw

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// ErrBucketConfigurationMismatch means the gateway did not confirm the requested settings.
var ErrBucketConfigurationMismatch = errors.New("bucket configuration does not match")

// BucketConfiguration contains only the settings requested by the BucketClass.
type BucketConfiguration struct {
	Versioning bool
	Tags       []types.Tag
	CORSRules  []types.CORSRule
}

// ApplyBucketConfiguration applies and verifies each requested setting.
func (c *Client) ApplyBucketConfiguration(ctx context.Context, name string, config *BucketConfiguration) error {
	return c.reconcileBucketConfiguration(ctx, name, config, true)
}

// CheckBucketConfiguration verifies requested settings without changing the bucket.
func (c *Client) CheckBucketConfiguration(ctx context.Context, name string, config *BucketConfiguration) error {
	return c.reconcileBucketConfiguration(ctx, name, config, false)
}

func (c *Client) reconcileBucketConfiguration(ctx context.Context, name string, config *BucketConfiguration, apply bool) error {
	if config == nil {
		return nil
	}
	bucket := aws.String(name)
	if config.Versioning {
		if err := c.reconcileVersioning(ctx, bucket, apply); err != nil {
			return fmt.Errorf("verify bucket versioning: %w", err)
		}
	}
	if len(config.Tags) != 0 {
		if err := c.reconcileTags(ctx, bucket, config.Tags, apply); err != nil {
			return fmt.Errorf("verify bucket tags: %w", err)
		}
	}
	if len(config.CORSRules) != 0 {
		if err := c.reconcileCORS(ctx, bucket, config.CORSRules, apply); err != nil {
			return fmt.Errorf("verify bucket CORS: %w", err)
		}
	}
	return nil
}

func (c *Client) reconcileVersioning(ctx context.Context, bucket *string, apply bool) error {
	if apply {
		_, err := c.s3Client.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
			Bucket: bucket,
			VersioningConfiguration: &types.VersioningConfiguration{
				Status: types.BucketVersioningStatusEnabled,
			},
		})
		if err != nil {
			return bucketConfigurationError(err, false)
		}
	}
	got, err := c.s3Client.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: bucket})
	if err != nil {
		return bucketConfigurationError(err, false)
	}
	if got.Status != types.BucketVersioningStatusEnabled {
		return ErrBucketConfigurationMismatch
	}
	return nil
}

func (c *Client) reconcileTags(ctx context.Context, bucket *string, tags []types.Tag, apply bool) error {
	input := &s3.GetBucketTaggingInput{Bucket: bucket}
	got, err := c.s3Client.GetBucketTagging(ctx, input)
	var existing []types.Tag
	switch {
	case err == nil:
		existing = got.TagSet
	case s3ErrorCode(err) == "NoSuchTagSet":
		// A gateway can report an empty tag set as a missing tag set.
	default:
		return bucketConfigurationError(err, apply)
	}

	if containsTags(existing, tags) {
		return nil
	}
	if !apply {
		return ErrBucketConfigurationMismatch
	}

	// PutBucketTagging replaces the entire set. Keep tags not managed by this class.
	unrelated := slices.DeleteFunc(existing, func(tag types.Tag) bool {
		return slices.ContainsFunc(tags, func(requested types.Tag) bool {
			return aws.ToString(tag.Key) == *requested.Key
		})
	})
	const maxTags = 50
	if len(unrelated)+len(tags) > maxTags {
		return fmt.Errorf("%w: merging requested and existing bucket tags would exceed %d tags", ErrBucketConfigurationMismatch, maxTags)
	}
	merged := tags
	if len(unrelated) != 0 {
		merged = make([]types.Tag, 0, len(unrelated)+len(tags))
		merged = append(merged, unrelated...)
		merged = append(merged, tags...)
		slices.SortFunc(merged, func(a, b types.Tag) int {
			return strings.Compare(aws.ToString(a.Key), aws.ToString(b.Key))
		})
	}
	_, err = c.s3Client.PutBucketTagging(ctx, &s3.PutBucketTaggingInput{
		Bucket:  bucket,
		Tagging: &types.Tagging{TagSet: merged},
	})
	if err != nil {
		return bucketConfigurationError(err, false)
	}

	got, err = c.s3Client.GetBucketTagging(ctx, input)
	if err != nil {
		return bucketConfigurationError(err, true)
	}
	if !containsTags(got.TagSet, merged) {
		return ErrBucketConfigurationMismatch
	}
	return nil
}

func containsTags(existing, requested []types.Tag) bool {
	for _, want := range requested {
		if !slices.ContainsFunc(existing, func(tag types.Tag) bool {
			return tag.Key != nil && want.Key != nil && *tag.Key == *want.Key &&
				tag.Value != nil && want.Value != nil && *tag.Value == *want.Value
		}) {
			return false
		}
	}
	return true
}

func (c *Client) reconcileCORS(ctx context.Context, bucket *string, rules []types.CORSRule, apply bool) error {
	if apply {
		_, err := c.s3Client.PutBucketCors(ctx, &s3.PutBucketCorsInput{
			Bucket:            bucket,
			CORSConfiguration: &types.CORSConfiguration{CORSRules: rules},
		})
		if err != nil {
			return bucketConfigurationError(err, false)
		}
	}
	got, err := c.s3Client.GetBucketCors(ctx, &s3.GetBucketCorsInput{Bucket: bucket})
	if err != nil {
		return bucketConfigurationError(err, apply)
	}
	if len(got.CORSRules) != len(rules) {
		return ErrBucketConfigurationMismatch
	}
	for i := range rules {
		if !equalCORSRule(&got.CORSRules[i], &rules[i]) {
			return ErrBucketConfigurationMismatch
		}
	}
	return nil
}

func equalCORSRule(a, b *types.CORSRule) bool {
	return slices.Equal(a.AllowedOrigins, b.AllowedOrigins) &&
		slices.Equal(a.AllowedMethods, b.AllowedMethods) &&
		slices.Equal(a.AllowedHeaders, b.AllowedHeaders) &&
		slices.Equal(a.ExposeHeaders, b.ExposeHeaders) &&
		aws.ToString(a.ID) == aws.ToString(b.ID) &&
		(a.MaxAgeSeconds == nil) == (b.MaxAgeSeconds == nil) &&
		aws.ToInt32(a.MaxAgeSeconds) == aws.ToInt32(b.MaxAgeSeconds)
}

func bucketConfigurationError(err error, verification bool) error {
	switch s3ErrorCode(err) {
	case "VersioningNotConfigured", "NotImplemented", "NoSuchTagSet", "NoSuchCORSConfiguration":
		verification = true
	case "NoSuchBucket":
		if !verification {
			return fmt.Errorf("%w: %w", ErrNoSuchBucket, err)
		}
	}
	if verification {
		return fmt.Errorf("%w: %w", ErrBucketConfigurationMismatch, err)
	}
	return classifyS3Error(err)
}
