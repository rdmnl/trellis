package main

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestAFailedCommandChangesNothing: a command that is refused, or that the
// network fails, leaves the project as it was, so the next one works.
func TestAFailedCommandChangesNothing(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	refused := func(what, want string, args ...string) {
		t.Helper()
		before := snapshot(t, p.root)
		err := p.atomically(func() error { return p.command(args[0], args[1:], false) })
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want an error with %q", what, err, want)
		}
		if after := snapshot(t, p.root); !maps.Equal(before, after) {
			for name := range after {
				if before[name] != after[name] {
					t.Errorf("%s: %s is not as it was", what, name)
				}
			}
			for name := range before {
				if _, ok := after[name]; !ok {
					t.Errorf("%s: %s is gone", what, name)
				}
			}
		}
		if len(p.changes) > 0 {
			t.Errorf("%s: reports changes it took back: %q", what, p.changes)
		}
	}
	must(p.newModule("orders"))

	// With no network and nothing downloaded, no capability can be had.
	restore := map[string]string{}
	for k, v := range map[string]string{"GOPROXY": "off", "GOFLAGS": "-modcacherw", "GOMODCACHE": t.TempDir()} {
		restore[k] = os.Getenv(k)
		must(os.Setenv(k, v))
	}
	for _, c := range []string{"postgres", "auth", "storage", "sentry", "openapi"} {
		p.changes = nil
		refused("enable "+c+" with no network", "go ", "enable", c)
		if exists(p.file("internal", "platform", c)) {
			t.Errorf("%s counts as enabled after it failed", c)
		}
	}
	for k, v := range restore {
		if v == "" {
			must(os.Unsetenv(k))
		} else {
			must(os.Setenv(k, v))
		}
	}
	must(p.enable("postgres"))

	p.changes = nil
	refused("a gateway named as a port", "its port would be Limits", "gateway", "orders", "limits")
	must(p.addSetting("orders", "SweepEvery", "time.Duration", "1h", true))
	p.changes = nil
	refused("a job whose interval a setting reads", "SWEEP_EVERY", "job", "orders", "Sweep", "2h")
	must(os.WriteFile(p.moduleFile("orders", "extra.go"), []byte("package orders\n\n// Placed is when.\nconst Placed = 1\n"), 0o644))
	for what, args := range map[string][]string{
		"a job named as a port":                {"job", "orders", "Store"},
		"a job named as a generated port":      {"job", "orders", "Tx"},
		"an event named as the Service":        {"event", "orders", "Service"},
		"an event the contract has, otherwise": {"event", "orders", "Placed"},
		"a module the go command ignores":      {"module", "vendor"},
		"a module of the database's schema":    {"module", "public"},
	} {
		refused(what, "name", args...)
	}

	// sync too, though it had files to rewrite before it failed.
	drain := p.file("internal", "platform", "drain", "drain_gen.go")
	src, err := os.ReadFile(drain)
	must(err)
	must(os.WriteFile(drain, append(src, "\n// Of an older scaffold.\n"...), 0o644))
	unknown := p.moduleFile("orders", "internal", "adapter", "soap")
	must(os.MkdirAll(unknown, 0o755))
	must(os.WriteFile(filepath.Join(unknown, "soap.go"), []byte("package soap\n"), 0o644))
	p.changes = nil
	refused("a sync that fails", "adapter soap is not one scaffold knows", "sync")
	if err := p.sync(); err == nil {
		t.Error("sync passes with an unknown adapter")
	}
	if now, err := os.ReadFile(drain); err != nil || string(now) != string(src) {
		t.Errorf("the sync that failed had nothing to take back (%v)", err)
	}
	must(os.RemoveAll(unknown))

	must(p.newModule("shipping"))
	goCmd(t, p.root, "build", "./...")
}

// TestShellValue: a shell that sources the env file reads each value whole.
func TestShellValue(t *testing.T) {
	for _, v := range []string{"", "1h30m", "https://example.com/a?b=c&d", "/tmp/mail box", `it's "$HOME" \ #1`, "a,b", "*"} {
		file := filepath.Join(t.TempDir(), "env")
		if err := os.WriteFile(file, []byte("X="+shellValue(v)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("sh", "-c", `. "$1"; printf %s "$X"`, "sh", file).CombinedOutput()
		if err != nil || string(out) != v {
			t.Errorf("X=%s is read as %q, %v; want %q", shellValue(v), out, err, v)
		}
	}
	if got := shellValue("1h30m"); got != "1h30m" {
		t.Errorf("a plain value is quoted: %s", got)
	}
}

// TestTenantWords: the words a business has for a tenant are taken, those
// the platform's code would hide are not.
func TestTenantWords(t *testing.T) {
	used, err := overlayNames()
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"workspace", "org", "organization", "team", "group", "account", "company", "customer", "project", "site", "store", "shop", "space", "tenant"} {
		if used[w] {
			t.Errorf("%s would be refused as a tenant's word", w)
		}
	}
	for _, w := range []string{"claims", "id", "ctx"} {
		if !used[w] {
			t.Errorf("%s is not refused, and hides the package", w)
		}
	}
}

// TestSQLCode: comments and the text of strings are no SQL; a body in
// dollar quotes is.
func TestSQLCode(t *testing.T) {
	for src, want := range map[string]string{
		"a -- b\nc":                     "a \nc",
		"a /* b /* c */ d */ e":         "a   e",
		"x = 'see -- the outbox' AND y": "x = '' AND y",
		`x = 'it''s' || E'a\'b' || z`:   "x = '' || E'' || z",
		`"it's" + 'b'`:                  `"it's" + ''`,
		"$$ SELECT 1 $$":                "$$ SELECT 1 $$",
		"'open":                         "''",
		`"open`:                         `"open`,
	} {
		if got := string(sqlCode([]byte(src), true)); got != want {
			t.Errorf("sqlCode(%q) = %q, want %q", src, got, want)
		}
	}
	for code, want := range map[string]bool{
		"SELECT orders.id FROM invoices AS orders":                        true,
		"SELECT orders.id FROM invoices orders WHERE true":                true,
		"WITH orders AS (SELECT 1) SELECT orders.x FROM orders":           true,
		"SELECT id FROM orders.orders":                                    false,
		"SELECT a FROM b JOIN orders.lines ON true":                       false,
		"INSERT INTO mine SELECT id FROM orders.orders WHERE paid":        false,
		"SELECT x FROM a, orders.b":                                       false,
		"UPDATE invoices orders SET paid = true WHERE orders.id = 1":      true,
		"DELETE FROM a USING orders.b WHERE a.id = 1 AND b.name = 'x as'": false,
	} {
		if got := sqlAlias([]byte(code), "orders"); got != want {
			t.Errorf("sqlAlias(%q) = %t, want %t", code, got, want)
		}
	}
}

// TestAFailedCommandKeepsWhatWasSavedMeanwhile: a failed command takes back
// what it wrote, not what the developer saved while it ran.
func TestAFailedCommandKeepsWhatWasSavedMeanwhile(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	save := func(name, text string) {
		t.Helper()
		must(os.MkdirAll(filepath.Dir(name), 0o755))
		must(os.WriteFile(name, []byte(text), 0o644))
	}
	must(p.newModule("orders"))
	domain := p.moduleFile("orders", "internal", "domain", "order.go")
	readme := p.file("README.md")
	events := p.moduleFile("orders", "events.go")
	save(domain, "package domain\n")
	save(readme, "old\n")

	eventsThen := ""
	err := p.atomically(func() error {
		must(p.addEvent("orders", "Paid"))
		must(p.newModule("billing"))
		save(domain, "package domain\n\n// Order is mine.\ntype Order struct{}\n") // one the command never writes
		must(os.Remove(readme))
		save(p.moduleFile("billing", "notes.md"), "mine\n") // in a directory the command made
		src, err := os.ReadFile(events)                     // one the command wrote, and writes again
		must(err)
		eventsThen = string(src) + "\n// Mine.\n"
		save(events, eventsThen)
		must(p.addEvent("orders", "Shipped"))
		return errors.New("half done")
	})
	if err == nil || !strings.Contains(err.Error(), "half done") || !strings.Contains(err.Error(), "internal/modules/orders/events.go") {
		t.Errorf("the command's error is %v, want its cause and the file both wrote", err)
	}
	want := map[string]string{
		domain:                              "package domain\n\n// Order is mine.\ntype Order struct{}\n",
		events:                              eventsThen,
		p.moduleFile("billing", "notes.md"): "mine\n",
	}
	for name, text := range want {
		if got, err := os.ReadFile(name); err != nil || string(got) != text {
			t.Errorf("%s is %q (%v), want it as it was saved: %q", p.rel(name), got, err, text)
		}
	}
	if exists(readme) {
		t.Error("a file removed while the command ran is back")
	}
	if entries, err := os.ReadDir(p.moduleFile("billing")); err != nil || len(entries) != 1 {
		t.Errorf("billing holds %v (%v), want the saved file alone", entries, err)
	}
	if exists(p.moduleFile("orders", "internal", "adapter", "publisher")) {
		t.Error("the command's publisher is still there")
	}
}

// TestAPanickingCommandChangesNothing: a command that panics leaves the
// project as it was, then panics on.
func TestAPanickingCommandChangesNothing(t *testing.T) {
	p := newProject(t)
	before := snapshot(t, p.root)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic was swallowed")
			}
		}()
		_ = p.atomically(func() error { //nolint:errcheck // it panics
			if err := p.newModule("orders"); err != nil {
				t.Fatal(err)
			}
			panic("half done")
		})
	}()
	if after := snapshot(t, p.root); !maps.Equal(before, after) {
		t.Error("the project is not as it was before the command that panicked")
	}
}

// TestAddingAStoreAgainKeepsItsPort: a store adapter removed by hand, its
// Store port kept, is added again without a second port; and a declaration
// a command would add a second time is refused, not left to fail the build.
func TestAddingAStoreAgainKeepsItsPort(t *testing.T) {
	p := newProject(t)
	if err := p.newModule("orders"); err != nil {
		t.Fatal(err)
	}
	if err := p.addAdapter("orders", "store"); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(p.moduleFile("orders", "internal", "adapter", "store")); err != nil {
		t.Fatal(err)
	}
	if err := p.addAdapter("orders", "store"); err != nil {
		t.Fatal(err)
	}
	ports := p.moduleFile("orders", "internal", "app", "ports.go")
	src, err := os.ReadFile(ports)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(src), "type Store interface"); n != 1 {
		t.Errorf("ports.go declares Store %d times, want once", n)
	}
	err = p.appendTo(ports, "storeport", tmplStorePort, data{Imp: p.modPath, M: "orders"})
	if err == nil || !strings.Contains(err.Error(), "declared already") {
		t.Errorf("adding Store a second time: %v, want it refused", err)
	}
}

// TestSyncKeepsAFileTakenOver: a generated file whose header was removed is
// the developer's: sync keeps it, says so, and does not remove it.
func TestSyncKeepsAFileTakenOver(t *testing.T) {
	p := newProject(t)
	name := p.file("internal", "root", "platform_gen.go")
	src, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	mine := strings.TrimPrefix(string(src), genHeader) + "\n// Mine now.\n"
	if err := os.WriteFile(name, []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
	p.changes = nil
	if err := p.sync(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(name); err != nil || string(got) != mine {
		t.Errorf("sync changed a file taken over (%v)", err)
	}
	if !slices.ContainsFunc(p.changes, func(c string) bool { return strings.HasPrefix(c, "kept") }) {
		t.Errorf("sync did not say it kept the file: %q", p.changes)
	}
}

// TestInitRenamesAnyGoMod: init names the module in a go.mod written in any
// of the forms go accepts, a quoted path and CRLF line ends included.
func TestInitRenamesAnyGoMod(t *testing.T) {
	p := newEmpty(t)
	if err := os.WriteFile(p.file("go.mod"), []byte("module \"example.com/old\" // first\r\n\r\ngo 1.27.5\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := openProject(p.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.initRepo("github.com/acme/shop", "shop"); err != nil {
		t.Fatal(err)
	}
	if mod, err := readModulePath(p.file("go.mod")); err != nil || mod != "github.com/acme/shop" {
		t.Errorf("go.mod names %q (%v), want github.com/acme/shop", mod, err)
	}
	if err := p.initRepo("github.com/acme/shop two", "shop"); err == nil {
		t.Error("a module path with a space was accepted")
	}
}

// TestSyncSaysWhatReleaseCameBefore: a release that syncs records itself,
// and the next release that syncs says which came before and where to read
// what to change by hand; a build that is no release keeps the record.
func TestSyncSaysWhatReleaseCameBefore(t *testing.T) {
	p := newProject(t)
	was := version
	t.Cleanup(func() { version = was })
	syncAs := func(v string) []string {
		t.Helper()
		version = v
		p.changes = nil
		if err := p.sync(); err != nil {
			t.Fatal(err)
		}
		return p.changes
	}
	upgraded := func(changes []string) string {
		for _, c := range changes {
			if strings.HasPrefix(c, "upgraded") {
				return c
			}
		}
		return ""
	}
	if c := upgraded(syncAs("v0.25.0")); c != "" {
		t.Errorf("the first release to sync says %q", c)
	}
	if c := upgraded(syncAs("v0.25.0")); c != "" {
		t.Errorf("the same release again says %q", c)
	}
	if c := upgraded(syncAs("")); c != "" || !exists(p.syncedFile()) {
		t.Errorf("a build that is no release: says %q, record kept %v", c, exists(p.syncedFile()))
	}
	if c := upgraded(syncAs("v0.26.0")); !strings.Contains(c, "from scaffold v0.25.0 to v0.26.0") {
		t.Errorf("a newer release says %q, want it to name v0.25.0", c)
	}
	if v, err := p.syncedBy(); err != nil || v != "v0.26.0" {
		t.Errorf("recorded %q (%v), want v0.26.0", v, err)
	}
}

// TestRollbackThroughALink: a write through a link that led nowhere is taken
// back with the file it made, and the link stays; a parent that is a file
// means that a file is not there.
func TestRollbackThroughALink(t *testing.T) {
	dir := t.TempDir()
	link, target, file := filepath.Join(dir, "link.md"), filepath.Join(dir, "target.md"), filepath.Join(dir, "tool")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Symlink("target.md", link))
	must(os.WriteFile(file, nil, 0o644))
	p := &project{root: dir, journal: &journal{files: map[string]*writtenFile{}}}
	must(p.writeFile(link, []byte("x")))
	must(p.journal.before(filepath.Join(file, "go.mod")))
	must(p.journal.after(filepath.Join(file, "go.mod")))
	if kept, err := p.journal.restore(); err != nil || len(kept) > 0 {
		t.Errorf("restore: %v, kept %q", err, kept)
	}
	if to, err := os.Readlink(link); err != nil || to != "target.md" {
		t.Errorf("the link is not as it was: %q, %v", to, err)
	}
	if exists(target) {
		t.Error("the file made through the link is still there")
	}
}
