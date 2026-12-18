//go:build tenancy

package postgres_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/caller"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant/tenanttest"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth/authtest"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres/postgrestest"
)

// column is the tenant column.
const column = tenant.Name + "_id"

func migration(sql string) fstest.MapFS {
	return fstest.MapFS{"00001_init.sql": {Data: []byte("-- +goose Up\n" + sql + "\n")}}
}

// notes is a module whose notes belong to a tenant, and whose registry
// belongs to none.
var notes = migration(`
CREATE TABLE notes (id bigint GENERATED ALWAYS AS IDENTITY, ` + column + ` uuid NOT NULL, body text NOT NULL, PRIMARY KEY (` + column + `, id));
CREATE TABLE registry (id uuid PRIMARY KEY);
CREATE VIEW note_bodies AS SELECT body FROM notes;
-- +goose StatementBegin
CREATE FUNCTION count_notes() RETURNS bigint LANGUAGE sql SECURITY DEFINER AS $$ SELECT count(*) FROM notes $$;
-- +goose StatementEnd`)

var notesGlobal = postgres.Tables{Global: map[string]string{"registry": "lists every tenant"}}

// connect migrates notes into a new database, and returns its logins and
// a pool of the service's login, of at most size connections.
func connect(t *testing.T, size int) (postgres.Logins, *postgres.DB) {
	t.Helper()
	logins := postgrestest.Database(t)
	if _, err := postgres.Migrate(t.Context(), logins, "m", notes, notesGlobal); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(logins.Service)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("pool_max_conns", strconv.Itoa(size))
	u.RawQuery = q.Encode()
	return logins, postgrestest.Open(t, u.String()).Module("m")
}

func bodies(t *testing.T, ctx context.Context, db postgres.Querier) []string {
	t.Helper()
	rows, err := db.Query(ctx, "SELECT body FROM notes ORDER BY body")
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func insert(ctx context.Context, db postgres.Querier, id uuid.UUID, body string) error {
	_, err := db.Exec(ctx, "INSERT INTO notes ("+column+", body) VALUES ($1, $2)", id, body)
	return err
}

// TestTenantsApart: on a pool of one connection, queries for tenants A, B,
// none, then A again each see only their tenant's rows, and write only
// into it.
func TestTenantsApart(t *testing.T) {
	logins, db := connect(t, 1)
	a, b := uuid.NewV7(), uuid.NewV7()
	inA, inB, none := tenanttest.With(t.Context(), a), tenanttest.With(t.Context(), b), t.Context()
	if err := insert(inA, db, a, "a1"); err != nil {
		t.Fatal(err)
	}
	if err := insert(inB, db, b, "b1"); err != nil {
		t.Fatal(err)
	}
	in := []context.Context{inA, inB, none, inA}
	want := [][]string{{"a1"}, {"b1"}, nil, {"a1"}}
	for i, ctx := range in {
		if got := bodies(t, ctx, db); !slices.Equal(got, want[i]) {
			t.Errorf("query %d sees %q, want %q", i, got, want[i])
		}
	}
	// A view and a SECURITY DEFINER function run as their owner, the
	// module's role, which the policy binds too (FORCE): through them, a
	// query still sees only its tenant's rows.
	for i, ctx := range in {
		rows, err := db.Query(ctx, "SELECT body FROM note_bodies ORDER BY body")
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want[i]) {
			t.Errorf("query %d sees %q through a view, want %q", i, got, want[i])
		}
		var n int
		if err := db.QueryRow(ctx, "SELECT count_notes()").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != len(want[i]) {
			t.Errorf("query %d counts %d rows through a SECURITY DEFINER function, want %d", i, n, len(want[i]))
		}
	}
	if err := insert(inA, db, b, "b2"); err == nil {
		t.Error("a query for A wrote a row of B")
	}
	if err := insert(none, db, a, "a2"); err == nil {
		t.Error("a query for no tenant wrote a row")
	}
	var n int
	if err := db.QueryRow(none, "SELECT count(*) FROM registry").Scan(&n); err != nil {
		t.Errorf("a global table, for no tenant: %v", err)
	}
	// Another tenant's ID set by a module's own SQL lasts until the next
	// checkout, which sets the connection again.
	if _, err := db.Exec(inA, "SELECT set_config('app."+tenant.Name+"_id', $1, false)", b.String()); err != nil {
		t.Fatal(err)
	}
	if got := bodies(t, inA, db); !slices.Equal(got, []string{"a1"}) {
		t.Errorf("after a query set tenant B, the next query for A sees %q", got)
	}

	// Migrating again keeps the policy: it does not lock the table again.
	before := policyOID(t, logins.Migrate)
	if _, err := postgres.Migrate(t.Context(), logins, "m", notes, notesGlobal); err != nil {
		t.Fatal(err)
	}
	if after := policyOID(t, logins.Migrate); after != before {
		t.Errorf("a second migration made the policy again")
	}
	if got := bodies(t, inB, db); !slices.Equal(got, []string{"b1"}) {
		t.Errorf("after a second migration, B sees %q", got)
	}
}

// policyOID returns the OID of the policy on notes.
func policyOID(t *testing.T, dbURL string) uint32 {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	var oid uint32
	if err := conn.QueryRow(t.Context(), `SELECT p.oid FROM pg_policy p JOIN pg_class c ON c.oid = p.polrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'm' AND c.relname = 'notes'`).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	return oid
}

// TestOnlyMigrationsSeeEveryTenant: on one connection of the service's
// login, SQL switching to every tenant, leaving the module's role, or
// both, sees no more than its tenant's rows. Nor does the migrate login's,
// but while migrations are applied (TestMigratingAcrossTenants).
func TestOnlyMigrationsSeeEveryTenant(t *testing.T) {
	logins, db := connect(t, 1)
	a, b := uuid.NewV7(), uuid.NewV7()
	inA := tenanttest.With(t.Context(), a)
	if err := insert(inA, db, a, "a1"); err != nil {
		t.Fatal(err)
	}
	if err := insert(tenanttest.With(t.Context(), b), db, b, "b1"); err != nil {
		t.Fatal(err)
	}
	all := "SELECT set_config('app." + tenant.Name + "_all', 'on', false)"
	conn, err := db.Pool().Acquire(db.Bind(inA))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for _, c := range []struct {
		name, sql string
		denied    bool // the query is refused, rather than filtered
	}{
		{"every tenant switched on", all, false},
		{"the module's role left", "RESET ROLE", true},
		{"every tenant switched on outside the role", all, true},
		{"the role taken again", "SET ROLE " + pgx.Identifier{roleOf(t, conn.Conn())}.Sanitize(), false},
	} {
		if _, err := conn.Exec(inA, c.sql); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got, err := conn.Query(inA, "SELECT body FROM m.notes ORDER BY body")
		var seen []string
		if err == nil {
			seen, err = pgx.CollectRows(got, pgx.RowTo[string])
		}
		switch {
		case c.denied && err == nil:
			t.Errorf("%s: the service's login reads the module's table: %q", c.name, seen)
		case !c.denied && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case !c.denied && !slices.Equal(seen, []string{"a1"}):
			t.Errorf("%s: a query for A sees %q", c.name, seen)
		}
	}

	mig, err := pgx.Connect(t.Context(), logins.Migrate)
	if err != nil {
		t.Fatal(err)
	}
	defer mig.Close(t.Context())
	if _, err := mig.Exec(t.Context(), "SET ROLE "+pgx.Identifier{roleOf(t, mig)}.Sanitize()+"; SET search_path TO m"); err != nil {
		t.Fatal(err)
	}
	if got := bodies(t, t.Context(), mig); len(got) != 0 {
		t.Errorf("the migrate login, for no tenant, sees %q", got)
	}
	if _, err := mig.Exec(t.Context(), all); err != nil {
		t.Fatal(err)
	}
	if got := bodies(t, t.Context(), mig); len(got) != 0 {
		t.Errorf("the migrate login, across every tenant, sees %q with no migration to apply", got)
	}
}

// policyOf returns the policy of notes, as PostgreSQL shows it.
func policyOf(t *testing.T, logins postgres.Logins) string {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), logins.Migrate)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	var using string
	if err := conn.QueryRow(t.Context(), "SELECT qual FROM pg_policies WHERE schemaname = 'm' AND tablename = 'notes'").Scan(&using); err != nil {
		t.Fatal(err)
	}
	return using
}

// TestMigratingAcrossTenants: a migration changes every tenant's rows,
// while the service's queries, beside it, see their own tenant's alone,
// also one that turns on every tenant; afterwards, and after a migration
// that fails, the policy is the plain one again.
func TestMigratingAcrossTenants(t *testing.T) {
	logins, db := connect(t, 4)
	plain := policyOf(t, logins)
	if strings.Contains(plain, "_all") {
		t.Fatalf("with no migration to apply, the policy knows every tenant: %s", plain)
	}
	a, b := uuid.NewV7(), uuid.NewV7()
	inA := tenanttest.With(t.Context(), a)
	if err := insert(inA, db, a, "a1"); err != nil {
		t.Fatal(err)
	}
	if err := insert(tenanttest.With(t.Context(), b), db, b, "b1"); err != nil {
		t.Fatal(err)
	}
	with := func(sql string) fstest.MapFS {
		fs := maps.Clone(notes)
		fs["00002_next.sql"] = &fstest.MapFile{Data: []byte("-- +goose Up\n" + sql + "\n")}
		return fs
	}

	_, err := postgres.Migrate(t.Context(), logins, "m", with("UPDATE notes SET body = 'lost'; SELECT 1/0;"), notesGlobal)
	if err == nil || !strings.Contains(err.Error(), "division by zero") {
		t.Fatalf("a migration that fails: %v", err)
	}
	if got := policyOf(t, logins); got != plain {
		t.Errorf("after a migration that failed, the policy is %s, want %s", got, plain)
	}

	done := make(chan error, 1)
	go func() {
		_, err := postgres.Migrate(t.Context(), logins, "m", with("SELECT pg_sleep(1.5); UPDATE notes SET body = body || '!';"), notesGlobal)
		done <- err
	}()
	sawMigrating := false
	for running := true; running; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			running = false
		default:
		}
		tx, err := db.Begin(inA)
		if err != nil {
			t.Fatal(err)
		}
		var using string
		if err := tx.QueryRow(inA, "SELECT qual FROM pg_policies WHERE schemaname = 'm' AND tablename = 'notes'").Scan(&using); err != nil {
			t.Fatal(err)
		}
		sawMigrating = sawMigrating || strings.Contains(using, "_all")
		if _, err := tx.Exec(inA, "SELECT set_config('app."+tenant.Name+"_all', 'on', true)"); err != nil {
			t.Fatal(err)
		}
		if got := bodies(t, inA, tx.(postgres.Querier)); len(got) != 1 || !strings.HasPrefix(got[0], "a1") {
			t.Fatalf("beside a migration, a query for A that turns on every tenant sees %q", got)
		}
		if err := tx.Rollback(inA); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !sawMigrating {
		t.Error("no query ran while the migration did")
	}
	for id, want := range map[uuid.UUID]string{a: "a1!", b: "b1!"} {
		if got := bodies(t, tenanttest.With(t.Context(), id), db); !slices.Equal(got, []string{want}) {
			t.Errorf("after a migration of every tenant's rows, a tenant sees %q, want %q", got, want)
		}
	}
	if got := policyOf(t, logins); got != plain {
		t.Errorf("after the migration, the policy is %s, want %s", got, plain)
	}
}

// TestPolicyChangeGivesWay: a long query of the service holds up the change
// of its table's policy, not the queries that come after the change.
func TestPolicyChangeGivesWay(t *testing.T) {
	logins, db := connect(t, 4)
	a := uuid.NewV7()
	inA := tenanttest.With(t.Context(), a)
	if err := insert(inA, db, a, "a1"); err != nil {
		t.Fatal(err)
	}
	long, err := db.Begin(inA)
	if err != nil {
		t.Fatal(err)
	}
	if got := bodies(t, inA, long.(postgres.Querier)); len(got) != 1 {
		t.Fatalf("sees %q", got)
	}
	next := maps.Clone(notes)
	next["00002_next.sql"] = &fstest.MapFile{Data: []byte("-- +goose Up\nSELECT 1;\n")}
	done := make(chan error, 1)
	go func() {
		_, err := postgres.Migrate(t.Context(), logins, "m", next, notesGlobal)
		done <- err
	}()
	var slowest time.Duration
	for end := time.Now().Add(4 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		start := time.Now()
		if got := bodies(t, inA, db); len(got) != 1 {
			t.Fatalf("sees %q", got)
		}
		slowest = max(slowest, time.Since(start))
	}
	if slowest > 3*time.Second {
		t.Errorf("a query waited %s behind the change of the policy", slowest)
	}
	if err := long.Rollback(inA); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Errorf("once the long query ended: %v", err)
	}
}

// TestPlansKnowATenantsRows: with many tenants, PostgreSQL expects about as
// many rows as a tenant has, whether or not the query names the tenant, and
// reads a page of them in an index's order, with no sort.
func TestPlansKnowATenantsRows(t *testing.T) {
	const tenants, rows = 40, 1000
	logins := postgrestest.Database(t)
	if _, err := postgres.Migrate(t.Context(), logins, "m", migration(`
CREATE TABLE notes (id uuid NOT NULL DEFAULT gen_random_uuid(), `+column+` uuid NOT NULL, at timestamptz NOT NULL, body text NOT NULL, PRIMARY KEY (`+column+`, id));
CREATE INDEX notes_by_time ON notes (`+column+`, at DESC, id);`), postgres.Tables{}); err != nil {
		t.Fatal(err)
	}
	db := postgrestest.Open(t, logins.Service).Module("m")
	var id uuid.UUID
	for range tenants {
		id = uuid.NewV7()
		if _, err := db.Exec(tenanttest.With(t.Context(), id), "INSERT INTO notes ("+column+", at, body) SELECT $1, now() - i * interval '1 minute', repeat('x', 80) FROM generate_series(1, $2) i", id, rows); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(t.Context(), "ANALYZE notes"); err != nil {
		t.Fatal(err)
	}
	ctx := tenanttest.With(t.Context(), id)
	plan := func(sql string) (nodes []string, expected float64) {
		t.Helper()
		var raw []byte
		if err := db.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+sql).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		type node struct {
			Type  string  `json:"Node Type"`
			Index string  `json:"Index Name"`
			Rows  float64 `json:"Plan Rows"`
			Plans []node  `json:"Plans"`
		}
		var out []struct{ Plan node }
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		var walk func(n node)
		walk = func(n node) {
			nodes = append(nodes, strings.TrimSpace(n.Type+" "+n.Index))
			for _, c := range n.Plans {
				walk(c)
			}
		}
		walk(out[0].Plan)
		return nodes, out[0].Plan.Rows
	}
	for _, where := range []string{"", " WHERE " + column + " = '" + id.String() + "'"} {
		if nodes, n := plan("SELECT * FROM notes" + where); n < rows/2 || n > rows*2 {
			t.Errorf("notes%s: PostgreSQL expects %v rows, the tenant has %d (%q)", where, n, rows, nodes)
		}
		nodes, _ := plan("SELECT * FROM notes" + where + " ORDER BY at DESC, id LIMIT 50")
		if slices.ContainsFunc(nodes, func(n string) bool { return strings.Contains(n, "Sort") }) || !slices.Contains(nodes, "Index Scan notes_by_time") {
			t.Errorf("a page of notes%s is not read in the index's order: %q", where, nodes)
		}
	}
}

// roleOf returns module m's role in conn's database.
func roleOf(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	var db string
	if err := conn.QueryRow(t.Context(), "SELECT current_database()").Scan(&db); err != nil {
		t.Fatal(err)
	}
	return postgres.Role(db, "m")
}

func TestTxStaysInItsTenant(t *testing.T) {
	_, db := connect(t, 2)
	a, b := uuid.NewV7(), uuid.NewV7()
	inA, inB := tenanttest.With(t.Context(), a), tenanttest.With(t.Context(), b)
	tx := postgres.NewTx(db)
	err := tx.Do(inA, func(ctx context.Context) error {
		if err := insert(ctx, postgres.On(ctx, db), a, "a1"); err != nil {
			return err
		}
		if err := insert(inB, postgres.On(tenanttest.With(ctx, b), db), b, "b1"); err == nil {
			t.Error("a query for B ran in A's transaction")
		}
		if err := tx.Do(tenanttest.With(ctx, b), func(context.Context) error { return nil }); err == nil {
			t.Error("B's work joined A's transaction")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := bodies(t, inA, db); !slices.Equal(got, []string{"a1"}) {
		t.Errorf("A sees %q", got)
	}
}

// TestEventsCarryTenantAndOrigin: an event is delivered in the tenant it
// was recorded in, started by the caller that recorded it, with no caller.
func TestEventsCarryTenantAndOrigin(t *testing.T) {
	_, db := connect(t, 2)
	a := uuid.NewV7()
	ctx := authtest.WithCaller(tenanttest.With(t.Context(), a), caller.Caller{Subject: "ada"})
	if err := postgres.Enqueue(ctx, db, "Happened", struct{}{}); err != nil {
		t.Fatal(err)
	}
	if err := postgres.Enqueue(t.Context(), db, "Happened", struct{}{}); err != nil {
		t.Fatal(err)
	}
	rctx, cancel := context.WithCancel(t.Context())
	type delivery struct {
		tenant           uuid.UUID
		origin           string
		caller, inTenant bool
	}
	var got []delivery
	err := postgres.Relay(rctx, db, slog.New(slog.DiscardHandler), func(ctx context.Context, _ int64, _ string, _ []byte) error {
		var d delivery
		d.tenant, d.inTenant = tenant.From(ctx)
		d.origin, _ = caller.Origin(ctx)
		_, d.caller = caller.From(ctx)
		got = append(got, d)
		if len(got) == 2 {
			cancel()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []delivery{{tenant: a, inTenant: true, origin: "ada"}, {}}
	if !slices.Equal(got, want) {
		t.Errorf("delivered %+v, want %+v", got, want)
	}
}

// TestMigrateRefuses: every table of a module belongs to a tenant, or is
// declared global with why.
func TestMigrateRefuses(t *testing.T) {
	for _, c := range []struct {
		name          string
		sql           string
		global, cross map[string]string
		want          string
	}{
		{"a table of no tenant", "CREATE TABLE t (n int);", nil, nil, "has no " + column + " column"},
		{"a nullable column", "CREATE TABLE t (" + column + " uuid);", nil, nil, "uuid NOT NULL"},
		{"a text column", "CREATE TABLE t (" + column + " text NOT NULL);", nil, nil, "uuid NOT NULL"},
		{"a global table with the column", "CREATE TABLE t (" + column + " uuid NOT NULL);", map[string]string{"t": "why"}, nil, "declared global"},
		{"a stale global entry", "CREATE TABLE t (" + column + " uuid NOT NULL);", map[string]string{"gone": "why"}, nil, "stale GlobalTables entry gone"},
		{"a global entry without why", "CREATE TABLE t (n int);", map[string]string{"t": " "}, nil, "say why"},
		{"a policy of the module's own", "CREATE TABLE t (" + column + " uuid NOT NULL); CREATE POLICY mine ON t USING (true);", nil, nil, "policies of its own (mine)"},
		{"a table without an index on the column", "CREATE TABLE t (id int PRIMARY KEY, " + column + " uuid NOT NULL);", nil, nil, "no index whose first column is " + column},
		{"a partial index", "CREATE TABLE t (" + column + " uuid NOT NULL); CREATE INDEX ON t (" + column + ") WHERE false;", nil, nil, "no index whose first column"},
		{"a cross-tenant table without the column", "CREATE TABLE t (n int);", nil, map[string]string{"t": "why"}, "declared cross-tenant"},
		{"a cross-tenant table with a nullable column", "CREATE TABLE t (" + column + " uuid);", nil, map[string]string{"t": "why"}, "uuid NOT NULL"},
		{"a cross-tenant entry without why", "CREATE TABLE t (" + column + " uuid NOT NULL);", nil, map[string]string{"t": ""}, "say why it is read across"},
		{"a stale cross-tenant entry", "CREATE TABLE t (n int);", map[string]string{"t": "why"}, map[string]string{"gone": "why"}, "stale CrossTenantTables entry gone"},
		{"a table declared both", "CREATE TABLE t (" + column + " uuid NOT NULL);", map[string]string{"t": "why"}, map[string]string{"t": "why"}, "both global and cross-tenant"},
		{"a materialized view", "CREATE TABLE t (" + column + " uuid NOT NULL); CREATE MATERIALIZED VIEW v AS SELECT * FROM t;", nil, nil, "materialized view v"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := postgres.Migrate(t.Context(), postgrestest.Database(t), "m", migration(c.sql), postgres.Tables{Global: c.global, CrossTenant: c.cross})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Migrate = %v, want an error saying %q", err, c.want)
			}
		})
	}
}

// TestCrossTenantTables: a cross-tenant table's rows each name a tenant,
// and a query in any tenant, or in none, reads every one; a tenant table
// declared cross-tenant later loses its policy.
func TestCrossTenantTables(t *testing.T) {
	logins := postgrestest.Database(t)
	members := `CREATE TABLE members (account text NOT NULL, ` + column + ` uuid NOT NULL, PRIMARY KEY (account, ` + column + `)); CREATE INDEX ON members (` + column + `);`
	// First a tenant table, as a module might have had it.
	if _, err := postgres.Migrate(t.Context(), logins, "m", migration(members), postgres.Tables{}); err != nil {
		t.Fatal(err)
	}
	// Then declared cross-tenant: read across tenants by account.
	cross := postgres.Tables{CrossTenant: map[string]string{"members": "an account's memberships, listed across tenants"}}
	if _, err := postgres.Migrate(t.Context(), logins, "m", migration(members), cross); err != nil {
		t.Fatal(err)
	}
	db := postgrestest.Open(t, logins.Service).Module("m")
	a, b := uuid.NewV7(), uuid.NewV7()
	for _, ws := range []uuid.UUID{a, b} {
		if _, err := db.Exec(tenanttest.With(t.Context(), ws), "INSERT INTO members (account, "+column+") VALUES ('ada', $1)", ws); err != nil {
			t.Fatal(err)
		}
	}
	for name, ctx := range map[string]context.Context{"in a": tenanttest.With(t.Context(), a), "in b": tenanttest.With(t.Context(), b), "in none": t.Context()} {
		var n int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM members WHERE account = 'ada'").Scan(&n); err != nil || n != 2 {
			t.Errorf("%s, ada's memberships: %d, %v; want both", name, n, err)
		}
	}
}
