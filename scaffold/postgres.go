package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The postgres capability: one PostgreSQL schema and role per module,
// migrations with goose, queries with sqlc. Enabling it creates
// internal/platform/postgres; that directory is what says it is enabled.

// sqlcTool is the sqlc that enable postgres pins, in its own Go module
// (tools/sqlc), so that its dependencies stay out of the service's go.mod.
// The service's own dependencies (pgx, goose) come at the versions this
// module requires.
const sqlcTool = "github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1"

func (p *project) postgres() bool {
	return exists(p.file("internal", "platform", "postgres"))
}

func (p *project) storeDir(m string, elem ...string) string {
	return p.moduleFile(m, append([]string{"internal", "adapter", "store"}, elem...)...)
}

// enable turns a capability on for the whole repository.
func (p *project) enable(capability string) error {
	switch capability {
	case "postgres":
	case "auth":
		return p.enableAuth()
	case "storage":
		return p.enableStorage()
	case "sentry":
		return p.enableSentry()
	case "openapi":
		return p.enableOpenAPI()
	case "tenancy":
		return fmt.Errorf("enable tenancy takes the service's word for a tenant: scaffold enable tenancy <name> (workspace, org, tenant)")
	default:
		return fmt.Errorf("capability %q: scaffold knows postgres, auth, storage, sentry, openapi and tenancy", capability)
	}
	if p.postgres() {
		return fmt.Errorf("postgres is already enabled")
	}
	mods, err := p.modules()
	if err != nil {
		return err
	}
	for _, m := range mods {
		if exists(p.storeDir(m)) {
			return fmt.Errorf("module %s already has a store, which keeps its data in memory: "+
				"enable postgres before adding stores, or delete the store adapters and their Store ports first", m)
		}
	}
	if err := os.MkdirAll(p.file("internal", "platform", "postgres"), 0o755); err != nil {
		return err
	}
	if err := p.create(p.file("cmd", "migrate", "main.go"), "migrate_main", tmplMigrateMain, data{Imp: p.modPath}); err != nil {
		return err
	}
	goVersion, err := p.goVersion()
	if err != nil {
		return err
	}
	if err := p.create(p.file("tools", "sqlc", "go.mod"), "sqlc_mod", tmplSQLCMod, data{Go: goVersion}); err != nil {
		return err
	}
	if err := p.ensureSQLC(); err != nil {
		return err
	}
	if err := p.sync(); err != nil {
		return err
	}
	if err := p.goCmd("mod", "tidy"); err != nil {
		return err
	}
	p.note("updated", p.file("go.mod"))
	return nil
}

// addPostgresStore creates module m's store on PostgreSQL.
func (p *project) addPostgresStore(m string) error {
	tenant, err := p.tenancyName()
	if err != nil {
		return err
	}
	d := data{Imp: p.modPath, M: m, Tenant: tenant}
	storeTest := tmplPostgresStoreTest
	if tenant != "" {
		storeTest = tmplPostgresStoreTestTenancy
	}
	steps := []struct{ name, tmpl, text string }{
		{p.storeDir(m, "store.go"), "pgstore", tmplPostgresStore},
		{p.storeDir(m, "store_test.go"), "pgstore_test", storeTest},
		{p.storeDir(m, "schema", "00001_init.sql"), "schema", tmplSchemaInit},
		{p.storeDir(m, "queries", m+".sql"), "queries", tmplQueries},
	}
	for _, s := range steps {
		if err := p.create(s.name, s.tmpl, s.text, d); err != nil {
			return err
		}
	}
	return nil
}

// syncPostgres regenerates the postgres capability's files: the platform
// package, each store's migrations, sqlc.yaml and sqlc's code. dbMods are
// the modules with a store, in build order.
func (p *project) syncPostgres(mods, dbMods []string) error {
	if err := p.writeOverlay("postgres"); err != nil {
		return err
	}
	if p.image == "" {
		if err := p.readPostgresOptions(); err != nil {
			return err
		}
	}
	if err := p.syncPostgresOptions(); err != nil {
		return err
	}
	var withQueries []string
	for _, m := range dbMods {
		if err := p.checkSQL(m, mods); err != nil {
			return err
		}
		if err := p.generate(p.storeDir(m, "schema_gen.go"), "schema_gen", tmplSchemaGen, data{M: m}); err != nil {
			return err
		}
		ok, err := hasQueries(p.storeDir(m, "queries"))
		if err != nil {
			return err
		}
		if ok {
			withQueries = append(withQueries, m)
		} else if err := p.remove(p.storeDir(m, "sqlcdb")); err != nil {
			return err
		}
	}
	if err := p.generate(p.file("sqlc.yaml"), "sqlc", tmplSQLC, data{Order: withQueries}); err != nil {
		return err
	}
	if len(withQueries) == 0 {
		return nil
	}
	if err := p.runSQLC(withQueries); err != nil {
		return err
	}
	// Last, since it imports sqlc's code: a module's first query may be the
	// one sqlc refuses.
	for _, m := range withQueries {
		if err := p.generate(p.storeDir(m, "queries_gen.go"), "queries_gen", tmplQueriesGen, data{Imp: p.modPath, M: m}); err != nil {
			return err
		}
	}
	return nil
}

// ensureSQLC adds sqlc to tools/sqlc's go.mod when it is not there: as
// postgres is enabled, or in a project where an older scaffold was stopped
// half-way through that.
func (p *project) ensureSQLC() error {
	gomod, err := os.ReadFile(p.file("tools", "sqlc", "go.mod"))
	if err != nil {
		return err
	}
	if bytes.Contains(gomod, []byte("\ntool ")) {
		return nil
	}
	return p.goCmd("-C", filepath.Join("tools", "sqlc"), "get", "-tool", sqlcTool)
}

// runSQLC regenerates package sqlcdb of every module in mods, and notes the
// files that changed. sqlc writes into a directory of its own first: a query
// it refuses, in any module, leaves every module's package as it was, so the
// rest still compiles and only the mistake is reported.
func (p *project) runSQLC(mods []string) (err error) {
	if err := p.ensureSQLC(); err != nil {
		return err
	}
	tool := p.file("tools", "sqlc")
	stale, err := filepath.Glob(filepath.Join(tool, ".generated-*")) // of a sync that was killed
	if err != nil {
		return err
	}
	for _, dir := range stale {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	tmp, err := os.MkdirTemp(tool, ".generated-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()

	// The project's sqlc.yaml, its paths seen from tmp and each package
	// written to tmp/<module>.
	const up = "../../../"
	config, err := os.ReadFile(p.file("sqlc.yaml"))
	if err != nil {
		return err
	}
	for _, m := range mods {
		store := "internal/modules/" + m + "/internal/adapter/store/"
		for from, to := range map[string]string{
			"schema: " + store + "schema\n":   "schema: " + up + store + "schema\n",
			"queries: " + store + "queries\n": "queries: " + up + store + "queries\n",
			"out: " + store + "sqlcdb\n":      "out: " + m + "\n",
		} {
			if bytes.Count(config, []byte(from)) != 1 {
				return fmt.Errorf("sqlc.yaml has no %q: scaffold sync writes it", strings.TrimSpace(from))
			}
			config = bytes.Replace(config, []byte(from), []byte(to), 1)
		}
	}
	if err := os.WriteFile(filepath.Join(tmp, "sqlc.yaml"), config, 0o644); err != nil {
		return err
	}
	if err := p.goCmd("-C", filepath.Join("tools", "sqlc"), "tool", "sqlc", "generate", "-f", filepath.Join(filepath.Base(tmp), "sqlc.yaml")); err != nil {
		return fmt.Errorf("sqlc: %s", strings.ReplaceAll(err.Error(), up, ""))
	}
	for _, m := range mods {
		if err := p.replaceDir(filepath.Join(tmp, m), p.storeDir(m, "sqlcdb")); err != nil {
			return err
		}
	}
	return nil
}

// replaceDir gives dir the files of from, and no other, writing only those
// that differ, and notes what changed.
func (p *project) replaceDir(from, dir string) error {
	files, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	kept := map[string]bool{}
	for _, f := range files {
		kept[f.Name()] = true
		b, err := os.ReadFile(filepath.Join(from, f.Name()))
		if err != nil {
			return err
		}
		name := filepath.Join(dir, f.Name())
		if old, err := os.ReadFile(name); err == nil && bytes.Equal(old, b) {
			continue
		}
		if err := os.WriteFile(name, b, 0o644); err != nil {
			return err
		}
		p.note("generated", name)
	}
	old, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, f := range old {
		if !kept[f.Name()] {
			if err := p.remove(filepath.Join(dir, f.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

var queryName = regexp.MustCompile(`(?m)^--\s*name:\s*\S`)

// hasQueries reports whether a queries directory holds a named query: sqlc
// refuses a module without one.
func hasQueries(dir string) (bool, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil {
		return false, err
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return false, err
		}
		if queryName.Match(b) {
			return true, nil
		}
	}
	return false, nil
}

var (
	sqlCreated   = regexp.MustCompile(`(?i)\bcreate\s+(?:(?:unlogged|temp|temporary|materialized|or\s+replace)\s+)*(?:table|view|type)\s+(?:if\s+not\s+exists\s+)?"?([a-z_][a-z0-9_]*)"?`)
	sqlIdentity  = regexp.MustCompile(`(?i)\b(set\s+(local\s+|session\s+)?role|reset\s+role|session\s+authorization|search_path|reset\s+all|set_config|current_setting)\b`)
	sqlOutbox    = regexp.MustCompile(`(?i)\b(outbox|received_messages|rate_limit_counts|job_schedule|tenant_list|river_[a-z_]*)\b`)
	sqlExtension = regexp.MustCompile(`(?i)\b(create|alter|drop)\s+extension\b`)
	// sqlUpdateSet ends text that a column assignment follows: an UPDATE of
	// a table (with its alias), or an upsert's DO UPDATE. Its SET role = …
	// sets a column named role, not the connection's role.
	sqlUpdateSet = regexp.MustCompile(`(?i)\b(update\s+(only\s+)?[a-z_][a-z0-9_."]*(\s+(as\s+)?[a-z_][a-z0-9_]*)?|do\s+update)\s*$`)
)

// sessionChange returns where code changes or reads the identity its
// connection acts with (sqlIdentity), skipping a column named role that an
// UPDATE sets; nil when it does not.
func sessionChange(code []byte) []int {
	for _, loc := range sqlIdentity.FindAllIndex(code, -1) {
		if !sqlUpdateSet.Match(code[:loc[0]]) {
			return loc
		}
	}
	return nil
}

// checkSQL refuses SQL in module m's store that reaches another module's
// schema or changes the identity the module's connections act as. The
// database refuses both too; this says so before it runs, and why.
func (p *project) checkSQL(m string, mods []string) error {
	// The module's own tables: orders.seen names a column of one, also when
	// another module is called orders. A real use of that module's schema is
	// then left to sqlc, which does not know it, and to the module's role.
	own := map[string]bool{}
	schema, err := filepath.Glob(p.storeDir(m, "schema", "*.sql"))
	if err != nil {
		return err
	}
	for _, f := range schema {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		for _, c := range sqlCreated.FindAllSubmatch(sqlCode(b, true), -1) {
			own[strings.ToLower(string(c[1]))] = true
		}
	}
	for _, sub := range []string{"schema", "queries"} {
		files, err := filepath.Glob(p.storeDir(m, sub, "*.sql"))
		if err != nil {
			return err
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			code := sqlCode(b, true)
			rel, err := filepath.Rel(p.root, f)
			if err != nil {
				return err
			}
			for _, other := range mods {
				if other == m || own[other] || sqlAlias(code, other) {
					continue
				}
				re := regexp.MustCompile(`(?i)(^|[^a-z0-9_."])"?` + regexp.QuoteMeta(other) + `"?\s*\.`)
				if re.Match(code) {
					return fmt.Errorf("%s names module %s's schema (%s.): a module reads and writes only its own tables. "+
						"Keep the %s ID it refers to as a plain column, with no foreign key, "+
						"and get %s's data through its contract (scaffold dep %s %s) or its events",
						filepath.ToSlash(rel), other, other, other, other, m, other)
				}
			}
			if sqlOutbox.Match(code) {
				return fmt.Errorf("%s: the outbox, received_messages, rate_limit_counts, job_schedule, tenant_list and river_* tables belong to the platform; publish events through the Events port, queue jobs through the Jobs port, handle a message once through the Once port, and count uses through the Limits port",
					filepath.ToSlash(rel))
			}
			if loc := sqlExtension.FindIndex(code); loc != nil {
				return fmt.Errorf("%s: %q: extensions are the database's, not a module's: declare it with scaffold postgres-extension <name> <version>; the admin step creates it, in schema extensions, which every module's search path has",
					filepath.ToSlash(rel), code[loc[0]:loc[1]])
			}
			if loc := sessionChange(code); loc != nil {
				return fmt.Errorf("%s: %q: a module's SQL never changes or reads the role, search path or settings its connections act with",
					filepath.ToSlash(rel), code[loc[0]:loc[1]])
			}
			if p.tenant != "" {
				if err := checkTenancySQL(filepath.ToSlash(rel), sqlCode(b, false)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// sqlAlias reports whether code gives a table or a subquery the name name:
// FROM invoices AS orders, JOIN invoices orders, WITH orders AS (.
func sqlAlias(code []byte, name string) bool {
	n := `"?` + regexp.QuoteMeta(name) + `"?`
	return regexp.MustCompile(`(?i)(\bas\s+` + n + `(\s|[,;()]|$)|\b(from|join|update|into)\s+[a-z0-9_."]+\s+` + n + `(\s|[,;()]|$)|\b(with|recursive|,)\s*` + n + `\s*(\([^)]*\)\s*)?as\s)`).Match(code)
}

// sqlCode returns SQL without its comments and, with blank, with the text
// of its string literals left out: what it says, not what it talks about. A
// dollar-quoted body ($$ … $$) is code.
func sqlCode(src []byte, blank bool) []byte {
	var out []byte
	for i := 0; i < len(src); {
		rest := src[i:]
		switch {
		case bytes.HasPrefix(rest, []byte("--")):
			n := bytes.IndexByte(rest, '\n')
			if n < 0 {
				n = len(rest)
			}
			i += n
		case bytes.HasPrefix(rest, []byte("/*")):
			depth := 0 // block comments nest
			for i < len(src) {
				switch {
				case bytes.HasPrefix(src[i:], []byte("/*")):
					depth++
					i += 2
				case bytes.HasPrefix(src[i:], []byte("*/")):
					depth--
					i += 2
				default:
					i++
				}
				if depth == 0 {
					break
				}
			}
			out = append(out, ' ')
		case rest[0] == '\'':
			// E'…' takes a backslash escape; '' is a quote in any.
			escapes := len(out) > 0 && (out[len(out)-1] == 'E' || out[len(out)-1] == 'e') &&
				(len(out) == 1 || !isWord(out[len(out)-2]))
			end := 1
			for end < len(rest) {
				if rest[end] == '\'' {
					if end+1 < len(rest) && rest[end+1] == '\'' {
						end += 2
						continue
					}
					break
				}
				if escapes && rest[end] == '\\' {
					end++
				}
				end++
			}
			end = min(end+1, len(rest))
			if blank {
				out = append(out, "''"...)
			} else {
				out = append(out, rest[:end]...)
			}
			i += end
		case rest[0] == '"':
			end := bytes.IndexByte(rest[1:], '"')
			if end < 0 {
				end = len(rest) - 2
			}
			out = append(out, rest[:end+2]...)
			i += end + 2
		default:
			out = append(out, rest[0])
			i++
		}
	}
	return out
}

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

const tmplMigrateMain = `// Command migrate applies every module's database migrations, each in the
// module's own schema, as the module's own role. Run it before the service.
package main

import (
	"os"

	"{{.Imp}}/internal/root"
)

func main() { os.Exit(root.Migrate()) }
`

const tmplPostgresStore = `// Package store implements the {{.M}} module's Store port on PostgreSQL.
//
// The module's tables are in schema/: goose migrations, which cmd/migrate
// applies in the module's own schema. Add each change as the next numbered
// file, and never edit one that has run. Its queries are in queries/, for
// sqlc: ` + "`go tool scaffold sync`" + ` turns them into package sqlcdb,
// and adds queries(ctx, s.db). Implement each Store method with it, and map
// its rows to and from the domain's types: sqlcdb's types never leave this
// package. Run on queries(ctx, s.db), a method joins the transaction of the
// app's Tx.Do when its ctx is inside one.
package store

import (
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
	"{{.Imp}}/internal/platform/postgres"
)

// Store is the {{.M}} module's app.Store on PostgreSQL.
type Store struct {
	db *postgres.DB
}

var _ app.Store = (*Store)(nil)

// New returns the Store on db, the module's handle on the pool.
func New(db *postgres.DB) *Store {
	return &Store{db: db}
}
`

const tmplPostgresStoreTest = `package store

import (
	"testing"

	"{{.Imp}}/internal/platform/postgres/postgrestest"
)

// TestMigrations applies the module's migrations to a new database. Test
// each Store method the same way, on New(postgrestest.New(t, "{{.M}}", Migrations())).
func TestMigrations(t *testing.T) {
	db := postgrestest.New(t, "{{.M}}", Migrations())
	if err := db.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
}
`

const tmplSchemaInit = `-- +goose Up
-- The {{.M}} module's tables. They are created in the module's own schema:
-- name them unqualified. Add each change as the next numbered file
-- (00002_create_<table>.sql); never edit a migration once it has run.
--
-- Refer to another module's rows by their ID, as a plain column: no foreign
-- key, join or query reaches another module's schema.
{{- if .Tenant}}
--
-- Every table has a {{.Tenant}}_id uuid NOT NULL column, its key first:
-- PRIMARY KEY ({{.Tenant}}_id, id). The database shows a query only its
-- {{.Tenant}}'s rows, by that column. A table of no {{.Tenant}} is declared in
-- GlobalTables (global.go) instead.
{{- end}}

-- +goose Down
`

const tmplQueries = `-- The {{.M}} module's queries, for sqlc (https://docs.sqlc.dev/). Put a
-- comment line naming each query and its kind (:one, :many or :exec) above
-- it, as "-- name" followed by a colon, the method name and the kind.
-- ` + "`go tool scaffold sync`" + ` turns each into a method of
-- sqlcdb.Queries. Name the module's tables unqualified.
`

const tmplSchemaGen = `package store

import (
	"embed"
	"io/fs"
)

//go:embed schema/*.sql
var schemaFiles embed.FS

// Migrations returns the module's migrations: the files of schema/.
func Migrations() fs.FS {
	sub, err := fs.Sub(schemaFiles, "schema")
	if err != nil {
		panic(err) // unreachable: "schema" is a valid path
	}
	return sub
}
`

const tmplSQLC = `# sqlc's configuration: one entry per module whose store has queries. Each
# entry sees only its module's schema, so a query cannot reach another
# module's tables.
version: "2"
sql:
{{- range .Order}}
  - name: {{.}}
    engine: postgresql
    schema: internal/modules/{{.}}/internal/adapter/store/schema
    queries: internal/modules/{{.}}/internal/adapter/store/queries
    gen:
      go:
        package: sqlcdb
        out: internal/modules/{{.}}/internal/adapter/store/sqlcdb
        sql_package: pgx/v5
        overrides:
          - db_type: uuid
            go_type: uuid.UUID
          - db_type: uuid
            nullable: true
            go_type: {import: uuid, type: UUID, pointer: true}
          # A vector goes as text ("[0.1,0.2]"), with no library of pgvector's.
          - db_type: vector
            go_type: string
          - db_type: vector
            nullable: true
            go_type: {type: string, pointer: true}
{{- else}} []
{{- end}}
`

const tmplRootMigrateGen = `package root

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"{{.Imp}}/internal/platform/env"
	"{{.Imp}}/internal/platform/postgres"
{{- range .Order}}{{if index $.StoreMods .}}
	{{.}}assembly "{{$.Imp}}/internal/modules/{{.}}/assembly"
{{- end}}{{end}}
)

// Migrate applies every module's migrations and returns the process exit
// code: it is what cmd/migrate runs.
func Migrate() int {
	format, level := logOptionsOf(os.Getenv)
	logger := newLogger(os.Stderr, format, level, "") // cmd/migrate is neither an api nor a worker process
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Migrating needs the two logins only: not the modules' settings, nor
	// the other capabilities' configuration. It runs as its own login, and
	// grants the module roles to the service's.
	r := env.NewReader(os.Getenv)
	logins := postgres.Logins{
		Migrate: env.Required(r, "MIGRATE_DATABASE_URL", env.String),
		Service: env.Required(r, "DATABASE_URL", env.String),
	}
	err := r.Err()
	if err == nil {
		err = migrateModules(ctx, logins, logger)
	} else {
		err = fmt.Errorf("config: %w", err)
	}
	if err != nil {
		logger.Error("migrate", "error", err)
		return 1
	}
	return 0
}

// migrateModules prepares each module's schema (role, outbox, River's
// tables), lets the service's login act as its role, and applies its
// migrations there, as that role{{if .Tenant}}; then it
// gives every table with a {{.Tenant}}_id column the {{.Tenant}} policy, and
// stops at a table that has none and is not global{{end}}.
func migrateModules(ctx context.Context, logins postgres.Logins, logger *slog.Logger) error {
	for _, m := range []struct {
		name       string
		migrations fs.FS
		tables     postgres.Tables
	}{
{{- range .Order}}{{if index $.DBMods .}}
		{"{{.}}", {{if index $.StoreMods .}}{{.}}assembly.Migrations(){{else}}nil{{end}}, postgres.Tables{
			{{- if and $.Tenant (index $.StoreMods .)}}Global: {{.}}assembly.GlobalTables(){{end}}
			{{- if index $.CrossMods .}}, CrossTenant: {{.}}assembly.CrossTenantTables(){{end}}}},
{{- end}}{{end}}
	} {
		n, err := postgres.Migrate(ctx, logins, m.name, m.migrations, m.tables)
		if err != nil {
			return err
		}
		logger.Info("migrated", "module", m.name, "applied", n)
	}
{{- if .ListMods}}
	// A module with per-tenant jobs keeps its own list of {{.Tenant}}s. The
	// service's workers fill it from the registry (jobqueue.KeepTenants).
	for _, m := range []string{ {{- range .Order}}{{if index $.ListMods .}}"{{.}}", {{end}}{{end -}} } {
		if err := postgres.PrepareTenantList(ctx, logins, m); err != nil {
			return err
		}
	}
{{- end}}
	return nil
}
`

const tmplQueriesGen = `package store

import (
	"context"

	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/store/sqlcdb"
	"{{.Imp}}/internal/platform/postgres"
)

// queries returns the module's sqlc queries, run in the transaction of the
// app's Tx.Do when ctx is inside one, else on db.
func queries(ctx context.Context, db *postgres.DB) *sqlcdb.Queries {
	return sqlcdb.New(postgres.On(ctx, db))
}
`

const tmplSQLCMod = `// sqlc, the query compiler, pinned in a Go module of its own so that its
// dependencies stay out of the service's go.mod. scaffold sync runs it.
module tools

go {{.Go}}
`

// tmplSQLCheck is the archtest check of the postgres capability: no
// constant string in a module's code holds SQL that changes or reads what
// its connections act with. The SQL files' check (checkSQL) refuses the
// same; this one covers SQL written in Go.
const tmplSQLCheck = `package archtest

import (
	"go/ast"
	"go/constant"
	"regexp"
	"strings"

	"github.com/rdmnl/trellis/archtest/engine"
)

// sessionSQL matches SQL that changes or reads the role, session or
// settings a connection acts with{{if .Tenant}}, the {{.Tenant}} setting among them{{end}}.
var sessionSQL = regexp.MustCompile(` + "`" + `(?i)\b(set_config|current_setting|set\s+(local\s+|session\s+)?role|reset\s+role|session\s+authorization|reset\s+all{{if .Tenant}}|app\.{{.Tenant}}_{{end}})` + "`" + `)

// updateSet ends SQL that a column assignment follows: an UPDATE of a
// table (with its alias), or an upsert's DO UPDATE. Its SET role = … sets a
// column named role, not the connection's role.
var updateSet = regexp.MustCompile(` + "`" + `(?i)\b(update\s+(only\s+)?[a-z_][a-z0-9_."]*(\s+(as\s+)?[a-z_][a-z0-9_]*)?|do\s+update)\s*$` + "`" + `)

// sessionChange returns where sql changes or reads what its connection
// acts with, skipping a column named role that an UPDATE sets; nil when it
// does not.
func sessionChange(sql string) []int {
	for _, loc := range sessionSQL.FindAllStringIndex(sql, -1) {
		if !updateSet.MatchString(sql[:loc[0]]) {
			return loc
		}
	}
	return nil
}

// sqlStaysInItsRole is the scaffold's check of the postgres capability: no
// constant string in a module's code, test code included, holds SQL that
// changes or reads the role, session or settings its connections act with.
// The service's login can do nothing outside a module's role, and the
// platform sets each connection{{if .Tenant}}'s {{.Tenant}}{{end}} on checkout; this keeps a module
// from leaving its role{{if .Tenant}} or its {{.Tenant}}{{end}} within one checkout.
func sqlStaysInItsRole(r *engine.Repo) []engine.Violation {
	var vs []engine.Violation
	for _, p := range r.SortedPkgs() {
		if !strings.HasPrefix(p.Rel+"/", "internal/modules/") {
			continue
		}
		for _, f := range p.Files {
			ast.Inspect(f.AST, func(n ast.Node) bool {
				e, ok := n.(ast.Expr)
				if !ok || f.Info == nil {
					return true
				}
				tv, ok := f.Info.Types[e]
				if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
					return true
				}
				// The outermost constant: "SET " + "ROLE" is one string.
				if loc := sessionChange(constant.StringVal(tv.Value)); loc != nil {
					vs = append(vs, engine.Violation{Rule: "scaffold-postgres", Check: "sql", Pkg: p.Rel, Pos: r.Pos(e.Pos()),
						Msg: "SQL that changes or reads what the module's connections act with: " + strings.ToLower(constant.StringVal(tv.Value)[loc[0]:loc[1]]),
						Fix: "remove it: the platform sets each connection's role{{if .Tenant}}, search path and {{.Tenant}}{{else}} and search path{{end}} from the module and the context (go tool scaffold docs data)"})
				}
				return false
			})
		}
	}
	return vs
}
`
