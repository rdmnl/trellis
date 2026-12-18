package postgres_test

import (
	"net/url"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres/postgrestest"
)

// TestServiceLoginHasNoRights: the service's login reads a module's table
// only acting as the module's role; once it leaves the role, it can do
// nothing.
func TestServiceLoginHasNoRights(t *testing.T) {
	logins := postgrestest.Database(t)
	if _, err := postgres.Migrate(t.Context(), logins, "m", fstest.MapFS{"00001_t.sql": {Data: []byte(
		"-- +goose Up\nCREATE TABLE t (n int);\n")}}, postgres.Tables{Global: map[string]string{"t": "a test table"}}); err != nil {
		t.Fatal(err)
	}
	db := postgrestest.Open(t, logins.Service).Module("m")
	conn, err := db.Pool().Acquire(db.Bind(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(t.Context(), "SELECT count(*) FROM t"); err != nil {
		t.Fatalf("as the module's role: %v", err)
	}
	if _, err := conn.Exec(t.Context(), "RESET ROLE"); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"SELECT count(*) FROM m.t",
		"SELECT count(*) FROM m.outbox",
		"CREATE TABLE public.x (n int)",
		"CREATE SCHEMA x",
		"CREATE ROLE x",
	} {
		if _, err := conn.Exec(t.Context(), stmt); err == nil {
			t.Errorf("after RESET ROLE, the service's login may %s", stmt)
		}
	}
}

// TestLoginsChecked: Migrate and Connect refuse a service login with
// rights of its own, and Migrate a migrate login that is the service's.
func TestLoginsChecked(t *testing.T) {
	logins := postgrestest.Database(t)
	admin := postgrestest.Admin(t, logins)
	u, err := url.Parse(logins.Service)
	if err != nil {
		t.Fatal(err)
	}
	service := pgx.Identifier{u.User.Username()}.Sanitize()
	exec := func(stmt string) {
		t.Helper()
		conn, err := pgx.Connect(t.Context(), admin)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(t.Context())
		if _, err := conn.Exec(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	empty := fstest.MapFS{}
	if _, err := postgres.Migrate(t.Context(), postgres.Logins{Migrate: logins.Migrate, Service: logins.Migrate}, "m", empty, postgres.Tables{}); err == nil ||
		!strings.Contains(err.Error(), "login of its own") {
		t.Errorf("Migrate with one login for both = %v", err)
	}
	if _, err := postgres.Migrate(t.Context(), logins, "m", empty, postgres.Tables{}); err != nil {
		t.Fatal(err)
	}
	// The extensions' schema, as the admin step makes it: every role may
	// use it, through PUBLIC, which is no right of the service login's own.
	exec("CREATE SCHEMA IF NOT EXISTS extensions") // postgrestest made it, if the service declares extensions
	exec("GRANT USAGE ON SCHEMA extensions TO PUBLIC")
	if _, err := postgres.Migrate(t.Context(), logins, "m", empty, postgres.Tables{}); err != nil {
		t.Errorf("Migrate, with PUBLIC's USAGE on extensions: %v", err)
	}
	if err := postgrestest.Open(t, logins.Service).Module("m").Ping(t.Context()); err != nil {
		t.Errorf("Ping, with PUBLIC's USAGE on extensions: %v", err)
	}
	for _, c := range []struct{ grant, revoke, want string }{
		{"ALTER ROLE " + service + " SUPERUSER", "ALTER ROLE " + service + " NOSUPERUSER", "is a superuser"},
		{"ALTER ROLE " + service + " BYPASSRLS", "ALTER ROLE " + service + " NOBYPASSRLS", "has BYPASSRLS"},
		{"ALTER ROLE " + service + " CREATEROLE", "ALTER ROLE " + service + " NOCREATEROLE", "has CREATEROLE"},
		{"GRANT CREATE ON DATABASE " + pgx.Identifier{strings.TrimPrefix(u.Path, "/")}.Sanitize() + " TO " + service,
			"REVOKE CREATE ON DATABASE " + pgx.Identifier{strings.TrimPrefix(u.Path, "/")}.Sanitize() + " FROM " + service, "may create schemas"},
		{"GRANT pg_read_all_data TO " + service, "REVOKE pg_read_all_data FROM " + service, "pg_read_all_data"},
		{"GRANT SELECT ON m.outbox TO " + service, "REVOKE SELECT ON m.outbox FROM " + service, "SELECT on m.outbox"},
		{"GRANT USAGE ON SCHEMA extensions TO " + service, "REVOKE USAGE ON SCHEMA extensions FROM " + service, "USAGE on schema extensions"},
	} {
		exec(c.grant)
		_, migErr := postgres.Migrate(t.Context(), logins, "m", empty, postgres.Tables{})
		pool, err := postgres.Open(t.Context(), logins.Service)
		if err != nil {
			t.Fatal(err)
		}
		connErr := pool.Module("m").Ping(t.Context())
		pool.Close()
		exec(c.revoke)
		for name, err := range map[string]error{"Migrate": migErr, "Connect": connErr} {
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s, after %s = %v, want an error saying %q", name, c.grant, err, c.want)
			}
		}
	}
}
