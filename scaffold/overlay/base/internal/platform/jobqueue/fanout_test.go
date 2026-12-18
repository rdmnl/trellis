//go:build tenancy

package jobqueue_test

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"uuid"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/caller"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant/tenanttest"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth/authtest"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/jobqueue"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres/postgrestest"
)

// sweepArgs is one tenant's run of a per-tenant job, as jobs_gen.go
// declares it.
type sweepArgs struct {
	Tenant string `json:"tenant" river:"unique"`
	Period string `json:"period" river:"unique"`
}

func (sweepArgs) Kind() string { return "test.sweep" }

type sweepWorker struct {
	river.WorkerDefaults[sweepArgs]
	runs chan ran
}

func (w *sweepWorker) Work(ctx context.Context, job *river.Job[sweepArgs]) error {
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		var r ran
		r.tenant, _ = tenant.From(ctx)
		r.origin, _ = caller.Origin(ctx)
		r.body = job.Args.Tenant
		w.runs <- r
		return nil
	})
}

// sorted returns n new tenant IDs, in order.
func sorted(n int) []uuid.UUID {
	ids := make([]uuid.UUID, n)
	for i := range ids {
		ids[i] = uuid.NewV7()
	}
	slices.SortFunc(ids, uuid.UUID.Compare)
	return ids
}

// listing is a registry's Tenants over ids.
func listing(ids []uuid.UUID) jobqueue.Tenants {
	return func(_ context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error) {
		i, _ := slices.BinarySearchFunc(ids, after, uuid.UUID.Compare)
		for i < len(ids) && ids[i] == after {
			i++
		}
		return ids[i:min(i+limit, len(ids))], nil
	}
}

// TestFanOut: a fan-out runs the job once in each tenant, started by who
// started the fan-out; it pages through the registry; a second fan-out of
// the same period queues nothing.
func TestFanOut(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 0)
	w := &sweepWorker{runs: make(chan ran, 3)}
	jobqueue.Add(q, w)
	run(t, q)

	ids := sorted(3)
	ctx := authtest.WithCaller(tenanttest.With(t.Context(), uuid.NewV7()), caller.Caller{Subject: "ada"})
	argsFor := func(period string) func(uuid.UUID) river.JobArgs {
		return func(id uuid.UUID) river.JobArgs { return sweepArgs{Tenant: id.String(), Period: period} }
	}
	if err := jobqueue.FanOut(ctx, q, listing(ids), argsFor("p1")); err != nil {
		t.Fatal(err)
	}
	var got []uuid.UUID
	for range ids {
		select {
		case r := <-w.runs:
			if id := r.tenant; id.String() != r.body || r.origin != "ada" {
				t.Errorf("the run for %s ran in %s, started by %q", r.body, id, r.origin)
			}
			got = append(got, r.tenant)
		case <-time.After(15 * time.Second):
			t.Fatalf("ran %d of %d runs", len(got), len(ids))
		}
	}
	slices.SortFunc(got, uuid.UUID.Compare)
	if !slices.Equal(got, ids) {
		t.Errorf("ran in %v, want %v", got, ids)
	}
	if err := jobqueue.FanOut(ctx, q, listing(ids), argsFor("p1")); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-w.runs:
		t.Errorf("a second fan-out of the period ran %s again", r.tenant)
	case <-time.After(2 * time.Second):
	}
}

// TestFanOutPages: a fan-out pages through more tenants than a page,
// queuing each once however often it runs; a registry listing tenants out
// of order stops it.
func TestFanOutPages(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	idle := jobqueue.New(db, slog.New(slog.DiscardHandler), 0)
	jobqueue.Add(idle, &sweepWorker{}) // known, never run
	argsFor := func(period string) func(uuid.UUID) river.JobArgs {
		return func(id uuid.UUID) river.JobArgs { return sweepArgs{Tenant: id.String(), Period: period} }
	}
	many := sorted(1201)
	for range 2 {
		if err := jobqueue.FanOut(t.Context(), idle, listing(many), argsFor("p2")); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := db.QueryRow(t.Context(), "SELECT count(*) FROM river_job WHERE args->>'period' = 'p2'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != len(many) {
		t.Errorf("two fan-outs over %d tenants queued %d runs", len(many), n)
	}

	unordered := func(context.Context, uuid.UUID, int) ([]uuid.UUID, error) {
		return []uuid.UUID{many[1], many[0]}, nil
	}
	if err := jobqueue.FanOut(t.Context(), idle, unordered, argsFor("p3")); err == nil || !strings.Contains(err.Error(), "ID order") {
		t.Errorf("FanOut over tenants out of order = %v", err)
	}
}

// TestKeepTenants: a module's list follows the registry's: it learns the
// tenants it was never told of, pauses the one the registry leaves out until
// it lists it again, and never brings back a removed one. A list from
// before tenants could be paused is brought up to date.
func TestKeepTenants(t *testing.T) {
	logins := postgrestest.Database(t)
	if _, err := postgres.Migrate(t.Context(), logins, "m", fstest.MapFS{}, postgres.Tables{}); err != nil {
		t.Fatal(err)
	}
	db := postgrestest.Open(t, logins.Service).Module("m")
	if _, err := db.Exec(t.Context(), "CREATE TABLE "+postgres.TenantList+" (id uuid PRIMARY KEY, removed boolean NOT NULL DEFAULT false)"); err != nil {
		t.Fatal(err)
	}
	if err := postgres.PrepareTenantList(t.Context(), logins, "m"); err != nil {
		t.Fatal(err)
	}
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 0)
	all := sorted(1203) // more than two pages
	suspended, removed := all[700], all[10]
	if err := jobqueue.RemoveTenant(t.Context(), q, removed); err != nil {
		t.Fatal(err)
	}
	without := func(gone ...uuid.UUID) []uuid.UUID {
		return slices.DeleteFunc(slices.Clone(all), func(id uuid.UUID) bool { return slices.Contains(gone, id) })
	}
	for _, step := range []struct {
		name         string
		listed, want []uuid.UUID
	}{
		{"a new list", all, without(removed)},
		{"one left out", without(suspended), without(removed, suspended)},
		{"the last ones left out", all[:5], all[:5]},
		{"listed again", all, without(removed)},
		{"none listed", nil, nil},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- jobqueue.KeepTenants(ctx, db, listing(step.listed), slog.New(slog.DiscardHandler)) }()
		var got []uuid.UUID
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			var err error
			if got, err = jobqueue.Listed(q)(t.Context(), uuid.UUID{}, 5000); err != nil {
				t.Fatal(err)
			}
			if slices.Equal(got, step.want) {
				break
			}
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, step.want) {
			t.Fatalf("%s: the list has %d tenants, want %d", step.name, len(got), len(step.want))
		}
	}
}

// TestPeriodIsWhenTheJobWasDue: two fan-outs due an interval apart are of
// two periods, however late each was queued.
func TestPeriodIsWhenTheJobWasDue(t *testing.T) {
	noon := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	job := func(due, created time.Time) *rivertype.JobRow {
		return &rivertype.JobRow{CreatedAt: created, Metadata: []byte(`{"due":"` + due.Format(time.RFC3339Nano) + `"}`)}
	}
	first := jobqueue.Period(job(noon.Add(-time.Second), noon.Add(time.Second)), time.Hour) // queued in the next hour
	second := jobqueue.Period(job(noon.Add(time.Hour-time.Second), noon.Add(time.Hour-time.Second)), time.Hour)
	if first == second || first != "2026-01-02T11:00:00Z" || second != "2026-01-02T12:00:00Z" {
		t.Errorf("periods %s and %s, want the hours each was due in", first, second)
	}
}

// TestTenantList: a module's list keeps the tenants the registry
// announced; a removal is final, whatever is announced after it, even
// before the announcement it follows.
func TestTenantList(t *testing.T) {
	logins := postgrestest.Database(t)
	if _, err := postgres.Migrate(t.Context(), logins, "m", fstest.MapFS{}, postgres.Tables{}); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second finds nothing to do
		if err := postgres.PrepareTenantList(t.Context(), logins, "m"); err != nil {
			t.Fatal(err)
		}
	}
	db := postgrestest.Open(t, logins.Service).Module("m")
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 0)
	ids := sorted(3)
	a, b, c := ids[0], ids[1], ids[2]
	steps := []struct {
		add bool
		id  uuid.UUID
	}{{true, a}, {true, b}, {true, a}, {false, b}, {true, b}, {false, c}, {true, c}}
	for _, s := range steps {
		op := jobqueue.RemoveTenant
		if s.add {
			op = jobqueue.AddTenant
		}
		if err := op(t.Context(), q, s.id); err != nil {
			t.Fatal(err)
		}
	}
	got, err := jobqueue.Listed(q)(t.Context(), uuid.UUID{}, 10)
	if err != nil || !slices.Equal(got, []uuid.UUID{a}) {
		t.Errorf("Listed = %v, %v; want only %v", got, err, a)
	}
}
