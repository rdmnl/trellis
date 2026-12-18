package storage

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// Audit is what the bucket's own settings, which the deployment sets, mean
// for the service's objects.
type Audit struct {
	// Versioned: the bucket keeps old versions (versioning enabled, or
	// suspended after it was), so a delete only hides an object, and its
	// data stays: DeleteAll and DeletePrefix do not erase.
	Versioned bool
	// DropsAbandonedUploads: an enabled rule over the whole bucket aborts
	// uploads in parts left open (AbortIncompleteMultipartUpload), so an
	// upload a client never completed stops costing its parts. Whether the
	// store acts on it shows only days later.
	DropsAbandonedUploads bool
}

// Audit reads the bucket's settings. The root calls it at start and logs a
// warning for each that is not as the package expects; reading them needs
// rights of the bucket's (s3:GetBucketVersioning,
// s3:GetLifecycleConfiguration), which credentials for objects alone may
// lack: its error is then a warning too.
func (c *Client) Audit(ctx context.Context) (Audit, error) {
	v, err := c.s3.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: &c.bucket})
	if err != nil {
		return Audit{}, fmt.Errorf("storage: the bucket's versioning: %w", err)
	}
	a := Audit{Versioned: v.Status != ""}
	l, err := c.s3.GetBucketLifecycleConfiguration(ctx, &s3.GetBucketLifecycleConfigurationInput{Bucket: &c.bucket})
	switch {
	case hasCode(err, "NoSuchLifecycleConfiguration"):
	case err != nil:
		return Audit{}, fmt.Errorf("storage: the bucket's lifecycle rules: %w", err)
	default:
		a.DropsAbandonedUploads = dropsAbandoned(l.Rules)
	}
	return a, nil
}

// Audit reads the bucket's settings as Client.Audit does, for a module
// whose checks depend on them: one that must erase what it deletes can
// refuse a versioned bucket.
func (b *Bucket) Audit(ctx context.Context) (Audit, error) {
	return b.c.Audit(ctx)
}

// dropsAbandoned reports whether one of rules is enabled, covers the whole
// bucket, and aborts uploads in parts after some days.
func dropsAbandoned(rules []types.LifecycleRule) bool {
	for _, rule := range rules {
		// An old-style rule names its prefix outside a filter: it still limits it.
		oldPrefix := aws.ToString(rule.Prefix) //nolint:staticcheck // read from rules others set, never written
		whole := oldPrefix == "" && (rule.Filter == nil || aws.ToString(rule.Filter.Prefix) == "" &&
			rule.Filter.And == nil && rule.Filter.Tag == nil && rule.Filter.ObjectSizeGreaterThan == nil && rule.Filter.ObjectSizeLessThan == nil)
		if rule.Status == types.ExpirationStatusEnabled && whole && rule.AbortIncompleteMultipartUpload != nil &&
			aws.ToInt32(rule.AbortIncompleteMultipartUpload.DaysAfterInitiation) > 0 {
			return true
		}
	}
	return false
}
