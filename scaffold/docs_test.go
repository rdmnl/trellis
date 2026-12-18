package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestGuideTopics checks that every section of the guide has a topic name,
// that every name is a section's, once, and that every link inside the
// guide reaches a heading.
func TestGuideTopics(t *testing.T) {
	g, err := parseGuide(guide)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, s := range g.sections {
		if seen[s.name] {
			t.Errorf("two sections are topic %q", s.name)
		}
		seen[s.name] = true
	}
	for heading, name := range topicNames {
		if !seen[name] {
			t.Errorf("topic %q names the section %q, which the guide does not have", name, heading)
		}
	}
	if _, err := g.render(guide); err != nil {
		t.Error(err)
	}
	if strings.Contains(g.preamble, "\n## ") {
		t.Error("the preamble holds a section")
	}
}

// TestDocs runs the docs command as a project's developer would.
func TestDocs(t *testing.T) {
	docsOf := func(args ...string) (string, error) {
		var b strings.Builder
		err := docs(&b, args)
		return b.String(), err
	}

	index, err := docsOf()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range topicNames {
		if !strings.Contains(index, "\n  "+name+" ") {
			t.Errorf("the index does not list topic %q:\n%s", name, index)
		}
	}
	if !strings.Contains(index, "Errors and logging (Errors in Sentry)") {
		t.Errorf("the index does not list a section's subsections:\n%s", index)
	}

	gw, err := docsOf("gateways")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(gw, "## Outside services (gateways)\n") || strings.Contains(gw, "\n## ") {
		t.Errorf("docs gateways is not exactly its section:\n%s", gw)
	}

	all, err := docsOf("all")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(all, "](#") {
		t.Error("docs all keeps a link a terminal cannot follow")
	}
	if !strings.Contains(all, "Data (`go tool scaffold docs data`)") {
		t.Error("docs all does not turn [Data](#data-postgresql) into the command printing it")
	}

	if _, err := docsOf("nope"); err == nil || !strings.Contains(err.Error(), "gateways, storage") {
		t.Errorf("an unknown topic: %v, want the list of topics", err)
	}
	if _, err := docsOf("data", "auth"); err == nil {
		t.Error("two topics: no error")
	}
}

// TestSeeDocs checks that a refused setting names the guide's topic, once,
// however many layers return the error.
func TestSeeDocs(t *testing.T) {
	dir := t.TempDir()
	src := "package app\n\ntype Settings struct {\n\tAddr string `env:\"lower\"`\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "settings.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := settingsOf(dir, "orders")
	if err == nil {
		t.Fatal("a lower-case env tag: no error")
	}
	err = seeDocs("gateways", err)
	if got := err.Error(); !strings.Contains(got, "upper snake case") ||
		!strings.HasSuffix(got, "\n  see: go tool scaffold docs config") ||
		strings.Count(got, "see:") != 1 {
		t.Errorf("error = %q, want the refusal then one see: go tool scaffold docs config", got)
	}
}
