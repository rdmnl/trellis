package postgres_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres/postgrestest"
)

// TestExtensionsChecked: cmd/migrate's check of the declared extensions
// says what is wrong, and the SQL the admin runs to fix it; once the admin
// step (AdminSQL) has run, it passes.
func TestExtensionsChecked(t *testing.T) {
	logins := postgrestest.Database(t)
	admin, err := pgx.Connect(t.Context(), postgrestest.Admin(t, logins))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close(context.Background()) })
	migrate, err := pgx.Connect(t.Context(), logins.Migrate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { migrate.Close(context.Background()) })
	check := func(exts []postgres.Extension) error {
		t.Helper()
		var err error
		txErr := pgx.BeginFunc(t.Context(), migrate, func(tx pgx.Tx) error {
			err = postgres.CheckExtensions(t.Context(), tx, exts)
			return nil
		})
		if txErr != nil {
			t.Fatal(txErr)
		}
		return err
	}
	exec := func(stmt string) {
		t.Helper()
		if _, err := admin.Exec(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	// From a database without the admin step's work, which postgrestest
	// does when the service declares extensions.
	exec("DROP SCHEMA IF EXISTS extensions CASCADE")
	trgm := []postgres.Extension{{Name: "pg_trgm", Version: "1.0"}}
	if err := check(nil); err != nil {
		t.Errorf("no extensions declared: %v", err)
	}
	for _, c := range []struct {
		setup string
		exts  []postgres.Extension
		want  []string
	}{
		{"", trgm, []string{"schema extensions is missing", "CREATE SCHEMA IF NOT EXISTS extensions", "CREATE EXTENSION pg_trgm SCHEMA extensions"}},
		{"CREATE EXTENSION pg_trgm SCHEMA public", trgm, []string{"in schema public", "ALTER EXTENSION pg_trgm SET SCHEMA extensions"}},
		{"", []postgres.Extension{{Name: "pg_trgm", Version: "99"}}, []string{"older than 99", "no pg_trgm 99 or later"}},
		{"", []postgres.Extension{{Name: "no_such_extension", Version: "1"}}, []string{"is not installed on the server", "not at all"}},
	} {
		if c.setup != "" {
			exec(c.setup)
		}
		err := check(c.exts)
		for _, w := range c.want {
			if err == nil || !strings.Contains(err.Error(), w) {
				t.Errorf("after %q, check(%v) = %v, want it to say %q", c.setup, c.exts, err, w)
			}
		}
	}
	exec("DROP EXTENSION pg_trgm")
	for _, stmt := range postgres.AdminSQL(trgm) {
		exec(stmt)
	}
	if err := check(trgm); err != nil {
		t.Errorf("after the admin step: %v", err)
	}
}

func TestAdminSQL(t *testing.T) {
	if got := postgres.AdminSQL(nil); got != nil {
		t.Errorf("AdminSQL(nil) = %q", got)
	}
	got := strings.Join(postgres.AdminSQL([]postgres.Extension{{Name: "vector", Version: "0.8"}}), "; ")
	want := "CREATE SCHEMA IF NOT EXISTS extensions; REVOKE ALL ON SCHEMA extensions FROM PUBLIC; GRANT USAGE ON SCHEMA extensions TO PUBLIC; CREATE EXTENSION IF NOT EXISTS vector SCHEMA extensions"
	if got != want {
		t.Errorf("AdminSQL = %q, want %q", got, want)
	}
}
