package main

import (
	"os"
	"testing"
)

// TestPinSelf: init leaves go.mod alone when the project already runs the
// scaffold as a tool (go tool scaffold init), and when this build has no
// release version to pin, which it says instead.
func TestPinSelf(t *testing.T) {
	p := newProject(t)
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(p.file("go.mod"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	before := read()
	if err := p.pinSelf(); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != before {
		t.Errorf("a build without a release version changed go.mod:\n%s", got)
	}

	goCmd(t, p.root, "mod", "edit", "-tool", selfModule)
	before = read()
	old := version
	version = "v9.9.9" // would fail to download, were it fetched
	t.Cleanup(func() { version = old })
	if err := p.pinSelf(); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != before {
		t.Errorf("pinSelf changed a go.mod that already runs the scaffold as a tool:\n%s", got)
	}
}
