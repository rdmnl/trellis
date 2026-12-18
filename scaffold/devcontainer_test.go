package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDevcontainer: scaffold devcontainer writes a dev container with the Go
// release go.mod pins, the golangci-lint archtest's configuration is for, and
// Docker for the tests; sync keeps the one it wrote in step, and leaves the
// developer's own alone.
func TestDevcontainer(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.addDevcontainer())
	if err := p.addDevcontainer(); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("a second dev container: %v, want it refused", err)
	}
	goVersion, err := p.toolchain()
	must(err)
	lint, err := os.ReadFile(filepath.Join("..", "archtest", "golangci", "VERSION"))
	must(err)

	type config struct {
		Name     string                    `json:"name"`
		Image    string                    `json:"image"`
		Features map[string]map[string]any `json:"features"`
	}
	read := func() config {
		t.Helper()
		src, err := os.ReadFile(p.devcontainerFile())
		must(err)
		if !strings.HasPrefix(string(src), genHeader) {
			t.Fatalf("devcontainer.json is not marked generated:\n%s", src)
		}
		var body []string
		for line := range strings.SplitSeq(string(src), "\n") {
			if !strings.HasPrefix(line, "//") {
				body = append(body, line)
			}
		}
		var c config
		if err := json.Unmarshal([]byte(strings.Join(body, "\n")), &c); err != nil {
			t.Fatalf("devcontainer.json without its comments is not JSON: %v\n%s", err, src)
		}
		return c
	}
	c := read()
	golang := c.Features["ghcr.io/devcontainers/features/go:1"]
	if c.Name != "shop" || c.Image == "" || golang["version"] != goVersion || golang["golangciLintVersion"] != strings.TrimSpace(string(lint)) {
		t.Errorf("devcontainer.json: %+v, want Go %s and golangci-lint %s", c, goVersion, lint)
	}
	if _, ok := c.Features["ghcr.io/devcontainers/features/docker-in-docker:4"]; !ok {
		t.Errorf("devcontainer.json has no Docker for the tests: %+v", c.Features)
	}

	// A version gone stale, as after an upgrade, comes back with sync.
	src, err := os.ReadFile(p.devcontainerFile())
	must(err)
	stale := strings.Replace(string(src), `"version": "`+goVersion+`"`, `"version": "1.25.0"`, 1)
	must(os.WriteFile(p.devcontainerFile(), []byte(stale), 0o644))
	must(p.sync())
	if got := read().Features["ghcr.io/devcontainers/features/go:1"]["version"]; got != goVersion {
		t.Errorf("after sync the dev container's Go is %v, want %s", got, goVersion)
	}

	// The developer's own dev container is theirs.
	own := "{\"image\": \"golang:1.25\"}\n"
	must(os.WriteFile(p.devcontainerFile(), []byte(own), 0o644))
	must(p.sync())
	if got, err := os.ReadFile(p.devcontainerFile()); err != nil || string(got) != own {
		t.Errorf("sync changed the developer's dev container: %q, %v", got, err)
	}
}
