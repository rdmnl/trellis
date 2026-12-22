package domain

import "example.com/fx/internal/kernel/tenant"

func Every(f tenant.Filter) bool { return f.All || tenant.Filter{All: true}.All }
