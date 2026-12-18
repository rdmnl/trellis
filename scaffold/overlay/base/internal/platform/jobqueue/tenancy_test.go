//go:build tenancy

package jobqueue_test

import (
	"context"
	"log/slog"
	"testing"
	"testing/fstest"
	"time"
	"uuid"

	"github.com/riverqueue/river"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/caller"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant/tenanttest"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth/authtest"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/jobqueue"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres/postgrestest"
)

const column = tenant.Name + "_id"

type writeArgs struct {
	Body string `json:"body"`
	Then string `json:"then"` // the body of a job this one queues
}

func (writeArgs) Kind() string { return "test.write" }

// ran is what a job saw of its context.
type ran struct {
	body      string
	tenant    uuid.UUID
	origin    string
	hasCaller bool
}

type writeWorker struct {
	river.WorkerDefaults[writeArgs]
	db   postgres.Querier
	q    *jobqueue.Queue
	runs chan ran
}

// Work writes a row in the job's tenant, as a store would, and queues the
// next job.
func (w *writeWorker) Work(ctx context.Context, job *river.Job[writeArgs]) error {
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		r := ran{body: job.Args.Body}
		r.tenant, _ = tenant.From(ctx)
		r.origin, _ = caller.Origin(ctx)
		_, r.hasCaller = caller.From(ctx)
		if _, err := w.db.Exec(ctx, "INSERT INTO notes ("+column+", body) VALUES ($1, $2)", r.tenant, r.body); err != nil {
			return err
		}
		if job.Args.Then != "" {
			if err := w.q.Insert(ctx, writeArgs{Body: job.Args.Then}, false); err != nil {
				return err
			}
		}
		w.runs <- r
		return nil
	})
}

// TestJobRunsInItsTenant: a job queued in tenant A writes its rows into A,
// started by the caller that queued it, with no caller; a job it queues
// does too.
func TestJobRunsInItsTenant(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{"00001_init.sql": {Data: []byte(`-- +goose Up
CREATE TABLE notes (id bigint GENERATED ALWAYS AS IDENTITY, ` + column + ` uuid NOT NULL, body text NOT NULL, PRIMARY KEY (` + column + `, id));
`)}})
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 0)
	w := &writeWorker{db: db, q: q, runs: make(chan ran, 10)}
	jobqueue.Add(q, w)
	run(t, q)

	a := uuid.NewV7()
	inA := tenanttest.With(t.Context(), a)
	if err := q.Insert(authtest.WithCaller(inA, caller.Caller{Subject: "ada"}), writeArgs{Body: "first", Then: "second"}, false); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"first", "second"} {
		select {
		case r := <-w.runs:
			if want := (ran{body: body, tenant: a, origin: "ada"}); r != want {
				t.Errorf("job ran with %+v, want %+v", r, want)
			}
		case <-time.After(15 * time.Second):
			t.Fatalf("job %s did not run", body)
		}
	}
	var inTenant, elsewhere int
	if err := db.QueryRow(inA, "SELECT count(*) FROM notes").Scan(&inTenant); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(tenanttest.With(t.Context(), uuid.NewV7()), "SELECT count(*) FROM notes").Scan(&elsewhere); err != nil {
		t.Fatal(err)
	}
	if inTenant != 2 || elsewhere != 0 {
		t.Errorf("tenant A has %d rows, another tenant %d; want 2 and 0", inTenant, elsewhere)
	}
}
