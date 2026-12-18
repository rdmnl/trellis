//go:build !tenancy

package auth

import (
	"context"

	"github.com/lestrrat-go/jwx/v4/jwt"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/env"
)

// The service keeps no tenants apart (scaffold enable tenancy): a token's
// tenant, if it names one, is not read.

type tenancyConfig struct{}

func readTenancyConfig(*env.Reader) tenancyConfig { return tenancyConfig{} }

func (c tenancyConfig) withDefaults() tenancyConfig { return c }

func withTenant(ctx context.Context, _ jwt.Token, _ Config) (context.Context, error) { return ctx, nil }
