package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestStopsUnderLoad: the service, with requests, events, inboxes, jobs and
// a periodic job all under way, is told to stop at some moment, again and
// again, as one process and as an api and a worker. Each time it ends soon,
// in good order and with no error logged; and once it has had time to catch
// up, every event of every request it answered has been handled, once.
func TestStopsUnderLoad(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, src string) {
		t.Helper()
		must(os.WriteFile(name, []byte(strings.ReplaceAll(src, "IMP", p.modPath)), 0o644))
	}
	edit := func(name string, pairs ...string) {
		t.Helper()
		b, err := os.ReadFile(name)
		must(err)
		s := string(b)
		for i := 0; i < len(pairs); i += 2 {
			if strings.Count(s, pairs[i]) != 1 {
				t.Fatalf("%s has not one %q:\n%s", name, pairs[i], s)
			}
			s = strings.Replace(s, pairs[i], pairs[i+1], 1)
		}
		write(name, s)
	}
	must(p.enable("postgres"))
	must(p.newModule("orders"))
	must(p.addAdapter("orders", "httpapi"))
	must(p.addEvent("orders", "LinePacked"))
	must(p.addJob("orders", "Pack", "", false))
	must(p.addJob("orders", "Sweep", "1s", false))
	must(p.newModule("ledger"))
	must(p.addAdapter("ledger", "store"))
	must(p.addSubscription("ledger", "orders", "LinePacked"))

	edit(p.moduleFile("orders", "events.go"), "	// Add the event's fields.\n", "	Line string\n")
	edit(p.moduleFile("orders", "orders.go"), "type Service interface {\n", "type Service interface {\n	// Place publishes an event for each of n lines, and packs the order.\n	Place(ctx context.Context, id string, n int) error\n",
		"package orders\n", "package orders\n\nimport \"context\"\n")
	write(p.moduleFile("orders", "internal", "app", "place.go"), `package app

import (
	"context"
	"fmt"

	"IMP/internal/modules/orders"
)

// Place publishes an event for each of n lines, and queues the order's job.
func (s *Service) Place(ctx context.Context, id string, n int) error {
	return s.ports.Tx.Do(ctx, func(ctx context.Context) error {
		for i := range n {
			if err := s.ports.Events.PublishLinePacked(ctx, orders.LinePacked{Line: fmt.Sprintf("%s/%d", id, i)}); err != nil {
				return err
			}
		}
		return s.ports.Jobs.EnqueuePack(ctx, Pack{})
	})
}
`)
	jobs := p.moduleFile("orders", "internal", "app", "jobs.go")
	edit(jobs, "func (s *Service) RunPack(ctx context.Context, j Pack) error {\n	return nil\n", `func (s *Service) RunPack(ctx context.Context, j Pack) error {
	select {
	case <-time.After(30 * time.Millisecond):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
`)
	edit(p.moduleFile("orders", "internal", "adapter", "httpapi", "httpapi.go"), `	// mux.HandleFunc("GET /orders/{id}", h.get)`, `	mux.HandleFunc("POST /orders/{id}", h.place)`)
	write(p.moduleFile("orders", "internal", "adapter", "httpapi", "place.go"), `package httpapi

import (
	"net/http"

	"IMP/internal/platform/httpjson"
)

func (h *Handler) place(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.Place(r.Context(), r.PathValue("id"), 3); err != nil {
		httpjson.Fail(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
`)
	write(p.storeDir("ledger", "schema", "00001_init.sql"), "-- +goose Up\nCREATE TABLE lines (line text PRIMARY KEY, times int NOT NULL DEFAULT 1);\n")
	write(p.storeDir("ledger", "queries", "ledger.sql"), "-- name: AddLine :exec\nINSERT INTO lines (line) VALUES ($1) ON CONFLICT (line) DO UPDATE SET times = lines.times + 1;\n")
	edit(p.moduleFile("ledger", "internal", "app", "ports.go"), "	// Add the methods the Service needs (Save, Get, ...).\n", "	AddLine(ctx context.Context, line string) error\n", "package app\n", "package app\n\nimport \"context\"\n")
	write(p.storeDir("ledger", "lines.go"), `package store

import "context"

// AddLine records a line.
func (s *Store) AddLine(ctx context.Context, line string) error {
	return queries(ctx, s.db).AddLine(ctx, line)
}
`)
	handlers := p.moduleFile("ledger", "internal", "app", "handlers.go")
	b, err := os.ReadFile(handlers)
	must(err)
	write(handlers, strings.NewReplacer("	return nil\n", `	id, _ := delivery.ID(ctx)
	return s.ports.Once.Do(ctx, "lines", id, func(ctx context.Context) error { return s.ports.Store.AddLine(ctx, e.Line) })
`, "import \"context\"", "import (\n\t\"context\"\n\n\t\"IMP/internal/kernel/delivery\"\n)").Replace(string(b)))
	b, err = os.ReadFile(handlers)
	must(err)
	if i := strings.Index(string(b), "type OrdersLinePacked struct {\n"); i < 0 {
		t.Fatalf("handlers.go has no OrdersLinePacked:\n%s", b)
	} else {
		i += len("type OrdersLinePacked struct {\n")
		write(handlers, string(b[:i])+"	Line string\n"+string(b[i:]))
	}
	edit(p.moduleFile("ledger", "internal", "adapter", "ordersevents", "linepacked.go"), "return app.OrdersLinePacked{}", "return app.OrdersLinePacked{Line: e.Line}")
	must(p.formatFile(jobs))
	must(p.ensureImport(jobs, "time"))
	must(p.sync())
	goCmd(t, p.root, "vet", "./...")
	bin := t.TempDir()
	goCmd(t, p.root, "build", "-race", "-o", bin, "./cmd/...")
	must(os.MkdirAll(p.file("internal", "stopping"), 0o755))
	write(p.file("internal", "stopping", "stopping_test.go"), stoppingTest)
	run := exec.Command("go", "test", "-count=1", "-v", "./internal/stopping")
	run.Dir, run.Env = p.root, append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "SHOP_BIN="+bin)
	out, err := run.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Logf("%s", out)
}

// stoppingTest is the half of TestStopsUnderLoad that runs the service,
// written into its project, with the project's own postgrestest.
const stoppingTest = `package stopping

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"IMP/internal/platform/postgres/postgrestest"
)

func TestStops(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	bin := os.Getenv("SHOP_BIN")
	logins := postgrestest.Database(t)
	env := []string{"PATH=" + os.Getenv("PATH"), "DATABASE_URL=" + logins.Service, "JOB_POLL_INTERVAL=100ms"}
	migrate := exec.Command(filepath.Join(bin, "migrate"))
	migrate.Env = append(env, "MIGRATE_DATABASE_URL="+logins.Migrate)
	if out, err := migrate.CombinedOutput(); err != nil {
		t.Fatalf("cmd/migrate: %v\n%s", err, out)
	}

	type process struct {
		what, addr string
		cmd        *exec.Cmd
		log        *bytes.Buffer
		done       chan error
	}
	start := func(what string) *process {
		t.Helper()
		l, err := net.Listen("tcp", "127.0.0.1:0")
		must(err)
		pr := &process{what: what, addr: l.Addr().String(), log: &bytes.Buffer{}, done: make(chan error, 1)}
		must(l.Close())
		pr.cmd = exec.Command(filepath.Join(bin, "shop"))
		pr.cmd.Env = append(append([]string{}, env...), "HTTP_ADDR="+pr.addr, "PROCESS="+what)
		pr.cmd.Stdout, pr.cmd.Stderr = pr.log, pr.log
		must(pr.cmd.Start())
		go func() { pr.done <- pr.cmd.Wait() }()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if resp, err := http.Get("http://" + pr.addr + "/readyz"); err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return pr
				}
			}
			if time.Now().After(deadline) {
				_ = pr.cmd.Process.Kill() //nolint:errcheck // the test fails anyway
				<-pr.done
				t.Fatalf("PROCESS=%s did not start:\n%s", what, pr.log)
			}
		}
	}
	stop := func(pr *process) {
		t.Helper()
		must(pr.cmd.Process.Signal(syscall.SIGTERM))
		began := time.Now()
		select {
		case err := <-pr.done:
			if err != nil || strings.Contains(pr.log.String(), "\"level\":\"ERROR\"") || strings.Contains(pr.log.String(), "DATA RACE") {
				t.Errorf("PROCESS=%s did not stop in good order: %v\n%s", pr.what, err, pr.log)
			}
		case <-time.After(8 * time.Second):
			_ = pr.cmd.Process.Signal(syscall.SIGQUIT) //nolint:errcheck // for its goroutines, in the log
			<-pr.done
			t.Fatalf("PROCESS=%s still ran %s after it was told to stop:\n%s", pr.what, time.Since(began).Round(time.Second), pr.log)
		}
	}

	var placed sync.Map // the orders answered, whose events must be handled
	var orders atomic.Int64
	// load sends requests to addr until ctx is done.
	load := func(ctx context.Context, addr string) *sync.WaitGroup {
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				for ctx.Err() == nil {
					id := fmt.Sprint(orders.Add(1))
					resp, err := http.Post("http://"+addr+"/orders/"+id, "", nil)
					if err != nil {
						return // the service stopped
					}
					resp.Body.Close()
					if resp.StatusCode == http.StatusNoContent {
						placed.Store(id, true)
					}
					time.Sleep(20 * time.Millisecond)
				}
			})
		}
		return &wg
	}
	for round := range 10 {
		var all []*process
		if round%2 == 0 {
			all = []*process{start("all")}
		} else {
			all = []*process{start("api"), start("worker")}
		}
		ctx, cancel := context.WithCancel(t.Context())
		wg := load(ctx, all[0].addr)
		for i := len(all) - 1; i >= 0; i-- { // the worker first, with the api still recording events
			time.Sleep(time.Duration(50+rand.IntN(700)) * time.Millisecond)
			stop(all[i])
		}
		cancel()
		wg.Wait()
	}

	last := start("all")
	admin, err := pgx.Connect(t.Context(), postgrestest.Admin(t, logins))
	must(err)
	defer admin.Close(context.WithoutCancel(t.Context()))
	var left int
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		must(admin.QueryRow(t.Context(), "SELECT (SELECT count(*) FROM orders.outbox)"+
			" + (SELECT count(*) FROM ledger.river_job WHERE state IN ('available', 'scheduled', 'running', 'retryable'))").Scan(&left))
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d events not handled yet 90s after the last start", left)
		}
	}
	stop(last)
	rows, err := admin.Query(t.Context(), "SELECT line, times FROM ledger.lines")
	must(err)
	handled := map[string]int{}
	var line string
	var times int
	_, err = pgx.ForEachRow(rows, []any{&line, &times}, func() error { handled[line] = times; return nil })
	must(err)
	n, lost, twice := 0, 0, 0
	placed.Range(func(id, _ any) bool {
		for i := range 3 {
			n++
			switch handled[fmt.Sprintf("%s/%d", id, i)] {
			case 0:
				lost++
			case 1:
			default:
				twice++
			}
		}
		return true
	})
	if n == 0 || lost > 0 || twice > 0 {
		t.Errorf("of %d events of the requests answered, %d were lost and %d handled more than once", n, lost, twice)
	}
	t.Logf("%d events over 10 stops", n)
}
`
