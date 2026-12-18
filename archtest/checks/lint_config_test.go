package checks

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLintConfigSkipsTopLevelVendor: a lint configuration in the top-level
// vendor/ is ignored, one in a deeper directory named vendor or at the root is
// reported.
func TestLintConfigSkipsTopLevelVendor(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		want int
	}{
		{"top-level vendor", "vendor/lib/.golangci.yml", 0},
		{"nested vendor", "internal/vendor/.golangci.yml", 1},
		{"project root", ".golangci.yml", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, filepath.FromSlash(tc.path))
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("run:\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			vs, err := checkLintConfig(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(vs) != tc.want {
				t.Errorf("%s: %d violations, want %d: %v", tc.path, len(vs), tc.want, vs)
			}
		})
	}
}
