package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestPerf measures what a service's background machinery costs the
// database as its modules grow: a service of N modules, each with a store,
// a job, an event and a subscription to the previous module's event, runs
// idle, then works a burst of jobs. It reports, per N: the queries a second
// and the database time while idle, the connections held, the service's
// CPU, an event's latency, and, during the burst, jobs a second and how
// long a request waiting for a connection takes.
//
// It runs only with TRELLIS_PERF=1 (make perf): minutes per N. PERF_MODULES
// lists the sizes (default 1,5,10,25), PERF_POOL the pool's size (pgxpool's
// default when unset), PERF_IDLE how long it watches the idle service
// (default 60s).
func TestPerf(t *testing.T) {
	if os.Getenv("TRELLIS_PERF") != "1" {
		t.Skip("set TRELLIS_PERF=1 to measure (make perf)")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not on PATH")
	}
	server := perfServer(t)
	bin := t.TempDir()
	install := exec.Command("go", "install", ".")
	install.Env = append(os.Environ(), "GOBIN="+bin, "GOWORK=off")
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("go install: %v\n%s", err, out)
	}
	sizes := []int{1, 5, 10, 25}
	if s := os.Getenv("PERF_MODULES"); s != "" {
		sizes = nil
		for f := range strings.SplitSeq(s, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(f))
			if err != nil || n < 1 {
				t.Fatalf("PERF_MODULES=%q: sizes, comma-separated", s)
			}
			sizes = append(sizes, n)
		}
	}
	var report []string
	for _, n := range sizes {
		dir := perfProject(t, filepath.Join(bin, "scaffold"), n)
		test := exec.Command("go", "test", "-count=1", "-v", "-timeout", "30m", "-run", "TestPerf", "./internal/perf/")
		test.Dir = dir
		test.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "TEST_DATABASE_URL="+server, "PERF_N="+strconv.Itoa(n))
		out, err := test.CombinedOutput()
		if err != nil {
			t.Fatalf("the measuring test of %d modules: %v\n%s", n, err, out)
		}
		for line := range strings.SplitSeq(string(out), "\n") {
			if _, rest, ok := strings.Cut(line, "PERF| "); ok {
				report = append(report, rest)
			}
		}
	}
	t.Logf("\n%s", strings.Join(report, "\n"))
}

// perfServer starts a PostgreSQL server of the test image's recording
// statements (pg_stat_statements), for TestPerf alone, and returns its
// superuser's URL. It is removed when the test ends.
func perfServer(t *testing.T) string {
	t.Helper()
	name := fmt.Sprintf("trellis-perf-%d", time.Now().UnixNano())
	run := exec.Command("docker", "run", "-d", "--rm", "--name", name, "-p", "127.0.0.1::5432",
		"-e", "POSTGRES_PASSWORD=perf", defaultImage,
		"-c", "shared_preload_libraries=pg_stat_statements", "-c", "pg_stat_statements.track=all",
		"-c", "max_connections=400")
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		if out, err := exec.Command("docker", "rm", "-f", name).CombinedOutput(); err != nil {
			t.Logf("remove the perf server %s: %v\n%s", name, err, out)
		}
	})
	out, err := exec.Command("docker", "port", name, "5432/tcp").Output()
	if err != nil {
		t.Fatalf("docker port: %v", err)
	}
	addr := strings.TrimSpace(strings.Split(string(out), "\n")[0])
	deadline := time.Now().Add(time.Minute)
	for {
		ready := exec.Command("docker", "exec", name, "pg_isready", "-U", "postgres", "-h", "127.0.0.1")
		if ready.Run() == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the perf server did not start within a minute")
		}
		time.Sleep(200 * time.Millisecond)
	}
	return "postgres://postgres:perf@" + addr + "/postgres?sslmode=disable"
}

// perfProject generates a service of n modules, m1 … mn: each with a store,
// a job Work (hourly, and queued in bursts by the test) that holds a
// transaction for 20ms, an event Done, and, from m2 on, a subscription to
// the previous module's Done. It returns the project's directory.
func perfProject(t *testing.T, scaffold string, n int) string {
	t.Helper()
	dir := t.TempDir()
	env := append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	runIn := func(args ...string) {
		t.Helper()
		cmd := exec.Command(scaffold, args...)
		cmd.Dir, cmd.Env = dir, env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("scaffold %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n\ngo 1.27.5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runIn("init", "github.com/acme/shop", "shop")
	runIn("enable", "postgres")
	for i := 1; i <= n; i++ {
		m := fmt.Sprintf("m%d", i)
		runIn("module", m)
		runIn("adapter", m, "store")
		runIn("job", m, "Work", "1h")
		runIn("event", m, "Done")
		if i > 1 {
			runIn("subscribe", m, fmt.Sprintf("m%d", i-1), "Done")
		}
		jobs := filepath.Join(dir, "internal", "modules", m, "internal", "app", "jobs.go")
		b, err := os.ReadFile(jobs)
		if err != nil {
			t.Fatal(err)
		}
		src := strings.Replace(string(b), "func (s *Service) RunWork(ctx context.Context, j Work) error {\n\treturn nil\n}",
			"func (s *Service) RunWork(ctx context.Context, j Work) error {\n"+
				"\treturn s.ports.Tx.Do(ctx, func(context.Context) error { time.Sleep(20 * time.Millisecond); return nil })\n}", 1)
		if src == string(b) {
			t.Fatalf("%s has no RunWork stub to replace:\n%s", jobs, b)
		}
		if err := os.WriteFile(jobs, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// m1's Emit publishes Done in a transaction, as a use case does: the
	// event is recorded in this process.
	runIn("job", "m1", "Emit")
	jobs := filepath.Join(dir, "internal", "modules", "m1", "internal", "app", "jobs.go")
	b, err := os.ReadFile(jobs)
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Replace(string(b), "func (s *Service) RunEmit(ctx context.Context, j Emit) error {\n\treturn nil\n}",
		"func (s *Service) RunEmit(ctx context.Context, j Emit) error {\n"+
			"\treturn s.ports.Tx.Do(ctx, func(ctx context.Context) error { return s.ports.Events.PublishDone(ctx, m1.Done{}) })\n}", 1)
	src = strings.Replace(src, "import (\n\t\"context\"\n\t\"time\"\n)", "import (\n\t\"context\"\n\t\"time\"\n\n\t\"github.com/acme/shop/internal/modules/m1\"\n)", 1)
	if !strings.Contains(src, "PublishDone") || !strings.Contains(src, "modules/m1\"") {
		t.Fatalf("%s: RunEmit or its imports not as expected:\n%s", jobs, b)
	}
	if err := os.WriteFile(jobs, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	runIn("sync")
	if err := os.MkdirAll(filepath.Join(dir, "internal", "perf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "internal", "perf", "perf_test.go"), []byte(perfProjectTest), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// perfProjectTest measures the generated service from inside it, where
// postgrestest gives it a database and its logins. Each result is a line
// starting "PERF| ", which TestPerf collects.
const perfProjectTest = `package perf

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/shop/internal/platform/postgres/postgrestest"
)

func TestPerf(t *testing.T) {
	n, err := strconv.Atoi(os.Getenv("PERF_N"))
	if err != nil {
		t.Fatal("PERF_N: the number of modules")
	}
	idle := 60 * time.Second
	if s := os.Getenv("PERF_IDLE"); s != "" {
		if idle, err = time.ParseDuration(s); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	build := exec.Command("go", "build", "-o", bin, "./cmd/...")
	build.Dir = filepath.Join("..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	logins := postgrestest.Database(t)
	admin := postgrestest.Admin(t, logins)
	migrate := exec.Command(filepath.Join(bin, "migrate"))
	migrate.Env = append(os.Environ(), "MIGRATE_DATABASE_URL="+logins.Migrate, "DATABASE_URL="+logins.Service)
	if out, err := migrate.CombinedOutput(); err != nil {
		t.Fatalf("cmd/migrate: %v\n%s", err, out)
	}
	ctx := t.Context()
	db, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	exec1 := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	scalar := func(sql string, args ...any) float64 {
		t.Helper()
		var v float64
		if err := db.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return v
	}
	exec1("CREATE EXTENSION IF NOT EXISTS pg_stat_statements")

	url := logins.Service
	if pool := os.Getenv("PERF_POOL"); pool != "" {
		sep := "?"
		if strings.Contains(url, "?") {
			sep = "&"
		}
		url += sep + "pool_max_conns=" + pool
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	service := exec.Command(filepath.Join(bin, "shop"))
	process := os.Getenv("PERF_PROCESS")
	if process == "" {
		process = "all"
	}
	service.Env = append(os.Environ(), "DATABASE_URL="+url, "HTTP_ADDR="+addr, "OTEL_SDK_DISABLED=true", "PROCESS="+process)
	var out strings.Builder
	service.Stdout, service.Stderr = &out, &out
	if err := service.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = service.Process.Signal(os.Interrupt)
		done := make(chan struct{})
		go func() { _ = service.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = service.Process.Kill()
		}
	})
	readyz := func() (time.Duration, bool) {
		start := time.Now()
		resp, err := http.Get("http://" + addr + "/readyz")
		if err != nil {
			return 0, false
		}
		resp.Body.Close()
		return time.Since(start), resp.StatusCode == http.StatusOK
	}
	deadline := time.Now().Add(time.Minute)
	for {
		if _, ok := readyz(); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the service is not ready after a minute:\n%s", out.String())
		}
		time.Sleep(100 * time.Millisecond)
	}

	const ours = "dbid = (SELECT oid FROM pg_database WHERE datname = current_database()) AND userid <> (SELECT oid FROM pg_roles WHERE rolname = current_user)"
	conns := func() float64 {
		return scalar("SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid() AND usename <> current_user")
	}
	pool := os.Getenv("PERF_POOL")
	if pool == "" {
		pool = "default"
	}
	report := func(format string, args ...any) {
		fmt.Printf("PERF| process=%s modules=%d pool=%s "+format+"\n", append([]any{process, n, pool}, args...)...)
	}

	// Idle: the service started, nothing to do.
	time.Sleep(15 * time.Second)
	exec1("SELECT pg_stat_statements_reset()")
	cpu0 := cpuTime(t, service.Process.Pid)
	start := time.Now()
	time.Sleep(idle)
	secs := time.Since(start).Seconds()
	cpu := (cpuTime(t, service.Process.Pid) - cpu0).Seconds()
	calls := scalar("SELECT coalesce(sum(calls), 0) FROM pg_stat_statements WHERE " + ours)
	dbTime := scalar("SELECT coalesce(sum(total_exec_time), 0) FROM pg_stat_statements WHERE " + ours)
	report("idle: %.1f queries/s, database time %.1f ms/s, connections %v, service CPU %.2f%%",
		calls/secs, dbTime/secs, conns(), 100*cpu/secs)
	rows, err := db.Query(ctx, "SELECT sum(calls)::bigint, left(regexp_replace(query, '\\s+', ' ', 'g'), 110) q FROM pg_stat_statements WHERE "+ours+" GROUP BY q ORDER BY 1 DESC LIMIT 10")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var c int64
		var q string
		if err := rows.Scan(&c, &q); err != nil {
			t.Fatal(err)
		}
		report("  idle top: %.1f/s %s", float64(c)/secs, q)
	}
	rows.Close()
	var idleReady []time.Duration
	for range 20 {
		d, _ := readyz()
		idleReady = append(idleReady, d)
		time.Sleep(50 * time.Millisecond)
	}

	// An event's latency: m1 records Done; m2's handler has run once its
	// inbox job is completed (the last module's has no subscriber: n = 1
	// measures nothing).
	if n > 1 {
		// Each event comes after a pause of 0.5s to 6s, so a relay that
		// waits longer while it finds nothing is caught at every point of
		// its wait.
		pause := func(i int) { time.Sleep(time.Duration(500+(i*733)%5500) * time.Millisecond) }
		var lat []time.Duration
		for i := range 15 {
			pause(i)
			before := scalar("SELECT count(*) FROM m2.river_job WHERE state = 'completed' AND kind <> 'm2.Work'")
			t0 := time.Now()
			// As Enqueue records it in another process: the event, and the
			// notification it sends on commit (none before the listener).
			exec1("INSERT INTO m1.outbox (event, payload) VALUES ('Done', '{}'); SELECT pg_notify('outbox', 'm1')")
			for scalar("SELECT count(*) FROM m2.river_job WHERE state = 'completed' AND kind <> 'm2.Work'") <= before {
				if time.Since(t0) > 30*time.Second {
					t.Fatal("an event was not handled within 30s")
				}
				time.Sleep(10 * time.Millisecond)
			}
			lat = append(lat, time.Since(t0))
		}
		report("event m1 -> m2, recorded by another process: p50 %s, p95 %s", pct(lat, 50), pct(lat, 95))

		// Recorded in this process: m1's Emit job publishes it; from the
		// job's start to the end of m2's handling, by the database's clock.
		lat = nil
		for i := range 15 {
			pause(i)
			before := scalar("SELECT count(*) FROM m2.river_job WHERE state = 'completed' AND kind <> 'm2.Work'")
			var id int64
			if err := db.QueryRow(ctx, "INSERT INTO m1.river_job (args, kind, max_attempts) VALUES ('{}', 'm1.Emit', 25) RETURNING id").Scan(&id); err != nil {
				t.Fatal(err)
			}
			t0 := time.Now()
			for scalar("SELECT count(*) FROM m2.river_job WHERE state = 'completed' AND kind <> 'm2.Work'") <= before {
				if time.Since(t0) > 30*time.Second {
					t.Fatal("an event was not handled within 30s")
				}
				time.Sleep(10 * time.Millisecond)
			}
			ms := scalar("SELECT extract(epoch FROM (SELECT max(finalized_at) FROM m2.river_job WHERE state = 'completed' AND kind <> 'm2.Work') - attempted_at) * 1000 FROM m1.river_job WHERE id = $1", id)
			lat = append(lat, time.Duration(ms*float64(time.Millisecond)))
			if ms > 200 {
				// Where a slow one spent its time, by the database's clock:
				// m1's job and the relay, until m2's inbox job is queued;
				// River, until it starts it; the handler.
				var relay, pickup, handler float64
				err := db.QueryRow(ctx, "SELECT extract(epoch FROM i.created_at - e.attempted_at) * 1000, "+
					"extract(epoch FROM i.attempted_at - i.created_at) * 1000, "+
					"extract(epoch FROM i.finalized_at - i.attempted_at) * 1000 "+
					"FROM m1.river_job e, (SELECT * FROM m2.river_job WHERE state = 'completed' AND kind <> 'm2.Work' ORDER BY finalized_at DESC LIMIT 1) i "+
					"WHERE e.id = $1", id).Scan(&relay, &pickup, &handler)
				if err != nil {
					t.Fatal(err)
				}
				report("  slow event in this process: %.0fms = job and relay %.0fms, River picking up the inbox job %.0fms, handler %.0fms", ms, relay, pickup, handler)
			}
		}
		report("event m1 -> m2, recorded in this process: p50 %s, p95 %s", pct(lat, 50), pct(lat, 95))
	}

	// A burst: 100 jobs in each module, each holding a transaction 20ms,
	// while a request needing a connection (GET /readyz) is timed.
	const perModule = 100
	t0 := time.Now()
	for i := 1; i <= n; i++ {
		exec1(fmt.Sprintf("INSERT INTO m%d.river_job (args, kind, max_attempts) SELECT '{}', 'm%d.Work', 25 FROM generate_series(1, %d)", i, i, perModule))
	}
	var (
		mu       sync.Mutex
		busy     []time.Duration
		maxConns float64
		stop     = make(chan struct{})
		wg       sync.WaitGroup
	)
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			d, _ := readyz()
			mu.Lock()
			busy = append(busy, d)
			mu.Unlock()
			time.Sleep(20 * time.Millisecond)
		}
	})
	left := func() float64 {
		var total float64
		for i := 1; i <= n; i++ {
			total += scalar(fmt.Sprintf("SELECT count(*) FROM m%d.river_job WHERE kind = 'm%d.Work' AND state <> 'completed'", i, i))
		}
		return total
	}
	for left() > 0 {
		if c := conns(); c > maxConns {
			maxConns = c
		}
		if time.Since(t0) > 10*time.Minute {
			t.Fatal("the burst was not worked within 10 minutes")
		}
		time.Sleep(200 * time.Millisecond)
	}
	took := time.Since(t0)
	close(stop)
	wg.Wait()
	report("burst of %d jobs (20ms each): %.0f jobs/s, max connections %v; GET /readyz idle p50 %s, during the burst p50 %s p95 %s max %s",
		n*perModule, float64(n*perModule)/took.Seconds(), maxConns, pct(idleReady, 50), pct(busy, 50), pct(busy, 95), pct(busy, 100))
}

// pct is the p-th percentile of ds.
func pct(ds []time.Duration, p int) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	i := (len(s)*p + 99) / 100
	i = max(1, min(i, len(s)))
	return s[i-1].Round(100 * time.Microsecond)
}

// cpuTime is the CPU time process pid has used, as ps reports it.
func cpuTime(t *testing.T, pid int) time.Duration {
	t.Helper()
	out, err := exec.Command("ps", "-o", "time=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		t.Fatalf("ps: %v", err)
	}
	f := strings.TrimSpace(string(out))
	var d time.Duration
	parts := strings.Split(f, ":")
	for i, p := range parts {
		v, err := strconv.ParseFloat(strings.ReplaceAll(p, "-", ""), 64)
		if err != nil {
			t.Fatalf("ps time %q: %v", f, err)
		}
		unit := time.Second
		switch len(parts) - 1 - i {
		case 1:
			unit = time.Minute
		case 2:
			unit = time.Hour
		}
		d += time.Duration(v * float64(unit))
	}
	return d
}
`
