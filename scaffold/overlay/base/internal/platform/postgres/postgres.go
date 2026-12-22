// Package postgres gives every module its own PostgreSQL schema and role. A
// module's queries act as its role, which owns its schema and nothing
// else: a module can neither read another module's tables nor hold a foreign
// key into them, so any module can later move to a database of its own.
//
// A process has one pool (Open), which every module shares through its own
// handle (Pool.Module): each connection checkout sets the connection to the
// module's role and schema, in one statement. With tenancy (scaffold enable
// tenancy), the same statement sets the tenant of the query's context, and
// the database shows a query only that tenant's rows (tenancy.go).
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/delivery"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/txmode"
)

// tracerName names the spans this package records.
const tracerName = "platform/postgres"

// maxIdentifier is PostgreSQL's longest identifier, in bytes.
const maxIdentifier = 63

// ExtensionSchema is the schema holding the database's extensions (scaffold
// postgres-extension): every module's search path has it after the
// module's own schema, so module SQL names their types and operators
// unqualified. The admin step creates it, and the extensions in it.
const ExtensionSchema = "extensions"

// migrateGroupSuffix names, after the database's name, the group role of
// the migrate logins (with tenancy, they alone work across every tenant).
// No module takes the name migrate, so no module role has it.
const migrateGroupSuffix = "_migrate"

// Role is the role of module m in database db: it owns schema m, and every
// connection of module m acts as it. Roles belong to the whole server, so
// the database name keeps two services' modules apart.
func Role(db, module string) string {
	return db + "_" + module
}

// Logins are a service's two PostgreSQL logins, as postgres:// URLs of the
// same database. The service's login has no rights of its own: it only
// acts as the module roles, one at a time, so SQL that leaves a module's
// role (RESET ROLE) can do nothing. cmd/migrate's login creates the roles
// and grants them to it.
type Logins struct {
	// Migrate is cmd/migrate's login (MIGRATE_DATABASE_URL): it creates
	// the module roles and schemas and applies the migrations. A user with
	// CREATEROLE that may create schemas in the database (its owner, say),
	// or a superuser.
	Migrate string
	// Service is the running service's login (DATABASE_URL): not a
	// superuser, without BYPASSRLS or CREATEROLE, owning nothing, granted
	// nothing but the module roles, each WITH INHERIT FALSE, SET TRUE
	// (PostgreSQL 16 or later). Connect refuses any other.
	Service string
}

// DefaultConns is how many connections the process's pool has when the URL
// does not say (pool_max_conns), or the machine's CPUs when they are more.
const DefaultConns = 10

// Pool is the process's connections, on the service's login, which every
// module shares through its handle (Module). Their number is
// max(DefaultConns, NumCPU), or pool_max_conns in the URL, for the whole
// process. A process that runs background work (Uses.Background) splits
// it (split): one connection for the listener that wakes the relays, when
// it keeps one, a part for background work (Background), and the rest for
// requests, which background work then never takes (OpenFor).
type Pool struct {
	pool *pgxpool.Pool
	bg   *pgxpool.Pool // background work's part (Background); nil when the process runs none
	w    *wakers
	// held and bgHeld hold a place for each transaction open on each part
	// (DB.hold).
	held, bgHeld *places
	unmeasure    func() error // stops the pool's metrics (measure)
}

// places hold one for each transaction open on a part of the pool, and
// count the transactions that waited for one.
type places struct {
	taken  chan struct{}
	waits  atomic.Int64
	waited atomic.Int64 // in all, in nanoseconds
}

func newPlaces(n int32) *places { return &places{taken: make(chan struct{}, max(1, n))} }

// take waits for a place until ctx is done.
func (p *places) take(ctx context.Context) error {
	select {
	case p.taken <- struct{}{}:
		return nil
	default:
	}
	start := time.Now()
	defer func() {
		p.waits.Add(1)
		p.waited.Add(int64(time.Since(start)))
	}()
	select {
	case p.taken <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("postgres: wait to begin a transaction: %w", ctx.Err())
	}
}

// Uses says what the process uses the pool for: serving requests, running
// background work (jobs, relays, the handlers of events), or both; and
// whether it keeps a connection for the listener that wakes the relays,
// which a process running background work for modules that record events
// does.
type Uses struct {
	Requests, Background, Listener bool
	Timeouts                       Timeouts
}

// Timeouts are what PostgreSQL ends on the pool's connections, so that one
// bad query, or a transaction left open, does not hold its locks and its
// connection for ever. 0 is no limit; a limit the URL sets itself
// (statement_timeout) stays.
type Timeouts struct {
	// Statement is how long a request's statement may run, and Background
	// one of background work; a transaction may ask for another
	// (txmode.Mode.StatementTimeout).
	Statement, Background time.Duration
	// IdleTransaction is how long a transaction may wait for its next
	// statement.
	IdleTransaction time.Duration
}

// on sets t's limits on the connections cfg opens.
func (t Timeouts) on(cfg *pgxpool.Config, statement time.Duration) {
	for name, d := range map[string]time.Duration{"statement_timeout": statement, "idle_in_transaction_session_timeout": t.IdleTransaction} {
		if _, set := cfg.ConnConfig.RuntimeParams[name]; !set && d > 0 {
			cfg.ConnConfig.RuntimeParams[name] = strconv.FormatInt(d.Milliseconds(), 10)
		}
	}
}

// split divides n connections as u asks, after the listener's: those for
// requests, and those for background work. Requests alone take them all.
// Background work alone keeps one for GET /readyz, which then never waits
// behind a job; both share them, half each. Each has at least two, even
// when that is more than n: work in a transaction holds one, and may take
// another, for another module's transaction or a relay's delivery
// (DB.hold).
func split(n int32, u Uses) (requests, background int32) {
	if u.Listener && u.Background {
		n--
	}
	switch {
	case !u.Background:
		return max(2, n), 0
	case !u.Requests:
		return 1, max(2, n-1)
	default:
		background = max(2, n/2)
		return max(2, n-background), background
	}
}

// Background returns ctx for background work (jobs, relays, the handlers
// of events): its checkouts come from the pool's background part, so they
// never take a connection a request waits for.
func Background(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey{}, true)
}

type backgroundKey struct{}

// wakers are the channels that wake each module's relay when the module
// has committed an event: in this process, at once; in another, through
// the process's one listener on the outbox channel (listen).
type wakers struct {
	mu   sync.Mutex
	ch   map[string]chan struct{}
	conn *pgx.ConnConfig // the listener's, when the process keeps one
	once sync.Once
	// maxWait is the longest a relay waits between looks, in nanoseconds:
	// RelayMaxInterval, but in tests.
	maxWait atomic.Int64
	// retry is how long the listener waits to reconnect, in nanoseconds:
	// listenerRetry, but in tests.
	retry atomic.Int64
}

// listenerRetry is how long the listener waits before it connects again.
const listenerRetry = 5 * time.Second

// outboxChannel is the channel Enqueue notifies, with its module's name,
// when the event it records commits.
const outboxChannel = "outbox"

// listen keeps a connection listening on the outbox channel until ctx is
// done, waking the relay of each module a notification names. It holds
// one connection, the one the pool's size keeps for it. While it
// reconnects, the relays find events by looking, at most RelayMaxInterval
// apart.
func (w *wakers) listen(ctx context.Context, logger *slog.Logger) {
	ctx = context.WithValue(ctx, untraced{}, true)
	for {
		err := w.listenOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		logger.WarnContext(ctx, "outbox listener: the relays look for events until it reconnects", "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(w.retry.Load())):
		}
	}
}

func (w *wakers) listenOnce(ctx context.Context) error {
	conn, err := pgx.ConnectConfig(ctx, w.conn)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, "LISTEN "+outboxChannel); err != nil {
		return err
	}
	w.wakeAll() // what was recorded while no one listened
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		w.wake(n.Payload)
	}
}

func (w *wakers) wakeAll() {
	w.mu.Lock()
	modules := make([]string, 0, len(w.ch))
	for m := range w.ch {
		modules = append(modules, m)
	}
	w.mu.Unlock()
	for _, m := range modules {
		w.wake(m)
	}
}

func (w *wakers) of(module string) chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	c, ok := w.ch[module]
	if !ok {
		c = make(chan struct{}, 1)
		w.ch[module] = c
	}
	return c
}

func (w *wakers) wake(module string) {
	select {
	case w.of(module) <- struct{}{}:
	default:
	}
}

// Open returns the process's pool on url, the service's login
// (Logins.Service). It connects lazily: the first connection reports a
// server that cannot be reached, or a login with rights of its own, which
// it refuses (checkLogin); the root pings every module's handle as the
// service starts, so either stops it.
func Open(ctx context.Context, url string) (*Pool, error) {
	return open(ctx, url, true, Uses{Requests: true, Background: true, Listener: true})
}

// OpenFor is Open for a process that uses the pool as u says: the root's,
// whose PROCESS decides.
func OpenFor(ctx context.Context, url string, u Uses) (*Pool, error) {
	return open(ctx, url, true, u)
}

// open is OpenFor; check has every new connection check its login first.
func open(ctx context.Context, url string, check bool, u Uses) (*Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("postgres: %w", err)
	}
	if check {
		cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			if err := checkLogin(context.WithValue(ctx, untraced{}, true), conn, ""); err != nil {
				return fmt.Errorf("postgres: %w", err)
			}
			return nil
		}
	}
	// Every checkout sets the connection to the module, and with tenancy
	// the tenant, of the context it is checked out for, overwriting what
	// the last checkout set. A connection whose setting fails is closed,
	// and the query fails: never does a query run as another module, or in
	// another tenant, than its context's.
	cfg.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
		if ctx.Value(pinging{}) != nil {
			return true, nil // an empty statement, as no module (Pool.Ping)
		}
		module, ok := ctx.Value(moduleKey{}).(string)
		if !ok {
			return false, errors.New("postgres: a connection checked out for no module: query through a module's handle (Pool.Module)")
		}
		if err := checkout(ctx, conn, module, sessionOf(ctx)); err != nil {
			return false, fmt.Errorf("postgres: act as module %s (has cmd/migrate run?): %w", module, err)
		}
		return true, nil
	}
	cfg.ConnConfig.Tracer = queryTracer{}
	if !strings.Contains(url, "pool_max_conns") {
		cfg.MaxConns = max(DefaultConns, int32(min(runtime.NumCPU(), 1<<15)))
	}
	requests, background := split(cfg.MaxConns, u)
	listener := u.Listener && u.Background
	bgCfg := cfg.Copy()
	cfg.MaxConns, bgCfg.MaxConns = requests, background
	cfg.MinConns, bgCfg.MinConns = min(cfg.MinConns, requests), min(bgCfg.MinConns, background)
	u.Timeouts.on(cfg, u.Timeouts.Statement)
	u.Timeouts.on(bgCfg, u.Timeouts.Background)
	w := &wakers{ch: map[string]chan struct{}{}}
	w.maxWait.Store(int64(RelayMaxInterval))
	w.retry.Store(int64(listenerRetry))
	if listener {
		w.conn = cfg.ConnConfig.Copy()
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("postgres: %w", err)
	}
	p := &Pool{pool: pool, w: w, held: newPlaces(requests - 1)}
	if background > 0 {
		p.bgHeld = newPlaces(background - 1)
		if p.bg, err = pgxpool.NewWithConfig(ctx, bgCfg); err != nil {
			pool.Close()
			return nil, fmt.Errorf("postgres: %w", err)
		}
	}
	if p.unmeasure, err = p.measure(); err != nil {
		p.Close()
		return nil, fmt.Errorf("postgres: metrics: %w", err)
	}
	return p, nil
}

// Module returns module m's handle on the pool.
func (p *Pool) Module(m string) *DB {
	return &DB{pool: p.pool, bg: p.bg, w: p.w, held: p.held, bgHeld: p.bgHeld, module: m, marker: "\n-- module " + m}
}

// Ping reaches the database through the pool: GET /readyz's check. It
// sends an empty statement, which reads nothing as any module, so its
// checkout sets none; the next checkout sets its own module, as every
// checkout does. DB.Ping checks a module's role as well.
func (p *Pool) Ping(ctx context.Context) error {
	if err := p.pool.Ping(context.WithValue(ctx, pinging{}, true)); err != nil {
		return fmt.Errorf("ping the database: %w", err)
	}
	return nil
}

// pinging marks the context of Pool.Ping's checkout.
type pinging struct{}

// Close closes the pool's connections.
func (p *Pool) Close() {
	if p.unmeasure != nil {
		if err := p.unmeasure(); err != nil {
			otel.Handle(err)
		}
	}
	p.pool.Close()
	if p.bg != nil {
		p.bg.Close()
	}
}

// checkout sets conn to act as module m, its schema then the extensions'
// as its search path, in session s, in one statement: a checkout costs one
// round trip.
func checkout(ctx context.Context, conn *pgx.Conn, module string, s session) error {
	sql := strings.Builder{}
	sql.WriteString("SELECT set_config('role', current_database() || '_' || $1, false), set_config('search_path', format('%I, %I', $1::text, $2::text), false)")
	args := []any{module, ExtensionSchema}
	settings := s.settings()
	for i := 0; i < len(settings); i += 2 {
		fmt.Fprintf(&sql, ", set_config($%d, $%d, false)", len(args)+1, len(args)+2)
		args = append(args, settings[i], settings[i+1])
	}
	_, err := conn.Exec(context.WithValue(ctx, untraced{}, true), sql.String(), args...)
	return err
}

// moduleKey is the context key of the module a checkout is for.
type moduleKey struct{}

// DB is one module's handle on the process's pool: every connection it
// checks out acts as the module's role, with the module's schema then the
// extensions' as its search path, so queries name the module's tables
// unqualified. Every query is traced, as a span named after its sqlc query.
//
// Each query's text gets the module's name as a last comment line (mark).
// pgx prepares and caches a statement per query text and connection, and
// PostgreSQL will not run a cached statement whose result type changed:
// two modules sending the same text about same-named tables of different
// columns would otherwise share one statement on a shared connection.
type DB struct {
	pool   *pgxpool.Pool
	bg     *pgxpool.Pool // background work's part of the pool (Background)
	held   *places       // a place for each transaction open on pool, and on bg
	bgHeld *places
	w      *wakers
	module string
	marker string // "\n-- module <module>", which mark appends
}

// on is the pool ctx checks out from: the background part for background
// work (Background).
func (d *DB) on(ctx context.Context) *pgxpool.Pool {
	if d.bg != nil && ctx.Value(backgroundKey{}) != nil {
		return d.bg
	}
	return d.pool
}

// heldKey marks the context of work inside a transaction that holds a
// place in places.
type heldKey struct{ places *places }

// hold waits for a place for a transaction in ctx's part of the pool, and
// returns ctx for the work inside it and what gives the place back. There
// is one place fewer than connections, so what the work does outside its
// transaction (another module's transaction it begins, a count of
// Limits.Take, a relay's delivery) always finds a connection in turn: with
// every connection held by a transaction waiting for a second one, all
// would wait for ever. A transaction inside another takes no place, as it
// is what the spare connection is for.
func (d *DB) hold(ctx context.Context) (context.Context, func(), error) {
	places := d.held
	if d.bg != nil && d.on(ctx) == d.bg {
		places = d.bgHeld
	}
	if places == nil || ctx.Value(heldKey{places}) != nil {
		return ctx, func() {}, nil
	}
	if err := places.take(ctx); err != nil {
		return ctx, nil, err
	}
	return context.WithValue(ctx, heldKey{places}, true), func() { <-places.taken }, nil
}

// mark returns sql as d's module's own text.
func (d *DB) mark(sql string) string { return markWith(sql, d.marker) }

func markWith(sql, marker string) string {
	if strings.HasSuffix(sql, marker) {
		return sql
	}
	return sql + marker
}

// markBatch marks every query of b, once.
func markBatch(b *pgx.Batch, marker string) {
	for _, q := range b.QueuedQueries {
		q.SQL = markWith(q.SQL, marker)
	}
}

// Module returns the module the handle is for.
func (d *DB) Module() string { return d.module }

// RequestConns returns how many of the process's connections serve
// requests, every module's together: the pool's size less background
// work's part and the listener's (OpenFor). An adapter that keeps its slow
// queries from taking them all sizes its limit with it, in its New. It is 1
// in a process that serves no requests (PROCESS=worker), where it says
// nothing of background work's part: a job's MaxRunning limits that.
// Elsewhere it is 2 or more.
func (d *DB) RequestConns() int { return int(d.pool.Config().MaxConns) }

// Bind returns ctx for d's module: a connection the pool checks out with it
// acts as the module. It is for River, which takes the pool itself
// (Pool); every method of DB binds its ctx.
func (d *DB) Bind(ctx context.Context) context.Context {
	return context.WithValue(ctx, moduleKey{}, d.module)
}

// Pool returns the pool d checks out from: a checkout acts as a module only
// with a ctx Bind returned. River's driver takes it: River's queries are
// background work, so it is the background part.
func (d *DB) Pool() *pgxpool.Pool {
	if d.bg != nil {
		return d.bg
	}
	return d.pool
}

// Exec runs sql as d's module.
func (d *DB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return d.on(ctx).Exec(d.Bind(ctx), d.mark(sql), args...)
}

// Query runs sql as d's module.
func (d *DB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return d.on(ctx).Query(d.Bind(ctx), d.mark(sql), args...)
}

// QueryRow runs sql as d's module.
func (d *DB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return d.on(ctx).QueryRow(d.Bind(ctx), d.mark(sql), args...)
}

// SendBatch runs b as d's module.
func (d *DB) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	markBatch(b, d.marker)
	return d.on(ctx).SendBatch(d.Bind(ctx), b)
}

// CopyFrom copies rows into table as d's module.
func (d *DB) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, rows pgx.CopyFromSource) (int64, error) {
	return d.on(ctx).CopyFrom(d.Bind(ctx), table, columns, rows)
}

// Begin begins a transaction as d's module; its queries are marked as
// d's (mark).
func (d *DB) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := d.on(ctx).Begin(d.Bind(ctx))
	if err != nil {
		return nil, err
	}
	return markedTx{Tx: tx, marker: d.marker}, nil
}

// BeginTx begins a transaction of d's module with opts, as Begin does.
func (d *DB) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := d.on(ctx).BeginTx(d.Bind(ctx), opts)
	if err != nil {
		return nil, err
	}
	return markedTx{Tx: tx, marker: d.marker}, nil
}

// markedTx is a transaction of a module whose queries it marks (DB.mark).
type markedTx struct {
	pgx.Tx
	marker string
}

func (t markedTx) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return markedTx{Tx: tx, marker: t.marker}, nil
}

func (t markedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.Tx.Exec(ctx, markWith(sql, t.marker), args...)
}

func (t markedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.Tx.Query(ctx, markWith(sql, t.marker), args...)
}

func (t markedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.Tx.QueryRow(ctx, markWith(sql, t.marker), args...)
}

func (t markedTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	markBatch(b, t.marker)
	return t.Tx.SendBatch(ctx, b)
}

// Ping checks that a connection can act as d's module: the server is
// reachable, the login has no rights of its own, and cmd/migrate has
// granted it the module's role.
func (d *DB) Ping(ctx context.Context) error {
	conn, err := d.on(ctx).Acquire(d.Bind(ctx))
	if err != nil {
		return err
	}
	defer conn.Release()
	return conn.Ping(ctx)
}

// Migrate creates module m's role, schema and outbox when they are missing,
// brings River's tables in m's schema up to date, then applies migrations
// (goose SQL files at its root; nil when m has no store) as m's role,
// recorded in m's own goose_db_version table. It returns the number of
// migrations it applied.
//
// With tenancy, it then keeps m's tenants apart: every table with the
// tenant column gets the tenant policy, but those tables declares (Tables);
// any other table stops the migration (tenancy.go). Without tenancy,
// tables is not read.
//
// It connects as logins.Migrate, grants m's role to logins.Service's
// login, and refuses a service login with rights of its own (Logins).
func Migrate(ctx context.Context, logins Logins, module string, migrations fs.FS, tables Tables) (int, error) {
	service, err := pgx.ParseConfig(logins.Service)
	if err != nil {
		return 0, fmt.Errorf("postgres: the service's login: %w", err)
	}
	cfg, err := pgx.ParseConfig(logins.Migrate)
	if err != nil {
		return 0, fmt.Errorf("postgres: the migrate login: %w", err)
	}
	conn, err := lockMigrations(ctx, cfg)
	if err != nil {
		return 0, err
	}
	defer conn.Close(context.WithoutCancel(ctx)) // and so unlock
	if err := prepare(ctx, conn, module, service.User); err != nil {
		return 0, fmt.Errorf("postgres: module %s: %w", module, err)
	}
	if err := migrateRiver(ctx, logins.Migrate, module); err != nil {
		return 0, err
	}
	n, err := migrateStore(ctx, cfg, module, migrations)
	if err != nil {
		return n, err
	}
	if err := keepTenantsApart(ctx, cfg, module, tables); err != nil {
		return n, fmt.Errorf("postgres: module %s: %w", module, err)
	}
	return n, nil
}

// lockMigrations connects as cfg says and waits until no other process
// migrates the database: several instances may each run cmd/migrate as they
// start. The lock is the connection's, held until it is closed. It is
// asked for again and again, not waited for, since a statement waiting on
// the server would block a migration's CREATE INDEX CONCURRENTLY.
func lockMigrations(ctx context.Context, cfg *pgx.ConnConfig) (*pgx.Conn, error) {
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("postgres: connect: %w", err)
	}
	for {
		var locked bool
		err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtext('platform/postgres migrations'))").Scan(&locked)
		if err == nil && locked {
			return conn, nil
		}
		if err == nil {
			select {
			case <-time.After(200 * time.Millisecond):
				continue
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
		return nil, errors.Join(fmt.Errorf("postgres: wait for another migration of the database to end: %w", err), conn.Close(context.WithoutCancel(ctx)))
	}
}

// Tables are what a module's store declares of its tables that the
// tenant policy does not keep apart, each with why (its GlobalTables and
// CrossTenantTables), with tenancy.
type Tables struct {
	// Global are the tables of no tenant: a registry of tenants, a
	// catalogue every tenant shares. They have no tenant column.
	Global map[string]string
	// CrossTenant are the tables whose rows each name a tenant, in the
	// tenant column, and that are read across tenants, by what a query is
	// given: memberships, listed by account. They have the column, and no
	// policy.
	CrossTenant map[string]string
}

// keepTenantsApart enforces tenancy on module m's tables, as m's role.
func keepTenantsApart(ctx context.Context, cfg *pgx.ConnConfig, module string, tables Tables) error {
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close(ctx)
	if err := actAs(ctx, conn, module); err != nil {
		return err
	}
	return enforceTenancy(ctx, conn, module, tables)
}

// migrateStore applies migrations in module m's schema, as m's role, and
// returns how many it applied. With tenancy, its connections work across
// every tenant: a migration that changes data changes every tenant's.
func migrateStore(ctx context.Context, cfg *pgx.ConnConfig, module string, migrations fs.FS) (int, error) {
	if migrations == nil {
		return 0, nil
	}
	db := stdlib.OpenDB(*cfg, stdlib.OptionAfterConnect(func(ctx context.Context, conn *pgx.Conn) error {
		if err := actAs(ctx, conn, module); err != nil {
			return err
		}
		return migrating(ctx, conn)
	}))
	defer db.Close()
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return 0, fmt.Errorf("postgres: %w", err)
	}
	p, err := goose.NewProvider(goose.DialectPostgres, db, migrations, goose.WithSessionLocker(locker))
	if errors.Is(err, goose.ErrNoMigrations) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("postgres: module %s: %w", module, err)
	}
	pending, err := p.HasPending(ctx)
	if err != nil {
		return 0, fmt.Errorf("postgres: migrate module %s: %w", module, err)
	}
	if !pending {
		return 0, nil
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return 0, fmt.Errorf("postgres: connect: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if err := actAs(ctx, conn, module); err != nil {
		return 0, err
	}
	applied := 0
	err = acrossTenants(ctx, conn, module, func() error {
		results, err := p.Up(ctx)
		applied = len(results)
		return err
	})
	if err != nil {
		return applied, fmt.Errorf("postgres: migrate module %s: %w", module, err)
	}
	return applied, nil
}

// migrateRiver brings River's tables in module m's schema up to date, as
// m's role, on the migrate login's url.
func migrateRiver(ctx context.Context, url, module string) error {
	pool, err := open(ctx, url, false, Uses{Requests: true})
	if err != nil {
		return err
	}
	defer pool.Close()
	db := pool.Module(module)
	ctx = db.Bind(ctx)
	m, err := rivermigrate.New(riverpgxv5.New(db.Pool()), &rivermigrate.Config{
		Schema: module,
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		return fmt.Errorf("postgres: module %s: river: %w", module, err)
	}
	if _, err := m.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("postgres: module %s: river: %w", module, err)
	}
	return nil
}

// prepare creates module m's role, schema, outbox and received_messages tables if missing, lets
// the connecting (migrate) login and the service's login act as that role,
// and checks the service's login.
func prepare(ctx context.Context, conn *pgx.Conn, module, service string) error {
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		// Roles are shared by the whole server: create them one at a time.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('platform/postgres'))"); err != nil {
			return err
		}
		var (
			db, login string
			version   int
		)
		err := tx.QueryRow(ctx, "SELECT current_database(), session_user, current_setting('server_version_num')::int").Scan(&db, &login, &version)
		if err != nil {
			return err
		}
		if version < 160000 {
			return fmt.Errorf("PostgreSQL %d.%d: the service's login acts as the module roles without inheriting their rights, which needs PostgreSQL 16 or later",
				version/10000, version%10000)
		}
		if err := serviceLoginExists(ctx, tx, service, login); err != nil {
			return err
		}
		role := Role(db, module)
		if len(role) > maxIdentifier || len(module) > maxIdentifier {
			return fmt.Errorf("role %s is longer than %d bytes: shorten the database or module name", role, maxIdentifier)
		}
		if err := prepareTenancy(ctx, tx, db); err != nil {
			return err
		}
		if err := checkExtensions(ctx, tx, Extensions()); err != nil {
			return err
		}
		var found bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", role).Scan(&found); err != nil {
			return err
		}
		r, s := pgx.Identifier{role}.Sanitize(), pgx.Identifier{module}.Sanitize()
		var stmts []string
		if !found {
			stmts = append(stmts, "CREATE ROLE "+r+" NOLOGIN")
		}
		stmts = append(stmts,
			// Both logins may act as the role, and neither inherits its rights.
			"GRANT "+r+" TO CURRENT_USER WITH INHERIT FALSE, SET TRUE",
			"GRANT "+r+" TO "+pgx.Identifier{service}.Sanitize()+" WITH INHERIT FALSE, SET TRUE",
			"CREATE SCHEMA IF NOT EXISTS "+s+" AUTHORIZATION "+r,
			"SET LOCAL ROLE "+r)
		run := func(stmt string) error {
			if _, err := tx.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("%s: %w", stmt, err)
			}
			return nil
		}
		for _, stmt := range stmts {
			if err := run(stmt); err != nil {
				return err
			}
		}
		// Each made only when it is missing: ALTER TABLE and CREATE INDEX
		// lock their table even to find they have nothing to do, and a
		// running service's publishes would wait behind them.
		ensure := func(kind, name, stmt string) error {
			query, args := "SELECT to_regclass($1) IS NULL", []any{pgx.Identifier{module, name}.Sanitize()}
			if kind == "column" {
				query = "SELECT NOT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass($1) AND attname = $2 AND NOT attisdropped) AND to_regclass($1) IS NOT NULL"
				table, column, _ := strings.Cut(name, ".")
				args = []any{pgx.Identifier{module, table}.Sanitize(), column}
			}
			var missing bool
			if err := tx.QueryRow(ctx, query, args...).Scan(&missing); err != nil || !missing {
				return err
			}
			return run(stmt)
		}
		for _, o := range []struct{ kind, name, stmt string }{
			{"table", "outbox", "CREATE TABLE " + s + ".outbox (" +
				"id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, " +
				"event text NOT NULL, " +
				"payload jsonb NOT NULL, " +
				"trace_context jsonb NOT NULL DEFAULT '{}', " +
				"carried jsonb NOT NULL DEFAULT '{}', " +
				"recorded_at timestamptz NOT NULL DEFAULT now(), " +
				"attempts integer NOT NULL DEFAULT 0, " +
				"retry_at timestamptz NOT NULL DEFAULT '-infinity', " +
				"last_error text)"},
			// An outbox made before events carried their tenant and origin.
			{"column", "outbox.carried", "ALTER TABLE " + s + ".outbox ADD COLUMN carried jsonb NOT NULL DEFAULT '{}'"},
			// An outbox made before a failed delivery waited to be tried again.
			{"column", "outbox.attempts", "ALTER TABLE " + s + ".outbox ADD COLUMN attempts integer NOT NULL DEFAULT 0"},
			{"column", "outbox.retry_at", "ALTER TABLE " + s + ".outbox ADD COLUMN retry_at timestamptz NOT NULL DEFAULT '-infinity'"},
			{"column", "outbox.last_error", "ALTER TABLE " + s + ".outbox ADD COLUMN last_error text"},
			// The messages from outside the module handled (Once).
			{"table", Received, "CREATE TABLE " + s + "." + Received + " (" +
				"consumer text NOT NULL, " +
				"id text NOT NULL, " +
				"received_at timestamptz NOT NULL DEFAULT now(), " +
				"PRIMARY KEY (consumer, id))"},
			{"index", "received_messages_by_age", "CREATE INDEX received_messages_by_age ON " + s + "." + Received + " (consumer, received_at)"},
			// The uses each key had in its current window (Limits).
			{"table", LimitCounts, "CREATE TABLE " + s + "." + LimitCounts + " (" +
				"key text PRIMARY KEY, " +
				"used integer NOT NULL, " +
				"window_end timestamptz NOT NULL)"},
			{"index", "rate_limit_counts_by_end", "CREATE INDEX rate_limit_counts_by_end ON " + s + "." + LimitCounts + " (window_end)"},
			// When each periodic job was last due (package jobqueue).
			{"table", JobSchedule, "CREATE TABLE " + s + "." + JobSchedule + " (" +
				"kind text PRIMARY KEY, " +
				"due_at timestamptz NOT NULL)"},
		} {
			if err := ensure(o.kind, o.name, o.stmt); err != nil {
				return err
			}
		}
		return checkLogin(ctx, tx, service)
	})
}

// serviceLoginExists checks that the service's login exists and is not the
// migrate login.
func serviceLoginExists(ctx context.Context, tx pgx.Tx, service, login string) error {
	if service == "" {
		return errors.New("the service's login (DATABASE_URL) names no user")
	}
	if service == login {
		return fmt.Errorf("the migrate login and the service's login are both %s: the service's login has no rights of its own, so cmd/migrate needs a login of its own (MIGRATE_DATABASE_URL)", login)
	}
	var found bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1 AND rolcanlogin)", service).Scan(&found); err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the service's login %s does not exist: create it with CREATE ROLE %s LOGIN PASSWORD '...', and nothing more",
			service, pgx.Identifier{service}.Sanitize())
	}
	return nil
}

// checkLogin refuses a service login (login; the session's, when "") with
// rights of its own: a superuser, BYPASSRLS, CREATEROLE, CREATEDB or
// REPLICATION; CREATE on the database; an object it owns; a role it
// inherits, administers, or acts as other than this database's module
// roles; membership of the migrate logins' group; a privilege granted to
// it, not to PUBLIC (USAGE on the extensions' schema, which every role has,
// is PUBLIC's), beyond CONNECT and TEMPORARY on the database. Acting as
// nothing but module roles, it can do nothing once it leaves one (RESET
// ROLE).
func checkLogin(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, login string) error {
	var (
		name, group                                  string
		super, bypass, createRole, createDB, replica bool
		createIn, owns, migrator                     bool
		roles, granted                               []string
	)
	err := q.QueryRow(ctx, `
		SELECT r.rolname, current_database() || $2, r.rolsuper, r.rolbypassrls, r.rolcreaterole, r.rolcreatedb, r.rolreplication,
			has_database_privilege(r.oid, current_database(), 'CREATE'),
			EXISTS (SELECT 1 FROM pg_namespace WHERE nspowner = r.oid) OR EXISTS (SELECT 1 FROM pg_class WHERE relowner = r.oid)
				OR EXISTS (SELECT 1 FROM pg_proc WHERE proowner = r.oid),
			coalesce(to_regrole(current_database() || $2) IS NOT NULL AND pg_has_role(r.oid, current_database() || $2, 'MEMBER'), false),
			coalesce((SELECT array_agg(format('%s (%s)', g.rolname, concat_ws(', ',
					CASE WHEN g.rolname = current_database() || $2 THEN 'the migrate group' END,
					CASE WHEN NOT starts_with(g.rolname, current_database() || '_') THEN 'not this database''s' END,
					CASE WHEN g.rolcanlogin THEN 'a login' END, CASE WHEN g.rolsuper THEN 'a superuser' END,
					CASE WHEN g.rolbypassrls THEN 'BYPASSRLS' END,
					CASE WHEN m.inherit_option THEN 'inherited' END, CASE WHEN m.admin_option THEN 'with ADMIN' END))
					ORDER BY g.rolname) FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid
				WHERE m.member = r.oid AND (m.inherit_option OR m.admin_option OR g.rolcanlogin OR g.rolsuper OR g.rolbypassrls
					OR NOT starts_with(g.rolname, current_database() || '_') OR g.rolname = current_database() || $2)), '{}'),
			coalesce((SELECT array_agg(DISTINCT what ORDER BY what) FROM (
				SELECT format('%s on schema %I', a.privilege_type, n.nspname) FROM pg_namespace n, aclexplode(n.nspacl) a WHERE a.grantee = r.oid
				UNION ALL SELECT format('%s on %s', a.privilege_type, c.oid::regclass) FROM pg_class c, aclexplode(c.relacl) a WHERE a.grantee = r.oid
				UNION ALL SELECT format('%s on column %s of %s', a.privilege_type, quote_ident(t.attname), t.attrelid::regclass)
					FROM pg_attribute t, aclexplode(t.attacl) a WHERE a.grantee = r.oid
				UNION ALL SELECT format('%s on function %s', a.privilege_type, f.oid::regprocedure) FROM pg_proc f, aclexplode(f.proacl) a WHERE a.grantee = r.oid
				UNION ALL SELECT format('%s on type %s', a.privilege_type, y.oid::regtype) FROM pg_type y, aclexplode(y.typacl) a WHERE a.grantee = r.oid
				UNION ALL SELECT format('%s on the database', a.privilege_type) FROM pg_database d, aclexplode(d.datacl) a
					WHERE d.datname = current_database() AND a.grantee = r.oid AND a.privilege_type NOT IN ('CONNECT', 'TEMPORARY')
				UNION ALL SELECT 'default privileges' FROM pg_default_acl d, aclexplode(d.defaclacl) a WHERE a.grantee = r.oid
			) granted(what)), '{}')
		FROM pg_roles r WHERE r.rolname = CASE WHEN $1 = '' THEN session_user ELSE $1 END`, login, migrateGroupSuffix).
		Scan(&name, &group, &super, &bypass, &createRole, &createDB, &replica, &createIn, &owns, &migrator, &roles, &granted)
	if err != nil {
		return fmt.Errorf("check the service's login: %w", err)
	}
	var has []string
	for _, c := range []struct {
		bad  bool
		what string
	}{
		{super, "is a superuser"}, {bypass, "has BYPASSRLS"}, {createRole, "has CREATEROLE"}, {createDB, "has CREATEDB"},
		{replica, "has REPLICATION"}, {createIn, "may create schemas in the database"}, {owns, "owns objects in the database"},
		{migrator, "is a migrate login (a member of " + group + ")"},
		{len(roles) > 0, "has memberships beyond acting as a module role (SET only, granted by cmd/migrate): " + strings.Join(roles, "; ")},
		{len(granted) > 0, "was granted privileges of its own: " + strings.Join(granted, "; ")},
	} {
		if c.bad {
			has = append(has, c.what)
		}
	}
	if len(has) > 0 {
		return fmt.Errorf("the service's login %s has rights of its own: it %s. It acts only as the module roles cmd/migrate grants it, so that SQL leaving a module's role can do nothing; use a login made with CREATE ROLE %s LOGIN PASSWORD '...', and nothing more",
			name, strings.Join(has, "; it "), pgx.Identifier{name}.Sanitize())
	}
	return nil
}

// actAs makes conn, a connection of its own (a migration's), act as module
// m: its role, and its schema then the extensions' as its search path.
func actAs(ctx context.Context, conn *pgx.Conn, module string) error {
	if err := checkout(ctx, conn, module, session{}); err != nil {
		return fmt.Errorf("act as module %s (has cmd/migrate run?): %w", module, err)
	}
	return nil
}

// Querier runs queries: a module's handle, or a transaction on it. sqlc's
// generated code runs on one.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	// CopyFrom and SendBatch run sqlc's :copyfrom and :batch queries.
	CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, rows pgx.CopyFromSource) (int64, error)
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// txKey is the context key of a module's transaction: one per module, so
// another module's transaction in ctx is never used.
type txKey struct {
	pool   *pgxpool.Pool
	module string
}

func keyOf(db *DB) txKey { return txKey{pool: db.pool, module: db.module} }

// txState is a transaction Tx.Do began, and the session its connection was
// set to: with tenancy, the tenant of the context it began with.
type txState struct {
	tx       pgx.Tx
	session  session
	recorded *bool // an event was enqueued in it: wake the relay once it commits
}

// Tx runs functions as transactions of one module. It implements the
// module's app.Tx port.
type Tx struct {
	db *DB
}

// NewTx returns the Tx of db, a module's handle.
func NewTx(db *DB) *Tx {
	return &Tx{db: db}
}

// Do runs fn in a transaction: the queries run on DB(ctx, db) and the events
// enqueued with fn's ctx commit when fn returns nil, and roll back when it
// fails. Inside another Do of the same module, it joins that transaction.
//
// With tenancy, the transaction stays in the tenant of the ctx it began
// with: joining it, or running a query in it, with a ctx for another tenant
// is an error. Work over several tenants runs one transaction per tenant.
//
// A mode ctx asks for (txmode.With) begins the transaction with that
// isolation, or read only; fn's ctx asks for none, so another module's
// transactions fn begins have the default. Joining a transaction, ctx asks
// for no mode: a transaction's is set when it begins.
func (t *Tx) Do(ctx context.Context, fn func(ctx context.Context) error) error {
	mode, hasMode := txmode.From(ctx)
	if hasMode {
		ctx = txmode.With(ctx, txmode.Mode{})
	}
	if st, ok := ctx.Value(keyOf(t.db)).(txState); ok {
		if s := sessionOf(ctx); s != st.session {
			return errOtherSession(st.session, s)
		}
		if hasMode {
			return fmt.Errorf("postgres: a Tx.Do asking for %+v joins a transaction begun already: ask for it in the outermost Do, which begins the transaction", mode)
		}
		return fn(ctx)
	}
	s := sessionOf(ctx)
	opts, err := txOptions(mode)
	if err != nil {
		return err
	}
	ctx, release, err := t.db.hold(ctx)
	if err != nil {
		return err
	}
	defer release()
	recorded := false
	err = pgx.BeginTxFunc(ctx, t.db, opts, func(tx pgx.Tx) error {
		if mode.StatementTimeout > 0 {
			if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL statement_timeout = %d", mode.StatementTimeout.Milliseconds())); err != nil {
				return fmt.Errorf("postgres: the transaction's statement timeout: %w", err)
			}
		}
		return fn(context.WithValue(ctx, keyOf(t.db), txState{tx: tx, session: s, recorded: &recorded}))
	})
	if err == nil && recorded && t.db.w != nil {
		t.db.w.wake(t.db.module)
	}
	return err
}

// txOptions are the options of a transaction begun in mode.
func txOptions(mode txmode.Mode) (pgx.TxOptions, error) {
	var opts pgx.TxOptions
	switch mode.Isolation {
	case txmode.ReadCommitted:
	case txmode.RepeatableRead:
		opts.IsoLevel = pgx.RepeatableRead
	case txmode.Serializable:
		opts.IsoLevel = pgx.Serializable
	default:
		return opts, fmt.Errorf("postgres: isolation %q: use a txmode constant", mode.Isolation)
	}
	if mode.ReadOnly {
		opts.AccessMode = pgx.ReadOnly
	}
	return opts, nil
}

// On returns the transaction of db that ctx carries, inside Tx.Do, or db
// itself. Another module's transaction in ctx is never used. With tenancy,
// a ctx for another tenant than the transaction's gets a Querier whose
// every query fails.
func On(ctx context.Context, db *DB) Querier {
	st, ok := ctx.Value(keyOf(db)).(txState)
	if !ok {
		return db
	}
	if s := sessionOf(ctx); s != st.session {
		return refused{errOtherSession(st.session, s)}
	}
	return st.tx
}

// TxOf returns the transaction of db that ctx carries, inside Tx.Do.
func TxOf(ctx context.Context, db *DB) (pgx.Tx, bool) {
	st, ok := ctx.Value(keyOf(db)).(txState)
	return st.tx, ok
}

func errOtherSession(began, now session) error {
	return fmt.Errorf("postgres: a query for %s in a transaction begun for %s: a transaction stays in the tenant it began in; run one per tenant", now, began)
}

// refused is a Querier whose every query fails with err.
type refused struct{ err error }

func (r refused) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, r.err
}

func (r refused) Query(context.Context, string, ...any) (pgx.Rows, error) { return nil, r.err }

func (r refused) QueryRow(context.Context, string, ...any) pgx.Row { return refusedRow(r) }

func (r refused) CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error) {
	return 0, r.err
}

func (r refused) SendBatch(_ context.Context, b *pgx.Batch) pgx.BatchResults {
	return pgx.FailedBatchResults(b, r.err)
}

type refusedRow struct{ err error }

func (r refusedRow) Scan(...any) error { return r.err }

// Enqueue records event, named name, in the outbox of db's module, as JSON,
// with ctx's trace context, which its delivery continues, and, with
// tenancy, ctx's tenant and who started the work (CarriedBy), which its
// delivery restores. Inside Tx.Do it is part of the transaction: it is
// published only if the transaction commits.
func Enqueue(ctx context.Context, db *DB, name string, event any) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("outbox: encode %s: %w", name, err)
	}
	carried, err := json.Marshal(CarriedBy(ctx))
	if err != nil {
		return fmt.Errorf("outbox: encode %s: %w", name, err)
	}
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	q := On(ctx, db)
	_, err = q.Exec(ctx, "INSERT INTO outbox (event, payload, trace_context, carried) VALUES ($1, $2, $3, $4)",
		name, payload, map[string]string(carrier), carried)
	st, inTx := ctx.Value(keyOf(db)).(txState)
	if err == nil && (!inTx || !*st.recorded) {
		// Sent when the event commits: the relays' listener, in whichever
		// process, wakes the module's relay. Once per transaction is
		// enough, however many events it records.
		_, err = q.Exec(ctx, "SELECT pg_notify($1, $2)", outboxChannel, db.module)
	}
	if err == nil {
		switch {
		case inTx:
			*st.recorded = true
		case db.w != nil:
			db.w.wake(db.module)
		}
	}
	if err != nil {
		return fmt.Errorf("outbox: record %s: %w", name, err)
	}
	return nil
}

// Received is the platform's table, in every module's schema, of the
// messages from outside the module it handled (Once): by consumer and ID,
// for ReceivedFor.
const Received = "received_messages"

// ReceivedFor is how long Once remembers a message it handled: a broker
// delivering it again later than that has it handled again. Brokers
// redeliver within minutes or hours, after an acknowledgement is lost.
const ReceivedFor = 7 * 24 * time.Hour

// receivedPrune is how many expired rows of a consumer Once deletes each
// time it records a message, which keeps the table to about ReceivedFor of
// messages without a job of its own.
const receivedPrune = 100

// Once runs a module's work once per message from outside it: it
// implements the module's app.Once port.
type Once struct {
	db *DB
	tx *Tx
}

// NewOnce returns the Once of db, a module's handle.
func NewOnce(db *DB) *Once {
	return &Once{db: db, tx: NewTx(db)}
}

// Do runs fn, in one transaction (or the one ctx carries) with recording
// message id as handled by consumer, unless it was recorded already: then
// it returns nil and fn does not run. fn's ctx carries id (delivery.ID).
// When fn fails, nothing is recorded, and the message is handled again
// when it is delivered again. consumer names what handles the message (a
// subscription, a queue), so two consumers of one message each handle it;
// an ID is unique among a consumer's messages, across every tenant.
func (o *Once) Do(ctx context.Context, consumer, id string, fn func(ctx context.Context) error) error {
	if consumer == "" || id == "" {
		return fmt.Errorf("postgres: Once.Do needs a consumer and a message ID (consumer %q, ID %q)", consumer, id)
	}
	return o.tx.Do(ctx, func(ctx context.Context) error {
		q := On(ctx, o.db)
		tag, err := q.Exec(ctx, "INSERT INTO "+Received+" (consumer, id) VALUES ($1, $2) ON CONFLICT DO NOTHING", consumer, id)
		if err != nil {
			return fmt.Errorf("postgres: record message %s of %s: %w", id, consumer, err)
		}
		if tag.RowsAffected() == 0 {
			return nil // handled already
		}
		// Rows another transaction is deleting are its own to delete: waiting
		// for them would be waiting for its handler.
		if _, err := q.Exec(ctx, "DELETE FROM "+Received+" WHERE (consumer, id) IN (SELECT consumer, id FROM "+Received+
			" WHERE consumer = $1 AND received_at < now() - make_interval(secs => $2) LIMIT $3 FOR UPDATE SKIP LOCKED)",
			consumer, ReceivedFor.Seconds(), receivedPrune); err != nil {
			return fmt.Errorf("postgres: forget old messages of %s: %w", consumer, err)
		}
		return fn(delivery.With(ctx, id))
	})
}

// JobSchedule is the platform's table, in every module's schema, of when
// each of the module's periodic jobs was last due: so one runs on time
// however often the service restarts (package jobqueue).
const JobSchedule = "job_schedule"

// LimitCounts is the platform's table, in every module's schema, of how
// many uses each key had in its current window (Limits).
const LimitCounts = "rate_limit_counts"

// limitsPrune is how many keys whose window ended over an hour ago Take
// deletes each time it counts, which keeps the table to the keys in use.
const limitsPrune = 100

// Limits counts the uses of a module's keys (a client address, an API key)
// within a window, across every instance of the service: it implements the
// module's app.Limits port.
type Limits struct {
	db *DB
}

// NewLimits returns the Limits of db, a module's handle.
func NewLimits(db *DB) *Limits {
	return &Limits{db: db}
}

// Take counts one use of key in its current window of length window,
// aligned to the clock (UTC), and reports whether it is within limit; when
// it is not, retryAfter is how long until the window ends. It counts at
// once, outside any transaction ctx carries, so a use that ends in a
// rolled-back transaction (a failed attempt) still counts. Give each limit
// keys of its own ("failed-key:" + address), always with one window.
func (l *Limits) Take(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, retryAfter time.Duration, err error) {
	if key == "" || limit < 1 || window < time.Second {
		return false, 0, fmt.Errorf("postgres: Limits.Take(%q, %d, %s): give a key, a limit of 1 or more and a window of 1s or more", key, limit, window)
	}
	var used int
	var left float64
	err = l.db.QueryRow(ctx, `
		INSERT INTO `+LimitCounts+` AS r (key, used, window_end)
		VALUES ($1, 1, to_timestamp((floor(extract(epoch FROM now()) / $2) + 1) * $2))
		ON CONFLICT (key) DO UPDATE SET
			used = CASE WHEN r.window_end = excluded.window_end THEN r.used + 1 ELSE 1 END,
			window_end = excluded.window_end
		RETURNING used, extract(epoch FROM window_end - now())::float8`,
		key, window.Seconds()).Scan(&used, &left)
	if err != nil {
		return false, 0, fmt.Errorf("postgres: count a use of %s: %w", key, err)
	}
	// A row another transaction holds is being counted again, and so is to
	// keep, or being deleted already.
	if _, err := l.db.Exec(ctx, "DELETE FROM "+LimitCounts+" WHERE key IN (SELECT key FROM "+LimitCounts+
		" WHERE window_end < now() - interval '1 hour' LIMIT $1 FOR UPDATE SKIP LOCKED)", limitsPrune); err != nil {
		return false, 0, fmt.Errorf("postgres: forget ended windows: %w", err)
	}
	if used <= limit {
		return true, 0, nil
	}
	return false, time.Duration(left * float64(time.Second)), nil
}

// RelayInterval is how often Relay looks for recorded events while it
// finds some; finding none, it waits twice as long each time, up to
// RelayMaxInterval. An event its module commits in this process wakes it
// at once.
const (
	RelayInterval    = 500 * time.Millisecond
	RelayMaxInterval = 2 * time.Second
)

const relayBatch = 100

// RelayAttempts is how many times Relay tries to deliver an event before it
// parks it. After a failed delivery the event waits before it is tried
// again, twice as long each time, from relayRetryFirst up to relayRetryMost,
// and the events after it wait with it: an event that keeps failing is
// parked after about two hours.
const (
	RelayAttempts   = 20
	relayRetryFirst = time.Second
	relayRetryMost  = 10 * time.Minute
)

// Relay hands the events recorded in the outbox of db's module to deliver,
// with their outbox ID, in the order they were recorded, and deletes each one delivered, until ctx
// is done. Each is delivered with the context it was recorded in restored:
// its trace and, with tenancy, its tenant and origin. Only one Relay per module delivers at a time, across every
// instance of the service. An event whose delivery fails stays, with its
// error (last_error), and is handed over again after a wait that doubles each
// time, the events after it waiting with it, so they keep their order:
// delivery is at least once. After RelayAttempts failures the event is
// parked: it stays in the outbox, logged at ERROR and counted in
// outbox.parked, and the events after it go on. Resetting its attempts
// (UPDATE <module>.outbox SET attempts = 0, retry_at = '-infinity' WHERE
// id = …) hands it over again.
func Relay(ctx context.Context, db *DB, logger *slog.Logger, deliver func(ctx context.Context, id int64, event string, payload []byte) error) error {
	ctx = Background(ctx)
	unmeasure, err := measureOutbox(ctx, db)
	if err != nil {
		return fmt.Errorf("outbox: metrics: %w", err)
	}
	defer func() {
		if err := unmeasure(); err != nil {
			otel.Handle(err)
		}
	}()
	var wake chan struct{}
	if db.w != nil {
		wake = db.w.of(db.module)
		if db.w.conn != nil {
			db.w.once.Do(func() { go db.w.listen(ctx, logger) }) // every relay runs until the process stops
		}
	}
	wait := RelayInterval
	for ctx.Err() == nil { // a wake may be ready as well as ctx's end: ctx wins
		found := false
		for ctx.Err() == nil { // events may be left once ctx is done: they wait for the next start
			n, more, err := relayOnce(ctx, db, deliver)
			if err != nil {
				if ctx.Err() == nil {
					logger.ErrorContext(ctx, "outbox relay", "error", err)
				}
				found = true // a failure retries at the short interval
				break
			}
			found = found || n > 0
			if !more {
				break
			}
		}
		ceiling := RelayMaxInterval
		if db.w != nil {
			ceiling = time.Duration(db.w.maxWait.Load())
		}
		if found {
			wait = RelayInterval
		} else {
			wait = min(2*wait, ceiling)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-wake:
			wait = RelayInterval / 2 // the next wait after an empty look is RelayInterval
		case <-timer.C:
		}
		timer.Stop()
	}
	return nil
}

// relayStatement bounds each of a round's own statements, and relayRound
// how long a round goes on delivering: what it delivered is then deleted,
// and the next round takes the rest. However slow the deliveries are, each
// round keeps what it did. relayFinish is how long the delivery under way
// when the service stops has to finish, before it is cut short: that is no
// failure, so it does not look like one.
const (
	relayStatement = 10 * time.Second
	relayRound     = 5 * time.Second
	relayFinish    = 5 * time.Second
)

// relayOnce delivers up to relayBatch events, for about relayRound, and
// deletes those delivered; more reports whether it left some it could
// deliver at once.
func relayOnce(ctx context.Context, db *DB, deliver func(ctx context.Context, id int64, event string, payload []byte) error) (n int, more bool, err error) {
	// Finish the round's bookkeeping even when ctx ends during delivery, and
	// keep the polling out of the traces.
	own := context.WithValue(context.WithoutCancel(ctx), untraced{}, true)
	statement := func(fn func(ctx context.Context) error) error {
		ctx, cancel := context.WithTimeout(own, relayStatement)
		defer cancel()
		return fn(ctx)
	}
	// An empty outbox, the usual case, costs one statement, not a
	// transaction.
	var pending bool
	if err := statement(func(ctx context.Context) error {
		return db.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM outbox WHERE attempts < $1 AND retry_at <= now())", RelayAttempts).Scan(&pending)
	}); err != nil || !pending {
		return 0, false, err
	}
	// The round's transaction holds a connection while each delivery takes
	// another.
	ctx, release, err := db.hold(ctx)
	if err != nil {
		return 0, false, err
	}
	defer release()
	var tx pgx.Tx
	if err := statement(func(ctx context.Context) (err error) { tx, err = db.Begin(ctx); return err }); err != nil {
		return 0, false, err
	}
	committed := false
	defer func() {
		if !committed {
			err = errors.Join(err, statement(tx.Rollback))
		}
	}()
	var mine bool
	if err := statement(func(ctx context.Context) error {
		return tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(hashtext(current_schema() || '.outbox'))").Scan(&mine)
	}); err != nil || !mine {
		return 0, false, err
	}
	type record struct {
		id       int64
		event    string
		payload  []byte
		trace    map[string]string
		carried  []byte
		attempts int
		due      bool // not waiting to be tried again
	}
	var records []record
	if err := statement(func(ctx context.Context) error {
		rows, err := tx.Query(ctx, "SELECT id, event, payload, trace_context, carried, attempts, retry_at <= now() FROM outbox "+
			"WHERE attempts < $1 ORDER BY id LIMIT $2", RelayAttempts, relayBatch)
		if err != nil {
			return err
		}
		records, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (record, error) {
			var rec record
			err := r.Scan(&rec.id, &rec.event, &rec.payload, &rec.trace, &rec.carried, &rec.attempts, &rec.due)
			return rec, err
		})
		return err
	}); err != nil {
		return 0, false, err
	}
	var (
		delivered  []int64
		deliverErr error
		failed     *record
		waiting    bool
	)
	delivering, stopDelivering := outlasting(ctx, relayFinish)
	defer stopDelivering()
	for end := time.Now().Add(relayRound); len(delivered) < len(records) && ctx.Err() == nil; {
		rec := records[len(delivered)]
		if !rec.due {
			waiting = true
			break // it waits to be tried again, and those after it with it
		}
		if deliverErr = deliverTraced(delivering, rec.id, rec.event, rec.payload, rec.trace, rec.carried, deliver); deliverErr != nil {
			deliverErr = fmt.Errorf("deliver %s (outbox id %d): %w", rec.event, rec.id, deliverErr)
			if delivering.Err() == nil { // not cut short as the service stops
				failed = &rec
			}
			break
		}
		delivered = append(delivered, rec.id)
		if time.Now().After(end) {
			break
		}
	}
	if len(delivered) > 0 {
		if err := statement(func(ctx context.Context) error {
			_, err := tx.Exec(ctx, "DELETE FROM outbox WHERE id = ANY($1)", delivered)
			return err
		}); err != nil {
			return 0, false, err
		}
	}
	if failed != nil {
		attempts := failed.attempts + 1
		if err := statement(func(ctx context.Context) error {
			_, err := tx.Exec(ctx, "UPDATE outbox SET attempts = $2, last_error = $3, retry_at = now() + $4::interval WHERE id = $1",
				failed.id, attempts, deliverErr.Error(), relayRetryAfter(attempts))
			return err
		}); err != nil {
			return 0, false, err
		}
		if attempts >= RelayAttempts {
			deliverErr = fmt.Errorf("%w; parked after %d attempts: it stays in the outbox, and the events after it go on", deliverErr, attempts)
		} else {
			deliverErr = fmt.Errorf("%w; tried again in %s, the events after it waiting", deliverErr, relayRetryAfter(attempts))
		}
	}
	committed = true // a failed commit leaves nothing to roll back
	if err := statement(tx.Commit); err != nil {
		return 0, false, err
	}
	more = ctx.Err() == nil && !waiting && (len(delivered) == relayBatch || (deliverErr == nil && len(delivered) < len(records)))
	return len(delivered), more, deliverErr
}

// relayRetryAfter is how long an event that failed attempts times waits to
// be tried again.
func relayRetryAfter(attempts int) time.Duration {
	wait := relayRetryFirst
	for range attempts - 1 {
		if wait *= 2; wait >= relayRetryMost {
			return relayRetryMost
		}
	}
	return wait
}

// outlasting returns ctx for work that may go on for d once ctx is done, and
// what releases it.
func outlasting(ctx context.Context, d time.Duration) (context.Context, func()) {
	longer, cancel := context.WithCancel(context.WithoutCancel(ctx))
	unhook := context.AfterFunc(ctx, func() {
		select {
		case <-time.After(d):
			cancel()
		case <-longer.Done():
		}
	})
	return longer, func() { unhook(); cancel() }
}

// deliverTraced delivers one recorded event in a span that continues the
// trace it was recorded in, with what it carried restored.
func deliverTraced(ctx context.Context, id int64, event string, payload []byte, carrier map[string]string, carried []byte, deliver func(ctx context.Context, id int64, event string, payload []byte) error) error {
	ctx = otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier(carrier))
	ctx, span := otel.Tracer(tracerName).Start(ctx, "outbox deliver "+event,
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(semconv.MessagingDestinationName(event)))
	defer span.End()
	var c Carried
	err := json.Unmarshal(carried, &c)
	if err == nil {
		ctx, err = restore(ctx, c)
	}
	if err == nil {
		err = deliver(ctx, id, event, payload)
	} else {
		err = fmt.Errorf("restore what the event carried: %w", err)
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	return err
}

// untraced marks a context whose queries are not traced: the pool's own
// setup, the relay's polling, and the job queue's (Untraced).
type untraced struct{}

// Untraced returns ctx for the platform's own polling, whose queries would
// each be a trace of their own; Traced returns ctx for the work it finds.
func Untraced(ctx context.Context) context.Context { return context.WithValue(ctx, untraced{}, true) }

// Traced undoes Untraced.
func Traced(ctx context.Context) context.Context { return context.WithValue(ctx, untraced{}, false) }

type spanKey struct{}

// queryTracer records each query of a module as a span.
type queryTracer struct{}

var sqlcName = regexp.MustCompile(`^-- name: (\w+)`)

func (q queryTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(untraced{}) == true {
		return ctx
	}
	module, _ := ctx.Value(moduleKey{}).(string)
	name := "query"
	if m := sqlcName.FindStringSubmatch(data.SQL); m != nil {
		name = m[1]
	}
	ctx, span := otel.Tracer(tracerName).Start(ctx, name,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemNamePostgreSQL,
			semconv.DBNamespace(module),
			semconv.DBQueryText(data.SQL),
		))
	return context.WithValue(ctx, spanKey{}, span)
}

func (q queryTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	span, ok := ctx.Value(spanKey{}).(trace.Span)
	if !ok {
		return
	}
	if data.Err != nil {
		span.RecordError(data.Err)
		span.SetStatus(codes.Error, data.Err.Error())
	}
	span.End()
}
