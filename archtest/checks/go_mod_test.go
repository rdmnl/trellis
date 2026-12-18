package checks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLocalReplaceThroughALink: a replace into third_party/ that a link
// takes outside it builds only where the link's target exists, so it is
// refused like any local path; a copy under third_party/ is accepted.
func TestLocalReplaceThroughALink(t *testing.T) {
	outside := t.TempDir()
	mod := func(dir, path string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+path+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, name string) {
		t.Helper()
		if err := os.Symlink(target, name); err != nil {
			t.Skipf("no symbolic links here: %v", err)
		}
	}
	mod(filepath.Join(outside, "acme"), "example.com/acme")

	root := t.TempDir()
	mod(filepath.Join(root, "third_party", "copy"), "example.com/acme")
	link(filepath.Join(outside, "acme"), filepath.Join(root, "third_party", "linked"))
	if msg, _ := localReplace(root, "example.com/acme", "./third_party/copy"); msg != "" {
		t.Errorf("a copy under third_party/: %s", msg)
	}
	if msg, _ := localReplace(root, "example.com/acme", "./third_party/linked"); !strings.Contains(msg, "through a link") {
		t.Errorf("a link out of third_party/: %q, want it refused", msg)
	}

	// third_party/ itself a link to a directory outside the repository.
	other := t.TempDir()
	link(outside, filepath.Join(other, "third_party"))
	if msg, _ := localReplace(other, "example.com/acme", "./third_party/acme"); !strings.Contains(msg, "through a link") {
		t.Errorf("third_party/ a link out of the repository: %q, want it refused", msg)
	}
}
