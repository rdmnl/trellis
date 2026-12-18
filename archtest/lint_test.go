package archtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The lint fixtures are in testdata/lint/<rule>/, each with want.txt listing
// every finding as "<file>:<line> <linter>"; testdata/clean has none. They run
// with the pinned golangci-lint and golangci/config.yml, as CI runs them for
// the default build.

// golangciLint finds the pinned golangci-lint, skipping when it is absent
// and failing when its version is not golangci/VERSION.
func golangciLint(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("golangci-lint")
	if err != nil {
		t.Skip("golangci-lint is not on PATH; CI installs the version in golangci/VERSION")
	}
	want, err := os.ReadFile(filepath.Join("golangci", "VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(bin, "version", "--short").Output()
	if err != nil {
		t.Fatalf("golangci-lint version: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != strings.TrimSpace(string(want)) {
		t.Fatalf("golangci-lint %s on PATH; the lint fixtures need %s (golangci/VERSION)", got, strings.TrimSpace(string(want)))
	}
	return bin
}

func TestLintFixtures(t *testing.T) {
	bin := golangciLint(t)
	config, err := filepath.Abs(filepath.Join("golangci", "config.yml"))
	if err != nil {
		t.Fatal(err)
	}
	fixtureEnv(t)
	for _, name := range append(fixtureDirs(t, "lint"), "clean") {
		t.Run(name, func(t *testing.T) {
			want := []string{}
			if name != "clean" {
				want = readWant(t, name)
			}
			got, err := lint(bin, config, filepath.Join("testdata", filepath.FromSlash(name)))
			if err != nil {
				t.Fatal(err)
			}
			for _, g := range got {
				if !slices.Contains(want, g.key) {
					t.Errorf("unexpected finding: %s: %s", g.key, g.text)
				}
			}
			for _, w := range want {
				if !slices.ContainsFunc(got, func(g lintFinding) bool { return g.key == w }) {
					t.Errorf("missing finding: %s", w)
				}
			}
		})
	}
}

type lintFinding struct{ key, text string }

// lint runs golangci-lint as CI does for the default build.
func lint(bin, config, dir string) ([]lintFinding, error) {
	cmd := exec.Command(bin, "run", "--config", config, "--output.json.path", "stdout", "--show-stats=false", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0",
		"GOWORK=off", "GOFLAGS=-mod=readonly", "GOTOOLCHAIN=local")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	var report struct {
		Issues []struct {
			FromLinter string
			Text       string
			Pos        struct {
				Filename string
				Line     int
			}
		}
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		return nil, fmt.Errorf("golangci-lint: %w (exit: %w)\n%s", err, runErr, stderr.String())
	}
	var out []lintFinding
	for _, i := range report.Issues {
		out = append(out, lintFinding{
			key:  fmt.Sprintf("%s:%d %s", filepath.ToSlash(i.Pos.Filename), i.Pos.Line, i.FromLinter),
			text: i.Text,
		})
	}
	return out, nil
}

// TestLintConfig is rules.md 21's check of the archtest module itself: the
// configuration is in golangci-lint's v2 format, with run.relative-path-mode
// gomod, and the pinned golangci-lint accepts it.
func TestLintConfig(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("golangci", "config.yml"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	if !regexp.MustCompile(`(?m)^version: "2"$`).MatchString(src) {
		t.Error(`golangci/config.yml: no top-level version: "2"`)
	}
	if !regexp.MustCompile(`(?m)^run:\n(?:[ \t]+.*\n|\s*\n)*?[ \t]+relative-path-mode: gomod$`).MatchString(src) {
		t.Error("golangci/config.yml: run.relative-path-mode is not gomod")
	}
	bin := golangciLint(t)
	if out, err := exec.Command(bin, "config", "verify", "--config", filepath.Join("golangci", "config.yml")).CombinedOutput(); err != nil {
		t.Errorf("golangci-lint config verify: %v\n%s", err, out)
	}
}
