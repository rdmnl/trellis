package engine

import (
	"fmt"
	"strconv"
	"strings"
)

// Violation is one finding. It names the rule, the package, the file and
// line, and what to do.
type Violation struct {
	Rule  string `json:"rule"`  // "1" … "22" (a rule of rules.md), "generated" or "builds" (a definition), or "tables"
	Check string `json:"check"` // layers, modules, module_imports, contracts, module_cycles, cmd, core_io, composition, libraries, io, config, exit, globals, goroutines, generators, test_code, test_names, package_names, go_mod, lint_config, builds, tables
	Pkg   string `json:"pkg"`   // the package, as a pattern; empty for a table finding
	Pos   string `json:"pos"`   // file:line relative to the Go module root; empty if none
	Msg   string `json:"msg"`
	Fix   string `json:"fix"`
}

func (v Violation) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s", v.ruleName(), v.Check)
	if v.Pos != "" {
		fmt.Fprintf(&b, " %s", v.Pos)
	}
	if v.Pkg != "" {
		fmt.Fprintf(&b, " [%s]", v.Pkg)
	}
	fmt.Fprintf(&b, ": %s", v.Msg)
	if v.Fix != "" {
		fmt.Fprintf(&b, "\n    fix: %s", v.Fix)
	}
	if sec := v.section(); sec != "" {
		fmt.Fprintf(&b, "\n    see: %s (%s)", describeCmd, sec)
	}
	return b.String()
}

// describeCmd prints the rules and tables a finding's see: line names: it
// works in any project that requires archtest, and after eject, which
// rewrites archtest's module path in the code it copies.
const describeCmd = "go run github.com/rdmnl/trellis/archtest/tools/describe"

// ruleName is how a finding names its rule: "rule 12", the definition or
// part of rules.md it comes from, or a repository's own rule as it is.
func (v Violation) ruleName() string {
	switch {
	case v.Rule == "generated":
		return "generated files"
	case sharedRule(v.Rule):
		return "rule " + v.Rule
	}
	return v.Rule
}

// section is the rule, definition or table a finding comes from, as
// describeCmd prints them; "" for a repository's own check.
func (v Violation) section() string {
	switch {
	case v.Rule == "generated":
		return `Definitions, "Generated file"`
	case v.Rule == "builds":
		return `Definitions, "Build"`
	case v.Rule == "tables":
		return "Tables"
	case sharedRule(v.Rule):
		return "rule " + v.Rule
	}
	return ""
}

// sharedRule reports whether r is the number of one of rules.md's rules.
func sharedRule(r string) bool {
	n, err := strconv.Atoi(r)
	return err == nil && n >= 1 && n <= 23 && strconv.Itoa(n) == r
}

func (v Violation) Key() string {
	return v.Rule + "\x00" + v.Pos + "\x00" + v.Pkg + "\x00" + v.Msg
}
