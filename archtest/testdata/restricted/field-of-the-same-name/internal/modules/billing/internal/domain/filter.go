package domain

import "example.com/fx/internal/kernel/tenant"

func Some(f tenant.Filter) bool { return f.All || tenant.Filter{All: true}.All }
