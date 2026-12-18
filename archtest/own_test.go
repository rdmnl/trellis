package archtest

import (
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rdmnl/trellis/archtest/engine"
)

// TestOwnCheck runs a repository's own check on testdata/clean: it sees each
// package's layer and module and the tables, runs once per build, and its
// findings are reported with the shared ones, once.
func TestOwnCheck(t *testing.T) {
	fixtureEnv(t)
	tables := baseTables()
	tables.Builds = []Build{
		{GOOS: "linux", GOARCH: "amd64", Why: "production"},
		{GOOS: "darwin", GOARCH: "arm64", Why: "developers"},
	}
	runs := 0
	noHTTPAdapters := func(r *engine.Repo) []engine.Violation {
		runs++
		if len(r.Tables.Modules) != 2 {
			t.Errorf("the check sees %d modules in the tables, want 2", len(r.Tables.Modules))
		}
		var vs []engine.Violation
		for _, p := range r.SortedPkgs() {
			if p.Layer == "adapter" && path.Base(p.Rel) == "httpapi" {
				vs = append(vs, engine.Violation{Rule: "shop-1", Check: "no_http", Pkg: p.Rel,
					Msg: "module " + p.Module + " has an HTTP adapter", Fix: "this service has no HTTP API"})
			}
		}
		return vs
	}
	vs, err := Check(filepath.Join("testdata", "clean"), tables, noHTTPAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if runs != 2 {
		t.Errorf("the check ran %d times, want once per build (2)", runs)
	}
	if len(vs) != 1 {
		t.Fatalf("got %d findings, want 1: %v", len(vs), vs)
	}
	got := vs[0].String()
	for _, want := range []string{"shop-1 no_http", "module internal/modules/orders has an HTTP adapter"} {
		if !strings.Contains(got, want) {
			t.Errorf("finding %q does not contain %q", got, want)
		}
	}
	if strings.Contains(got, "see:") {
		t.Errorf("a repository's own finding points to archtest's rules: %q", got)
	}
}
