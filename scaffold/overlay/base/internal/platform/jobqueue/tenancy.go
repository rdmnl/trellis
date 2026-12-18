//go:build tenancy

package jobqueue

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/caller"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
)

// restore returns ctx in the tenant the job was queued in, started by who
// queued it, or started the work that did. A periodic job carries neither.
func restore(ctx context.Context, c postgres.Carried) (context.Context, error) {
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

// Tenants lists the tenants work runs for, in ID order: those after after
// (the zero ID: from the first), at most limit. The registry module's
// contract implements it (scaffold tenants), and decides which tenants
// work runs for: a suspended or deleted one, say, may be left out.
type Tenants func(ctx context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error)

// fanOutPage is how many tenants FanOut lists, and queues jobs for, at a
// time.
const fanOutPage = 500

// FanOut queues, for every tenant tenants lists, the job argsFor returns,
// in that tenant, started by who started the fan-out: one run of a
// per-tenant job (scaffold job --per-tenant) each. argsFor's args are
// unique by kind and their fields tagged river:"unique", the tenant and
// period (Period) among them: a fan-out of a period that ran before, or
// a retry of one that failed half way, queues nothing twice. It runs
// across every tenant without setting any: it reads the registry, whose
// table of tenants belongs to none.
func FanOut(ctx context.Context, q *Queue, tenants Tenants, argsFor func(tenant uuid.UUID) river.JobArgs) error {
	client, err := q.build()
	if err != nil {
		return err
	}
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	carried := postgres.CarriedBy(ctx)
	var after uuid.UUID
	for {
		ids, err := listPage(ctx, tenants, after)
		if err != nil {
			return err
		}
		params := make([]river.InsertManyParams, 0, len(ids))
		for _, id := range ids {
			after = id
			c := carried
			c.Tenant = id.String()
			meta, err := json.Marshal(metadata{Trace: carrier, Carried: c})
			if err != nil {
				return err
			}
			params = append(params, river.InsertManyParams{
				Args:       argsFor(id),
				InsertOpts: &river.InsertOpts{Metadata: meta, UniqueOpts: river.UniqueOpts{ByArgs: true}},
			})
		}
		if len(params) > 0 {
			q.starting.RLock()
			_, err := client.InsertMany(q.db.Bind(ctx), params)
			q.starting.RUnlock()
			if err != nil {
				return fmt.Errorf("jobqueue: queue the runs for every %s: %w", tenant.Name, err)
			}
		}
		if len(ids) < fanOutPage {
			return nil
		}
	}
}

// AddTenant records in the queue's module's tenant list that the registry
// announced tenant id, unless it was removed: a removal is final.
func AddTenant(ctx context.Context, q *Queue, id uuid.UUID) error {
	_, err := q.db.Exec(ctx, "INSERT INTO "+postgres.TenantList+" AS l (id) VALUES ($1) ON CONFLICT (id) DO UPDATE SET paused = false WHERE l.paused", id)
	if err != nil {
		return fmt.Errorf("jobqueue: add %s %s: %w", tenant.Name, id, err)
	}
	return nil
}

// RemoveTenant records in the queue's module's tenant list that the
// registry removed tenant id, for good.
func RemoveTenant(ctx context.Context, q *Queue, id uuid.UUID) error {
	_, err := q.db.Exec(ctx, "INSERT INTO "+postgres.TenantList+" (id, removed) VALUES ($1, true) ON CONFLICT (id) DO UPDATE SET removed = true", id)
	if err != nil {
		return fmt.Errorf("jobqueue: remove %s %s: %w", tenant.Name, id, err)
	}
	return nil
}

// keepTenantsEvery is how often KeepTenants compares the list with the
// registry's, and keepTenantsRetry how soon after a failure.
const (
	keepTenantsEvery = 5 * time.Minute
	keepTenantsRetry = 15 * time.Second
)

// KeepTenants keeps the tenant list of db's module as the registry lists
// the tenants work runs for: at once, so that a new module's list is full
// right after its deploy, then every few minutes, until ctx is done. A
// tenant the registry lists is added; one it leaves out (suspended, say) is
// paused, and runs no per-tenant job until it is listed again; a removed
// one stays removed. The registry's events say sooner what it adds and
// removes; this learns what they did not say: what happened before the
// module was there, or while an older version of the service relayed them.
// The root runs it for each module with a list, in a process that works,
// with the registry module's Tenants.
func KeepTenants(ctx context.Context, db *postgres.DB, tenants func(ctx context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error), logger *slog.Logger) error {
	ctx = postgres.Background(ctx)
	for {
		wait := keepTenantsEvery
		if err := keepTenants(ctx, db, tenants); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			logger.WarnContext(ctx, "jobqueue: the list of "+tenant.Name+"s is not up to date: tried again in a while", "module", db.Module(), "error", err)
			wait = keepTenantsRetry
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

// keepTenants compares the list with the registry's once, page by page,
// writing only what differs.
func keepTenants(ctx context.Context, db *postgres.DB, tenants Tenants) error {
	// A tenant added while the registry is read may be missing from what it
	// listed before: it is left as it is.
	var start time.Time
	if err := db.QueryRow(ctx, "SELECT now()").Scan(&start); err != nil {
		return err
	}
	var after uuid.UUID
	for {
		ids, err := listPage(ctx, tenants, after)
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, "INSERT INTO "+postgres.TenantList+` AS l (id) SELECT unnest($1::uuid[])
			ON CONFLICT (id) DO UPDATE SET paused = false WHERE l.paused`, ids); err != nil {
			return err
		}
		last := len(ids) < fanOutPage
		until := after
		if !last {
			until = ids[len(ids)-1]
		}
		if _, err := db.Exec(ctx, "UPDATE "+postgres.TenantList+` SET paused = true
			WHERE id > $1 AND ($2 OR id <= $3) AND NOT removed AND NOT paused AND added_at < $4 AND id <> ALL($5::uuid[])`,
			after, last, until, start, ids); err != nil {
			return err
		}
		if last {
			return nil
		}
		after = until
	}
}

// listPage returns the page of tenants after after, checking that it is
// one: at most fanOutPage, in ID order.
func listPage(ctx context.Context, tenants Tenants, after uuid.UUID) ([]uuid.UUID, error) {
	ids, err := tenants(ctx, after, fanOutPage)
	if err != nil {
		return nil, fmt.Errorf("jobqueue: list the %ss: %w", tenant.Name, err)
	}
	if len(ids) > fanOutPage {
		return nil, fmt.Errorf("jobqueue: Tenants returned %d %ss, more than the %d asked for", len(ids), tenant.Name, fanOutPage)
	}
	for _, id := range ids {
		if id.Compare(after) <= 0 {
			return nil, fmt.Errorf("jobqueue: Tenants returned %s %s after %s: it lists them after its after argument, in ID order", tenant.Name, id, after)
		}
		after = id
	}
	if ids == nil {
		ids = []uuid.UUID{} // an empty array in SQL, not NULL
	}
	return ids, nil
}

// Listed lists the tenants of the queue's module's tenant list that were
// neither removed nor paused: what a module that is not the registry fans
// out over.
func Listed(q *Queue) Tenants {
	return func(ctx context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error) {
		rows, err := q.db.Query(ctx, "SELECT id FROM "+postgres.TenantList+" WHERE NOT removed AND NOT paused AND id > $1 ORDER BY id LIMIT $2", after, limit)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	}
}

// Period names the period a fan-out job queues runs for: with every, the
// interval of a scheduled fan-out, the interval it was due in; without,
// the fan-out job itself. Its retries, and a second fan-out of the same
// interval, name the same period; the next one, due an interval later
// (queueDue), never does, however late either was queued.
func Period(job *rivertype.JobRow, every time.Duration) string {
	if every > 0 {
		at := job.CreatedAt
		var meta metadata
		if json.Unmarshal(job.Metadata, &meta) == nil && !meta.Due.IsZero() {
			at = meta.Due
		}
		return at.UTC().Truncate(every).Format(time.RFC3339)
	}
	return fmt.Sprintf("job %d", job.ID)
}
