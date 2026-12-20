package main

const tmplWorker = `// Package worker runs the {{.M}} module's background work: what the module
// does on a schedule or in a loop, not in answer to a request or an event.
// Like every inbound adapter, it does its work by calling the app.
//
// Its New, settings and Close: go tool scaffold docs processes.
package worker

import (
	"context"
	"log/slog"

	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
)

// Settings are the worker's own settings, read only in a process that runs
// it (PROCESS=worker or all, serving), never for an api process or a
// command: each field from {{upper .M}}_WORKER_<FIELD> in upper snake case
// (Addr is {{upper .M}}_WORKER_ADDR), or the variable its env tag names
// (` + "`" + `env:"…"` + "`" + `); required unless it has a default (` + "`" + `default:"30s"` + "`" + `).
// The types and tags are a module setting's: go tool scaffold docs config.
type Settings struct {
}

// Validate checks the settings together, once each is read. An error stops
// the service from starting.
func (s Settings) Validate() error {
	return nil
}

// Worker is the {{.M}} module's background work.
type Worker struct {
	svc      *app.Service
	settings Settings
	logger   *slog.Logger
}

// New returns the Worker calling svc, configured by its settings. The
// assembly builds it only in a process that runs it. New may also return
// an error, when building the worker can fail, and the Worker may have a
// Close() error, called when the service stops: the assembly follows what
// New and Close say.
func New(svc *app.Service, settings Settings, logger *slog.Logger) *Worker {
	return &Worker{svc: svc, settings: settings, logger: logger}
}

// Run works until ctx is done, then returns nil. An error it returns stops
// the whole service: log the failures it can live with and carry on.
func (w *Worker) Run(ctx context.Context) error {
	<-ctx.Done()
	return nil
}
`

const tmplSubscribeGen = `// Package {{.From}}events subscribes the {{.M}} module to the {{.From}}
// module's events. Each event has its own file, which converts the event into
// the app's own input; this file has the app handle it.
package {{.From}}events

import (
	"context"

	"{{.Imp}}/internal/modules/{{.From}}"
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
	"{{.Imp}}/internal/platform/eventbus"
)

// Subscribe has appService handle, on eventBus, the {{.From}} events the {{.M}} module
// converts.
func Subscribe(eventBus *eventbus.Bus, appService *app.Service) {
{{- range .Evs}}
	eventbus.Subscribe(eventBus, func(ctx context.Context, e {{$.From}}.{{.}}) error {
		return appService.Handle{{exported $.From}}{{.}}(ctx, convert{{.}}(e))
	})
{{- end}}
}
`

const tmplSubscribeInboxGen = `// Package {{.From}}events subscribes the {{.M}} module to the {{.From}}
// module's events, through the module's inbox. Each event has its own file,
// which converts the event into the app's own input. This file queues each
// event delivered on the bus as a job of the module, once per event ID, and
// has the app handle it when the job runs: retried with backoff until it
// succeeds.
package {{.From}}events

import (
	"context"

	"github.com/riverqueue/river"

	"{{.Imp}}/internal/modules/{{.From}}"
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
	"{{.Imp}}/internal/platform/eventbus"
	"{{.Imp}}/internal/platform/jobqueue"
)
{{range .Evs}}
// {{unexported .}}Job is a {{$.From}}.{{.}} in the {{$.M}} module's inbox.
type {{unexported .}}Job struct {
	EventID string        ` + "`" + `json:"event_id" river:"unique"` + "`" + `
	Event   {{$.From}}.{{.}} ` + "`" + `json:"event"` + "`" + `
}

func ({{unexported .}}Job) Kind() string { return "{{$.M}}.{{$.From}}.{{.}}" }

type {{unexported .}}Worker struct {
	river.WorkerDefaults[{{unexported .}}Job]
	svc *app.Service
}

// Work has the app handle the event, with its ID in ctx (delivery.ID): the
// same each time the event is delivered again.
func (w *{{unexported .}}Worker) Work(ctx context.Context, job *river.Job[{{unexported .}}Job]) error {
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		return w.svc.Handle{{exported $.From}}{{.}}(eventbus.WithID(ctx, job.Args.EventID), convert{{.}}(job.Args.Event))
	})
}
{{end}}
// Subscribe has appService handle, through jobQueue, the {{.From}} events the {{.M}}
// module converts. Its names have a capital letter, as no module's does, so
// none hides a module's package.
func Subscribe(eventBus *eventbus.Bus, appService *app.Service, jobQueue *jobqueue.Queue) {
{{- range .Evs}}
	jobqueue.Add(jobQueue, &{{unexported .}}Worker{svc: appService})
	eventbus.Subscribe(eventBus, func(ctx context.Context, e {{$.From}}.{{.}}) error {
		id, ok := eventbus.ID(ctx)
		if !ok {
			return jobqueue.ErrNoEventID
		}
		return jobQueue.Insert(ctx, {{unexported .}}Job{EventID: id, Event: e}, true)
	})
{{- end}}
}
`

const tmplJobsFile = `package app

import "context"

// This file holds the module's background jobs. Each is a type, its input,
// stored as JSON until the job runs, and a Run method doing it. Queue one
// with s.ports.Jobs.Enqueue<Job>; a <Job>Every constant runs it on a
// schedule as well. A failed job is retried: 25 tries in all, waiting
// attempt⁴ seconds between them, unless a <Job>Attempts constant sets its
// tries (the first included) and a <Job>RetryAfter its first wait, which
// doubles after each failure. The generated jobs_gen.go states how long
// each job's retries may take. To wait as an outside service asks (429 or
// 503 with Retry-After), return retry.After(d, err). delivery.Attempt(ctx)
// says which try a run is, n == of on the last.
`

const tmplJob = `{{if .PerTenant}}// {{.Job}} is a background job of the {{.M}} module, run once for every
// {{.Tenant}}, in it{{if .Every}}, every {{.Job}}Every{{end}}. Queue a run for every {{.Tenant}} with
// s.ports.Jobs.Enqueue{{.Job}}ForEvery{{exported .Tenant}}, for the {{.Tenant}} of ctx with
// s.ports.Jobs.Enqueue{{.Job}}.
{{- else}}// {{.Job}} is a background job of the {{.M}} module. Queue it with
// s.ports.Jobs.Enqueue{{.Job}}{{if .Every}}; it also runs every {{.Job}}Every{{end}}.
{{- end}}
type {{.Job}} struct {
	// Add the fields the job needs.
}
{{if .PerTenant}}
// {{.Job}}PerTenant has {{.Job}} run once for every {{.Tenant}} the registry lists.
const {{.Job}}PerTenant = true
{{end}}{{if .Every}}
// {{.Job}}Every is how often {{.Job}} runs, on one instance of the service,
// unless {{upper .M}}_{{upperSnake .Job}}_EVERY says otherwise.
const {{.Job}}Every = {{.Every}}
{{end}}
// Run{{.Job}} does the {{.Job}} job{{if .PerTenant}} for the {{.Tenant}} of ctx{{end}}. It may run more than once: keep it
// idempotent. An error has it retried later, with backoff.
func (s *Service) Run{{.Job}}(ctx context.Context, j {{.Job}}) error {
	return nil
}
`

const tmplJobsGen = `// Package jobs runs the {{.M}} module's background jobs with River: it
// implements the app's Jobs port, and has each job's Run method do it.
package jobs

import (
	"context"
{{- if .JobsUseTime}}
	"time"
{{- end}}
{{- if .PerTenant}}
	"uuid"
{{- end}}

	"github.com/riverqueue/river"
{{if .TenantInJobs}}
	"{{.Imp}}/internal/kernel/{{.Tenant}}"
{{- end}}
{{- if and .PerTenant (not .IsRegistry)}}
	"{{.Imp}}/internal/modules/{{.Registry}}"
{{- end}}
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
{{- if and .PerTenant (not .IsRegistry)}}
	"{{.Imp}}/internal/platform/eventbus"
{{- end}}
	"{{.Imp}}/internal/platform/jobqueue"
)

// Jobs is the {{.M}} module's app.Jobs.
type Jobs struct {
	queue *jobqueue.Queue
}

var _ app.Jobs = (*Jobs)(nil)

// New returns the Jobs queuing on queue.
func New(queue *jobqueue.Queue) *Jobs {
	return &Jobs{queue: queue}
}
{{- if .TenantInJobs}}

// tenantOf names ctx's {{.Tenant}}, in which a unique job is unique; ""
// for none.
func tenantOf(ctx context.Context) string {
	if id, ok := {{.Tenant}}.From(ctx); ok {
		return id.String()
	}
	return ""
}
{{- end}}
{{- if .EveryJobs}}

// Every is how often the module's periodic jobs run, as the deployment sets
// it: each from its variable, by default the job's <Job>Every.
type Every struct {
{{- range .EveryJobs}}
	{{.Name}} time.Duration // {{.EveryVar}}
{{- end}}
}
{{- end}}
{{range .Jobs}}
// {{.Name}} is {{.Retry}}.
type {{unexported .Name}}Args struct {
	Job app.{{.Name}} ` + "`" + `json:"job"{{if .UniqueFor}} river:"unique"{{end}}` + "`" + `
{{- if .PerTenant}}
	// Tenant and Period make a fan-out's run unique: a second fan-out of
	// the period queues nothing for the {{$.Tenant}}.
	Tenant string ` + "`" + `json:"tenant,omitempty" river:"unique"` + "`" + `
	Period string ` + "`" + `json:"period,omitempty" river:"unique"` + "`" + `
{{- else if and .Unique $.Tenant}}
	// Tenant makes the job unique in its {{$.Tenant}}: another {{$.Tenant}}'s equal
	// job is queued.
	Tenant string ` + "`" + `json:"tenant,omitempty" river:"unique"` + "`" + `
{{- end}}
}

func ({{unexported .Name}}Args) Kind() string { return "{{$.M}}.{{.Name}}" }
{{- if or .Attempts .UniqueFor .Limited}}

// InsertOpts gives River, on every insert of {{.Name}}:{{if .Attempts}} its attempts;{{end}}{{if .UniqueFor}} its uniqueness
// (an equal job{{if $.Tenant}} of the {{$.Tenant}}{{end}} queued in the same period of {{.Name}}UniqueFor is not
// queued);{{end}}{{if .Limited}} its queue, which runs at most {{.Name}}MaxRunning at once;{{end}}
func ({{unexported .Name}}Args) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
{{- if .Attempts}}
		MaxAttempts: app.{{.Name}}Attempts,
{{- end}}
{{- if .UniqueFor}}
		UniqueOpts: river.UniqueOpts{ByArgs: true, ByPeriod: app.{{.Name}}UniqueFor},
{{- end}}
{{- if .Limited}}
		Queue: "{{$.M}}_{{.Queue}}",
{{- end}}
	}
}
{{- end}}

// Enqueue{{.Name}} queues j{{if .UniqueFor}}, unless an equal job was queued in this period of
// {{.Name}}UniqueFor{{else if .UniqueWhileQueued}}, unless an equal job is waiting to start
// ({{.Name}}UniqueWhileQueued){{end}}.
func (j *Jobs) Enqueue{{.Name}}(ctx context.Context, job app.{{.Name}}) error {
	return {{if .UniqueWhileQueued}}j.queue.InsertUnlessWaiting(ctx, {{template "jobArgs" (jobArgs $ .)}}){{else}}j.queue.Insert(ctx, {{template "jobArgs" (jobArgs $ .)}}, false){{end}}
}
{{- if .Delayed}}

// Enqueue{{.Name}}At queues j to run at at{{if .UniqueFor}}, unless an equal job runs in that
// period of {{.Name}}UniqueFor{{else if .UniqueWhileQueued}}, unless an equal job is waiting to
// start by then ({{.Name}}UniqueWhileQueued){{end}}.
func (j *Jobs) Enqueue{{.Name}}At(ctx context.Context, job app.{{.Name}}, at time.Time) error {
	return j.queue.InsertAt{{if .UniqueWhileQueued}}UnlessWaiting{{end}}(ctx, {{template "jobArgs" (jobArgs $ .)}}, at)
}
{{- end}}

type {{unexported .Name}}Worker struct {
	river.WorkerDefaults[{{unexported .Name}}Args]
	svc *app.Service
{{- if .TimeoutSetting}}
	timeout time.Duration // the settings' {{.Name}}Timeout
{{- end}}
{{- if .SharedLimit}}
	queue  *jobqueue.Queue
	shared *jobqueue.SharedLimit // {{.Name}}SharedLimit: {{quote .SharedLimit}}
{{- end}}
}

func (w *{{unexported .Name}}Worker) Work(ctx context.Context, job *river.Job[{{unexported .Name}}Args]) error {
{{- if .SharedLimit}}
	return w.shared.Run(ctx, w.queue, {{if .Timeout}}app.{{.Name}}Timeout{{else if .TimeoutSetting}}w.timeout{{else}}0{{end}}, func(ctx context.Context) error {
		return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
			return w.svc.Run{{.Name}}(ctx, job.Args.Job)
		})
	})
{{- else}}
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		return w.svc.Run{{.Name}}(ctx, job.Args.Job)
	})
{{- end}}
}
{{- if .SharedLimit}}

// Timeout is {{.Name}}'s own, and the time a run may wait for its turn among
// the jobs that share its limit.
func (w *{{unexported .Name}}Worker) Timeout(*river.Job[{{unexported .Name}}Args]) time.Duration {
	return w.shared.Timeout({{if .Timeout}}app.{{.Name}}Timeout{{else if .TimeoutSetting}}w.timeout{{else}}0{{end}})
}
{{- else if .Timeout}}

// Timeout cancels a run of {{.Name}} after {{.Name}}Timeout.
func (w *{{unexported .Name}}Worker) Timeout(*river.Job[{{unexported .Name}}Args]) time.Duration {
	return app.{{.Name}}Timeout
}
{{- else if .TimeoutSetting}}

// Timeout cancels a run of {{.Name}} after the settings' {{.Name}}Timeout.
func (w *{{unexported .Name}}Worker) Timeout(*river.Job[{{unexported .Name}}Args]) time.Duration {
	return w.timeout
}
{{- end}}
{{- if .RetryAfter}}

// NextRetry waits {{.Name}}RetryAfter after a first failure, doubling.
func (w *{{unexported .Name}}Worker) NextRetry(job *river.Job[{{unexported .Name}}Args]) time.Time {
	return jobqueue.NextRetry(job.JobRow, app.{{.Name}}RetryAfter)
}
{{- end}}
{{- if .PerTenant}}

// {{unexported .Name}}EachArgs is a fan-out of {{.Name}}: it queues a run for
// every {{$.Tenant}}.
type {{unexported .Name}}EachArgs struct {
	Job       app.{{.Name}} ` + "`" + `json:"job"` + "`" + `
	Scheduled bool ` + "`" + `json:"scheduled,omitempty"` + "`" + `
}

func ({{unexported .Name}}EachArgs) Kind() string { return "{{$.M}}.{{.Name}}.each" }

// Enqueue{{.Name}}ForEvery{{exported $.Tenant}} queues a run of job for every {{$.Tenant}}.
func (j *Jobs) Enqueue{{.Name}}ForEvery{{exported $.Tenant}}(ctx context.Context, job app.{{.Name}}) error {
	return j.queue.Insert(ctx, {{unexported .Name}}EachArgs{Job: job}, false)
}

type {{unexported .Name}}EachWorker struct {
	river.WorkerDefaults[{{unexported .Name}}EachArgs]
	queue   *jobqueue.Queue
	tenants jobqueue.Tenants
{{- if .Every}}
	every   time.Duration // how often the fan-out is scheduled
{{- end}}
}

func (w *{{unexported .Name}}EachWorker) Work(ctx context.Context, job *river.Job[{{unexported .Name}}EachArgs]) error {
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		period := jobqueue.Period(job.JobRow, 0)
{{- if .Every}}
		if job.Args.Scheduled {
			period = jobqueue.Period(job.JobRow, w.every)
		}
{{- end}}
		return jobqueue.FanOut(ctx, w.queue, w.tenants, func(id uuid.UUID) river.JobArgs {
			return {{unexported .Name}}Args{Job: job.Args.Job, Tenant: id.String(), Period: period}
		})
	})
}
{{- end}}
{{end}}
{{- if and .PerTenant (not .IsRegistry)}}
// tenantAddedJob is a {{.Registry}}.{{exported .Tenant}}Added in the module's inbox:
// the {{.Tenant}} joins the module's list, unless it was removed.
type tenantAddedJob struct {
	EventID string    ` + "`" + `json:"event_id" river:"unique"` + "`" + `
	ID      uuid.UUID ` + "`" + `json:"id"` + "`" + `
}

func (tenantAddedJob) Kind() string { return "{{.M}}.tenants.added" }

type tenantAddedWorker struct {
	river.WorkerDefaults[tenantAddedJob]
	queue *jobqueue.Queue
}

func (w *tenantAddedWorker) Work(ctx context.Context, job *river.Job[tenantAddedJob]) error {
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		return jobqueue.AddTenant(ctx, w.queue, job.Args.ID)
	})
}

// tenantRemovedJob is a {{.Registry}}.{{exported .Tenant}}Removed in the module's
// inbox: the {{.Tenant}} leaves the module's list, for good.
type tenantRemovedJob struct {
	EventID string    ` + "`" + `json:"event_id" river:"unique"` + "`" + `
	ID      uuid.UUID ` + "`" + `json:"id"` + "`" + `
}

func (tenantRemovedJob) Kind() string { return "{{.M}}.tenants.removed" }

type tenantRemovedWorker struct {
	river.WorkerDefaults[tenantRemovedJob]
	queue *jobqueue.Queue
}

func (w *tenantRemovedWorker) Work(ctx context.Context, job *river.Job[tenantRemovedJob]) error {
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		return jobqueue.RemoveTenant(ctx, w.queue, job.Args.ID)
	})
}

{{end}}
// Register has queue run the module's jobs with svc{{range .Jobs}}{{if .Every}}, and schedules {{.Name}}{{end}}{{end}}{{if .PerTenant}};
// {{if .IsRegistry}}its per-tenant jobs run for the {{.Tenant}}s svc, the registry, lists{{else}}its per-tenant jobs run for the {{.Tenant}}s of its list, which the registry's events on bus keep{{end}}{{end}}.
func Register(queue *jobqueue.Queue, svc *app.Service{{if .EveryJobs}}, every Every{{end}}{{if .JobSettings}}, settings app.Settings{{end}}{{if .SharedJobs}}, shared *jobqueue.SharedLimits{{end}}{{if and .PerTenant (not .IsRegistry)}}, bus *eventbus.Bus{{end}}) {
{{- if .PerTenant}}
	perTenant := {{if .IsRegistry}}svc.Tenants{{else}}jobqueue.Listed(queue){{end}}
{{- end}}
{{- if and .PerTenant (not .IsRegistry)}}
	jobqueue.Add(queue, &tenantAddedWorker{queue: queue})
	jobqueue.Add(queue, &tenantRemovedWorker{queue: queue})
	eventbus.Subscribe(bus, func(ctx context.Context, e {{.Registry}}.{{exported .Tenant}}Added) error {
		id, ok := eventbus.ID(ctx)
		if !ok {
			return jobqueue.ErrNoEventID
		}
		return queue.Insert(ctx, tenantAddedJob{EventID: id, ID: e.ID}, true)
	})
	eventbus.Subscribe(bus, func(ctx context.Context, e {{.Registry}}.{{exported .Tenant}}Removed) error {
		id, ok := eventbus.ID(ctx)
		if !ok {
			return jobqueue.ErrNoEventID
		}
		return queue.Insert(ctx, tenantRemovedJob{EventID: id, ID: e.ID}, true)
	})
{{- end}}
{{- range .Jobs}}
	jobqueue.Add(queue, &{{unexported .Name}}Worker{svc: svc{{if .TimeoutSetting}}, timeout: settings.{{.Name}}Timeout(){{end}}{{if .SharedLimit}}, queue: queue,
		shared: shared.Of({{quote .SharedLimit}}, {{if .MaxRunning}}app.{{.Name}}MaxRunning{{else}}settings.{{.Name}}MaxRunning(){{end}}, "{{$.M}}.{{.Name}}"){{end}}})
{{- if .Limited}}
	jobqueue.Limit(queue, "{{$.M}}_{{.Queue}}", {{if .MaxRunning}}app.{{.Name}}MaxRunning{{else}}settings.{{.Name}}MaxRunning(){{end}})
{{- end}}
{{- if .UniqueFor}}
	jobqueue.Remember(queue, app.{{.Name}}UniqueFor)
{{- end}}
{{- if .PerTenant}}
	jobqueue.Add(queue, &{{unexported .Name}}EachWorker{queue: queue, tenants: perTenant{{if .Every}}, every: {{template "jobEvery" .}}{{end}}})
{{- if .Every}}
	queue.Every({{template "jobEvery" .}}, {{unexported .Name}}EachArgs{Scheduled: true})
{{- end}}
{{- else if .Every}}
	queue.Every({{template "jobEvery" .}}, {{unexported .Name}}Args{})
{{- end}}
{{- end}}
}
`
