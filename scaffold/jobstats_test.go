package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestJobStats: scaffold job-stats gives a module a JobStats port, which
// the root gives every module's queue; it needs postgres.
func TestJobStats(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	contains := func(name string, wants ...string) {
		t.Helper()
		src, err := os.ReadFile(name)
		must(err)
		for _, want := range wants {
			if !strings.Contains(string(src), want) {
				t.Errorf("%s lacks %q:\n%s", name, want, src)
			}
		}
	}
	must(p.newModule("ops"))
	if err := p.watchJobs("ops"); err == nil || !strings.Contains(err.Error(), "enable postgres") {
		t.Errorf("job-stats without postgres: %v", err)
	}
	must(p.enable("postgres"))
	must(p.addAdapter("ops", "store"))
	must(p.newModule("notes"))
	must(p.addJob("notes", "Write", "", false))
	must(p.newModule("mail"))
	must(p.addJob("mail", "Send", "", false))
	must(p.watchJobs("ops"))
	if err := p.watchJobs("ops"); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("job-stats twice: %v", err)
	}
	contains(p.moduleFile("ops", "internal", "app", "ports_gen.go"), "JobStats JobStats", "Stats(ctx context.Context) ([]jobstats.Kind, error)")
	contains(p.moduleFile("ops", "assembly", "assembly_gen.go"), "JobStats *jobqueue.Watched", "JobStats: res.JobStats,")
	contains(p.file("internal", "root", "modules_gen.go"), "JobStats: jobStats}", "jobStats.Add(jobqueue.New(notesDB, ", "jobStats.Add(jobqueue.New(mailDB, ")

	// The ops app reads them.
	must(os.WriteFile(filepath.Join(p.moduleFile("ops", "internal", "app"), "health.go"), []byte(`package app

import (
	"context"

	"github.com/acme/shop/internal/kernel/jobstats"
)

// Queues returns what every module's job queue holds.
func (s *Service) Queues(ctx context.Context) ([]jobstats.Kind, error) {
	return s.ports.JobStats.Stats(ctx)
}
`), 0o644))
	// A command of ops builds ops alone, and still reads the others' queues.
	must(p.addAdapter("ops", "cli"))
	cli := p.moduleFile("ops", "internal", "adapter", "cli", "cli.go")
	src, err := os.ReadFile(cli)
	must(err)
	must(os.WriteFile(cli, []byte(strings.Replace(string(src), "		// \"import\": c.importFile, // <service> ops import -file orders.csv\n", `		"queues": func(ctx context.Context, _ []string, _ io.Reader, out io.Writer) error {
			kinds, err := c.svc.Queues(ctx)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(out, "%+v", kinds)
			return err
		},
`, 1)), 0o644))
	must(p.addImports(cli, "fmt"))
	must(p.sync())
	goCmd(t, p.root, "fmt", "./...")
	test := p.file("internal", "root", "queues_test.go")
	must(os.WriteFile(test, []byte(`package root

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/acme/shop/internal/platform/postgres"
)

func TestQueues(t *testing.T) {
	if n := neededModules(false, false, "ops"); len(n) != 1 || !n["ops"] {
		t.Errorf("a command of ops needs %v, want ops alone", n)
	}
	if n := neededModules(true, false, ""); len(n) != 2 || !n["notes"] || !n["mail"] {
		t.Errorf("a worker process needs %v, want notes and mail", n)
	}
	cfg := ConfigForTest(t)
	pool, err := postgres.OpenFor(t.Context(), cfg.Platform.DatabaseURL, postgres.Uses{Requests: true})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Module("notes").Exec(t.Context(), "INSERT INTO river_job (kind, args, max_attempts, queue, state) VALUES ('notes.Write', '{}', 3, 'default', 'available')"); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runCommand(t.Context(), cfg, slog.New(slog.DiscardHandler), []string{"ops", "queues"}, &out); err != nil || !strings.Contains(out.String(), "Module:notes Kind:notes.Write Waiting:1") {
		t.Errorf("the queues ops reads: %s, %v", out.String(), err)
	}
}
`), 0o644))
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./internal/root")
	must(os.Remove(test))
	checkRules(t, p.root)
}
