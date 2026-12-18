package engine

import "testing"

func TestMatch(t *testing.T) {
	cases := []struct {
		pattern, rel string
		want         bool
	}{
		{"internal/x", "internal/x", true},
		{"internal/x", "internal/x/y", false},
		{"internal/x/...", "internal/x", true},
		{"internal/x/...", "internal/x/y/z", true},
		{"internal/x/...", "internal/xy", false},
		{"internal/*/app", "internal/orders/app", true},
		{"internal/*/app", "internal/orders/sub/app", false},
		{".", ".", true},
		{".", "internal", false},
		{"*", "anything/at/all", true},
	}
	for _, c := range cases {
		if got := Match(c.pattern, c.rel); got != c.want {
			t.Errorf("Match(%q, %q) = %v, want %v", c.pattern, c.rel, got, c.want)
		}
	}
	for _, bad := range []string{"./x", "x/.../y", "x/a*", "...", ""} {
		if ValidPattern(bad, false) == nil {
			t.Errorf("ValidPattern(%q) = nil, want an error", bad)
		}
	}
}
