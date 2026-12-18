package checks

import (
	"bytes"
	"errors"
	"fmt"
	"go/version"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"golang.org/x/mod/modfile"
)

// release matches an exact Go release: go1.25.4.
var release = regexp.MustCompile(`^go1\.[0-9]+\.[0-9]+$`)

// minGo is the lowest go directive rule 18 accepts.
const minGo = "go1.25"

// checkGoMod is rule 18: go.mod is tidy, its toolchain is pinned to an exact
// release that the running toolchain is not older than, and a replace
// points to a local path only to a copy of the module under third_party/.
// It runs once per Go module, not per build.
func checkGoMod(root string) ([]Violation, error) {
	name := filepath.Join(root, "go.mod")
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	mf, err := modfile.Parse(name, data, nil)
	if err != nil {
		return nil, err
	}
	var vs []Violation
	report := func(line int, msg, fix string) {
		pos := "go.mod"
		if line > 0 {
			pos = fmt.Sprintf("go.mod:%d", line)
		}
		vs = append(vs, Violation{Rule: "18", Check: "go_mod", Pos: pos, Msg: msg, Fix: fix})
	}

	toolchain := ""
	switch {
	case mf.Go == nil:
		report(0, "go.mod has no go directive", "add one: go 1.25.4 or later, with three parts or a toolchain directive")
	case version.Compare("go"+mf.Go.Version, minGo) < 0:
		report(mf.Go.Syntax.Start.Line, fmt.Sprintf("the go directive is %s; it is at least 1.25", mf.Go.Version), "raise it")
	}
	if mf.Toolchain != nil {
		toolchain = mf.Toolchain.Name
		if !release.MatchString(toolchain) {
			report(mf.Toolchain.Syntax.Start.Line, fmt.Sprintf("the toolchain directive %s is not an exact Go release", toolchain),
				"pin an exact release: toolchain go1.25.4")
			toolchain = ""
		}
	} else if mf.Go != nil {
		toolchain = "go" + mf.Go.Version
		if !release.MatchString(toolchain) {
			report(mf.Go.Syntax.Start.Line, fmt.Sprintf("the go directive %s does not name an exact release and there is no toolchain directive", mf.Go.Version),
				"give the go directive three parts (go 1.25.4), or add a toolchain directive with an exact release")
			toolchain = ""
		}
	}
	if toolchain != "" {
		running, _, _ := strings.Cut(runtime.Version(), " ")
		switch {
		case !release.MatchString(running):
			report(0, fmt.Sprintf("the checks run on %s, which is not a Go release; the repository pins %s", running, toolchain),
				"run the checks with GOTOOLCHAIN="+toolchain)
		case version.Compare(running, toolchain) < 0:
			report(0, fmt.Sprintf("the checks run on %s, older than the pinned %s", running, toolchain),
				"run the checks with GOTOOLCHAIN="+toolchain)
		}
	}
	for _, r := range mf.Replace {
		if !modfile.IsDirectoryPath(r.New.Path) {
			continue
		}
		if msg, fix := localReplace(root, r.Old.Path, r.New.Path); msg != "" {
			report(r.Syntax.Start.Line, fmt.Sprintf("replace %s => %s %s", r.Old.Path, r.New.Path, msg), fix)
		}
	}

	diff, err := tidyDiff(root)
	if err != nil {
		return nil, err
	}
	if diff != "" {
		report(0, "go mod tidy -diff reports changes:\n"+indent(diff, "      "), "run go mod tidy and commit go.mod and go.sum")
	}
	return vs, nil
}

// thirdParty is the directory of the repository that holds copies of Go
// modules not published yet, each one a local replace may point to.
const thirdParty = "third_party"

// localReplace checks a replace of module old by the directory dir: it is
// accepted only into a copy of old committed under third_party/, its own
// go.mod naming old. It returns what is wrong and the fix, or "".
func localReplace(root, old, dir string) (msg, fix string) {
	rel := filepath.ToSlash(filepath.Clean(dir))
	if filepath.IsAbs(dir) || !strings.HasPrefix(rel, thirdParty+"/") {
		return "points to a local path outside " + thirdParty + "/",
			"depend on a published version, or commit a copy of the module under " + thirdParty + "/ and replace it by that (replace " + old + " => ./" + thirdParty + "/<name>)"
	}
	if inside, err := inThirdParty(root, rel); err == nil && !inside {
		return "points through a link to a directory outside " + thirdParty + "/",
			"commit the module's files under " + rel + " instead of a link to them"
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel), "go.mod"))
	if err != nil {
		return "points to no Go module (" + rel + "/go.mod cannot be read)",
			"copy the whole module into " + rel + ", its go.mod included"
	}
	if got := modfile.ModulePath(data); got != old {
		return fmt.Sprintf("points to the Go module %q, not %s", got, old),
			"copy " + old + " itself into " + rel + ", or replace the module " + rel + " declares"
	}
	return "", ""
}

// inThirdParty reports whether rel, a directory of root, is under root's
// own third_party/ once every link on the way is resolved: a link out of
// it (or third_party/ itself a link) builds only where its target exists.
func inThirdParty(root, rel string) (bool, error) {
	r, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false, err
	}
	d, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return false, err
	}
	in, err := filepath.Rel(filepath.Join(r, thirdParty), d)
	if err != nil {
		return false, err
	}
	return in != "." && in != ".." && !strings.HasPrefix(in, ".."+string(filepath.Separator)), nil
}

// tidyDiff runs go mod tidy -diff with GOWORK=off and no GOFLAGS, and
// returns the diff it prints ("" when go.mod and go.sum are tidy).
func tidyDiff(root string) (string, error) {
	cmd := exec.Command("go", "mod", "tidy", "-diff")
	cmd.Dir = root
	env := []string{"GOWORK=off", "GOFLAGS="}
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "GOWORK=") && !strings.HasPrefix(e, "GOFLAGS=") {
			env = append(env, e)
		}
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return "", nil
	case errors.As(err, &exit) && stdout.Len() > 0:
		return strings.TrimRight(stdout.String(), "\n"), nil
	default:
		return "", fmt.Errorf("go mod tidy -diff in %s: %w\n%s", root, err, stderr.String())
	}
}

func indent(s, prefix string) string {
	return prefix + strings.ReplaceAll(s, "\n", "\n"+prefix)
}
