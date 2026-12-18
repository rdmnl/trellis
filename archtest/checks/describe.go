package checks

import (
	"fmt"
	"io"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/rdmnl/trellis/archtest/engine"
	"github.com/rdmnl/trellis/archtest/stdlib"
)

// rules names every rule of rules.md, the check or linter that decides it,
// and its title.
var rules = []struct{ rule, check, title string }{
	{"1", "layers", "Every package is in one layer, and imports point inward."},
	{"2", "modules", "Every module has the same shape."},
	{"3", "module_imports", "A module uses another only through its contract and its own adapters."},
	{"4", "contracts", "A contract can be served remotely."},
	{"5", "module_cycles", "Modules do not depend on each other in a cycle."},
	{"6", "composition", "Only a module's assembly builds its services and adapters."},
	{"7", "cmd", "A cmd package only starts the program."},
	{"8", "libraries", "Every outside package is imported only where an entry allows it."},
	{"9", "io", "I/O stays out of domain, app, contract, kernel and wire."},
	{"10", "config", "Configuration is read only where the table allows."},
	{"11", "exit", "Only main ends the process."},
	{"12", "globals", "No hidden state."},
	{"13", "goroutines", "Goroutines start only where the table allows."},
	{"14", "golangci-lint: revive (context-as-argument), containedctx, contextcheck", "Context is passed, never kept."},
	{"15", "test_code", "Test code stays in tests."},
	{"16", "test_names", "Test files are named after the file they test."},
	{"17", "package_names", "No catch-all packages."},
	{"18", "go_mod", "go.mod is tidy, pinned and builds anywhere."},
	{"19", "golangci-lint: errcheck, errorlint", "Errors are never dropped."},
	{"20", "golangci-lint: gofmt, gci, standard linters", "The code is formatted and passes the standard analysers."},
	{"21", "lint_config", "The lint configuration is the shared one."},
	{"22", "golangci-lint: nolintlint", "A lint suppression is narrow and says why."},
	{"23", "restricted", "Restricted code is used only where an entry allows it."},
	{"Definitions, Generated file", "generators", "A file is generated only when a Generators entry trusts its generator there."},
	{"Definitions, Build", "builds", "Every .go file is in a listed build."},
}

// Describe prints every rule, every list the checks use and every table
// entry, for the docs.
func Describe(w io.Writer) error {
	var b strings.Builder
	b.WriteString("# archtest\n\n## Rules\n\n| Rule | Checked by | |\n|---|---|---|\n")
	for _, r := range rules {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", r.rule, r.check, r.title)
	}

	b.WriteString("\n## Rule 1: what each layer may import\n\n")
	layers := make([]string, 0, len(mayImport))
	for l := range mayImport {
		layers = append(layers, l)
	}
	sort.Strings(layers)
	for _, l := range layers {
		fmt.Fprintf(&b, "- %s: %s\n", l, strings.Join(mayImport[l], ", "))
	}

	list := func(title string, items []string) {
		sort.Strings(items)
		fmt.Fprintf(&b, "\n## %s\n\n", title)
		for _, it := range items {
			fmt.Fprintf(&b, "- `%s`\n", it)
		}
	}
	list("Rule 4: the methods a contract type may declare", keys(contractMethods))
	list("Rule 4: the streams a contract's method may carry, one each way", []string{"io.Reader, as a parameter", "io.ReadCloser, as a result"})
	paths, isIO := stdlib.Packages()
	var ioPkgs []string
	for i, p := range paths {
		if isIO[i] {
			ioPkgs = append(ioPkgs, p)
		}
	}
	list(fmt.Sprintf("Rules 8 and 9: standard library I/O packages (of %s; the rest only compute)", stdlib.GoVersion), ioPkgs)
	list("Rule 9: I/O functions the core never calls", keys(ioFuncs))
	list("Rule 10: references that read configuration (and an import of flag)", keys(configRefs))
	list("Rule 11: names of outside functions that end the process", keys(exitNames))
	list("Rule 12: process-wide changes allowed only in root and cmd (and names matching "+setterName.String()+")", keys(processWide))
	list("Rule 12: changes that are not process-wide", keys(notProcessWide))
	list("Rule 15: packages only test code imports", []string{"testing", "testing/...", "net/http/httptest"})
	list("Rule 17: catch-all package names", keys(catchAll))
	list("Rule 21: lint configuration files a repository may not have", keys(lintConfigNames))

	b.WriteString("\n## Tables\n\nEvery entry has a Why.\n\n")
	tt := reflect.TypeFor[engine.Tables]()
	for i := range tt.NumField() {
		f := tt.Field(i)
		elem := f.Type.Elem()
		var fields []string
		for j := range elem.NumField() {
			if n := elem.Field(j).Name; n != "Why" {
				fields = append(fields, n)
			}
		}
		fmt.Fprintf(&b, "- `%s`: %s\n", f.Name, strings.Join(fields, ", "))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return slices.Sorted(slices.Values(out))
}
