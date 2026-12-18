package postgres_test

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres/postgrestest"
)

// TestModulesShareOnePool: two modules on one pool of one connection take
// turns on it, each acting as its own role in its own schema; neither
// reaches the other's table, uses the other's transaction, or checks out a
// connection without saying which module it is.
func TestModulesShareOnePool(t *testing.T) {
	logins := postgrestest.Database(t)
	table := fstest.MapFS{"00001_t.sql": {Data: []byte("-- +goose Up\nCREATE TABLE t (n int);\n")}}
	for _, m := range []string{"a", "b"} {
		if _, err := postgres.Migrate(t.Context(), logins, m, table, postgres.Tables{Global: map[string]string{"t": "a test table"}}); err != nil {
			t.Fatal(err)
		}
	}
	u, err := url.Parse(logins.Service)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("pool_max_conns", "1")
	u.RawQuery = q.Encode()
	pool := postgrestest.Open(t, u.String())
	a, b := pool.Module("a"), pool.Module("b")

	ctx := t.Context()
	pids := map[string]int{}
	for _, d := range []*postgres.DB{a, b, a} {
		if _, err := d.Exec(ctx, "INSERT INTO t VALUES (1)"); err != nil {
			t.Fatalf("module %s: %v", d.Module(), err)
		}
		var role, path string
		var pid int
		if err := d.QueryRow(ctx, "SELECT current_user, current_setting('search_path'), pg_backend_pid()").Scan(&role, &path, &pid); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(role, "_"+d.Module()) || path != d.Module()+", "+postgres.ExtensionSchema {
			t.Errorf("module %s's connection acts as %s, search path %q", d.Module(), role, path)
		}
		pids[d.Module()] = pid
	}
	if pids["a"] != pids["b"] {
		t.Errorf("one connection, yet the modules ran on backends %v", pids)
	}
	if n := count(t, a, "t"); n != 2 {
		t.Errorf("module a has %d rows, want its own 2", n)
	}
	if n := count(t, b, "t"); n != 1 {
		t.Errorf("module b has %d rows, want its own 1", n)
	}
	if _, err := b.Exec(ctx, "SELECT count(*) FROM a.t"); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("module b read module a's table: %v", err)
	}
	if _, err := a.Pool().Exec(ctx, "SELECT 1"); err == nil || !strings.Contains(err.Error(), "no module") {
		t.Errorf("a checkout for no module = %v, want it refused", err)
	}
	err = postgres.NewTx(a).Do(ctx, func(ctx context.Context) error {
		if got := postgres.On(ctx, b); got != postgres.Querier(b) {
			t.Error("module b's query would run in module a's transaction")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestSameQueryInTwoModules: two modules each have a table t, with columns
// of different types, and send the same query text, alternating on one
// connection. pgx prepares and caches a statement per query text and
// connection, and PostgreSQL caches its plan: neither may carry one
// module's table, or its result type, into the other's turn.
func TestSameQueryInTwoModules(t *testing.T) {
	logins := postgrestest.Database(t)
	tables := map[string]string{
		"a": "CREATE TABLE t (v int);\nINSERT INTO t VALUES (1), (2);\n",
		"b": "CREATE TABLE t (v text);\nINSERT INTO t VALUES ('x');\n",
	}
	for m, sql := range tables {
		fs := fstest.MapFS{"00001_t.sql": {Data: []byte("-- +goose Up\n" + sql)}}
		if _, err := postgres.Migrate(t.Context(), logins, m, fs, postgres.Tables{Global: map[string]string{"t": "a test table"}}); err != nil {
			t.Fatal(err)
		}
	}
	u, err := url.Parse(logins.Service)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("pool_max_conns", "1")
	u.RawQuery = q.Encode()
	pool := postgrestest.Open(t, u.String())
	a, b := pool.Module("a"), pool.Module("b")

	const query = "SELECT v::text, pg_backend_pid() FROM t ORDER BY v"
	const typed = "SELECT v FROM t ORDER BY v"
	want := map[string]string{"a": "1,2", "b": "x"}
	pids := map[int]bool{}
	// PostgreSQL may switch a prepared statement to a generic plan after
	// its fifth run: run each module's past that.
	for i := range 8 {
		for _, d := range []*postgres.DB{a, b} {
			rows, err := d.Query(t.Context(), query)
			if err != nil {
				t.Fatalf("turn %d, module %s: %v", i, d.Module(), err)
			}
			var got []string
			for rows.Next() {
				var v string
				var pid int
				if err := rows.Scan(&v, &pid); err != nil {
					t.Fatal(err)
				}
				got = append(got, v)
				pids[pid] = true
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("turn %d, module %s: %v", i, d.Module(), err)
			}
			if s := strings.Join(got, ","); s != want[d.Module()] {
				t.Errorf("turn %d, module %s read %q, want its own %q", i, d.Module(), s, want[d.Module()])
			}
			// The same text, with a result type that differs by module, on
			// the handle and in a transaction.
			scan := func(q postgres.Querier) error {
				if d.Module() == "a" {
					var v int
					return q.QueryRow(t.Context(), typed).Scan(&v)
				}
				var v string
				return q.QueryRow(t.Context(), typed).Scan(&v)
			}
			if err := scan(d); err != nil {
				t.Errorf("turn %d, module %s, a result type of its own: %v", i, d.Module(), err)
			}
			err = postgres.NewTx(d).Do(t.Context(), func(ctx context.Context) error { return scan(postgres.On(ctx, d)) })
			if err != nil {
				t.Errorf("turn %d, module %s, in a transaction: %v", i, d.Module(), err)
			}
		}
	}
	if len(pids) != 1 {
		t.Errorf("one connection, yet the modules ran on backends %v", pids)
	}
}

// TestSplit: the pool's size is the whole process's; what runs there
// decides how it is divided.
func TestSplit(t *testing.T) {
	for _, c := range []struct {
		n                    int32
		u                    postgres.Uses
		requests, background int32
	}{
		{11, postgres.Uses{Requests: true}, 11, 0},
		{11, postgres.Uses{Background: true, Listener: true}, 1, 9},
		{11, postgres.Uses{Background: true}, 1, 10},
		{11, postgres.Uses{Requests: true, Background: true, Listener: true}, 5, 5},
		{4, postgres.Uses{Background: true, Listener: true}, 1, 2},
		{4, postgres.Uses{Requests: true, Background: true, Listener: true}, 2, 2},
		{1, postgres.Uses{Requests: true}, 2, 0},
		{4, postgres.Uses{Requests: true, Listener: true}, 4, 0}, // no background work: no listener
	} {
		r, b := postgres.Split(c.n, c.u)
		if r != c.requests || b != c.background {
			t.Errorf("Split(%d, %+v) = %d requests, %d background; want %d, %d", c.n, c.u, r, b, c.requests, c.background)
		}
	}
}

// TestWorkInsideATransactionFindsAConnection: requests and jobs that each
// take a second connection inside their transaction (another module's
// transaction, a limit's count) all finish, many more at once than there
// are connections.
func TestWorkInsideATransactionFindsAConnection(t *testing.T) {
	logins := postgrestest.Database(t)
	for _, m := range []string{"a", "b"} {
		if _, err := postgres.Migrate(t.Context(), logins, m, fstest.MapFS{}, postgres.Tables{}); err != nil {
			t.Fatal(err)
		}
	}
	pool, err := postgres.OpenFor(t.Context(), sized(t, logins.Service, 4), postgres.Uses{Requests: true, Background: true, Listener: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	a, b := pool.Module("a"), pool.Module("b")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const n = 20
	errs := make(chan error, 2*n)
	for _, ctx := range []context.Context{ctx, postgres.Background(ctx)} {
		for range n {
			go func() {
				errs <- postgres.NewTx(a).Do(ctx, func(ctx context.Context) error {
					if _, err := postgres.On(ctx, a).Exec(ctx, "SELECT pg_sleep(0.01)"); err != nil {
						return err
					}
					if _, _, err := postgres.NewLimits(a).Take(ctx, "k", 1000, time.Minute); err != nil {
						return err
					}
					return postgres.NewTx(b).Do(ctx, func(ctx context.Context) error {
						_, err := postgres.On(ctx, b).Exec(ctx, "SELECT 1")
						return err
					})
				})
			}()
		}
	}
	for range 2 * n {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
}

// TestMigrateAtOnce: several instances migrating a new database at once all
// succeed.
func TestMigrateAtOnce(t *testing.T) {
	logins := postgrestest.Database(t)
	errs := make(chan error, 3)
	for range 3 {
		go func() {
			_, err := postgres.Migrate(t.Context(), logins, "m", fstest.MapFS{}, postgres.Tables{})
			errs <- err
		}()
	}
	for range 3 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

// TestMigrateBlocksNoPublish: a migration with nothing to change neither
// waits for a transaction that published nor holds up the next publish.
func TestMigrateBlocksNoPublish(t *testing.T) {
	logins := postgrestest.Database(t)
	migrate := func(ctx context.Context) error {
		_, err := postgres.Migrate(ctx, logins, "m", fstest.MapFS{}, postgres.Tables{})
		return err
	}
	if err := migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	db := postgrestest.Open(t, logins.Service).Module("m")
	err := postgres.NewTx(db).Do(t.Context(), func(ctx context.Context) error {
		if err := postgres.Enqueue(ctx, db, "Happened", 1); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return migrate(ctx)
	})
	if err != nil {
		t.Errorf("migrating beside an open transaction that published: %v", err)
	}
}

// TestBackgroundHasItsPart: background work checks out from its part of
// the pool, so requests keep theirs.
func TestBackgroundHasItsPart(t *testing.T) {
	logins := postgrestest.Database(t)
	if _, err := postgres.Migrate(t.Context(), logins, "m", fstest.MapFS{}, postgres.Tables{}); err != nil {
		t.Fatal(err)
	}
	pool, err := postgres.OpenFor(t.Context(), sized(t, logins.Service, 7), postgres.Uses{Requests: true, Background: true, Listener: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := pool.Module("m")
	if _, err := db.Exec(postgres.Background(t.Context()), "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	requests, background := postgres.Stats(pool)
	if requests.MaxConns() != 3 || background.MaxConns() != 3 || background.AcquireCount() != 1 || requests.AcquireCount() != 0 {
		t.Errorf("after a background query: requests %d of %d acquired, background %d of %d; want 0 of 3, 1 of 3",
			requests.AcquireCount(), requests.MaxConns(), background.AcquireCount(), background.MaxConns())
	}
	if n := db.RequestConns(); n != 3 {
		t.Errorf("RequestConns = %d, want the requests' part, 3", n)
	}
	if _, err := db.Exec(t.Context(), "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	if requests, _ = postgres.Stats(pool); requests.AcquireCount() != 1 {
		t.Errorf("a request's query acquired %d from the requests' part, want 1", requests.AcquireCount())
	}
	api, err := postgres.OpenFor(t.Context(), sized(t, logins.Service, 7), postgres.Uses{Requests: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(api.Close)
	if requests, background := postgres.Stats(api); requests.MaxConns() != 7 || background != nil {
		t.Errorf("a process serving requests alone: %d for requests, background %v; want all 7, none", requests.MaxConns(), background)
	}
	if n := api.Module("m").RequestConns(); n != 7 {
		t.Errorf("RequestConns = %d in a process serving requests alone, want all 7", n)
	}
}

// sized is url with a pool of n connections.
func sized(t *testing.T, raw string, n int) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("pool_max_conns", strconv.Itoa(n))
	u.RawQuery = q.Encode()
	return u.String()
}
