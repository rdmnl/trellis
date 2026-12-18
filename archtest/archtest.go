// Package archtest checks a Go module against rules.md, the shared Go
// architecture rules: every check of rules.md that archtest names, with the
// repository's tables, and the repository's own checks after them.
//
// A repository runs every check in one test:
//
//	// internal/archtest/archtest_test.go
//	func TestArchitecture(t *testing.T) { archtest.Run(t, Tables) }
//
// No shared check can be switched off; the tables only allow named things. A
// repository adds stricter checks of its own as engine.Check functions:
//
//	archtest.Run(t, Tables, noSQLInHandlers)
//
// The lint rules (14, 19, 20, 22) are checked by golangci-lint with this
// module's golangci/config.yml, at the version in golangci/VERSION.
package archtest

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/rdmnl/trellis/archtest/checks"
	"github.com/rdmnl/trellis/archtest/engine"
)

// The tables a repository fills in, and what the checks report.
type (
	Tables       = engine.Tables
	Layer        = engine.Layer
	Module       = engine.Module
	Library      = engine.Library
	Build        = engine.Build
	Constructor  = engine.Constructor
	ConfigReader = engine.ConfigReader
	Exit         = engine.Exit
	Panic        = engine.Panic
	Global       = engine.Global
	Setter       = engine.Setter
	Goroutine    = engine.Goroutine
	Generator    = engine.Generator
	TestFile     = engine.TestFile
	Restricted   = engine.Restricted
	Violation    = engine.Violation
)

// Run checks the Go module that contains the current directory, with every
// shared check and then the repository's own, and reports every violation
// as a test error.
func Run(t *testing.T, tables Tables, own ...engine.Check) {
	t.Helper()
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	vs, err := Check(root, tables, own...)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		t.Error(v.String())
	}
}

// Check loads the Go module at root once per build and returns every
// violation, of the shared checks and of own, sorted and reported once.
func Check(root string, tables Tables, own ...engine.Check) ([]Violation, error) {
	return checks.Check(root, tables, own...)
}

// Merge returns every entry of ts, table by table, in order: a repository
// made by the scaffold runs with the tables the scaffold generates merged with
// its own.
//
// Libraries entries of different arguments with the same Path become one, so
// a repository widens a generated entry by adding its own: In and Tests are
// the union of both, and the Whys are joined. Two entries of one argument
// stay two, and so do entries that disagree on IO, Config or File; the
// libraries check reports both.
func Merge(ts ...Tables) Tables {
	var out Tables
	ov := reflect.ValueOf(&out).Elem()
	for _, t := range ts {
		tv := reflect.ValueOf(t)
		for i := range tv.NumField() {
			ov.Field(i).Set(reflect.AppendSlice(ov.Field(i), tv.Field(i)))
		}
	}
	out.Libraries = mergeLibraries(ts)
	return out
}

func mergeLibraries(ts []Tables) []Library {
	var out []Library
	earlier := map[string]int{} // Path: index in out of the first entry of an earlier argument
	for _, t := range ts {
		here := map[string]int{}
		for _, l := range t.Libraries {
			if i, ok := earlier[l.Path]; ok && out[i].IO == l.IO && out[i].Config == l.Config && out[i].File == l.File {
				m := &out[i]
				m.In = union(m.In, l.In)
				m.Tests = union(m.Tests, l.Tests)
				if l.Why != "" && l.Why != m.Why {
					m.Why += "; " + l.Why
				}
				continue
			}
			if _, ok := here[l.Path]; !ok {
				here[l.Path] = len(out)
			}
			l.In = slices.Clone(l.In)
			l.Tests = slices.Clone(l.Tests)
			out = append(out, l)
		}
		for p, i := range here {
			if _, ok := earlier[p]; !ok {
				earlier[p] = i
			}
		}
	}
	return out
}

// union appends to a every pattern of b it does not hold yet.
func union(a, b []string) []string {
	for _, p := range b {
		if !slices.Contains(a, p) {
			a = append(a, p)
		}
	}
	return a
}

func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("archtest: no go.mod above the current directory")
		}
		dir = parent
	}
}
