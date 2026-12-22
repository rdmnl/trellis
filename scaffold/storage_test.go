package main

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestStorageVersions: enable storage requires the SDK at the versions
// this module requires, which its overlay is built and tested with.
func TestStorageVersions(t *testing.T) {
	f, err := os.Open("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	required := map[string]string{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(s.Text()), "require "))
		if len(fields) >= 2 {
			required[fields[0]] = fields[1]
		}
	}
	for _, m := range storageModules {
		path, version, _ := strings.Cut(m, "@")
		if required[path] != version {
			t.Errorf("enable storage gets %s, this module requires %s", m, required[path])
		}
	}
}

// TestStorage: enable storage and an objects adapter give a module a
// handle on the object store, which a project's own test stores through
// (TEST_STORAGE_URL, else storagetest's own Garage); no other code of the project may import an
// object-storage SDK.
func TestStorage(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.newModule("docs"))
	if err := p.addAdapter("docs", "objects"); err == nil || !strings.Contains(err.Error(), "enable storage") {
		t.Errorf("an objects adapter without storage: %v", err)
	}
	must(p.enable("storage"))
	must(p.addAdapter("docs", "objects"))
	if err := p.enable("storage"); err == nil {
		t.Error("storage enabled twice")
	}
	read := func(name ...string) string {
		t.Helper()
		b, err := os.ReadFile(p.file(name...))
		must(err)
		return string(b)
	}
	for file, want := range map[string]string{
		"internal/root/modules_gen.go":                    `Storage: objectStore.Module("docs", nil)`,
		"internal/root/platform_gen.go":                   `env.Required(r, "STORAGE_URL", env.String)`,
		"internal/modules/docs/assembly/assembly_gen.go":  "Objects: objects.New(res.Storage)",
		"internal/modules/docs/internal/app/ports_gen.go": "Objects Objects",
	} {
		if s := read(strings.Split(file, "/")...); !strings.Contains(s, want) {
			t.Errorf("%s lacks %q:\n%s", file, want, s)
		}
	}
	env, err := p.envFile()
	must(err)
	if !strings.Contains(env, "STORAGE_URL=") {
		t.Errorf("scaffold env lacks STORAGE_URL:\n%s", env)
	}

	// A method of the port, stored through the handle, and tested against
	// the store.
	ports := p.moduleFile("docs", "internal", "app", "ports.go")
	src, err := os.ReadFile(ports)
	must(err)
	text := strings.Replace(string(src), "package app\n", "package app\n\nimport \"context\"\n", 1)
	text = strings.Replace(text, "type Objects interface {\n\t// Add the methods the Service needs.\n}",
		"type Objects interface {\n\tSaveNote(ctx context.Context, name, text string) error\n}", 1)
	must(os.WriteFile(ports, []byte(text), 0o644))
	dir := p.moduleFile("docs", "internal", "adapter", "objects")
	must(os.WriteFile(filepath.Join(dir, "note.go"), []byte(`package objects

import (
	"context"
	"strings"
)

// SaveNote stores text as the note name.
func (o *Objects) SaveNote(ctx context.Context, name, text string) error {
	return o.bucket.Put(ctx, "notes/"+name, strings.NewReader(text), int64(len(text)), "text/plain")
}
`), 0o644))
	must(os.WriteFile(filepath.Join(dir, "note_test.go"), []byte(`package objects_test

import (
	"io"
	"testing"

	"`+p.modPath+`/internal/modules/docs/internal/adapter/objects"
	"`+p.modPath+`/internal/platform/storage/storagetest"
)

func TestSaveNote(t *testing.T) {
	b := storagetest.New(t, "docs", nil)
	if err := objects.New(b).SaveNote(t.Context(), "a.txt", "hello"); err != nil {
		t.Fatal(err)
	}
	r, err := b.Get(t.Context(), "notes/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	got, err := io.ReadAll(r.Body)
	if err != nil || string(got) != "hello" {
		t.Errorf("stored %q, %v", got, err)
	}
}
`), 0o644))
	must(p.sync())
	goCmd(t, p.root, "build", "./...")
	goCmd(t, p.root, "vet", "./...")
	// The project's tests, the root's and the note's included: they reach
	// the test store (TEST_STORAGE_URL, else storagetest's container).
	goCmd(t, p.root, "test", "-count=1", "./...")
	checkRules(t, p.root)

	// The SDK anywhere but the platform's storage package is refused.
	must(os.WriteFile(filepath.Join(dir, "raw.go"), []byte(`package objects

import "github.com/aws/aws-sdk-go-v2/service/s3"

var _ *s3.Client
`), 0o644))
	must(p.sync())
	cmd := goTest(p.root, "./internal/archtest")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "imports the object-storage SDK github.com/aws/aws-sdk-go-v2/service/s3") {
		t.Errorf("archtest with the SDK in a module: %v\n%s", err, out)
	}
}

// goTest returns go test -count=1 pkg in dir, for a test expecting it to
// fail.
func goTest(dir, pkg string) *exec.Cmd {
	cmd := exec.Command("go", "test", "-count=1", pkg)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	return cmd
}

// TestTenancyAfterObjects: tenancy enabled in a project with an objects
// adapter gives it the declaration its assembly reads, and keeps one the
// developer wrote.
func TestTenancyAfterObjects(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []string{"postgres", "auth", "storage"} {
		must(p.enable(c))
	}
	must(p.newModule("docs"))
	must(p.addAdapter("docs", "objects"))
	must(p.newModule("media"))
	must(p.addAdapter("media", "objects"))
	objects := func(m, file string) string { return p.moduleFile(m, "internal", "adapter", "objects", file) }
	const mine = "package objects\n\n// Global is what every workspace shares.\nfunc Global() map[string]string {\n\treturn map[string]string{\"logo.png\": \"every workspace shows it\"}\n}\n"
	must(os.WriteFile(objects("media", "shared.go"), []byte(mine), 0o644))

	must(p.enableTenancy("workspace"))
	if !exists(objects("docs", "global.go")) {
		t.Error("docs' objects adapter has no global.go")
	}
	if exists(objects("media", "global.go")) {
		t.Error("media's objects adapter, which declares Global, got a second one")
	}
	// An adapter added now has one too.
	must(p.newModule("exports"))
	must(p.addAdapter("exports", "objects"))
	goCmd(t, p.root, "vet", "./...")
	checkRules(t, p.root)

	must(os.WriteFile(objects("docs", "global.go"), []byte("package objects\n"), 0o644))
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "its objects adapter declares no Global") {
		t.Errorf("a global.go without Global: %v", err)
	}
}
