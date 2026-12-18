package postgres

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// An Extension is a PostgreSQL extension the service needs (scaffold
// postgres-extension), at Version or later. The admin step that makes the
// database and its logins creates it, in ExtensionSchema: neither login may
// (most extensions, pgvector among them, need a superuser).
type Extension struct {
	Name    string
	Version string
}

// AdminSQL is what the admin runs, once per database, for the extensions:
// their schema, which every role may use and none may create in, and each
// extension in it.
func AdminSQL(extensions []Extension) []string {
	if len(extensions) == 0 {
		return nil
	}
	s := ident(ExtensionSchema)
	stmts := []string{"CREATE SCHEMA IF NOT EXISTS " + s, "REVOKE ALL ON SCHEMA " + s + " FROM PUBLIC", "GRANT USAGE ON SCHEMA " + s + " TO PUBLIC"}
	for _, e := range extensions {
		stmts = append(stmts, "CREATE EXTENSION IF NOT EXISTS "+ident(e.Name)+" SCHEMA "+s)
	}
	return stmts
}

// checkExtensions checks, on the migrate login's tx, that every extension
// the service needs is in ExtensionSchema at its version or later, and that
// every role may use the schema; else it says what the admin runs.
func checkExtensions(ctx context.Context, tx pgx.Tx, extensions []Extension) error {
	if len(extensions) == 0 {
		return nil
	}
	var problems, fixes []string
	var usable bool
	err := tx.QueryRow(ctx, `SELECT coalesce((SELECT has_schema_privilege('public', oid, 'USAGE') FROM pg_namespace WHERE nspname = $1), false)`,
		ExtensionSchema).Scan(&usable)
	if err != nil {
		return err
	}
	s := ident(ExtensionSchema)
	if !usable {
		problems = append(problems, "schema "+ExtensionSchema+" is missing, or not every role may use it")
		fixes = append(fixes, "CREATE SCHEMA IF NOT EXISTS "+s, "REVOKE ALL ON SCHEMA "+s+" FROM PUBLIC", "GRANT USAGE ON SCHEMA "+s+" TO PUBLIC")
	}
	for _, e := range extensions {
		var installed, schema, available *string
		err := tx.QueryRow(ctx, `SELECT x.extversion, n.nspname, (SELECT default_version FROM pg_available_extensions WHERE name = $1)
			FROM (SELECT 1) one LEFT JOIN pg_extension x ON x.extname = $1 LEFT JOIN pg_namespace n ON n.oid = x.extnamespace`, e.Name).
			Scan(&installed, &schema, &available)
		if err != nil {
			return err
		}
		name := ident(e.Name)
		switch {
		case installed == nil && (available == nil || older(*available, e.Version)):
			have := "not at all"
			if available != nil {
				have = "at " + *available
			}
			problems = append(problems, fmt.Sprintf("extension %s %s or later is not installed on the server (it has it %s): install its packages, or use an image that has them", e.Name, e.Version, have))
		case installed == nil:
			problems = append(problems, "extension "+e.Name+" is not created")
			fixes = append(fixes, "CREATE EXTENSION "+name+" SCHEMA "+s)
		default:
			if *schema != ExtensionSchema {
				problems = append(problems, fmt.Sprintf("extension %s is in schema %s, not %s", e.Name, *schema, ExtensionSchema))
				fixes = append(fixes, "ALTER EXTENSION "+name+" SET SCHEMA "+s)
			}
			if older(*installed, e.Version) {
				problems = append(problems, fmt.Sprintf("extension %s is at %s, older than %s", e.Name, *installed, e.Version))
				if available != nil && !older(*available, e.Version) {
					fixes = append(fixes, "ALTER EXTENSION "+name+" UPDATE TO '"+*available+"'")
				} else {
					problems = append(problems, "the server has no "+e.Name+" "+e.Version+" or later to update to: install its packages")
				}
			}
		}
	}
	if len(problems) == 0 {
		return nil
	}
	msg := "the database's extensions are not as the service declares (scaffold postgres-extension): " + strings.Join(problems, "; ")
	if len(fixes) > 0 {
		msg += ". As the admin (a superuser, or the cloud's admin role), in this database, run:\n\t" + strings.Join(fixes, ";\n\t") + ";"
	}
	return fmt.Errorf("%s", msg)
}

// older reports whether version a is older than b, comparing the numbers
// of their dotted parts ("0.8.1" is not older than "0.8"); a version that
// is not numbers is older unless equal.
func older(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(pa), len(pb)) {
		var x, y int
		var errX, errY error
		if i < len(pa) {
			x, errX = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, errY = strconv.Atoi(pb[i])
		}
		if errX != nil || errY != nil {
			return a != b
		}
		if x != y {
			return x < y
		}
	}
	return false
}

// plainIdent is an identifier SQL takes unquoted.
var plainIdent = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// ident is name as an SQL identifier: quoted only when it must be
// (uuid-ossp), so the SQL an admin is given reads as they would write it.
func ident(name string) string {
	if plainIdent.MatchString(name) {
		return name
	}
	return pgx.Identifier{name}.Sanitize()
}
