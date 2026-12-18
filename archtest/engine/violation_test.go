package engine

import (
	"strings"
	"testing"
)

// TestViolationSee: a finding of archtest's own rules points to the command
// that prints them, which every project has, not to a file it lacks.
func TestViolationSee(t *testing.T) {
	for _, c := range []struct {
		rule, want string
	}{
		{"8", "\n    see: go run github.com/rdmnl/trellis/archtest/tools/describe (rule 8)"},
		{"generated", "\n    see: go run github.com/rdmnl/trellis/archtest/tools/describe (Definitions, \"Generated file\")"},
		{"tables", "\n    see: go run github.com/rdmnl/trellis/archtest/tools/describe (Tables)"},
	} {
		got := Violation{Rule: c.rule, Check: "libraries", Msg: "imports x"}.String()
		if !strings.HasSuffix(got, c.want) || strings.Contains(got, "rules.md") {
			t.Errorf("rule %s: %q, want it to end with %q", c.rule, got, c.want)
		}
	}
}
