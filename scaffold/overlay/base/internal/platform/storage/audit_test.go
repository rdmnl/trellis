package storage

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// TestDropsAbandoned: only an enabled rule over the whole bucket, with
// days, counts.
func TestDropsAbandoned(t *testing.T) {
	abort := &types.AbortIncompleteMultipartUpload{DaysAfterInitiation: aws.Int32(2)}
	on := types.ExpirationStatusEnabled
	for _, c := range []struct {
		name string
		rule types.LifecycleRule
		want bool
	}{
		{"no filter", types.LifecycleRule{Status: on, AbortIncompleteMultipartUpload: abort}, true},
		{"an empty prefix", types.LifecycleRule{Status: on, Filter: &types.LifecycleRuleFilter{Prefix: aws.String("")}, AbortIncompleteMultipartUpload: abort}, true},
		{"disabled", types.LifecycleRule{Status: types.ExpirationStatusDisabled, AbortIncompleteMultipartUpload: abort}, false},
		{"no abort", types.LifecycleRule{Status: on}, false},
		{"0 days", types.LifecycleRule{Status: on, AbortIncompleteMultipartUpload: &types.AbortIncompleteMultipartUpload{DaysAfterInitiation: aws.Int32(0)}}, false},
		{"a prefix", types.LifecycleRule{Status: on, Filter: &types.LifecycleRuleFilter{Prefix: aws.String("a/")}, AbortIncompleteMultipartUpload: abort}, false},
		{"an old-style prefix", types.LifecycleRule{Status: on, Prefix: aws.String("a/"), AbortIncompleteMultipartUpload: abort}, false}, //nolint:staticcheck // rules others set
		{"a tag", types.LifecycleRule{Status: on, Filter: &types.LifecycleRuleFilter{Tag: &types.Tag{Key: aws.String("k"), Value: aws.String("v")}}, AbortIncompleteMultipartUpload: abort}, false},
		{"and", types.LifecycleRule{Status: on, Filter: &types.LifecycleRuleFilter{And: &types.LifecycleRuleAndOperator{}}, AbortIncompleteMultipartUpload: abort}, false},
		{"a size", types.LifecycleRule{Status: on, Filter: &types.LifecycleRuleFilter{ObjectSizeGreaterThan: aws.Int64(1)}, AbortIncompleteMultipartUpload: abort}, false},
	} {
		if got := dropsAbandoned([]types.LifecycleRule{c.rule}); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
