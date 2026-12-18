package main

import _ "embed"

// An ejected project keeps its API specs' JSON (internal/wire/apispec) in
// step by hand: eject gives it the command that writes it, tools/apispec,
// and a test that fails when a spec was edited and the command not run.

// apispecCode is the code that turns the API specs into
// internal/wire/apispec.
//
//go:embed apispec.go
var apispecCode []byte

// yamlModule is the YAML reader tools/apispec needs, at the version this
// module requires (TestOpenAPIVersions).
const yamlModule = "go.yaml.in/yaml/v4@v4.0.0"

// specByHand is how the API specs' JSON is written once the scaffold no
// longer writes it.
const specByHand = "go run ./tools/apispec"

// ejectSpecLibrary is the archtest entry of tools/apispec.
const ejectSpecLibrary = `{Path: "go.yaml.in/yaml/v4", In: []string{"tools/apispec"}, IO: false, Why: "tools/apispec reads the API specs, which are YAML"},
`

// ejectSpecs writes tools/apispec.
func (p *project) ejectSpecs() error {
	if err := p.goCmd("get", yamlModule); err != nil {
		return err
	}
	if err := p.writeGenerated(p.file("tools", "apispec", "apispec.go"), apispecCode); err != nil {
		return err
	}
	if err := p.create(p.file("tools", "apispec", "main.go"), "apispec_main", tmplAPISpecMain, data{}); err != nil {
		return err
	}
	return p.create(p.file("tools", "apispec", "main_test.go"), "apispec_test", tmplAPISpecTest, data{})
}

const tmplAPISpecMain = `// Command apispec writes internal/wire/apispec/apispec.go, the JSON the
// service embeds and checks requests against, from the API specs of
// api/openapi. Run it, from the repository's root, after editing a spec.
package main

import (
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	src, err := apispecSource(filepath.Join("api", "openapi"))
	if err == nil {
		err = os.WriteFile(filepath.Join("internal", "wire", "apispec", "apispec.go"), src, 0o644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "apispec:", err)
		os.Exit(1)
	}
}
`

const tmplAPISpecTest = `package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestUpToDate fails when a spec was edited and its JSON not written again.
func TestUpToDate(t *testing.T) {
	root := filepath.Join("..", "..")
	want, err := apispecSource(filepath.Join(root, "api", "openapi"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, "internal", "wire", "apispec", "apispec.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("internal/wire/apispec/apispec.go is not what api/openapi says: go run ./tools/apispec")
	}
}
`
