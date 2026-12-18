//go:build tenancy

package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/caller"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant"
)

// The service keeps tenants apart (scaffold enable tenancy), in the
// database. Every table of a module with the tenant column has the tenant
// policy, enabled and forced (a module's role owns its tables, and
// PostgreSQL applies its own policies to an owner only when forced): a
// query sees and writes only the rows of the tenant its connection is set
// to, and a connection set to none sees no rows. Every connection checkout
// sets it from the context of the query, so the database, not each query,
// keeps tenants apart.
//
// Only a migrate login works across every tenant: a member of the group
// role <db>_migrate, which cmd/migrate's login creates and the service's
// login never joins. While cmd/migrate has migrations to apply, the policy
// of each table is the one that lets it (migratingExpr), which honours the
// setting for every tenant only on such a login's connections
// (session_user: SET ROLE does not change it), so no SQL the service sends
// sees every tenant's rows. The rest of the time it is the plain one
// (policyExpr), which knows one tenant alone.

const (
	// tenantColumn is the column naming the tenant a row belongs to.
	tenantColumn = tenant.Name + "_id"
	// tenantSetting is the setting naming the tenant a connection works
	// for: a UUID, or empty for none.
	tenantSetting = "app." + tenant.Name + "_id"
	// allSetting is "on" when a migrate login's connection works across
	// every tenant.
	allSetting = "app." + tenant.Name + "_all"
	// policyName names the tenant policy on each table.
	policyName = "tenancy"
	// policyExpr is the tenant policy: the rows of the connection's tenant.
	// It is a plain equality, so that PostgreSQL knows how many rows a
	// tenant has, also of a query that names the tenant itself, and reads an
	// index on the tenant and a time in the order of the time.
	policyExpr = "(" + tenantColumn + " = " + connTenant + ")"
	// migratingExpr is the tenant policy while migrations are applied: the
	// rows of the connection's tenant, or, on a migrate login's connection
	// set to work across every tenant, every row. It is a range of the
	// tenant column, from and to the connection's tenant, or the whole range
	// of UUIDs, so an index on the column still serves the service's
	// queries, as an OR of the two cases would not; but PostgreSQL takes it
	// and a query's own condition on the tenant for two independent ones,
	// and expects far too few rows.
	migratingExpr = "(" + tenantColumn + " >= CASE WHEN " + everyTenant + " THEN '00000000-0000-0000-0000-000000000000'::uuid ELSE " + connTenant + " END" +
		" AND " + tenantColumn + " <= CASE WHEN " + everyTenant + " THEN 'ffffffff-ffff-ffff-ffff-ffffffffffff'::uuid ELSE " + connTenant + " END)"
	connTenant  = "nullif(current_setting('" + tenantSetting + "', true), '')::uuid"
	everyTenant = "(current_setting('" + allSetting + "', true) = 'on'" +
		" AND pg_has_role(session_user, current_database() || '" + migrateGroupSuffix + "', 'MEMBER'))"
)

// session is what a connection is set to for the work of a context: a
// tenant, or none; on a migration's connection, every tenant.
type session struct {
	tenant string // a UUID; "" for none
	all    bool
}

func sessionOf(ctx context.Context) session {
	if id, ok := tenant.From(ctx); ok {
		return session{tenant: id.String()}
	}
	return session{}
}

func (s session) String() string {
	switch {
	case s.all:
		return "every " + tenant.Name
	case s.tenant != "":
		return tenant.Name + " " + s.tenant
	}
	return "no " + tenant.Name
}

// settings are the settings a checkout gives a connection for s, as name,
// value pairs, overwriting what an earlier checkout set.
func (s session) settings() []string {
	all := ""
	if s.all {
		all = "on"
	}
	return []string{tenantSetting, s.tenant, allSetting, all}
}

// migrating sets a migration's connection to work across every tenant: a
// migration that changes data changes every tenant's. The policy honours
// it because the connection's login is a migrate login (prepareTenancy).
func migrating(ctx context.Context, conn *pgx.Conn) error {
	settings := session{all: true}.settings()
	_, err := conn.Exec(context.WithValue(ctx, untraced{}, true),
		"SELECT set_config($1, $2, false), set_config($3, $4, false)", settings[0], settings[1], settings[2], settings[3])
	return err
}

// prepareTenancy creates the group role of the migrate logins, <db>_migrate,
// when it is missing (its creator is then a member), and checks that the
// login migrating is one: its migrations work across every tenant.
func prepareTenancy(ctx context.Context, tx pgx.Tx, db string) error {
	migrators := db + migrateGroupSuffix
	if len(migrators) > maxIdentifier {
		return fmt.Errorf("role %s is longer than %d bytes: shorten the database name", migrators, maxIdentifier)
	}
	var found bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", migrators).Scan(&found); err != nil {
		return err
	}
	if !found {
		if _, err := tx.Exec(ctx, "CREATE ROLE "+pgx.Identifier{migrators}.Sanitize()+" NOLOGIN"); err != nil {
			return fmt.Errorf("create the migrate logins' group role %s: %w", migrators, err)
		}
	}
	var member bool
	var login string
	if err := tx.QueryRow(ctx, "SELECT pg_has_role(session_user, $1, 'MEMBER'), session_user", migrators).Scan(&member, &login); err != nil {
		return err
	}
	if !member {
		return fmt.Errorf("the migrate login %s is not a member of %s, so its migrations would change no %s's rows: GRANT %s TO %s",
			login, migrators, tenant.Name, migrators, login)
	}
	return nil
}

// Carried is what a job or an event records of the context it was queued
// or published in, and what running it restores: the tenant, and who
// started the work.
type Carried struct {
	// Tenant is the tenant's ID; "" for none.
	Tenant string `json:"tenant,omitempty"`
	// Origin is the subject of the request that started the work.
	Origin string `json:"origin,omitempty"`
}

// CarriedBy returns what work queued or published in ctx carries: ctx's
// tenant, and the subject of ctx's caller or, with none, ctx's origin.
func CarriedBy(ctx context.Context) Carried {
	var c Carried
	if id, ok := tenant.From(ctx); ok {
		c.Tenant = id.String()
	}
	if who, ok := caller.From(ctx); ok {
		c.Origin = who.Subject
	} else if origin, ok := caller.Origin(ctx); ok {
		c.Origin = origin
	}
	return c
}

// restore returns ctx in the tenant c names, started by c's origin: an
// event is delivered as it was published.
func restore(ctx context.Context, c Carried) (context.Context, error) {
	if c.Tenant != "" {
		id, err := uuid.Parse(c.Tenant)
		if err != nil {
			return ctx, fmt.Errorf("%s %q: %w", tenant.Name, c.Tenant, err)
		}
		ctx = tenant.With(ctx, id)
	}
	if c.Origin != "" {
		ctx = caller.WithOrigin(ctx, c.Origin)
	}
	return ctx, nil
}

// platformTable reports whether a table of a module's schema is the
// platform's own: the outbox, the received messages, River's tables,
// goose's and the tenant list. They are global: the relay and River read
// them across every tenant, and a message's ID is unique across them.
func platformTable(name string) bool {
	return name == "outbox" || name == Received || name == LimitCounts || name == JobSchedule || name == "goose_db_version" || name == TenantList || strings.HasPrefix(name, "river_")
}

// TenantList is the platform's table, in the schema of a module with
// per-tenant jobs, of the tenants the registry announced: their IDs, whether
// each was removed, and whether it is paused, left out of what the registry
// lists (jobqueue.KeepTenants). A removal is final: tenant IDs are never
// reused, so a removed ID stays, and a later announcement of it changes
// nothing.
const TenantList = "tenant_list"

// PrepareTenantList creates module m's tenant list, as m's role, when it
// is missing. A worker process fills it from the registry
// (jobqueue.KeepTenants).
func PrepareTenantList(ctx context.Context, logins Logins, module string) error {
	cfg, err := pgx.ParseConfig(logins.Migrate)
	if err != nil {
		return fmt.Errorf("postgres: the migrate login: %w", err)
	}
	conn, err := lockMigrations(ctx, cfg)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if err := actAs(ctx, conn, module); err != nil {
		return err
	}
	var exists, pauses bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL,
		EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass($1) AND attname = 'paused')`,
		pgx.Identifier{module, TenantList}.Sanitize()).Scan(&exists, &pauses); err != nil {
		return fmt.Errorf("postgres: module %s: %w", module, err)
	}
	stmt := ""
	switch {
	case !exists:
		stmt = "CREATE TABLE " + TenantList + " (id uuid PRIMARY KEY, removed boolean NOT NULL DEFAULT false, " +
			"paused boolean NOT NULL DEFAULT false, added_at timestamptz NOT NULL DEFAULT now())"
	case !pauses:
		// A list made before a tenant could be paused.
		stmt = "ALTER TABLE " + TenantList + " ADD COLUMN paused boolean NOT NULL DEFAULT false, ADD COLUMN added_at timestamptz NOT NULL DEFAULT now()"
	default:
		return nil
	}
	if _, err := conn.Exec(ctx, stmt); err != nil {
		return fmt.Errorf("postgres: module %s: %w", module, err)
	}
	return nil
}

// policyMark is the comment on a tenant policy this code made: the hash of
// expr, what it was made from, then the expression as PostgreSQL shows it. A
// policy whose comment differs was made from another, or changed since.
func policyMark(expr, shown string) string {
	sum := sha256.Sum256([]byte(expr))
	return "scaffold tenancy " + hex.EncodeToString(sum[:6]) + ": " + shown
}

// is reports whether p is the tenant policy made from expr.
func (p *policy) is(expr string) bool {
	return p != nil && p.permissive && p.allCommands && p.public && p.using == p.check && p.comment == policyMark(expr, p.using)
}

const (
	// lockWait is how long a change of a table's policy waits for the
	// table, which the queries after it wait behind, before it gives way to
	// them and tries again; lockTries is how many times.
	lockWait  = 2 * time.Second
	lockTries = 30
)

// changeTable runs change in a transaction of its own: a change of a
// table's policy locks the table, so each is made alone, and gives way to a
// long query of the running service rather than hold up every other one.
func changeTable(ctx context.Context, conn *pgx.Conn, name string, change func(tx pgx.Tx) error) error {
	for try := 1; ; try++ {
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = %d", lockWait.Milliseconds())); err != nil {
				return err
			}
			return change(tx)
		})
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "55P03" || try == lockTries {
			if err != nil {
				return fmt.Errorf("table %s: %w", name, err)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("table %s: %w", name, ctx.Err())
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// switchPolicies makes the policy of each table of module m that has the
// tenant policy from expr, where it is not already.
func switchPolicies(ctx context.Context, conn *pgx.Conn, module, expr string) error {
	var tables []table
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) (err error) {
		tables, err = schemaTables(ctx, tx, module)
		return err
	})
	if err != nil {
		return err
	}
	for _, t := range tables {
		if t.policy == nil || t.policy.is(expr) {
			continue
		}
		if err := changeTable(ctx, conn, t.name, func(tx pgx.Tx) error { return t.setPolicy(ctx, tx, expr) }); err != nil {
			return err
		}
	}
	return nil
}

// acrossTenants runs apply, which applies module m's migrations, with the
// policies that let them work across every tenant, on conn, which acts as
// m's role. When apply fails, the plain policies are put back; when it does
// not, enforceTenancy does it, once it has checked the tables.
func acrossTenants(ctx context.Context, conn *pgx.Conn, module string, apply func() error) error {
	err := switchPolicies(ctx, conn, module, migratingExpr)
	if err == nil {
		err = apply()
	}
	if err != nil {
		return errors.Join(err, switchPolicies(context.WithoutCancel(ctx), conn, module, policyExpr))
	}
	return nil
}

// enforceTenancy keeps the tenants of module m's tables apart, on conn,
// which acts as m's role. A table with the tenant column gets the tenant
// policy, enabled and forced, unless it already has it; the platform's
// tables and the global ones (each with why) are left alone; a cross-tenant
// one (with why) has the column, uuid NOT NULL, and no policy, and loses
// the platform's if it had it. Any other table is an error, and so is an
// entry that names no table, a global table with the tenant column, a
// cross-tenant one without it, and a table declared both. Nothing changes
// unless everything is right.
func enforceTenancy(ctx context.Context, conn *pgx.Conn, module string, tables Tables) error {
	global, cross := tables.Global, tables.CrossTenant
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(global)) {
		if strings.TrimSpace(global[name]) == "" {
			errs = append(errs, fmt.Errorf("global table %s: say why it belongs to no %s", name, tenant.Name))
		}
		if _, both := cross[name]; both {
			errs = append(errs, fmt.Errorf("table %s is declared both global and cross-tenant: a global table has no %s column, a cross-tenant one has it", name, tenantColumn))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cross)) {
		if strings.TrimSpace(cross[name]) == "" {
			errs = append(errs, fmt.Errorf("cross-tenant table %s: say why it is read across %ss", name, tenant.Name))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	var protect, open []table
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		schema, err := schemaTables(ctx, tx, module)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, t := range schema {
			seen[t.name] = true
			why, isGlobal := global[t.name]
			crossWhy, isCross := cross[t.name]
			switch {
			case platformTable(t.name):
			case isGlobal && isCross:
			case isGlobal && t.hasColumn:
				errs = append(errs, fmt.Errorf("table %s is declared global (%s) but has %s: a table with the column holds a %s's rows; remove it from GlobalTables, or declare it in CrossTenantTables if it is read across %ss",
					t.name, why, tenantColumn, tenant.Name, tenant.Name))
			case isGlobal:
			case isCross && !t.hasColumn:
				errs = append(errs, fmt.Errorf("table %s is declared cross-tenant (%s) but has no %s column: give it %s uuid NOT NULL, the %s each row names, or declare it in GlobalTables",
					t.name, crossWhy, tenantColumn, tenantColumn, tenant.Name))
			case isCross && (t.columnType != "uuid" || !t.notNull):
				errs = append(errs, fmt.Errorf("cross-tenant table %s: %s is %s; it is uuid NOT NULL, so that every row names a %s",
					t.name, tenantColumn, t.columnType, tenant.Name))
			case isCross && len(t.otherPolicies) > 0:
				errs = append(errs, fmt.Errorf("cross-tenant table %s has policies of its own (%s): it is read across %ss; drop them",
					t.name, strings.Join(t.otherPolicies, ", "), tenant.Name))
			case isCross:
				open = append(open, t)
			case t.kind == "m":
				errs = append(errs, fmt.Errorf("materialized view %s: PostgreSQL keeps no %s apart in it; declare it in GlobalTables if it holds no %s's rows, or use a view",
					t.name, tenant.Name, tenant.Name))
			case !t.hasColumn:
				errs = append(errs, fmt.Errorf("table %s has no %s column and is not declared global: give it %s uuid NOT NULL, or declare it in the store's GlobalTables, with why it belongs to no %s",
					t.name, tenantColumn, tenantColumn, tenant.Name))
			case t.columnType != "uuid" || !t.notNull:
				nullable := ", nullable"
				if t.notNull {
					nullable = ""
				}
				errs = append(errs, fmt.Errorf("table %s: %s is %s%s; it is uuid NOT NULL, so that every row belongs to a %s",
					t.name, tenantColumn, t.columnType, nullable, tenant.Name))
			case len(t.otherPolicies) > 0:
				errs = append(errs, fmt.Errorf("table %s has permissive policies of its own (%s), which would show rows of other %ss: the platform's policy is the only one; drop them",
					t.name, strings.Join(t.otherPolicies, ", "), tenant.Name))
			case !t.indexed:
				errs = append(errs, fmt.Errorf("table %s has no index whose first column is %s: the policy filters every query by it, so without one each query reads every %s's rows; make the primary key (%s, id)",
					t.name, tenantColumn, tenant.Name, tenantColumn))
			default:
				protect = append(protect, t)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(global)) {
			if !seen[name] {
				errs = append(errs, fmt.Errorf("stale GlobalTables entry %s: the module has no such table", name))
			}
		}
		for _, name := range slices.Sorted(maps.Keys(cross)) {
			if !seen[name] {
				errs = append(errs, fmt.Errorf("stale CrossTenantTables entry %s: the module has no such table", name))
			}
		}
		return errors.Join(errs...)
	})
	if err != nil {
		return err
	}
	for _, t := range protect {
		if t.rls && t.forced && t.policy.is(policyExpr) {
			continue
		}
		if err := changeTable(ctx, conn, t.name, func(tx pgx.Tx) error { return t.protect(ctx, tx) }); err != nil {
			return err
		}
	}
	for _, t := range open {
		if t.policy == nil && !t.forced && !t.rls {
			continue
		}
		if err := changeTable(ctx, conn, t.name, func(tx pgx.Tx) error { return t.unprotect(ctx, tx) }); err != nil {
			return err
		}
	}
	return nil
}

// table is a table, or materialized view, of a module's schema.
type table struct {
	oid           uint32
	name, kind    string
	rls, forced   bool
	hasColumn     bool
	columnType    string
	notNull       bool
	indexed       bool     // a valid, non-partial index starts with the tenant column
	policy        *policy  // the tenant policy, when it has one
	otherPolicies []string // its other permissive policies
}

type policy struct {
	permissive, allCommands, public bool
	using, check, comment           string
}

// schemaTables lists the tables of schema m, with their tenant column and
// policies.
func schemaTables(ctx context.Context, tx pgx.Tx, schema string) ([]table, error) {
	rows, err := tx.Query(ctx, `
		SELECT c.oid, c.relname, c.relkind::text, c.relrowsecurity, c.relforcerowsecurity,
			a.attname IS NOT NULL, coalesce(format_type(a.atttypid, a.atttypmod), ''), coalesce(a.attnotnull, false),
			EXISTS (SELECT 1 FROM pg_index i WHERE i.indrelid = c.oid AND i.indkey[0] = a.attnum AND i.indisvalid AND i.indpred IS NULL)
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = $2 AND a.attnum > 0 AND NOT a.attisdropped
		WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'm')
		ORDER BY c.relname`, schema, tenantColumn)
	if err != nil {
		return nil, err
	}
	tables, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (table, error) {
		var t table
		err := r.Scan(&t.oid, &t.name, &t.kind, &t.rls, &t.forced, &t.hasColumn, &t.columnType, &t.notNull, &t.indexed)
		return t, err
	})
	if err != nil {
		return nil, err
	}
	byOID := map[uint32]*table{}
	for i := range tables {
		byOID[tables[i].oid] = &tables[i]
	}
	rows, err = tx.Query(ctx, `
		SELECT p.polrelid, p.polname, p.polpermissive, p.polcmd::text = '*', p.polroles = '{0}'::oid[],
			coalesce(pg_get_expr(p.polqual, p.polrelid), ''), coalesce(pg_get_expr(p.polwithcheck, p.polrelid), ''),
			coalesce(obj_description(p.oid, 'pg_policy'), '')
		FROM pg_policy p
		JOIN pg_class c ON c.oid = p.polrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1`, schema)
	if err != nil {
		return nil, err
	}
	var (
		rel  uint32
		name string
		p    policy
	)
	_, err = pgx.ForEachRow(rows, []any{&rel, &name, &p.permissive, &p.allCommands, &p.public, &p.using, &p.check, &p.comment}, func() error {
		t := byOID[rel]
		switch {
		case t == nil:
		case name == policyName:
			cp := p
			t.policy = &cp
		case p.permissive:
			t.otherPolicies = append(t.otherPolicies, name)
		}
		return nil
	})
	return tables, err
}

// unprotect leaves t, a cross-tenant table, read across tenants: it drops
// the platform's policy and row-level security, which it had as a tenant
// table.
func (t table) unprotect(ctx context.Context, tx pgx.Tx) error {
	name := pgx.Identifier{t.name}.Sanitize()
	var stmts []string
	if t.policy != nil {
		stmts = append(stmts, "DROP POLICY "+policyName+" ON "+name)
	}
	if t.forced {
		stmts = append(stmts, "ALTER TABLE "+name+" NO FORCE ROW LEVEL SECURITY")
	}
	if t.rls {
		stmts = append(stmts, "ALTER TABLE "+name+" DISABLE ROW LEVEL SECURITY")
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("%s: %w", stmt, err)
		}
	}
	return nil
}

// protect gives t the tenant policy, enabled and forced, changing only what
// is missing: each change locks the table.
func (t table) protect(ctx context.Context, tx pgx.Tx) error {
	name := pgx.Identifier{t.name}.Sanitize()
	if !t.policy.is(policyExpr) {
		if err := t.setPolicy(ctx, tx, policyExpr); err != nil {
			return err
		}
	}
	for _, c := range []struct {
		done bool
		stmt string
	}{
		{t.rls, "ALTER TABLE " + name + " ENABLE ROW LEVEL SECURITY"},
		{t.forced, "ALTER TABLE " + name + " FORCE ROW LEVEL SECURITY"},
	} {
		if c.done {
			continue
		}
		if _, err := tx.Exec(ctx, c.stmt); err != nil {
			return fmt.Errorf("%s: %w", c.stmt, err)
		}
	}
	return nil
}

// setPolicy makes t's tenant policy from expr, in place of the one it has,
// and marks it so (policyMark).
func (t table) setPolicy(ctx context.Context, tx pgx.Tx, expr string) error {
	name := pgx.Identifier{t.name}.Sanitize()
	for _, stmt := range []string{
		"DROP POLICY IF EXISTS " + policyName + " ON " + name,
		"CREATE POLICY " + policyName + " ON " + name + " AS PERMISSIVE FOR ALL TO PUBLIC USING " + expr + " WITH CHECK " + expr,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("%s: %w", stmt, err)
		}
	}
	var comment string
	err := tx.QueryRow(ctx, `
		SELECT format('COMMENT ON POLICY %I ON %I IS %L', polname, $2::text, $3::text || pg_get_expr(polqual, polrelid))
		FROM pg_policy WHERE polrelid = $1 AND polname = $4`,
		t.oid, t.name, policyMark(expr, ""), policyName).Scan(&comment)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, comment)
	return err
}
