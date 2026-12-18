package checks

import "testing"

func TestSplitDeclKey(t *testing.T) {
	for _, tc := range []struct{ key, pkg, name string }{
		{"internal/kernel/tenant.All", "internal/kernel/tenant", "All"},
		{"internal/kernel/tenant.(*Guard).Open", "internal/kernel/tenant", "(*Guard).Open"},
		{"internal/x.T.M", "internal/x", "T.M"},
		{".Main", "", "Main"},
		{"internal/root", "internal/root", ""},
		{"internal/...", "internal/...", ""},
		{"internal/modules/*/internal/app", "internal/modules/*/internal/app", ""},
	} {
		pkg, name := splitDeclKey(tc.key)
		if pkg != tc.pkg || name != tc.name {
			t.Errorf("splitDeclKey(%q) = %q, %q; want %q, %q", tc.key, pkg, name, tc.pkg, tc.name)
		}
	}
}
