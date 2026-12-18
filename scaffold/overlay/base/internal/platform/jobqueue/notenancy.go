//go:build !tenancy

package jobqueue

import (
	"context"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
)

// restore returns ctx as a job runs in: without tenancy, unchanged.
func restore(ctx context.Context, _ postgres.Carried) (context.Context, error) { return ctx, nil }
