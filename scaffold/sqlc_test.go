package main

import (
	"os"
	"strings"
	"testing"
)

// TestSQLC: what sqlc writes for the types and query kinds a store may use
// builds and passes the rules, with nothing to add by hand; a module's SQL
// may name its own table, or say in a text, what is also another module's
// name.
func TestSQLC(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.enable("postgres"))
	must(p.newModule("orders"))
	must(p.newModule("reports"))
	must(p.addAdapter("reports", "store"))
	schema, queries := p.storeDir("reports", "schema", "00001_init.sql"), p.storeDir("reports", "queries", "reports.sql")
	must(os.WriteFile(schema, []byte(`-- +goose Up
CREATE TYPE status AS ENUM ('placed', 'paid');
CREATE TABLE orders (
	id uuid PRIMARY KEY,
	status status NOT NULL,
	before status,
	device macaddr,
	embedding vector(3) NOT NULL,
	summary vector(3),
	seen int NOT NULL DEFAULT 0 CHECK (orders.seen >= 0)
);
`), 0o644))
	const named = `-- name: See :exec
INSERT INTO orders (id, status, embedding) VALUES ($1, $2, $3) ON CONFLICT (id) DO UPDATE SET seen = orders.seen + 1;

-- name: Orders :many
SELECT * FROM orders WHERE status::text <> 'orders.paid, see the outbox';

-- name: Near :many
SELECT id FROM orders ORDER BY embedding::text LIMIT 5;

-- name: CopyOrders :copyfrom
INSERT INTO orders (id, status, embedding) VALUES ($1, $2, $3);

-- name: Pay :batchexec
UPDATE orders SET status = 'paid' WHERE id = $1;
`
	must(os.WriteFile(queries, []byte(named), 0o644))
	must(p.sync())
	models, err := os.ReadFile(p.storeDir("reports", "sqlcdb", "models.go"))
	must(err)
	for _, want := range []string{"Embedding string", "Summary *string"} {
		if !strings.Contains(strings.Join(strings.Fields(string(models)), " "), want) {
			t.Errorf("models.go lacks %q:\n%s", want, models)
		}
	}
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "mod", "tidy", "-diff")
	checkRules(t, p.root)

	// What really names another module's schema, or the platform's tables,
	// is still refused.
	must(p.newModule("billing"))
	for sql, want := range map[string]string{
		"SELECT id FROM billing.invoices":       "names module billing's schema",
		"SELECT count(*) FROM outbox":           "belong to the platform",
		"SELECT set_config('role', 'x', false)": "never changes or reads the role",
	} {
		must(os.WriteFile(queries, []byte(named+"\n-- name: Bad :one\n"+sql+";\n"), 0o644))
		if err := p.sync(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("sync with %q: %v, want an error with %q", sql, err, want)
		}
	}
}

// TestSQLCRefusesAQuery: a query sqlc refuses is reported where it is, and
// leaves every module's generated code, so the project still builds; once it
// is right, sync writes what changed, and removes what is gone.
func TestSQLCRefusesAQuery(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.enable("postgres"))
	write := func(m, sql string) {
		t.Helper()
		must(os.WriteFile(p.storeDir(m, "queries", m+".sql"), []byte(sql), 0o644))
	}
	for _, m := range []string{"orders", "reports"} {
		must(p.newModule(m))
		must(p.addAdapter(m, "store"))
		must(os.WriteFile(p.storeDir(m, "schema", "00001_init.sql"), []byte("-- +goose Up\nCREATE TABLE lines (id uuid PRIMARY KEY, n int NOT NULL);\n"), 0o644))
	}
	const good = "-- name: Lines :many\nSELECT * FROM lines;\n"
	write("orders", good)
	must(p.sync())
	before := snapshot(t, p.root)

	// A wrong query in one module, its first there; then one in the other.
	for _, m := range []string{"reports", "orders"} {
		write(m, good+"\n-- name: Bad :one\nSELECT nothing FROM lines;\n")
		err := p.sync()
		at := "internal/modules/" + m + "/internal/adapter/store/queries/" + m + ".sql:5"
		if err == nil || !strings.Contains(err.Error(), at) || !strings.Contains(err.Error(), "nothing") || strings.Contains(err.Error(), "../") {
			t.Errorf("sync with a wrong query of %s: %v, want it named at %s", m, err, at)
		}
		after := snapshot(t, p.root)
		for name, was := range before {
			if strings.Contains(name, "sqlcdb") && after[name] != was {
				t.Errorf("a wrong query of %s changed or removed %s", m, name)
			}
		}
		for name := range after {
			if strings.Contains(name, ".generated-") {
				t.Errorf("sync left %s", name)
			}
		}
		goCmd(t, p.root, "build", "./...")
		write(m, good)
	}

	write("orders", strings.Replace(good, "Lines", "AllLines", 1))
	must(os.WriteFile(p.storeDir("orders", "queries", "more.sql"), []byte("-- name: One :one\nSELECT * FROM lines LIMIT 1;\n"), 0o644))
	must(p.sync())
	if b, err := os.ReadFile(p.storeDir("orders", "sqlcdb", "orders.sql.go")); err != nil || !strings.Contains(string(b), "AllLines") || !exists(p.storeDir("orders", "sqlcdb", "more.sql.go")) {
		t.Errorf("sync did not write the new queries: %v\n%s", err, b)
	}
	must(os.Remove(p.storeDir("orders", "queries", "more.sql")))
	must(p.sync())
	if exists(p.storeDir("orders", "sqlcdb", "more.sql.go")) {
		t.Error("sync kept the code of a queries file that is gone")
	}
	p.changes = nil
	must(p.sync())
	if len(p.changes) > 0 {
		t.Errorf("a sync with nothing to change reports %q", p.changes)
	}
	goCmd(t, p.root, "build", "./...")
}
