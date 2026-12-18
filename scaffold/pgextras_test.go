package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestPostgresOptions: the test server's image and the declared extensions
// are written to generated files, read back by every sync; module SQL may
// not create extensions itself.
func TestPostgresOptions(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := p.setPostgresImage("postgres:18"); err == nil {
		t.Error("postgres-image accepted a project without postgres")
	}
	must(p.enable("postgres"))
	must(p.newModule("docs"))
	must(p.addAdapter("docs", "store"))
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(name)
		must(err)
		return string(b)
	}
	if got := read(p.imagePath()); !strings.Contains(got, `const Image = "postgres:18-alpine"`) {
		t.Errorf("the default image is not written:\n%s", got)
	}
	for _, bad := range []string{"postgres", "Postgres:18", "postgres:", "pgvector/pgvector@sha256:abc", "postgres 18"} {
		if err := p.setPostgresImage(bad); err == nil {
			t.Errorf("postgres-image accepted %q", bad)
		}
	}
	digest := "pgvector/pgvector:0.8.1-pg18@sha256:" + strings.Repeat("ab", 32)
	for _, good := range []string{"registry.example.com:5000/team/pg:18", digest, "pgvector/pgvector:0.8.1-pg18"} {
		must(p.setPostgresImage(good))
		if got := read(p.imagePath()); !strings.Contains(got, `const Image = "`+good+`"`) {
			t.Errorf("image %s is not written:\n%s", good, got)
		}
	}
	for _, bad := range [][2]string{{"Vector", "0.8"}, {"vector", "v0.8"}, {"vector", "0.8-beta"}, {"vector;drop", "1"}} {
		if err := p.addPostgresExtension(bad[0], bad[1]); err == nil {
			t.Errorf("postgres-extension accepted %v", bad)
		}
	}
	must(p.addPostgresExtension("vector", "0.7"))
	must(p.addPostgresExtension("pg_trgm", "1.6"))
	must(p.addPostgresExtension("vector", "0.8"))
	p.image, p.extensions = "", nil // as a new run of scaffold: read back
	must(p.sync())
	got := read(p.extensionsPath())
	want := "{Name: \"pg_trgm\", Version: \"1.6\"},\n\t\t{Name: \"vector\", Version: \"0.8\"},"
	if !strings.Contains(got, want) {
		t.Errorf("extensions_gen.go:\n%s\nwant it to list\n%s", got, want)
	}
	if got := read(p.imagePath()); !strings.Contains(got, "pgvector/pgvector:0.8.1-pg18") {
		t.Errorf("sync lost the image:\n%s", got)
	}

	schema := p.storeDir("docs", "schema", "00002_vector.sql")
	for _, stmt := range []string{"CREATE EXTENSION vector", "create  extension if not exists vector", "ALTER EXTENSION vector UPDATE", "DROP EXTENSION vector"} {
		must(os.WriteFile(schema, []byte("-- +goose Up\n"+stmt+";\n"), 0o644))
		if err := p.sync(); err == nil || !strings.Contains(err.Error(), "scaffold postgres-extension") {
			t.Errorf("sync with %q in a migration = %v", stmt, err)
		}
	}
	must(os.Remove(schema))
	must(p.sync())
}

// TestPostgrestestNeedsAServer: with no server (no Docker, no
// TEST_DATABASE_URL), a store test fails, unless POSTGRESTEST_SKIP=1, which
// CI may not set.
func TestPostgrestestNeedsAServer(t *testing.T) {
	p := newProject(t)
	for _, err := range []error{p.enable("postgres"), p.newModule("docs"), p.addAdapter("docs", "store")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	// Only go on PATH: no docker.
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return k == "PATH" || k == "TEST_DATABASE_URL" || k == "CI" || k == "POSTGRESTEST_SKIP"
	})
	env = append(env, "PATH="+filepath.Join(strings.TrimSpace(string(goroot)), "bin"), "GOWORK=off", "CGO_ENABLED=0")
	for _, c := range []struct {
		env    []string
		passes bool
		want   string
	}{
		{nil, false, "no PostgreSQL server: set TEST_DATABASE_URL, or start Docker"},
		{[]string{"POSTGRESTEST_SKIP=1"}, true, "skipped, as POSTGRESTEST_SKIP=1 asks"},
		{[]string{"POSTGRESTEST_SKIP=1", "CI=true"}, false, "which CI may not set"},
	} {
		cmd := exec.Command("go", "test", "-count=1", "-v", "./internal/modules/docs/internal/adapter/store")
		cmd.Dir = p.root
		cmd.Env = append(slices.Clone(env), c.env...)
		out, err := cmd.CombinedOutput()
		if (err == nil) != c.passes || !strings.Contains(string(out), c.want) {
			t.Errorf("with %v: err = %v, want passing %v and output saying %q:\n%s", c.env, err, c.passes, c.want, out)
		}
	}
}

// TestOverlayNamesDoNotCollide: an overlay file becomes <name>_gen.go in a
// project, so none may share that name with a stand-in, which sync writes
// in its place.
func TestOverlayNamesDoNotCollide(t *testing.T) {
	err := filepath.WalkDir("overlay", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_gen.go") || strings.HasSuffix(path, "_gen_test.go") {
			return err
		}
		var gen string
		if strings.HasSuffix(path, "_test.go") {
			gen = strings.TrimSuffix(path, "_test.go") + "_gen_test.go"
		} else {
			gen = strings.TrimSuffix(path, ".go") + "_gen.go"
		}
		if _, err := os.Stat(gen); err == nil {
			t.Errorf("%s becomes %s in a project, which is also a stand-in sync writes: rename it", path, filepath.Base(gen))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestPostgresStandIns: the overlay's image_gen.go and extensions_gen.go
// are what sync writes for the default image and no extensions.
func TestPostgresStandIns(t *testing.T) {
	d := data{Image: defaultImage}
	for path, tmpl := range map[string]string{
		filepath.Join("overlay", "base", "internal", "platform", "postgres", "postgrestest", "image_gen.go"): tmplPostgresImage,
		filepath.Join("overlay", "base", "internal", "platform", "postgres", "extensions_gen.go"):            tmplPostgresExtensions,
	} {
		want, err := render(filepath.Base(path), genHeader+tmpl, d)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			if os.Getenv("SCAFFOLD_UPDATE") != "" {
				if err := os.WriteFile(path, want, 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			t.Errorf("%s is not what sync generates by default; run with SCAFFOLD_UPDATE=1:\n%s\nwant\n%s", path, got, want)
		}
	}
}

// TestPlatformTestsWithAnExtension: once the service declares an
// extension, which postgrestest installs in each test database, the
// generated tests of internal/platform/postgres still pass.
func TestPlatformTestsWithAnExtension(t *testing.T) {
	t.Setenv("SCAFFOLD_PLATFORM_TESTS", "1") // the platform's own tests, in a project
	p := newProject(t)
	for _, err := range []error{p.enable("postgres"), p.newModule("docs"), p.addAdapter("docs", "store"), p.addPostgresExtension("pg_trgm", "1.6")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	goCmd(t, p.root, "test", "-count=1", "./internal/platform/postgres/...", "./internal/modules/docs/...")
}
