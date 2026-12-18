//go:build !tenancy

package authtest

import "github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth"

func configureTenancy(*auth.Config) {}
