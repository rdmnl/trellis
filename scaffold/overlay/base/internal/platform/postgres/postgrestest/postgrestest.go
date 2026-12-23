// Package postgrestest gives a test a PostgreSQL database of its own: one
// holding one module's migrated schema, or an empty one. A test reaches it
// as production does: cmd/migrate's login migrates, and the service's
// login, a non-superuser with no rights of its own, runs the queries. The
// server's admin user only creates the database and the two logins.
package postgrestest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
)

const password = "postgrestest"

// Container is the name of the test container of Image: started on first
// use and kept running, so later test runs start at once (remove it with
// docker rm -f). Projects with another image get another container.
func Container() string {
	sum := sha256.Sum256([]byte(Image))
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '-'
	}, strings.ToLower(strings.SplitN(Image, "@", 2)[0]))
	if len(name) > 40 {
		name = name[len(name)-40:]
	}
	return "postgrestest-" + strings.Trim(name, "-.") + "-" + hex.EncodeToString(sum[:4])
}

// New returns module m's handle on a new database holding m's schema with
// migrations applied, and drops the database when t ends. It migrates as
// cmd/migrate does, with the migrate login: with tenancy, a table the
// migrations make that has no tenant column, and that Global does not
// declare, fails t. The handle's pool is the service's login's, as in
// production.
//
// The server is the one Database uses; with none, t fails.
func New(t testing.TB, module string, migrations fs.FS, opts ...Option) *postgres.DB {
	t.Helper()
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	ctx := context.Background()
	logins := Database(t)
	if _, err := postgres.Migrate(ctx, logins, module, migrations, o.tables); err != nil {
		t.Fatal(err)
	}
	return Open(t, logins.Service).Module(module)
}

// Open returns the pool on url, a service login's, as the service opens it,
// and closes it when t ends.
func Open(t testing.TB, url string) *postgres.Pool {
	t.Helper()
	pool, err := postgres.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// An Option changes what New does.
type Option func(*options)

type options struct {
	tables postgres.Tables
}

// Global declares the module's tables that belong to no tenant, with why:
// its store's GlobalTables, with tenancy.
//
//	db := postgrestest.New(t, "orders", Migrations(), postgrestest.Global(GlobalTables()))
func Global(tables map[string]string) Option {
	return func(o *options) { o.tables.Global = tables }
}

// CrossTenant declares the module's tables whose rows each name a tenant
// and that are read across tenants, with why: its store's
// CrossTenantTables, with tenancy.
//
//	db := postgrestest.New(t, "members", Migrations(), postgrestest.Global(GlobalTables()), postgrestest.CrossTenant(CrossTenantTables()))
func CrossTenant(tables map[string]string) Option {
	return func(o *options) { o.tables.CrossTenant = tables }
}

// Database returns the logins of a new, empty database, made as in
// production: Migrate, a login with CREATEROLE that owns the database, so
// that postgres.Migrate can create any module's role and schema in it, and
// Service, a login with no rights of its own. When t ends it drops the
// database and every role made for it.
//
// The database has every extension the service declares, made as the admin
// step makes them in production (postgres.AdminSQL), as the server's admin.
//
// The server is TEST_DATABASE_URL when it is set (a postgres:// URL of a
// superuser, which creates the databases, roles and extensions), else the
// Container(), which Database starts with Docker when it is not running.
// With neither, t fails: a test that passed ran its SQL. POSTGRESTEST_SKIP=1
// skips it instead, on a machine without Docker; never where CI is set.
func Database(t testing.TB) postgres.Logins {
	t.Helper()
	server := serverURL(t)
	u, err := url.Parse(server)
	if err != nil {
		t.Fatalf("postgrestest: server URL: %v", err)
	}
	name := "test_" + strings.ToLower(rand.Text())
	db := pgx.Identifier{name}.Sanitize()
	// Their names hold a second _, which no module role's does.
	migrate, service := name+"_migrate_login", name+"_service_login"
	pw := rand.Text()
	t.Cleanup(func() {
		run(t, server, "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)")
		dropRoles(t, server, postgres.Role(name, ""))
	})
	run(t, server, "CREATE ROLE "+pgx.Identifier{migrate}.Sanitize()+" LOGIN CREATEROLE PASSWORD '"+pw+"'")
	run(t, server, "CREATE ROLE "+pgx.Identifier{service}.Sanitize()+" LOGIN PASSWORD '"+pw+"'")
	run(t, server, "CREATE DATABASE "+db+" OWNER "+pgx.Identifier{migrate}.Sanitize())
	u.Path = "/" + name
	for _, stmt := range postgres.AdminSQL(postgres.Extensions()) {
		run(t, u.String(), stmt)
	}
	login := func(user string) string {
		l := *u
		l.User = url.UserPassword(user, pw)
		return l.String()
	}
	return postgres.Logins{Migrate: login(migrate), Service: login(service)}
}

// Admin returns the URL of logins' database as the server's admin user,
// for a test that checks what a login may not do.
func Admin(t testing.TB, logins postgres.Logins) string {
	t.Helper()
	db, err := url.Parse(logins.Service)
	if err != nil {
		t.Fatalf("postgrestest: %v", err)
	}
	u, err := url.Parse(serverURL(t))
	if err != nil {
		t.Fatalf("postgrestest: server URL: %v", err)
	}
	u.Path = db.Path
	return u.String()
}

// dropRoles drops every role on server whose name starts with prefix: the
// logins and module roles made for one test database, roles that cannot
// log in first (the logins granted them).
func dropRoles(t testing.TB, server, prefix string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, server)
	if err != nil {
		t.Fatalf("postgrestest: %v", err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, "SELECT rolname FROM pg_roles WHERE starts_with(rolname, $1) ORDER BY rolcanlogin, rolname", prefix)
	if err != nil {
		t.Fatalf("postgrestest: list roles: %v", err)
	}
	roles, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("postgrestest: list roles: %v", err)
	}
	for _, r := range roles {
		if _, err := conn.Exec(ctx, "DROP ROLE IF EXISTS "+pgx.Identifier{r}.Sanitize()); err != nil {
			t.Fatalf("postgrestest: drop role %s: %v", r, err)
		}
	}
}

// run executes stmt on server, as its admin user.
func run(t testing.TB, server, stmt string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, server)
	if err != nil {
		t.Fatalf("postgrestest: %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, stmt); err != nil {
		t.Fatalf("postgrestest: %s: %v", stmt, err)
	}
}

var (
	once      sync.Once
	container string
	startErr  error
)

func serverURL(t testing.TB) string {
	if u := os.Getenv("TEST_DATABASE_URL"); u != "" {
		return u
	}
	once.Do(func() { container, startErr = startContainer() })
	if startErr != nil {
		skip := os.Getenv("POSTGRESTEST_SKIP") == "1"
		switch {
		case skip && os.Getenv("CI") != "":
			t.Fatalf("postgrestest: no PostgreSQL server, and POSTGRESTEST_SKIP=1, which CI may not set: a test that passes in CI ran its SQL (%v)", startErr)
		case skip:
			t.Skipf("postgrestest: no PostgreSQL server; skipped, as POSTGRESTEST_SKIP=1 asks (%v)", startErr)
		}
		t.Fatalf("postgrestest: no PostgreSQL server: set TEST_DATABASE_URL, or start Docker; POSTGRESTEST_SKIP=1 skips the test instead, outside CI (%v)", startErr)
	}
	return container
}

// startContainer starts the Container if it is not running, and returns its
// URL once it accepts connections.
func startContainer() (string, error) {
	if _, err := exec.LookPath("docker"); err != nil {
		return "", err
	}
	running, err := docker("inspect", "-f", "{{.State.Running}}", Container())
	switch {
	case errors.Is(err, errNoAnswer):
		return "", err
	case err != nil: // no such container yet
		if err := haveImage(downloadWithin); err != nil {
			return "", err
		}
		_, err = docker("run", "-d", "--name", Container(), "-e", "POSTGRES_PASSWORD="+password,
			"-p", "127.0.0.1::5432", Image)
		if err != nil && !strings.Contains(err.Error(), "already in use") { // another test binary won the race
			return "", err
		}
	case running != "true":
		if _, err := docker("start", Container()); err != nil {
			return "", err
		}
	}
	addr, err := docker("port", Container(), "5432/tcp")
	if err != nil {
		return "", err
	}
	server := fmt.Sprintf("postgres://postgres:%s@%s/postgres?sslmode=disable", password, strings.Fields(addr)[0])
	deadline := time.Now().Add(60 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		conn, err := pgx.Connect(ctx, server)
		if err == nil {
			err = conn.Ping(ctx)
			conn.Close(ctx)
		}
		cancel()
		if err == nil {
			return server, nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("container %s does not accept connections: %w", Container(), err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// How long Docker gets to answer, and to download the Image: less than go
// test gives a package by default (10 minutes), so that a test that waits
// for Docker says so.
const (
	answerWithin   = time.Minute
	downloadWithin = 5 * time.Minute
)

// errNoAnswer is Docker taking too long.
var errNoAnswer = errors.New("no answer from Docker in time")

// haveImage downloads the Image within limit when Docker does not have it.
// docker run would too, but silently, for as long as it takes.
func haveImage(limit time.Duration) error {
	if _, err := docker("image", "inspect", "-f", "{{.Id}}", Image); err == nil || errors.Is(err, errNoAnswer) {
		return err
	}
	fmt.Fprintf(os.Stderr, "postgrestest: downloading the image %s, once\n", Image)
	if _, err := dockerWithin(limit, "pull", "-q", Image); err != nil {
		return fmt.Errorf("download the image (docker pull %s does it by hand): %w", Image, err)
	}
	return nil
}

func docker(args ...string) (string, error) { return dockerWithin(answerWithin, args...) }

func dockerWithin(limit time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.WaitDelay = time.Second // for a process of its own that outlives it
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return "", fmt.Errorf("docker %s: %w (%s)", args[0], errNoAnswer, limit)
	}
	if err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}
