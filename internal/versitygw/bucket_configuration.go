package versitygw

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// BucketConfiguration contains opt-in settings for a newly provisioned bucket.
type BucketConfiguration struct {
	Versioning bool
	Tags       []s3types.Tag
	CORSRules  []s3types.CORSRule
}

// BucketConfigurationNotPersistedError identifies the setting that could not be confirmed.
type BucketConfigurationNotPersistedError struct {
	setting string
	cause   error
}

func (e *BucketConfigurationNotPersistedError) Error() string {
	return "gateway did not persist bucket " + e.setting
}

func (e *BucketConfigurationNotPersistedError) Unwrap() error {
	return e.cause
}

// ConfigureBucket applies the requested settings and reads back each one before succeeding.
func (c *Client) ConfigureBucket(ctx context.Context, name string, config BucketConfiguration) error {
	bucket := aws.String(name)
	if config.Versioning {
		if err := c.enableVersioning(ctx, bucket); err != nil {
			return err
		}
	}
	if len(config.Tags) != 0 {
		if err := c.setBucketTags(ctx, bucket, config.Tags); err != nil {
			return err
		}
	}
	if len(config.CORSRules) != 0 {
		return c.setBucketCORS(ctx, bucket, config.CORSRules)
	}
	return nil
}

func (c *Client) enableVersioning(ctx context.Context, bucket *string) error {
	const setting = "versioning=Enabled (POSIX requires --versioning-dir)"
	_, err := c.s3Client.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
		Bucket: bucket,
		VersioningConfiguration: &s3types.VersioningConfiguration{
			Status: s3types.BucketVersioningStatusEnabled,
		},
	})
	if err != nil {
		return bucketConfigurationWriteError(setting, err)
	}
	out, err := c.s3Client.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: bucket})
	if err != nil || out.Status != s3types.BucketVersioningStatusEnabled {
		return &BucketConfigurationNotPersistedError{setting: setting, cause: err}
	}
	return nil
}

func (c *Client) setBucketTags(ctx context.Context, bucket *string, tags []s3types.Tag) error {
	getInput := &s3.GetBucketTaggingInput{Bucket: bucket}
	var existing []s3types.Tag
	current, err := c.s3Client.GetBucketTagging(ctx, getInput)
	switch {
	case err == nil:
		existing = current.TagSet
	case s3ErrorCode(err) != "NoSuchTagSet":
		return &BucketConfigurationNotPersistedError{setting: "tags", cause: err}
	}
	if hasBucketTags(existing, tags) {
		return nil
	}

	// PutBucketTagging replaces the entire tag set. Preserve tags the class
	// does not manage when retrying creation of a bucket we already own.
	merged := slices.Clip(tags)
	for _, tag := range existing {
		if slices.ContainsFunc(tags, func(requested s3types.Tag) bool {
			return aws.ToString(requested.Key) == aws.ToString(tag.Key)
		}) {
			continue
		}
		if len(merged) == 50 {
			return &BucketConfigurationNotPersistedError{setting: "tags (merging existing tags would exceed the 50-tag limit)"}
		}
		merged = append(merged, tag)
	}
	if len(merged) != len(tags) {
		slices.SortFunc(merged, func(a, b s3types.Tag) int {
			return strings.Compare(aws.ToString(a.Key), aws.ToString(b.Key))
		})
	}

	_, err = c.s3Client.PutBucketTagging(ctx, &s3.PutBucketTaggingInput{
		Bucket:  bucket,
		Tagging: &s3types.Tagging{TagSet: merged},
	})
	if err != nil {
		return bucketConfigurationWriteError("tags", err)
	}
	out, err := c.s3Client.GetBucketTagging(ctx, getInput)
	if err != nil || !hasBucketTags(out.TagSet, merged) {
		return &BucketConfigurationNotPersistedError{setting: "tags", cause: err}
	}
	return nil
}

func hasBucketTags(tags, required []s3types.Tag) bool {
	for _, want := range required {
		if !slices.ContainsFunc(tags, func(got s3types.Tag) bool {
			return got.Key != nil && got.Value != nil &&
				*got.Key == aws.ToString(want.Key) && *got.Value == aws.ToString(want.Value)
		}) {
			return false
		}
	}
	return true
}

func (c *Client) setBucketCORS(ctx context.Context, bucket *string, rules []s3types.CORSRule) error {
	_, err := c.s3Client.PutBucketCors(ctx, &s3.PutBucketCorsInput{
		Bucket:            bucket,
		CORSConfiguration: &s3types.CORSConfiguration{CORSRules: rules},
	})
	if err != nil {
		return bucketConfigurationWriteError("CORS rules", err)
	}
	out, err := c.s3Client.GetBucketCors(ctx, &s3.GetBucketCorsInput{Bucket: bucket})
	if err != nil || len(out.CORSRules) != len(rules) {
		return &BucketConfigurationNotPersistedError{setting: "CORS rules", cause: err}
	}
	for i := range rules {
		if !sameCORSRule(&out.CORSRules[i], &rules[i]) {
			return &BucketConfigurationNotPersistedError{setting: "CORS rules"}
		}
	}
	return nil
}

func sameCORSRule(a, b *s3types.CORSRule) bool {
	return slices.Equal(a.AllowedOrigins, b.AllowedOrigins) &&
		slices.Equal(a.AllowedMethods, b.AllowedMethods) &&
		slices.Equal(a.AllowedHeaders, b.AllowedHeaders) &&
		slices.Equal(a.ExposeHeaders, b.ExposeHeaders) &&
		aws.ToString(a.ID) == aws.ToString(b.ID) &&
		(a.MaxAgeSeconds == nil) == (b.MaxAgeSeconds == nil) &&
		aws.ToInt32(a.MaxAgeSeconds) == aws.ToInt32(b.MaxAgeSeconds)
}

func bucketConfigurationWriteError(setting string, err error) error {
	switch s3ErrorCode(err) {
	case "VersioningNotConfigured", "NotImplemented":
		return &BucketConfigurationNotPersistedError{setting: setting, cause: err}
	default:
		return fmt.Errorf("put bucket %s: %w", setting, classifyS3Error(err))
	}
}
