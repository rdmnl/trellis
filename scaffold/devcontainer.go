package main

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"
)

// devcontainerFile is the dev container's configuration, which
// scaffold devcontainer writes and every sync keeps in step.
func (p *project) devcontainerFile() string {
	return p.file(".devcontainer", "devcontainer.json")
}

// addDevcontainer writes the project's dev container: the Go toolchain go.mod
// pins, golangci-lint at the version archtest's configuration is for, and
// Docker inside the container, where the tests start their own PostgreSQL
// and object store.
func (p *project) addDevcontainer() error {
	if exists(p.devcontainerFile()) {
		return fmt.Errorf("the project has a dev container already (.devcontainer/devcontainer.json): scaffold sync keeps the one scaffold wrote in step")
	}
	return p.writeDevcontainer()
}

// syncDevcontainer rewrites the dev container scaffold wrote, so its versions
// follow go.mod and archtest; one the developer wrote is left alone.
func (p *project) syncDevcontainer() error {
	name := p.devcontainerFile()
	head, err := os.ReadFile(name)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !bytes.HasPrefix(head, []byte(genHeader)) {
		return nil
	}
	return p.writeDevcontainer()
}

func (p *project) writeDevcontainer() error {
	goVersion, err := p.toolchain()
	if err != nil {
		return err
	}
	dir, _, err := p.archtestSource()
	if err != nil {
		return err
	}
	lint, err := os.ReadFile(filepath.Join(dir, "golangci", "VERSION"))
	if err != nil {
		return fmt.Errorf("the golangci-lint version archtest is for: %w", err)
	}
	d := struct{ Name, Go, Lint string }{path.Base(p.modPath), goVersion, strings.TrimSpace(string(lint))}
	return p.generate(p.devcontainerFile(), "devcontainer", tmplDevcontainer, d)
}

// toolchain is the Go release go.mod pins, without its "go" (1.25.4): its
// toolchain directive, or its go directive (archtest rule 18).
func (p *project) toolchain() (string, error) {
	name := p.file("go.mod")
	data, err := os.ReadFile(name)
	if err != nil {
		return "", err
	}
	mf, err := modfile.ParseLax(name, data, nil)
	if err != nil {
		return "", err
	}
	if mf.Toolchain != nil {
		return strings.TrimPrefix(mf.Toolchain.Name, "go"), nil
	}
	if mf.Go != nil && strings.Count(mf.Go.Version, ".") == 2 {
		return mf.Go.Version, nil
	}
	return "", fmt.Errorf("go.mod pins no exact Go release (go 1.25.4, or a toolchain directive): the dev container installs that one")
}

const tmplDevcontainer = `// The dev container (VS Code, Codespaces): the Go toolchain go.mod pins,
// golangci-lint at the version archtest's configuration is for, and Docker
// inside the container. The tests start their own PostgreSQL and object
// store in it, as on a laptop: TEST_DATABASE_URL and TEST_STORAGE_URL stay
// unset. go tool scaffold sync keeps the versions in step; delete this file
// and write your own to keep it apart.
{
	"name": "{{.Name}}",
	"image": "mcr.microsoft.com/devcontainers/base:bookworm",
	"features": {
		"ghcr.io/devcontainers/features/go:1": {
			"version": "{{.Go}}",
			"golangciLintVersion": "{{.Lint}}"
		},
		"ghcr.io/devcontainers/features/docker-in-docker:4": {}
	},
	"postCreateCommand": "go mod download"
}
`
