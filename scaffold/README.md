# trellis: one shape for every Go service

Every service starts from the scaffold and keeps its shape, whatever it
does: a **modular monolith of ports and adapters** that passes the shared
architecture rules, checked by the archtest module:
`go run github.com/rdmnl/trellis/archtest/tools/describe` lists every rule and table, at
the version the project pins. You never decide where code goes or how it is wired. The
**scaffold**, a Go tool pinned in `go.mod`, writes the code every service
shares, creates the structure and generates the wiring. You write business
code only, in the files listed below.

This guide ships with the scaffold. In a project, `go tool scaffold docs`
prints it for the scaffold version the project pins, so it always describes
the code the project has: `go tool scaffold docs <topic>` prints one
section, `go tool scaffold docs all` the whole guide. Read the topic before
changing that part of a project; the scaffold's errors and checks name the
topic to read.

## Start

```sh
go tool scaffold init github.com/acme/shop shop   # once: module path, binary name, shared code
go tool scaffold enable postgres                   # once, if the service keeps data (before any store)
go tool scaffold enable auth                       # once, if requests carry tokens of an issuer
go tool scaffold enable tenancy workspace          # once, if the service keeps tenants apart (after postgres and auth)
go tool scaffold module orders                     # then one module per business capability
```

## Commands

| Command | What it makes |
|---|---|
| `init <module-path> <service>` | Names the Go module and the binary (`cmd/<service>`), and writes the code every service shares. Run once, first. |
| `enable postgres` | Keeps every module's data in PostgreSQL (see [Data](#data-postgresql)). Run once, before any `store`. |
| `enable auth` | Verifies each request's token and gives handlers and apps its caller; every route says who may call it (see [Authentication](#authentication)). Run once. |
| `enable tenancy <name>` | Keeps tenants apart in the database: each request, job and event works in one tenant's rows. `<name>` is the business's word for a tenant (`workspace`, `org`), chosen once (see [Tenancy](#tenancy)). Run once, after `enable postgres` and `enable auth`. |
| `enable storage` | Keeps modules' files in an S3-compatible object store (`STORAGE_URL`; see [Files (object storage)](#files-object-storage)). Run once. |
| `enable sentry` | Reports every error the service logs to Sentry (`SENTRY_DSN`; see [Errors in Sentry](#errors-in-sentry)). Optional; run once. |
| `enable openapi` | Keeps the service's API specs in `api/openapi/`, OpenAPI 3.1: every request body is checked against its operation's schema, and archtest keeps the operations and the modules' routes the same (see [API specs (OpenAPI)](#api-specs-openapi)). Writes a first spec. Optional; run once. |
| `module <name>` | A module: its contract, domain, app and assembly. Named after what it does in the business: the name of a package of the platform or the kernel (`storage`, `problem`, `sse`, their test helpers) is refused, since generated files would import both. |
| `adapter <module> httpapi` | An HTTP API for the module. |
| `adapter <module> store` | A `Store` port and the adapter that implements it. |
| `adapter <module> objects` | An `Objects` port and the adapter that implements it on the module's handle on the object store. Needs storage. |
| `adapter <module> worker` | A long-running loop for the module, calling its app. For work that can be queued or scheduled, use `job`. |
| `adapter <module> cli` | Commands of the module, run by the service's binary: `<service> <module> <command> [arguments]` (see [Processes](#processes-api-and-worker)). |
| `dep <from> <to>` | Lets `<from>` call `<to>`: a port in `<from>`'s app and a `<to>client` adapter. Refuses cycles. |
| `event <module> <Event>` | Declares an event in the module's contract and generates its publisher. |
| `subscribe <module> <from> <Event>` | Lets `<module>` react to `<from>`'s event: a handler in its app and a converter in a subscriber adapter. With postgres, through the module's inbox. |
| `job-stats <module>` | Lets the module read what every module's job queue holds, for a health page: a `JobStats` port (see [Data](#data-postgresql)). Needs postgres. |
| `job <module> <Job> [<every>] [--per-tenant]` | A background job of the module, run by River: its input type and `Run<Job>` in `app/jobs.go`, queued with `s.ports.Jobs.Enqueue<Job>`. With `<every>` (`30s`, `1h`), it also runs on that schedule, which `<MODULE>_<JOB>_EVERY` changes. With `--per-tenant` (tenancy), it runs once in every tenant: the registry's, which other modules learn from its events (see [Tenancy](#tenancy)). Needs postgres. |
| `tickets <module>` | Lets the module seal **tickets**, strings handed outside that bring work back to the tenant it was in: `internal/app/tickets.go`, where it lists their purposes, and a `Tickets` port on its Service. The service then requires `TICKET_KEYS`. Needs tenancy. |
| `tenant-gate` | Keeps **read-only tenants** (frozen until they pay, suspended, under a legal hold) from being changed: the registry's contract gets `ReadOnly`, a stub in its app and a test that fails until it is implemented, and the root answers every request that may write in a read-only tenant with the refusal `ReadOnly` returns, but those its spec marks `x-tenant-read-only: allowed` (see [Tenancy](#tenancy)). Needs a registry and enable openapi. |
| `tenants <module>` | Makes the module the **registry**, which lists the tenants per-tenant jobs run for: `Tenants` in its contract's `Service`, a stub in its app and a test that fails until it is implemented; the events `<Name>Added` and `<Name>Removed`, which it publishes; and a generated daily job announcing every tenant again. Run again for another module to move it. Needs tenancy. |
| `postgres-image <image>` | The test PostgreSQL server's image, with a tag or a digest (`pgvector/pgvector:0.8.1-pg18`): one with every extension the service declares. Needs postgres. |
| `postgres-extension <name> <version>` | Declares an extension the service needs, at version or later (`vector 0.8`); run again to change the version. The admin step creates it, `cmd/migrate` checks it, postgrestest creates it in each test database (see [Data](#data-postgresql)). Needs postgres. |
| `gateway <module> <name>` | Lets the module reach a service outside this one (an email API, a payment provider): a port named after it in the app (`mailer` → `Mailer`; given with capitals, `OpenAI`, as given), and its adapter in `adapter/gateway/<name>/`, configured by the module's settings or its own. |
| `standin <module> <gateway>` | A local stand-in for the gateway, in `adapter/gateway/<name>/standin/`, which `STANDINS=<module>/<gateway>` puts in its place; and the port's one test, which both run (see [Stand-ins](#stand-ins)). |
| `setting <module> <Name> <type> [<default>]` | A setting of the module, read from `<MODULE>_<NAME>` when the service starts: a field of `app/settings.go`. Required unless given a default. See [Configuration](#configuration). |
| `scope <module> <name>` | A scope of the module, `<module>:<name>` (`orders:read`): a typed constant `Scope<Name>` in its contract's `scopes.go`, for routes to require. Needs auth. |
| `scopes [-v\|--json]` | Lists every scope of the service and what it allows, the first sentence of its doc: what the issuer maps roles to. `-v` gives every doc in full; `--json` gives, for tools and agents, each scope's module, constant, kernel constant, file, summary and doc. |
| `lint` | Runs golangci-lint with archtest's configuration, once for each build archtest checks, its tags included (see [Checking the rules](#checking-the-rules)). |
| `env` | Lists every environment variable the service reads, as an env file: the required ones to fill in, the optional ones at their defaults. |
| `devcontainer` | A dev container (VS Code, Codespaces), `.devcontainer/devcontainer.json`: the Go release `go.mod` pins, golangci-lint at the version archtest's configuration is for, and Docker inside the container, where the tests start their own servers (see [Tests](#tests)). Every sync keeps its versions in step; delete it and write your own to keep it apart. Run once. |
| `eject [--confirm]` | Makes the service stop depending on the scaffold and on archtest, for good (see [Leaving the scaffold](#leaving-the-scaffold)). Without `--confirm` it only says what it does. |
| `docs [<topic>\|all]` | Prints this guide, as the scaffold version the project pins has it: the list of topics, one topic (`docs gateways`), or all of it. Needs no project. |
| `sync` | Rewrites every file the scaffold owns, from its version and the directories, runs sqlc, and removes the generated files it no longer produces. Every other command runs it too. |

A command that fails, `sync` too, changes nothing: refused, or stopped
half-way (no network to download a module), it takes back what it wrote. A
file you save while it runs stays as you saved it. Fix the error and run it
again.

Names: a module is lower-case letters and digits, named after what it does
(`orders`, `billing`). Structure words and catch-alls (`store`, `app`,
`util`, `common`, ...) are refused, and so are names ending in `client` or
`events`. An event is an exported name in the past tense (`OrderPaid`).

## The shape

```
cmd/<service>/main.go                         os.Exit(root.Main()); nothing else
internal/root/                                config, logger, telemetry, signals, HTTP server, shutdown (generated)
internal/root/telemetry.go                    safeKeys: the attributes of yours that may leave the region (written once, yours)
internal/root/modules_gen.go                  builds every module, dependencies first
internal/root/process_gen.go                  PROCESS: what a process runs, all, api or worker
internal/kernel/<name>/                       value types every module shares (add when needed)
internal/kernel/problem/                      refusals a client acts on: kinds, codes, fields at fault (generated)
internal/kernel/caller/                       who is calling: the caller in the context (enable auth; generated)
internal/kernel/delivery/                     the ID of the event or message being handled (generated)
internal/kernel/paging/                       a long list, a page at a time: by cursor or by page number (generated)
internal/kernel/txmode/                       the isolation or read-only mode Tx.Do begins a transaction with (generated)
internal/kernel/ticketerr/                    why a ticket does not open: not one, or expired (enable tenancy; generated)
internal/platform/auth/                       verifies tokens; auth.Required, auth.Public, auth.Anonymous; authtest for tests (enable auth; generated)
internal/platform/env/                        reads settings from the environment (generated)
internal/platform/eventbus/                   typed in-process event bus (generated)
internal/platform/httpjson/                   JSON decode/write, problem responses (Fail), request IDs (generated)
internal/platform/openapi/                    checks request bodies against the API specs' schemas (enable openapi; generated)
internal/platform/lifecycle/                  runs the server and the modules' background work together (generated)
internal/platform/telemetry/                  OpenTelemetry: traces, metrics, trace IDs in logs (generated)
internal/platform/redact/                     what errors, logs, traces and metrics may carry out of the region (generated)
internal/platform/postgres/                   the shared pool, per-module schema and role, migrations, outbox (enable postgres; generated)
internal/platform/jobqueue/                   per-module River client: jobs and inboxes (enable postgres; generated)
internal/modules/<m>/<m>.go                   contract: Service interface, data types, sentinel errors, the codes of its fields
internal/modules/<m>/events.go                contract: the module's events
internal/modules/<m>/scopes.go                contract: the module's scopes (enable auth)
internal/modules/<m>/assembly/assembly_gen.go builds the module; generated
internal/modules/<m>/internal/domain/         business types and rules
internal/modules/<m>/internal/app/            service.go, ports.go, handlers.go, jobs.go, settings.go, ports_gen.go
internal/modules/<m>/internal/platform/<name>/ the module's own technical code, for it alone (a browser driver, a protocol only it speaks)
internal/modules/<m>/<m>test/env.go           the module's settings for tests of the whole service (written once, yours)
internal/modules/<m>/internal/adapter/
    httpapi/          serves the contract, or the app itself, over HTTP
    worker/           the module's background work
    cli/              the module's commands, run by the service's binary
    store/            implements the Store port; with postgres:
        schema/       goose migrations: the module's tables
        queries/      sqlc queries
        sqlcdb/       sqlc's code (generated)
    <other>client/    implements the port to another module, by calling its contract
    gateway/<name>/   implements a port to a service outside this one (email, payments, storage)
        standin/      its local stand-in, which STANDINS puts in its place
        <name>test/   the port's one test, run by the gateway's tests and the stand-in's
    publisher/        publishes the module's events (generated; with postgres, through an outbox)
    <other>events/    reacts to another module's events: a converter per event (with postgres, through the inbox)
    jobs/             runs the module's jobs with River (generated)
cmd/migrate/                                  applies every module's migrations (enable postgres)
tools/sqlc/                                   sqlc, pinned in a Go module of its own (enable postgres)
sqlc.yaml                                     one entry per module with queries (generated)
api/errors.yaml                               every code the service answers with, for its clients (generated)
api/openapi/<name>.yaml                       an API spec, OpenAPI 3.1: its operations are the modules' routes (enable openapi; yours)
internal/wire/apispec/                        the API specs, in JSON, which the service embeds (enable openapi; generated)
```

Every assembly has the same signature, `New(Resources, Deps) (*Module, error)`:
`Resources` holds what the root gives the module (the logger, the event bus
and, with postgres, the module's handle on the process's one database pool), `Deps` the modules it
calls, as their contract interfaces. An adapter that cannot be built (a
gateway that cannot connect) is its error, which stops the service at
start. Every built module has `Service()`, `RegisterRoutes(mux)`, `Run(ctx)`,
its background work, and `Close()`, which releases what its adapters opened
once the work has stopped; the root closes the modules last built first. The root runs
the HTTP server and every module's `Run` together, or only one of them (see
[Processes](#processes-api-and-worker)). When one fails, all of them stop.

## The flow (always the same)

```
request    → httpapi → <m>.Service (contract) → app.Service → domain
app        → its ports (app.Ports) → adapters: store, <other>client, gateway, publisher
outside service:            app → port → gateway/<name> → the service's API
other module, synchronous:  app → port → <other>client → <other>.Service
other module, asynchronous: app → Events port → publisher → event bus
                            → <m>events subscriber → app handler of the other module
                            (with postgres: publisher → outbox table, in the app's
                             transaction → relay, after commit → event bus
                             → subscriber's inbox: a River job in its schema → app handler,
                             retried until it succeeds)
background jobs:            app → Jobs port → River job in the module's schema → jobs → app
background loop:            worker → app
```

A module never imports another module's packages, except its contract, and
only adapters call another module. Modules never depend on each other in a
cycle: when one would form, the other direction becomes an event.

## Where to put what

| You need to… | Write it in |
|---|---|
| Add an operation the module offers | `<m>.go`: a method on `Service` (`ctx` first, `error` last), plus its request and result types |
| Add a business rule, entity, validation or state change | `internal/domain/` |
| Implement an operation (a use case) | `internal/app/service.go`: a method on `Service`, using `s.ports` |
| Read or write the module's data | Methods on the `Store` port (`internal/app/ports.go`), implemented in `internal/adapter/store/` |
| Add or change a table | The next numbered file in `store/schema/` (`00002_create_orders.sql`); never edit one that has run |
| Add a query | `store/queries/<m>.sql`, named for sqlc, then `scaffold sync`; use it in `store.go` through `sqlcdb` |
| Call another module | `scaffold dep`, then methods on the port in `ports.go`, implemented in `<other>client/` by calling `<other>.Service` |
| Tell other modules something happened | `scaffold event`, add fields to the event in `events.go`, then call `s.ports.Events.Publish<Event>` |
| React to another module's event | `scaffold subscribe`, fill in the input type and `Handle…` in `app/handlers.go`, and the conversion in `<other>events/<event>.go` |
| Make several writes atomic (with their events) | `s.ports.Tx.Do(ctx, func(ctx context.Context) error { … })` in the app, using the `ctx` it passes |
| Do something later, retried until it succeeds | `scaffold job <m> <Job>`, fill in its fields and `Run<Job>` in `app/jobs.go`, and queue it with `s.ports.Jobs.Enqueue<Job>`, inside `Tx.Do` to queue it only if the transaction commits |
| Limit how often a key may do something (failed sign-ins per address a minute, calls per API key) | `ok, after, err := s.ports.Limits.Take(ctx, "failed-key:"+addr, 10, time.Minute)` in the app; refused, `return problem.RetryAfter(ErrTooManyAttempts, after)`, 429 with `Retry-After`. Counted across every instance, at once, outside the transaction, so a failed attempt counts. The client's address comes from the handler, `httpjson.ClientAddr(r)`, which reads `X-Forwarded-For` only from the proxies `HTTP_TRUSTED_PROXIES` names |
| Handle a message from a broker once | the module's worker consumes it, the app handles it inside `s.ports.Once.Do(ctx, consumer, id, fn)`, and the worker acknowledges it once `Do` returns nil (see [Processes](#processes-api-and-worker)) |
| Do something on a schedule | `scaffold job <m> <Job> <every>`: it runs on one instance at a time, every `<Job>Every` |
| Run a long-lived loop (a consumer, a poller of something outside) | `scaffold adapter <m> worker`, then `Run` in `internal/adapter/worker/`, calling the app |
| Run a use case by hand (try it locally, an operator's one-off task) | `scaffold adapter <m> cli`, then a command in `internal/adapter/cli/` that parses its arguments and calls the app; run it as `<service> <m> <command>` |
| Run a use case without an outside service (on a laptop, or with one gateway real) | `scaffold standin <m> <gateway>`, then write the stand-in in `adapter/gateway/<gateway>/standin/`; run with `STANDINS=<m>/<gateway>` |
| Give an entity an ID | `uuid.NewV7()` from the standard library `uuid` package, where the entity is created; `uuid` columns in SQL |
| Read the current time | `s.now()` in the app: an unexported `now func() time.Time` field on `app.Service`, set to `time.Now` by `NewService`, which the app's tests replace (see [Tests](#tests)); domain functions take the time as an argument |
| Expose an endpoint | `internal/adapter/httpapi/`: a route in `Register` and its handler, decoding with `httpjson.Decode`, calling `<m>.Service` and answering any error with `httpjson.Fail` (a route that streams its answer as it is made needs a call taking a function or a channel, which a contract cannot have: `New` may take the module's own `svc *app.Service` instead of `svc <m>.Service`); with auth, registered through `auth.Required`, `auth.Public` or `auth.Anonymous`. Every module registers on the service's one mux with full paths (`GET /v1/orders/{id}`): the scaffold sets no prefix or version, so a service keeps the paths its clients use, and serves several APIs side by side (`/app/v1/…`, `/api/v1/…`). A module whose routes share a base keeps it in a `const` in its `httpapi` |
| Say what a request body may hold (required fields, lengths, values, formats) | With `enable openapi`, the operation's request body schema in its spec, `api/openapi/<name>.yaml`; `httpjson.Decode` refuses a body it does not take, field by field. Rules that need the service's data (a name already taken) are the app's |
| Serve a WebSocket | A route whose handler takes the connection over with a library (a `Libraries` entry for it), behind the route's `auth` wrapper; `drain.OnStop(r.Context(), …)` closes it politely as the service stops (see [Processes](#processes-api-and-worker)) |
| Let only some callers reach a route | `scaffold scope <m> <name>`, then `mux.Handle(pattern, auth.Required(handler, <m>.Scope<Name>))` |
| Know who is calling | `caller.From(ctx)` (`internal/kernel/caller`), in the handler or the app; per-resource checks ("may this caller edit this order") are the app's |
| Pass a large file from a module to another | A method of the contract with one `io.Reader` parameter, and its size (`Put(ctx, name, body io.Reader, size int64) error`), or one `io.ReadCloser` result, which the caller closes (`Open(ctx, name) (io.ReadCloser, error)`): the body of `httpjson.BodyReader` goes on to `Bucket.Put` or `UploadPart` in the other module, never held whole. The reader is read once, during the call. When the client can reach the object store, a presigned link is better still |
| Return an error other modules can test | A sentinel in the contract (`var ErrNoStock = errors.New(...)`); one a client acts on is a refusal, below |
| Refuse a request in a way a client acts on (not found, a conflict, a limit) | A sentinel in the contract made by the refusal's kind, with its code and detail written in it: `var ErrNotFound = problem.NotFound("order_not_found", "the order does not exist")`; the app returns it (see [Errors and logging](#errors-and-logging)) |
| Refuse invalid input, field by field | `return problem.Fields(problem.Field{Pointer: "/name", Code: problem.CodeTooLong}, …)` from the domain or the app, with `problem`'s codes or the contract's own (`const CodeOutOfStock problem.Code = "out_of_stock" // what it means`) |
| Give a list that can grow a page at a time | `httpjson.CursorQuery` or `httpjson.NumberQuery` in the handler, `paging.CursorPage[T]` or `paging.NumberPage[T]` from the contract, and the store's query from `paging.Key` (see [Lists](#lists-pagination)) |
| Share a value type between modules (an ID, money) | A new package `internal/kernel/<name>/`: data and pure functions only |
| Give use cases a technical helper (hash a password, seal a field, a keyed hash, a TOTP code) | A kernel package of plain data and pure functions, the keys passed in as data (`secret.Seal(key, plain)`, the key from the module's settings), rebuilt on each call: the app may call it, and kernel types stay data a contract can carry. A library it uses (`golang.org/x/crypto/...`) gets a `Libraries` entry for that package |
| Check a time zone's name | In the adapter the name comes through: `time.LoadLocation` reads the zone database (files, `ZONEINFO`), which is I/O; the handler refuses an unknown name and gives the app the `*time.Location`, or the checked name |
| Build against a Go module not published yet (another repository of yours, no tag) | A copy of it committed under `third_party/<name>/`, its `go.mod` included, and `replace <module> => ./third_party/<name>` in `go.mod`: the only local `replace` rule 18 accepts. It is outside, like any library (a `Libraries` entry where it is imported), and unchecked; replace the copy by a published version once there is one |
| Share technical code between adapters (a protocol's client used by several modules' gateways) | A new package `internal/platform/<name>/`, with no business types and no templates |
| Technical code only one module needs (a browser driver its gateways use) | `internal/modules/<m>/internal/platform/<name>/`: the platform layer, for that module alone, with no business types. Adapters never import each other, so two gateways share technical code this way |
| Call a service outside this one (send email, charge a card) | `scaffold gateway <m> <name>`, then the port's methods in `app/ports.go`, in the module's terms (`SendReceipt(ctx, Receipt)`), implemented in `adapter/gateway/<name>/`; hosts and keys are settings, HTTP calls go through `telemetry.HTTPClient` |
| Keep what an outside service needs to look like (email templates, request bodies) | In the gateway: `adapter/gateway/<name>/templates/`, embedded with `//go:embed` into an `embed.FS` (or a `string`), which needs no `Globals` entry. Templates edited at run time are the module's data: a table in its schema, managed through its contract |
| Give a module a setting (a limit, a host, a key) | `scaffold setting <m> <Name> <type> [<default>]`, document it in `app/settings.go`, and read it as `s.ports.Settings.<Name>`; checks across settings go in `Validate` |
| Configure the service | Environment variables only, read by the root at start; `scaffold env` lists them all |
| Trace a step of your own | `otel.Tracer("<module>").Start(ctx, "<step>")` in an adapter; HTTP, queries, the outbox and event handlers are traced already |

## Files: yours or generated

- **Generated: never edit.** Every file whose name ends in `_gen.go` (or
  `_gen_test.go`) and that starts with `// Code generated by scaffold. DO NOT
  EDIT.`: the root, the shared platform packages and their tests, and what
  the scaffold derives from the directories (assemblies, `Ports`,
  publishers, subscriber registration, the root's wiring). To change one,
  change the directories or run a command; `sync` rewrites it. Also
  generated: `sqlc.yaml` and sqlc's `sqlcdb/`.
- **Taking one file over.** Remove a generated file's header and it is
  yours: `sync` keeps it as it is (it says `kept`), never removes it, and
  no longer updates it, so after an upgrade you compare it with what the
  scaffold would write yourself. Put the header back to hand it back. To
  take every file over, see [Leaving the scaffold](#leaving-the-scaffold).
- **Yours.** Everything else. `scaffold` creates these files once, or appends
  one declaration to them (a port to `ports.go`, an event to `events.go`, a
  handler to `handlers.go`), and never touches them again.
- **Do not create directories by hand** under `internal/modules/<m>/internal/adapter/`:
  `sync` refuses an adapter it does not know.

### Installing

The scaffold is a Go tool pinned in each service's `go.mod`, so everyone
working on the service, and CI, run the same version:

```sh
go mod init github.com/acme/shop
go get -tool github.com/rdmnl/trellis/scaffold@latest
go tool scaffold init github.com/acme/shop shop
```

`init` adds archtest (`github.com/rdmnl/trellis/archtest`) at the version
this scaffold was released with.

Tests that need a database or an object store need their servers:
PostgreSQL through `postgrestest` (see [Data](#data-postgresql)), and
`TEST_STORAGE_URL` with storage (see [Files](#files-object-storage)).

### Upgrading

A service gets a newer scaffold's fixes and features like any dependency:

```sh
go get -tool github.com/rdmnl/trellis/scaffold@vX.Y.Z
go tool scaffold sync      # rewrites every generated file, removes those it no longer produces
go mod tidy
```

`sync` also raises archtest to the release this scaffold ships with, never
lower: a newer archtest release never turns a passing build red.

Files you own are never touched by an upgrade, so a newer scaffold never
changes their shape. When a release changes what your own code must look
like, or a generated API your code calls, the changelog's **Migrate by
hand** section for that release says what to change. `sync` records the
release that ran it (`internal/root/scaffold_gen.go`), so after an upgrade
it says which release you came from, and that every release after it is to
be read.

### Leaving the scaffold

`go tool scaffold eject --confirm` makes the service depend on neither the
scaffold nor archtest, keeping its shape and its checks. Commit first: it
cannot be undone. It syncs once more, then:

- every generated file becomes yours: no header, no `_gen` in its name
  (`ports_gen.go`, whose name `ports.go` is taken, is `ports_wiring.go`);
- the archtest tables gain an entry, with why, for each thing the
  scaffold's code did that only a generated file may do without one (its
  goroutines, package-level values, config reads, global setters, tests
  spanning a package's files), and lose the `scaffold` generator;
- archtest, at the version the service pins, is copied into
  `tools/archtest/` (test code, so in no layer), with its lint
  configuration: CI lints with `--config tools/archtest/golangci/config.yml`;
- with API specs, the project gets the command that writes their JSON,
  which the service embeds: `go run ./tools/apispec` after editing a spec
  (its test fails until then);
- this guide is written to `docs/architecture.md`, and every `go tool
  scaffold docs` pointer in the code names its section there;
- `go.mod` drops `github.com/rdmnl/trellis/scaffold` and `github.com/rdmnl/trellis/archtest`.

From then on nothing regenerates the wiring: a new module, adapter, event or
job is written by hand, in the shape this guide describes (assembly,
`Ports`, the root's wiring, the archtest tables, `sqlc.yaml`), and archtest
checks it. sqlc stays: `go -C tools/sqlc tool sqlc generate -f
../../sqlc.yaml`, after deleting the store's `sqlcdb/`.

## Data (PostgreSQL)

With `enable postgres`, each module owns a PostgreSQL **schema** named after
it, and a **role** (`<database>_<module>`) that owns that schema and nothing
else. Every query of a module acts as its role, with its schema as the
search path, so SQL names the module's tables unqualified.

- **One pool per process.** The root opens one pool (`postgres.OpenFor`) and
  gives each module a handle on it (`*postgres.DB`, in `Resources.DB`).
  Every checkout sets the connection to the module's role and search path
  (and, with tenancy, the tenant) in one statement, so a checkout costs one
  round trip, and a connection serves every module in turn. A checkout for
  no module is refused. The pool has `max(10, NumCPU)`
  connections, or `pool_max_conns` in `DATABASE_URL`
  (`...?pool_max_conns=20`): the process's whole count, which is what to
  weigh against the server's `max_connections`. Connect directly, or
  through a pooler in session mode only: a checkout sets its module's role
  at the session level, which a pooler in transaction mode (PgBouncer's
  `pool_mode = transaction`) would hand to other clients' queries, and the
  relays' listener needs its session too. The old `*pgxpool.Pool` of
  a module's own is gone: `sync` stops at a module file that still names
  it.
- **Background work never takes a request's connection.** The pool is
  divided by what `PROCESS` runs. One connection is the relays' listener
  (below) when a module records events and the process runs background
  work. `PROCESS=api` gives the rest to requests. `PROCESS=worker` keeps
  one for `GET /readyz`, which then answers at once however busy the jobs
  are, and gives the rest to background work: jobs, relays, event
  handlers. `PROCESS=all` splits the rest in half. A command
  (`<service> <module> <command>`) has them all. Requests and background
  work have at least two each, even when `pool_max_conns` says fewer in all:
  give a pool 8 or more. Code running a job, a relay or a handler checks out
  from background work's part on its own (`postgres.Background(ctx)` marks
  the context; the platform sets it).
- **Work inside a transaction may need a second connection:** another
  module's transaction it begins through a contract, `Limits.Take`, a
  relay's delivery. Each part of the pool therefore begins at most one
  transaction fewer than it has connections; the next `Tx.Do` waits its
  turn (as long as its `ctx` allows). With one always free, transactions
  never all wait for each other. Two levels are covered: a third
  transaction begun inside the second is not, so keep calls between modules
  in a transaction shallow.
- **PostgreSQL ends what runs too long,** so one bad query does not hold its
  locks and its connection for ever: a request's statement after
  `DATABASE_STATEMENT_TIMEOUT` (`30s`), one of background work after
  `DATABASE_BACKGROUND_STATEMENT_TIMEOUT` (`5m`), and a transaction that
  waits for its next statement after `DATABASE_IDLE_TRANSACTION_TIMEOUT`
  (`1m`: keep slow outside calls out of `Tx.Do`). `0` is no limit, and a
  limit in `DATABASE_URL` itself stays. A job's scan known to take longer
  asks for it: `s.ports.Tx.Do(txmode.With(ctx, txmode.Mode{StatementTimeout:
  20 * time.Minute}), fn)`. `cmd/migrate` has none of these limits.
- **A module's slow queries should not take every request's connection.**
  `db.RequestConns()` is how many connections this process has for
  requests, every module's together, after the division above. An adapter
  limiting its slow queries sizes the limit with it in its `New` (a store:
  `make(chan struct{}, max(1, db.RequestConns()/2))`), so it follows
  `pool_max_conns` and `PROCESS`. It is 1 in a process that serves no
  requests: apply the limit to requests' queries only, and limit a job's
  with `<Job>MaxRunning`.
- **Each module's SQL is its own text.** pgx caches one prepared statement
  per SQL text and connection, and two modules can send the same text
  (`SELECT v FROM t`) about different tables, with different result types,
  on one connection. The handle (`DB`, and every transaction it begins)
  appends `-- module <name>` to each query, so each module gets its own
  statement. There is no `DB.Acquire`: a raw connection would bypass the
  marker.

- **No cross-module foreign keys, joins or queries.** Another module's row is
  referred to by its ID, as a plain column. Its existence is checked through
  that module's contract when writing; its changes arrive as events. Three
  layers refuse a cross-module reference: `sync` (with an explanation), sqlc
  (each module sees only its own schema) and PostgreSQL (the role has no
  rights on another schema). So any module can move to its own database.
- **Migrations** are goose SQL files in `store/schema/`. `cmd/migrate`
  applies each module's migrations in its schema, as its role, recorded in
  the module's own `goose_db_version`. Run it before the service.
- **Queries** are sqlc files in `store/queries/`. `sync` runs sqlc and
  writes `store/sqlcdb/`. sqlc is pinned in `tools/sqlc`, a Go module of its
  own, so its many dependencies stay out of the service's `go.mod`; it needs
  a C compiler (cgo). sqlc's types never leave the store package: `store.go`
  maps them to and from domain types. Its `:copyfrom` and `:batch…` queries
  work as the others do, in the transaction of `Tx.Do` too; but PostgreSQL
  refuses `COPY` into a table with a tenant's policy: with tenancy, insert
  many rows with `INSERT … SELECT unnest(…)`.
- **Transactions:** the app has a `Tx` port. Everything it does with the
  `ctx` that `s.ports.Tx.Do` passes commits together or not at all: every
  `Store` call (stores run their queries on `queries(ctx, s.db)`, which joins
  the transaction) and every published event. A transaction never spans two
  modules: another module's handle never joins it. It begins at the
  database's default, READ COMMITTED; a report reading several statements
  from one snapshot begins its transaction read only, at REPEATABLE READ:
  `s.ports.Tx.Do(txmode.ReadOnlySnapshot(ctx), fn)` (`internal/kernel/txmode`;
  `txmode.With(ctx, txmode.Mode{Isolation: txmode.Serializable})` for
  SERIALIZABLE, whose commit can fail when a concurrent transaction made
  its reads stale: try again). `fn`'s `ctx` asks for no mode, so another
  module's transactions it begins have the default; a `Tx.Do` that joins a
  transaction may not ask for one.
- **Events: transactional outbox.** Publishing records the event in the
  module's `outbox` table, in the app's transaction, so an event is
  published if and only if its writes commit. A relay, part of the module's
  `Run`, publishes the recorded events on the bus, oldest first, and
  deletes them. Only one relay per module delivers at a time, across every
  instance. The `outbox` table belongs to `platform/postgres`, and a
  module's own SQL never names it. A module whose events another
  module handles has a schema and an outbox even when it has no store: a
  worker process relays them, so it reads that module's settings too.
- **An event that fails to publish is tried again, in order.** It stays
  with its error (`last_error`) and is tried again after 1 s, then twice as
  long each time, up to every 10 minutes; the events after it wait, so the
  order holds. After 20 failures (about two hours) it is **parked**: logged
  at ERROR, counted in `outbox.parked`, no longer tried, and the events
  after it go on. Fix the cause, then `UPDATE <module>.outbox SET attempts
  = 0, retry_at = '-infinity' WHERE id = …` sends it again.
- **Relays are woken, and look when they are not.** Recording an event
  also sends a notification (`pg_notify` on the `outbox` channel) that
  goes out when the transaction commits. Each process running background
  work keeps one connection listening on it, counted in the pool, and
  wakes the module's relay: an event reaches its subscribers' inboxes in a
  few milliseconds when recorded in the same process, and well under a
  second from another (`PROCESS=api` recording, `PROCESS=worker`
  relaying). A relay delivers for about 5 seconds at a time, then deletes
  what it delivered and goes on, so a backlog drains however slow each
  delivery is. A relay also looks by itself, every 500 ms while it finds
  events and up to every 2 s while it finds none, one statement each time:
  the safety net while the listener reconnects (it does so on its own,
  logging a warning), when events take up to 2 s. A relay holds a
  connection while it delivers, and the delivery takes another, which the
  pool keeps free (above).
- **Each subscriber has an inbox.** The relay delivers an event to each
  subscribing module's inbox: a River job in that module's schema, queued
  once per event (the job is unique by the event's ID, `<module>/<outbox
  id>`). The event leaves the outbox when every inbox has it. River then runs
  the module's handler, outside the relay, and retries it with backoff when
  it fails (25 attempts over about three weeks); a job that runs out of
  attempts stays in `river_job` as discarded. One subscriber failing never
  holds up another, nor the publisher.
- **Delivery is at least once.** A handler can run twice for one event, so
  it is idempotent (`INSERT … ON CONFLICT DO NOTHING`, a unique key). A
  write with no natural key of its own (an entry appended to a log) keys it
  by the event's ID, `delivery.ID(ctx)` (`internal/kernel/delivery`), the
  same each time the event is delivered again; or the handler runs inside
  `s.ports.Once.Do(ctx, "<handler>", id, fn)`. Inside `Tx.Do`, its writes,
  the events it publishes and the jobs it queues commit together.
- **Jobs** (`scaffold job`) are River jobs in the module's schema, run by
  the module's River client as its role: up to 10 at a time per instance,
  retried with backoff, each continuing the trace it was queued in. Each
  failed attempt is logged at WARN; the last, after which River discards the
  job, at ERROR (reported to Sentry with `enable sentry`). A
  periodic job runs on one instance at a time. Every module's schema has
  River's tables, which `cmd/migrate` keeps up to date; like `outbox`, a
  module's own SQL never names them. [River UI](https://riverqueue.com/docs/river-ui)
  shows a module's jobs when pointed at its schema.
- **Retries per job.** By default a failed job is retried 25 times, about
  three weeks in all (River's attempt⁴ seconds). A job sets its own with two
  constants beside its type in `app/jobs.go`: `<Job>Attempts` (tries in
  all) and `<Job>RetryAfter` (the first wait, doubling each time, ±10%,
  never more than a day). `sync` states each job's whole window in a comment
  on its generated type ("tried 12 times in all, … its last try starts up to
  1d10h7m after the first fails"): doubling is easy to misjudge. An outside
  API answering 429 or 503 with `Retry-After` is not a failure: return
  `retry.After(d, err)` (`internal/kernel/retry`) and the job runs again
  after `d` (at most a day), without spending an attempt; it can wait so at
  most as many times as it has attempts. A run knows which attempt it is:
  `n, of, _ := delivery.Attempt(ctx)` (`internal/kernel/delivery`), `n ==
  of` on the last, so a job that must give up cleanly (fail the order, tell
  the user) does so then, rather than counting its tries itself. An event
  handler's run has it too.
- **A run lost with its process** (killed, out of memory, its machine gone)
  leaves its job running until River takes it back: `delivery.RescueAfter`
  (an hour) after the run started, or the job's timeout when that is
  longer, found by a look every 30 seconds. It is then tried again as after
  a failure. Lost on its last attempt, it is discarded, with no ERROR line
  and no run to clean up after it. So work that must be given up by a
  deadline whatever happens to its job has a delayed check (below), at a
  deadline that counts each attempt as the longer of its timeout and
  `delivery.RescueAfter` plus a minute. A process that stops in good order
  loses no run: one that does not end in time is cut short and tried
  again at once, without spending an attempt.
- **More per job,** with constants beside its type in `app/jobs.go`:
  - `<Job>Timeout` (a `time.Duration`): how long a run may take before
    its context is cancelled and the attempt fails; by default River's
    minute. A job calling slow outside services gives itself longer.
  - `<Job>UniqueFor` (a `time.Duration`): a job equal to one already
    queued in the same period (by every field of its type; periods are
    aligned to the clock, in UTC) is not queued again, and `Enqueue<Job>`
    returns nil. A run that is done still counts in its period: "at most
    one such email per account a minute" is `SendWelcomeUniqueFor =
    time.Minute` with the account in the job. With tenancy, it is unique in
    its tenant. A module's jobs that are done are kept for a day, or for its
    longest `UniqueFor` when that is longer: a job that runs often beside one
    unique for a month leaves a month of rows.
  - `<Job>UniqueWhileQueued = true`: a job equal to one waiting to start
    (by every field of its type; with tenancy, in its tenant) is not queued
    again, and `Enqueue<Job>` returns nil. One that is running or done does
    not count, so "index this document again after every change" never
    misses a change: queued inside the change's `Tx.Do`, the waiting job is
    kept from starting before the change commits. A job waiting to be
    retried counts too, and runs when its wait is over, with the attempts
    it has left. Two transactions at the same time may each queue one, and
    a job may start while an equal one still runs: it spares needless
    runs, and the work stays idempotent. A periodic run, or one queued for
    every tenant, is queued whatever waits. With `<Job>Delayed`, a job
    waiting for a later time than the one asked for does not count. A job
    has this or `<Job>UniqueFor`, not both.
  - `<Job>Delayed = true`: the `Jobs` port also has `Enqueue<Job>At(ctx,
    j, at)`, queuing a run at `at` (at once when it is past). River moves
    jobs due later to the jobs to run every 5 seconds, so one starts up to
    that long after `at`. "Undo this in an hour unless it was confirmed" is
    a delayed job that reads whether it was.
  - `<Job>MaxRunning` (a whole number): at most this many runs of the job
    at once, per instance (n instances run up to n times as many): a job
    calling a paid or rate-limited service (a language model) is kept
    under its limit. The job gets a queue of its own,
    `<module>_<job>`, beside the module's shared `MaxWorkers`. Jobs already
    waiting in a queue whose limit was removed still run, one at a time,
    and so do those an older version still queues there (within a minute).
  - `<Job>SharedLimit = "model"`, beside `<Job>MaxRunning`: the runs of
    every job that names this limit, in any module, count together, per
    instance, so a budget that is one for them all (the calls a model takes
    at once) holds. They all say one number, or the service stops at start:
    a constant, or a method of each module's `Settings` reading one shared
    setting. A run waits for its turn before it begins: its timeout counts
    from then, and at a stop it goes back to the queue with no attempt
    spent. While it waits, `JobStats` and `job.queue.jobs` count it as
    running, and a run lost with its process is taken back 10 minutes later
    than it would be, when its timeout is close to an hour or over.
- **The constants may be worked out:** `ImportAttempts = domain.ImportTries
  + 4` or `SyncUniqueFor = domain.PollEvery`, from the module's own
  packages (domain, contract, kernel) and `time`'s units; `sync` works
  them out as Go does, and refuses one that uses anything else.
- **An option from the module's settings:** a method of `Settings`
  instead of the constant, `func (s Settings) <Job>Timeout()
  time.Duration` or `func (s Settings) <Job>MaxRunning() int`, which the
  jobs adapter calls once, at start: a job waiting on a call whose limit
  is a setting outlasts it (`return s.ModelTimeout + time.Minute`), and a
  deployment sets how many run at once. A job has one form of an option,
  never both.
- **Reading the queues:** `scaffold job-stats <module>` gives the module
  a `JobStats` port: `Stats(ctx)` returns, for each kind of job of every
  module, how many wait, are scheduled, run, will be retried, were
  discarded, completed or cancelled (those finished as long as River keeps
  them, a day, and the discarded a week), when the longest-waiting one
  could have started, since when the oldest runs, and since when the one
  failing longest has
  (`internal/kernel/jobstats`). Each module counts its own queue, as its
  own role: a health page reads them without reading another module's
  tables.
- **A deadline is a delayed job, not a sweep.** Work that may go quiet
  (an attempt stuck for 15 minutes, a reservation not paid in time) queues
  its own check at its deadline, `Enqueue<Job>At(ctx, j, deadline)`, in its
  tenant, rather than a periodic job looking through every tenant: with
  tenancy, a sweep runs once per tenant each time, thousands of jobs that
  nearly all find nothing.
- **A periodic job's interval is a setting:** `<Job>Every` is the default
  of `<MODULE>_<JOB>_EVERY` (`SendDigest` of `notifications` is
  `NOTIFICATIONS_SEND_DIGEST_EVERY`), a duration over 0 the deployment may
  set, read when the module starts (`scaffold env` lists it).
- **A periodic job keeps its rhythm across restarts.** When it was last
  due is in the module's schema (`job_schedule`), so a daily job runs daily
  in a service deployed several times a day. It first runs an interval after
  the service first starts with it; runs missed while no worker was up are
  made up for by one, as a worker starts. With several workers, one queues
  each run.
- **Jobs are polled, not notified.** River holds no LISTEN connection
  (one per module, outside the pool); each module's River looks for jobs
  every `JOB_POLL_INTERVAL` (default `1s`). A job queued outside a
  transaction by the process that works it usually starts at once; now
  and then River sees it only at its next look. Every other job
  starts within one interval: one queued inside `Tx.Do` (River cannot see
  it before the commit), and, with `PROCESS=api` and `PROCESS=worker`,
  every job the api queues for the worker, which is in another process.
  Only `PROCESS=all` and jobs a worker's own jobs queue outside a
  transaction start at once. The cost when idle: each worker process sends
  about (modules with jobs or an inbox) / `JOB_POLL_INTERVAL` fetch
  queries a second, 25 a second for 25 such modules at `1s`, besides each
  relay's look every 2 s (above).
- **IDs** are version 7 UUIDs: `uuid.NewV7()` from the standard library, and
  `uuid` columns. They sort by creation time and keep indexes compact. sqlc
  maps `uuid` columns to `uuid.UUID` (`*uuid.UUID` when nullable). `sync`
  refuses `uuid.New()` and `uuid.NewV4()` outside tests: those are random
  (version 4). A missing ID is the zero UUID, `id == uuid.Nil()` (the type
  has no `IsZero`).
- **Two logins** (PostgreSQL 16 or later), each a `postgres://` URL of the
  same database:
  - `MIGRATE_DATABASE_URL`, read by `cmd/migrate` only: a login with
    `CREATEROLE` that may create schemas in the database (its owner), or a
    superuser. It creates the module roles and schemas, applies the
    migrations as each module's role, and grants each module role to the
    service's login.
  - `DATABASE_URL`, the service's login: **no rights of its own.** Not a
    superuser, no `BYPASSRLS`, `CREATEROLE` or `CREATEDB`, owning nothing,
    granted nothing but the module roles, each `WITH INHERIT FALSE, SET
    TRUE`: it acts as one module's role at a time and holds none of their
    rights itself. SQL that leaves a module's role (`RESET ROLE`) can do
    nothing. Every new connection checks this, and the service refuses a
    login with more (so does `cmd/migrate`): a privilege granted to the
    login itself on any object (a table, a schema) counts; one every role
    has through `PUBLIC` (`USAGE` on `extensions`) does not.

  Make them once per database, as an admin:

  ```sql
  CREATE ROLE shop_migrate_login LOGIN CREATEROLE PASSWORD '...';
  CREATE ROLE shop_service_login LOGIN PASSWORD '...';   -- nothing more
  CREATE DATABASE shop OWNER shop_migrate_login;
  -- with declared extensions (scaffold postgres-extension), in shop:
  CREATE SCHEMA IF NOT EXISTS extensions;
  REVOKE ALL ON SCHEMA extensions FROM PUBLIC;
  GRANT USAGE ON SCHEMA extensions TO PUBLIC;
  CREATE EXTENSION IF NOT EXISTS vector SCHEMA extensions;
  ```

  Each module's role is `<database>_<module>`, and a module name has no
  `_`: a login named with a second `_` is never a module's role. Create the
  service's login with SQL, as above, not in a cloud provider's console:
  one may grant the logins it makes roles of its own, which the check
  refuses.
- **A module's code stays in its role.** `sync` refuses SQL in a store that
  switches role or session (`SET ROLE`, `SET role = …`, `RESET ROLE`, `SESSION
  AUTHORIZATION`, `RESET ALL`, `search_path`) or reads or sets a setting
  (`set_config`, `current_setting`). A column named `role` is a column:
  `UPDATE members SET role = $1` (or an upsert's `DO UPDATE SET role = …`)
  sets it, and passes. An archtest check generated for every
  postgres project (`internal/archtest/sql_gen_test.go`) refuses the same
  in Go: a constant string of a module's code, test code included, holding
  any of them, in any case. A schema taken from `pg_dump` starts with
  `SELECT pg_catalog.set_config('search_path', '', false);` and `SET`
  lines: delete them, and the schema-qualified names, before it becomes a
  migration.
- **Extensions** belong to the database, not to a module. Declare each the
  service needs, with the least version it takes: `scaffold
  postgres-extension vector 0.8`. The admin step that makes the database
  and its logins creates them, in one schema, `extensions`, which every
  role may use and none may create in; every module's search path is
  `<module>, extensions`, so migrations and sqlc queries name their types
  and operators unqualified (`embedding vector(1536)`, `ORDER BY embedding
  <-> $1`). Most extensions, pgvector among them, need a superuser or the
  cloud's admin role, so neither login creates them, and `sync` refuses
  `CREATE`, `ALTER` or `DROP EXTENSION` in a migration. `cmd/migrate`
  checks each declared extension is there, in `extensions`, at its version
  or later, and stops with the exact SQL for the admin when not (`CREATE
  EXTENSION`, `ALTER EXTENSION ... UPDATE TO`, `SET SCHEMA`). The test
  server needs an image with them: `scaffold postgres-image
  pgvector/pgvector:0.8.1-pg18` (a tag or a digest, never latest).
- **Tests** connect as production does: `postgrestest.Database(t)` makes a
  new database with a migrate login and a service login of its own, and a
  store's tests call `postgrestest.New(t, "<module>", Migrations())`, which
  migrates as the migrate login and returns the module's handle on a pool
  of the service's login. The server's admin user only does the admin step:
  the database, the logins and the declared extensions; the database is
  dropped when the test ends. The server is `TEST_DATABASE_URL` (a
  superuser's URL), or else a container of the project's image
  (`postgrestest.Image`, `scaffold postgres-image`), named after it
  (`postgrestest.Container()`), which the first test starts with Docker and
  later runs reuse. **Without either, the test fails**: a passing run ran
  its SQL. `POSTGRESTEST_SKIP=1` skips store tests instead, on a machine
  without Docker; postgrestest refuses it when `CI` is set.

## Lists (pagination)

A list that can grow is given a page at a time, in one of two ways, the
same in every module (`internal/kernel/paging`). Each list takes one:

| | By cursor | By page number |
|---|---|---|
| For | A feed, infinite scroll, a public API, a list that grows | A table people jump about in: "page 3 of 12" |
| The client sends | `?limit=50&cursor=…` | `?page=3&page_size=50` |
| It gets | `{"items": […], "next_cursor": "…"}`, with no `next_cursor` on the last page | `{"items": […], "page": 3, "page_size": 50, "total": 581}` |
| A row added meanwhile | Neither hides another nor shows one twice | Shifts the others by one |
| A deep page | Costs what the first does | Reads every row before it, and the total reads them all |

Take the cursor unless the screen needs page numbers or a total. A client
going back a page keeps the cursors it came by.

- **What a client may ask for** is `httpjson.ListOptions`: 50 items a page
  unless it says, and at most 100, unless the list says (`Size`,
  `MaxSize`). More is refused, 422 `invalid_input` with `/limit`
  `too_large`, never given less: the client would take it for the whole
  list. Page numbers go as far as the first 10,000 rows (`MaxRows`). With
  `enable openapi`, the operation's parameters say the same to whoever
  builds a client (`limit`: `minimum: 1, maximum: 100, default: 50`); the
  service checks them here, not by the spec.
- **The orders a list takes** are named: `Sorts: []string{"newest", "name"}`,
  the default first. The client picks one with `sort`, and the store
  switches on `q.Sort`, with a query and a key for each.
- **A cursor is opaque:** the client sends back what it got. One of another
  order or another list, or changed, is refused (`/cursor`
  `invalid_cursor`), and the client begins again at the first page. It is
  not secret: whoever holds it can read the key in it. Nor is it a right:
  the query still says which rows the caller may see.

### A list by cursor

The route reads the query, the contract's method takes it and returns a
page (`Orders(ctx context.Context, q paging.CursorQuery)
(paging.CursorPage[Order], error)`), and the app passes both on:

```go
func (h *Handler) orders(w http.ResponseWriter, r *http.Request) {
	q, err := httpjson.CursorQuery(r, httpjson.ListOptions{})
	if err != nil {
		httpjson.Fail(w, r, h.logger, err)
		return
	}
	page, err := h.svc.Orders(r.Context(), q)
	if err != nil {
		httpjson.Fail(w, r, h.logger, err)
		return
	}
	httpjson.Write(w, r, http.StatusOK, paging.MapCursorPage(page, orderJSON))
}
```

The store reads the rows after a key: the values the list is ordered by,
the last of them the row's ID, so that no two rows have the same key.

```sql
-- name: OrdersNewest :many
SELECT * FROM orders
WHERE (created_at, id) < (@created_at::timestamptz, @id::uuid)
ORDER BY created_at DESC, id DESC
LIMIT @size::int;
```

```go
// newest is the key of the orders, the newest first.
type newest struct {
	CreatedAt time.Time
	ID        uuid.UUID
}

// Orders returns a page of the orders, the newest first.
func (s *Store) Orders(ctx context.Context, q paging.CursorQuery) (paging.CursorPage[orders.Order], error) {
	after, err := paging.Key(q, newest{CreatedAt: paging.EndOfTime(), ID: uuid.Max()})
	if err != nil {
		return paging.CursorPage[orders.Order]{}, err
	}
	rows, err := queries(ctx, s.db).OrdersNewest(ctx, sqlcdb.OrdersNewestParams{
		CreatedAt: pgtype.Timestamptz{Time: after.CreatedAt, Valid: true},
		ID:        after.ID,
		Size:      q.Fetch(),
	})
	if err != nil {
		return paging.CursorPage[orders.Order]{}, err
	}
	page, err := paging.NewCursorPage(q, rows, func(o sqlcdb.Order) newest { return newest{o.CreatedAt.Time, o.ID} })
	return paging.MapCursorPage(page, orderOf), err
}
```

- **Compare whole rows,** `(created_at, id) < (…, …)`, and give the first
  page a start before every row, as above. PostgreSQL then goes to the page
  by an index on the same columns, `(created_at DESC, id DESC)` (with
  tenancy, `<name>_id` before them). With `@cursor IS NULL OR …`, or
  `created_at < … OR (created_at = … AND id < …)`, it reads every row
  before the page: 900,000 rows in, 50 ms where this takes 0.02.
- **Every column of the key goes the same way,** all `DESC` with `<`, or all
  ascending with `>`, and is `NOT NULL`: a comparison with a null finds
  nothing, and the list would end there.
- **Where a list starts:** the newest first, at `paging.EndOfTime()` and
  `uuid.Max()`; ascending, at the type's least value (`""`, `uuid.Nil()`),
  provided no row has it all. A text from Z to A has no last value: its
  first page, when `q.Cursor` is empty, is a query of its own.
- **An ID alone will do** for the newest first when IDs are `uuid.NewV7()`,
  which sort by when they were made: `WHERE id < @id`, and the key is the
  `uuid.UUID`.

### Items the caller may not see

When the query can tell what the caller may see, it says so in its `WHERE`,
and nothing below is needed: it is the fastest, and every page is full. When
another module answers (who may read an order), the app checks the items a
page at a time, with `paging.Visible`:

```go
// Orders returns a page of the orders the caller may see, the newest first.
func (s *Service) Orders(ctx context.Context, q paging.CursorQuery) (paging.CursorPage[orders.Order], error) {
	return paging.Visible(ctx, q, s.ports.Store.Orders, s.mayRead)
}
```

`mayRead(ctx, items []orders.Order) ([]orders.Order, error)` gets the items
read together, so it asks the other module once for them all, and returns
those the caller may see, in their order. `Visible` then reads on until the
page is full or the list ends.

- **A page may be short, or empty, with more to come:** it reads at most 10
  times for one page (`paging.MaxReads`), so a caller who may see almost
  nothing does not have the whole list read. A client goes on until there is
  no `next_cursor`, never stopping at a short page.
- **Never take items out of the rows before `NewCursorPage`:** it finds no
  row past the page, and the list ends there with more to read.
- **A list by page number has its check in the query,** always, and in its
  `count(*)`: a total of what the caller may not see tells them it is there.

### A list by page number

`httpjson.NumberQuery` reads the query, and the contract's method takes a
`paging.NumberQuery` and returns a `paging.NumberPage[Order]`. The store
reads the page and counts the list, both with the same `WHERE`:

```sql
-- name: OrdersPage :many
SELECT * FROM orders ORDER BY name, id LIMIT @size::int OFFSET @skip::int;

-- name: CountOrders :one
SELECT count(*) FROM orders;
```

```go
// OrdersByName returns a page of the orders, by name.
func (s *Store) OrdersByName(ctx context.Context, q paging.NumberQuery) (paging.NumberPage[orders.Order], error) {
	rows, err := queries(ctx, s.db).OrdersPage(ctx, sqlcdb.OrdersPageParams{Size: q.Fetch(), Skip: q.Offset()})
	if err != nil {
		return paging.NumberPage[orders.Order]{}, err
	}
	total, err := queries(ctx, s.db).CountOrders(ctx)
	if err != nil {
		return paging.NumberPage[orders.Order]{}, err
	}
	return paging.MapNumberPage(paging.NewNumberPage(q, rows, total), orderOf), nil
}
```

The order ends with the ID here too: rows with the same name would
otherwise change places between two pages. A page past the end has no
items, and the total says so.

## Authentication

With `enable auth`, the service verifies the signed token (a JWT) each
request carries and knows its **caller**: the token's subject and the scopes
it grants. It never issues tokens: an identity module, an identity service or
an outside OIDC provider does, and verifying works the same for each.

- **Where the token comes from:** the `Authorization: Bearer` header, or,
  when `AUTH_COOKIE` names one and there is no such header, that cookie (set
  it `HttpOnly`, `Secure`, `SameSite=Lax`). The cookie is not read on a
  request that may write (not `GET`, `HEAD` or `OPTIONS`) that the browser
  says another site sent (`Sec-Fetch-Site: cross-site`), so a page elsewhere
  cannot act as the person signed in, whatever the cookie's `SameSite`.
  No token: the request has no
  caller. A token that is present is verified, on `auth.Public` routes too:
  an invalid or expired one gets 401 `invalid_token`, so the client knows
  to renew it, and while the issuer's keys are not loaded yet, 503
  `auth_unavailable` with `Retry-After`. An `auth.Anonymous` route's
  credentials are never read. Why a token was refused goes on the request's span,
  never to the client.
- **Verification is strict.** The algorithms are `AUTH_ALGORITHMS`, never
  the token's own choice; `none` and HMAC are refused, so is a key the token
  embeds or points to (`jwk`, `jku`, `x5u`). `exp` is required, `iss` and
  `aud` match `AUTH_ISSUER` and `AUTH_AUDIENCE` exactly, `nbf` and `iat` are
  checked, with 30 s of clock skew. Only a compact JWS is read.
- **ID tokens are not access tokens.** When the issuer's ID tokens can carry
  an `aud` equal to `AUTH_AUDIENCE` (one client ID reused for login and the
  API), set `AUTH_TOKEN_TYPE=at+jwt` if the issuer types its access tokens
  (RFC 9068): every token's `typ` must then be it.
- **Keys:** `AUTH_JWKS_URL`, the issuer's JWK set, over https (http only on
  `localhost`, `127.0.0.1` or `::1`, for local runs; a redirect to plain http
  is not followed), fetched through `telemetry.HTTPClient` when a process
  that serves routes starts, again every 10 minutes, and when a token names a
  key ID the service does not know, at most once a minute (the issuer rotated
  its keys). A failed fetch keeps the keys the service has. Or
  `AUTH_PUBLIC_KEY`, a PEM or JWK public key, for local runs. A key marked for
  encryption (`use: enc`, or `key_ops` without `verify`) never verifies a
  token. A key of the issuer's that the service cannot use (a curve it does not
  know, a broken one) is logged and left out, and the others are used; one
  with a key ID of its own that was whole before stays in use until 24 hours
  after. Such a key in `AUTH_PUBLIC_KEY` stops the service at start.
- **Every route says who may call it,** with one of four (five with
  tenancy: `auth.InTenant`, see [Tenancy](#tenancy)):
  - `auth.Required(handler, scopes...)`: a caller with the scopes; 401
    `token_required` without a caller, 403 `missing_scope` without one of
    the scopes, which its `scopes` member lists (`["orders:read"]`).
  - `auth.Public(handler)`: anyone, a caller or not, for a route that
    serves everyone and may serve a caller more. A token it carries is
    still verified.
  - `auth.Optional(handler)`: anyone, with its caller when its token is
    valid, and without one when it is expired, invalid or cannot be checked
    yet, for a page a browser is sent back to, which must answer with a
    page or a redirect of its own (an OAuth callback, where a person comes
    back after their session expired). `auth.Refused(ctx)` says why a token
    was not accepted (`auth.ErrInvalidToken`, `auth.ErrNoKeys`), so the
    page can ask to sign in again. It must not take the lack of a caller
    for a right.
  - `auth.Anonymous(handler)`: anyone, and the request's credentials are
    not read: no caller, and no 401 for a token or cookie the service
    cannot verify. For routes that take no credential of the service's:
    signing in and renewing a session (an expired cookie must not block
    them), an open protocol's endpoints (OAuth metadata, token,
    registration), a webhook signed with its own secret, or a route that
    checks a credential its module issues, which the handler reads from
    the request itself.

  A route with none fails archtest (a check the scaffold generates), and
  gets 500 at run time. `auth.Resource(metadata, wrapper)` around any but
  `Anonymous` and `Optional` gives the route its own protected resource
  metadata (see MCP clients below). `auth.WithHeaders(set, wrapper)` around any of them
  gives headers to every answer of the route, those of the middleware
  included: the CORS headers of a route pages of other sites call, which
  could not read its 401 without them. Its preflight is a route of its own:
  `OPTIONS …`, `Anonymous`, with the same headers. `GET /healthz` is public. The wrapper is the
  outermost handler of the route: wrapped in another middleware, the
  run-time check no longer sees it and answers 500. Put other middleware
  inside it. One that passes on a copy of its request (`r.WithContext`)
  defers `httpjson.CarryBack(r, served)`, or the temporary files of a
  multipart form the route parses are never removed.
- **Scopes, never roles.** A module declares its scopes in its contract
  (`scaffold scope orders read` → `orders.ScopeRead`, `"orders:read"`); the
  scopes in a token are its permissions, and the issuer maps a user's roles
  to them (`scaffold scopes` lists them all). A scope's doc says, in its
  first sentence, what the scope lets a caller do, which is what
  `scaffold scopes` shows; who gets it and how routes use it come after.
  A token's scopes are read from `AUTH_SCOPE_CLAIM` (default `scope`): a
  space-separated string or an array (`scp`). A module that grants scopes, a token issuer below the modules that
  declare them, names them from `internal/kernel/scopes` (generated, kept in
  step with the contracts): `scopes.OrdersRead`, `scopes.All()`, without
  importing the contracts it may not.
- **What the caller says:** `Subject`, `Scopes` and `Expires`, and, when
  the token carries them, the standard claims: `ClientID` (`client_id`,
  RFC 9068, else `azp`), the application acting; `Actor` (`act.sub`, RFC
  8693), who acts for the subject in a delegated token (`Delegated()`);
  `SessionID` (`sid`), to end every session but this one; `AuthTime`,
  `AuthMethods` (`amr`, RFC 8176) and `ACR`, for a step that needs a recent
  or a stronger sign-in (RFC 9470). A token carrying one of another type
  than its standard says is invalid. A route for the person alone refuses
  a delegated caller, or a client it does not know.
- **Inside a handler,** `auth.RequireCaller(w, r)` and
  `auth.RequireScopes(w, r, scopes...)` answer 401 or 403 and return false.
  **In the app,** `caller.From(ctx)` gives the caller, for checks that depend
  on the resource ("may this caller edit this order"), which are business.
- **Only the middleware sets a caller.** `caller.With` is restricted (rule 23): the generated tables allow it in `internal/platform/auth` and in
  `authtest` alone, so no module can make up a caller. `caller.WithOrigin`,
  who started a job or a handler's work, is restricted too: with tenancy,
  the platform records it (see [Tenancy](#tenancy)).
- **A second kind of caller** (staff who sign in to a back office with
  accounts of their own, beside customers with the issuer's tokens) is a
  module's, not `auth`'s, which knows one issuer. The module
  (`scaffold module staff`) keeps the accounts and their sessions, and its
  routes check them:

  ```go
  mux.Handle("POST /staff/v1/sign-in", auth.Anonymous(http.HandlerFunc(h.signIn)))
  mux.Handle("GET /staff/v1/accounts", auth.Anonymous(h.signedIn(h.accounts)))

  // signedIn serves f to a member of staff, and answers 401 to anyone else.
  func (h *Handler) signedIn(f func(http.ResponseWriter, *http.Request, staff.Member)) http.Handler {
  	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
  		var token string
  		if c, err := r.Cookie(sessionCookie); err == nil {
  			token = c.Value
  		}
  		who, err := h.svc.Authenticate(r.Context(), token)
  		if err != nil {
  			httpjson.Fail(w, r, h.logger, err)
  			return
  		}
  		f(w, r, who)
  	})
  }
  ```

  - `Authenticate` refuses an empty, unknown or expired token with a
    sentinel of the contract: `var ErrNotSignedIn =
    problem.Unauthenticated("not_signed_in", "sign in first")`.
  - The session's token is random (`crypto/rand`), and the table keeps its
    hash, with when it ends. Its cookie has a name of its own, never
    `AUTH_COOKIE`'s, and is `HttpOnly`, `Secure`, `SameSite=Strict`, with
    the staff routes' `Path`.
  - Who is signed in is an argument, of the handler and of each use case,
    which checks what their role allows. It is never the context's caller:
    `caller.From` finds none on these routes, so neither kind of caller
    passes for the other.
  - With tenancy, these routes are in no tenant. A use case about one tenant
    enters it through an `own` entry of rule 23, for that one function (see
    [Tenancy](#tenancy)).
  - Archtest sees an `Anonymous` route and cannot tell that it checks a
    session. A test of the module does: it sends every route but the
    sign-in's a request with no cookie, and one with a customer's token,
    and wants 401.
- **Revocation** takes effect when a token expires: keep tokens short-lived,
  which is the issuer's job.
- **Tests:** `authtest.New(t)` is an issuer with a key of its own:
  `iss.Handler(t, mux)` serves a module's routes as the service does, and
  `iss.Token(t, "user-1", orders.ScopeRead)` mints a token it accepts;
  `iss.TokenFor(t, authtest.Claims{Subject: "ada", Actor: "apikey:k1",
  SessionID: "s1", AuthMethods: []string{"pwd"}, …})` one with the standard
  claims, or an expired one (`Expires` in the past); with tenancy,
  `iss.TokenForIn(t, id, claims)`. An
  app's tests set a caller with `authtest.WithCaller(ctx, caller.Caller{…})`.
  `root.ConfigForTest` accepts the tokens of a new `authtest.Issuer`; set
  `cfg.Platform.Auth` to your issuer's `Config()` to send tokens.
- **MCP clients and other OAuth clients** find the issuer from the service
  itself when `AUTH_RESOURCE` names the service's URL
  (`https://api.example.com/mcp`): the service serves its protected
  resource metadata (RFC 9728) at
  `/.well-known/oauth-protected-resource/mcp`, and every 401 carries
  `WWW-Authenticate: Bearer resource_metadata="…"`. A resource with many
  addresses, each with its own metadata and audience (an MCP server per
  tenant or per connection), registers each route inside
  `auth.Resource(metadata, auth.Required(…))`: `metadata(r)` returns the
  URL of that address's metadata (`""` for the service's), which its 401
  and 403 answers name, a token refused before the route runs included
  (RFC 9728 5.1). `r.PathValue` works in it. The module serves that
  metadata itself, on an `Anonymous` route.
- **Event streams (SSE)** use `sse.Serve(w, r, caller.Expires, fn)`: it
  sends the headers, a heartbeat every 15 s, and ends the stream when the
  token expires or the service stops, first telling the client to reconnect
  within a second (`retry: 1000`): with a fresh token, or to another
  instance. A request with a token (a header's or the cookie's) and no expiry is refused. `sse.LastEventID(r)`
  says where a reconnecting client left off. Other requests still drain at
  a stop.
- An older project's `internal/archtest/archtest_test.go` does not run the
  generated checks: `enable auth` and `sync` say so, and the fix is to pass
  `append(generatedChecks, checks...)...` to `archtest.Run`. Auth's tables
  need archtest v0.2.0 (rule 23), which `enable auth` requires.

## Tenancy

With `enable tenancy <name>`, each request, job and event works for one
**tenant**, and the database shows it only that tenant's rows. `<name>` is
the business's word for a tenant, chosen once: with `workspace`, rows carry
a `workspace_id` column, the kernel package is `internal/kernel/workspace`
(`workspace.From(ctx)`), and its test helper `workspacetest`. Below,
`<name>` is that word.

- **One tenant per token,** from its tenant claim (`AUTH_TENANT_CLAIM`,
  default `<name>_id`, a UUID). The scopes in the token are the caller's
  permissions in that tenant. A token without the claim is valid, for no
  tenant: its requests see no tenant's rows, and only routes that need no
  tenant serve it (list my tenants, pick one, create one). Switching tenant
  is getting another token from the issuer. A claim that is not a UUID makes
  the token invalid (401).
- **The database keeps tenants apart,** not each query. Every table of a
  module has a `<name>_id uuid NOT NULL` column, first in its key
  (`PRIMARY KEY (<name>_id, id)`), and `cmd/migrate` gives each
  such table the same row-level security policy (`USING` and `WITH CHECK`,
  enabled and forced, since a module's role owns its tables): a query sees
  and writes only the rows of its context's tenant. Every connection
  checkout sets the tenant from the query's context, with the module's
  role, in the same statement, overwriting whatever the last checkout set. A context with no tenant sees no rows:
  fail closed. The policy is `<name>_id = <the connection's tenant>`, so
  PostgreSQL knows how many rows a tenant has, whether or not a query names
  the tenant too, and an index on `(<name>_id, created_at DESC, id)` gives a
  page of the newest rows without reading the others.
- **Nothing in the running service sees every tenant.** Only a migrate
  login can: a member of the group role `<database>_migrate`, which
  `cmd/migrate`'s login creates (and so joins) when it is missing. A
  migration works across every tenant, so one that changes data changes
  every tenant's. `cmd/migrate` gives a module's tables a policy that lets it
  only while it has migrations of the module to apply, and the plain one
  again once they are, or when one fails. It honours "every tenant" only on
  such a login's connections (`session_user`, which `SET ROLE` does not
  change), so the service's queries beside it see their own tenant's rows
  alone; at any other time, a migrate login too sees one tenant at most. The
  service's login is never a member, and refuses to start if it is. A new
  migrate login (a rotated password, a CI login) joins with `GRANT
  <database>_migrate TO <login>`.
- **Global tables are declared,** in the store's `GlobalTables()`
  (`store/global.go`, which `sync` creates), each with why: a registry of
  tenants, a catalogue every tenant shares. They have no `<name>_id`
  column.
- **Cross-tenant tables are declared too:** a table whose rows each name a
  tenant, in the `<name>_id` column, but that is read across tenants by
  what a query is given (memberships, listed by account when it signs in),
  goes in the store's `CrossTenantTables()` (a function you add beside
  `GlobalTables`), with why. `cmd/migrate` checks the column is `uuid NOT
  NULL` and gives the table no policy: a query in any tenant, or in none,
  reads every row, so its queries filter by what they are given, never by
  a tenant. A tenant table declared cross-tenant later loses its policy.
  The store's tests pass it as well: `postgrestest.New(t, "<module>",
  Migrations(), postgrestest.Global(GlobalTables()),
  postgrestest.CrossTenant(CrossTenantTables()))`.
- **Anything else stops `cmd/migrate`:** any other table without the
  column, a global table that has it, a cross-tenant one that lacks it, a
  table declared both, an entry naming no table, a column that is not
  `uuid NOT NULL`, a tenant table with no index whose first column is
  `<name>_id` (every query would read every tenant's rows), a permissive
  policy of the module's own, and a materialized view (which PostgreSQL
  keeps no tenant apart in). The platform's tables (`outbox`,
  `received_messages`, `rate_limit_counts`, `job_schedule`, River's, `goose_db_version`, `tenant_list`) are
  global by the platform's declaration, and module SQL may not name them.
- **Work across every tenant runs once in each.** `scaffold job <module>
  <Job> [<every>] --per-tenant` declares a per-tenant job
  (`<Job>PerTenant = true` in `app/jobs.go`): the app queues a run for
  every tenant with `s.ports.Jobs.Enqueue<Job>ForEvery<Name>`, and with
  `<every>` it runs on that schedule. A fan-out job pages through the
  module's tenants and queues one run per tenant, in it; `Run<Job>` gets
  each run's tenant from `ctx`, as any job does, and never sets it. Each
  run is unique by kind, tenant and period, so a second fan-out of the same
  period, or the retry of one that failed half way, queues nothing twice.
  The **registry** is the module `scaffold tenants <module>` names:
  `Tenants(ctx, after, limit)` in its contract lists the tenants work runs
  for, in ID order (it decides about suspended or deleted ones), from a
  table declared in `GlobalTables` whose ID column is not `<name>_id`;
  until it is implemented, its test fails. Its own per-tenant jobs page
  `Tenants`. It publishes `<Name>Added` where it adds a tenant and
  `<Name>Removed` where it removes one; `scaffold tenants` declares both.
  Any other module with a per-tenant job does not call the registry, so it
  may sit at any layer, below the registry too: it subscribes to those
  events and keeps its own list (`tenant_list`, in its schema, created by
  `cmd/migrate`), and its fan-outs page that. A removal is final: tenant
  IDs are never reused, so a removed ID stays in the list and a later
  `<Name>Added` for it changes nothing, whatever order the events arrive
  in. Each worker process also compares the list with the registry's
  `Tenants`, as it starts and every 5 minutes after: so a module's first
  per-tenant job finds every tenant right after the deploy, an event
  missed is made up for, and a tenant `Tenants` leaves out (suspended) is
  paused, its jobs stopped in every module until it is listed again. The
  registry's generated `Announce<Name>s` job publishes `<Name>Added`
  for every tenant `Tenants` lists, daily, for the modules that keep
  something else for each tenant. A back-office view across
  tenants is a module of its own, with a global read model fed by events:
  counts, statuses and IDs, never a tenant's content.
- **Jobs and events keep their tenant.** Queuing a job or publishing an
  event records the tenant and the **origin**, the subject of the caller
  who started the work; running the job or delivering the event restores
  both, before any query. The origin (`caller.Origin(ctx)`) is for logs and
  audit: a job or handler has no caller, so `auth.RequireCaller` and
  `auth.RequireTenant` never pass there, and an actor the business needs
  goes in the event's payload. Jobs queued by jobs or handlers inherit both;
  a periodic job starts with neither.
- **A transaction stays in one tenant.** Inside `Tx.Do`, a query (or a
  joined `Tx.Do`) whose context names another tenant fails. Work over
  several tenants runs one transaction per tenant.
- **In a handler,** `auth.RequireTenant(w, r, scopes...)` returns the caller
  and its tenant, or answers 401 (no caller) or 403 (`wrong_tenant`: no
  tenant; `missing_scope`). **In the app,** `<name>.From(ctx)` gives the tenant, for a new
  row's `<name>_id`.
- **A tenant in the path:** register the route with
  `auth.InTenant(handler, "<name>_id", scopes...)`
  (`GET /<name>s/{<name>_id}/members`). It serves only a caller whose token
  is for the path's tenant, with the scopes there: 401 without a token, 403
  `wrong_tenant` for a token for no tenant or another (a path value that is
  not a UUID too: it never says whether the tenant exists), 403
  `missing_scope`. A pattern without that wildcard answers 500.
- **Setting the tenant is fenced** (rule 23). `<name>.With` is
  restricted: the generated tables allow it only where the platform sets it
  (the auth middleware, the job and event restore, a ticket's opening), in
  `<name>test`, and in the registry's app, once it calls it (`sync` writes
  that entry): the registry enters the tenants it lists, as much of its
  work names its tenant rather than arriving in it (creating one, a
  sign-up, an invitation). Every other use is an entry of yours in `own`,
  with why. An entry's `In` can name the one function that needs it
  (`internal/modules/reports/internal/app.(*Service).Rebuild`). Work that
  comes back from outside is a ticket's, not an entry's.
- **Tickets bring work back to its tenant.** A webhook, a browser
  following a link, a message from a broker or a job pod's call arrives in
  no tenant, or in another. `scaffold tickets <module>` lets the module
  seal **tickets**: in a tenant, `s.ports.Tickets.Seal(ctx, purpose, data,
  ttl)` returns a short string to hand outside (a link's token, a job's ID
  at the broker, a provider's metadata); where the work comes back,
  `s.ports.Tickets.Open(ctx, purpose, ticket)` returns `ctx` in the
  tenant it was sealed in, and its data. So a module comes back only to a
  tenant the service put in a ticket, never to one an outside value merely
  names, with no entry of its own. A ticket opens only in its module, for
  its purpose (listed in `app/tickets.go`): a download link's is no
  webhook's. Its tenant, expiry and data are encrypted (AES-256-GCM, a key
  derived per module): it says nothing to whoever holds it, and is 71
  characters plus 4/3 of its data. `Open` fails for another module's,
  another purpose's or a changed one (`ticketerr.ErrInvalid`), and an
  expired one (`ticketerr.ErrExpired`), from `internal/kernel/ticketerr`,
  so the app tells them apart with `errors.Is` (a client may ask for a
  fresh link for an expired one);
  `SealLasting` makes one that never expires, for what lives outside as
  long as what it names (a subscription's metadata). What else ends a
  ticket (a revoked link, a used invitation, an API key's deletion) is the
  module's to check, in the tenant, once it is open; `ctx` keeps the
  request's caller, if any. **Keys:** `TICKET_KEYS`, each 32 random bytes in
  base64 (`openssl rand -base64 32`), comma-separated: the first seals,
  every one opens. Rotate by putting a new key first, and drop an old one
  once no ticket it sealed must open (never, while lasting tickets it
  sealed are kept). **Tests:** `tickettest.For(t, "<module>")` is an app's
  `Tickets` port; `root.ConfigForTest` has a key of the test's own.
- **A module's SQL stays in its tenant:** besides what every postgres
  project refuses (see [Data](#data-postgresql)), `sync` refuses `SET
  app.…` and row-level security of its own (`CREATE POLICY`, `… ROW LEVEL
  SECURITY`) in a store's SQL, and the generated archtest check refuses
  `app.<name>_` in a constant string of a module's code. A query that sets
  another tenant anyway lasts until the next checkout, which sets the
  connection again; one that turns on every tenant changes nothing.
- **Enabling it on a service with data:** every existing table gets a
  migration adding `<name>_id uuid NOT NULL` (and filling it in: a migration
  works across every tenant), or a `GlobalTables` entry; `cmd/migrate` stops
  until each has one. Existing store tests set a tenant, and pass
  `postgrestest.Global(GlobalTables())`.
- **Pooling:** direct connections, or a pooler in session mode only. A pooler
  in transaction mode (PgBouncer's) would hand one request's tenant to
  another's queries.
- **Read-only tenants** (`scaffold tenant-gate`): a tenant frozen until it
  pays, suspended or under a legal hold keeps its data readable and
  changes none of it. The registry answers `ReadOnly(ctx, id) error` in
  its contract: nil for a writable tenant, and for a read-only one the
  refusal to answer with, `problem.ErrTenantReadOnly` (403
  `tenant_read_only`) or one of its contract's own saying why (an unpaid
  plan's `problem.PaymentRequired`, 402); keep it to one quick read of a
  table in `GlobalTables`. Before every request that may write (any method
  but `GET`, `HEAD` and `OPTIONS`) in a tenant, the root asks it, after the
  token is checked and before the route's handler runs, and answers a
  read-only tenant's with the refusal, so a module never checks it itself
  and none can forget to. The writes that stay open (cancelling,
  paying, exporting, deleting) say so in their operation, in the API spec:
  `x-tenant-read-only: allowed`, which takes that one value and only on a
  write. A request in no tenant passes; a `ReadOnly` that fails (an error
  that is no refusal) answers 500, and nothing is written. Moving the
  registry (`scaffold tenants`) gives the new one `ReadOnly` too. The gate
  covers requests only: a job or an event's handler that writes in a
  tenant (sending a reminder, starting a recording) checks the tenant
  itself, in its module, as its work requires.
- **Tests:** a store's tests run in a tenant, `ctx :=
  <name>test.With(t.Context(), uuid.NewV7())`, or their queries see no rows;
  a test of several tenants sets up and checks each in its own context;
  `postgrestest.New(t, "<module>", Migrations(),
  postgrestest.Global(GlobalTables()))` migrates as `cmd/migrate` does. An
  HTTP test mints a token for a tenant with `iss.TokenIn(t, id, "user-1",
  scopes...)`.

## Outside services (gateways)

A module reaches a service outside this one (an email API, a payment
provider) through a **gateway**: a port in its app, in the
module's own terms, and the adapter implementing it in
`adapter/gateway/<name>/`. The app never sees a URL, an SDK type or a wire
format; `s.ports.Mailer.SendReceipt(ctx, Receipt{…})` is all it knows.

- **A gateway is the module's own.** It belongs to one module, uses that
  module's code and settings, and moves with it. Two modules that send email have a
  gateway each, with ports in their own terms.
- **What the outside service needs to look like is the module's too:**
  email templates, request bodies, mappings of the service's errors. They
  live in the gateway (`templates/`, embedded). Only the technical client
  underneath (an SMTP client, retries of a protocol) may be shared, in
  `internal/platform/<name>/`.
- **A gateway's settings are its own:** its package declares `Settings`
  (and, to check them together, `Validate() error`), and `New(settings
  Settings, logger *slog.Logger)` gets them. Each is read from
  `<MODULE>_<GATEWAY>_<FIELD>` (`Host` of `orders`' `mailer` is
  `ORDERS_MAILER_HOST`), or the variable its `env:"…"` tag names, with the
  same types and tags as a module's settings, and only when the gateway is
  built: a gateway a stand-in replaces needs none of its settings. A
  gateway may instead take the module's settings, `New(settings
  app.Settings, …)`, as gateways written before this did, or none,
  `New(logger)`; but then STANDINS cannot spare its settings. Settings of the whole module (a limit
  the app applies) stay in `app/settings.go`.
- **A gateway that connects says so:** its `New` returns `(*Gateway, error)`
  when building it can fail (dialling a broker or a gRPC server, say), and an error stops
  the service at start, after closing the gateways built before it. A
  gateway that holds a connection has `Close() error`, called when the
  service stops, after the module's work. The assembly follows what `New` and
  `Close` say; `sync` refuses another signature. The worker adapter works the
  same way (see [Processes](#processes-api-and-worker)).
- **A gateway can say whether its service is reachable now:** with
  `Ready(ctx context.Context) error`, it is one of `GET /readyz`'s checks,
  named `<module>/<gateway>`. Make it cheap (a ping, a connection's state):
  probes call it every few seconds.
- **A gateway is one way of reaching outside: one client and protocol,**
  not one brand. Two services reached through different clients or
  protocols (one provider's REST API and another's SDK, a browser and a
  vendor SDK) are two
  gateways. Services reached through the same client and protocol, differing
  only in configuration (two mail providers both read over IMAP, differing
  in host and credentials), are one gateway, each service's description
  data in a file of its own in it, and the app says which one per call. A large
  gateway is one package of several files.
- **What a module's gateways share technically** (an IMAP client, a
  browser driver) goes in the module's own platform package
  (`internal/modules/<m>/internal/platform/<name>/`), since adapters never
  import each other. Platform knows no business types: code that speaks the
  module's domain stays in the gateway.
- **HTTP calls go through `telemetry.HTTPClient(timeout)` by default:** each
  is a client span (`POST api.example.com`) in the caller's trace. The
  exception is a call repeated so often that its spans would drown the rest
  (a poll every few seconds, a connectivity probe): use a plain
  `&http.Client{Timeout: …}` there, with a comment saying why. Nothing
  checks this; a reviewer does.
- **A service called many times a second** (a model's API, a stream for each
  user) needs connections of its own: the default client keeps two idle ones
  for each host, and makes the others again for each call.
  `telemetry.HTTPClientWith(timeout, func(t *http.Transport) {
  t.MaxIdleConnsPerHost = 64 })` is `HTTPClient` with them, and with the
  timeouts `t` is given; the gateway's `Close` calls
  `client.CloseIdleConnections()`. For another kind of transport,
  `telemetry.Transport(base)` traces any `http.RoundTripper`.
- **URLs a customer gives (webhooks) go through `publichttp.Client(timeout)`.**
  It connects only to public addresses: loopback, private, link-local,
  CGNAT, metadata (`169.254.169.254`, `fd00:ec2::254`) and other
  non-global addresses are refused with `publichttp.ErrRefused`. The check
  is on the address dialled, after DNS, so a name resolving to `10.0.0.5`
  and a redirect to `localhost` are refused too. It uses no proxy, follows
  at most 3 redirects and sends no trace context to the customer.
- **Tests:** the app's tests use a fake of the port; the gateway's own tests
  call a fake of the service (`httptest.NewServer`). With a stand-in, the
  gateway's tests and the stand-in's both run the port's one test.
- A call that must eventually succeed (send the receipt) runs in a job, so
  River retries it, and the gateway stays a plain call.

### Stand-ins

A **stand-in** is a local implementation of a gateway's port, to run a use
case without the outside service: on a laptop, writing to a local folder or
only logging what it would send; or with one gateway real (the one being
tried) and the others stood in. It is production code, in
`adapter/gateway/<name>/standin/`; `scaffold standin <m> <name>` writes it,
each port method a stub that logs its call and returns zero values.

- **`STANDINS` picks them:** `STANDINS=orders/mailer,orders/pricer`, the
  names `GET /readyz` uses. A name that is no gateway, or a gateway with no
  stand-in, stops the process at start, with every other configuration
  problem. The assembly builds the stand-in instead of the gateway, and
  reads the stand-in's settings (its own `Settings`, from
  `<MODULE>_<GATEWAY>_STANDIN_<FIELD>`: a folder to write to) instead of the
  gateway's.
- **Where they run:** in a command (`STANDINS=orders/mailer shop orders
  notify …`), yes. In a process serving routes, yes, to try an HTTP flow
  locally: it logs a warning when it starts, and `GET /readyz` always fails,
  so a deployment never sends it traffic. In background work, never: a
  worker pulls its own work, and with a stand-in it would take real jobs and
  lose their results. `PROCESS=worker` with `STANDINS` does not start, and
  `PROCESS=all` with `STANDINS` serves the routes only.
- **One test for both:** `adapter/gateway/<name>/<name>test` declares
  `Port(t, newPort)`, the test of what the port promises (what a call
  returns, the errors it reports), and the tests of the gateway and of its
  stand-in both run it, so the two cannot drift apart. `sync` refuses a
  stand-in when either does not; `scaffold standin` writes both, adding
  `TestPort` to the gateway's tests.
- **The stubs follow the port:** the methods of the interfaces the port
  embeds are stubbed too, when the app declares them (in any of its files);
  an interface of another package's (`io.Closer`) is refused, to be written
  by hand. The stand-in's imports are in the linter's groups.
- **Postgres and the object store have no stand-in:** the module's data is
  its own, not an outside service. Run them locally.

**Moving a gateway to settings of its own** (projects whose gateways take
`app.Settings`): move the gateway's fields from `app/settings.go` to a
`Settings` struct in the gateway's package, and their checks from the app's
`Validate` to the gateway's; keep each variable's name with `env:"OLD_NAME"`,
or rename it in the deployment; change `New`'s parameter to `settings
Settings`; move their test values in `<m>test.Env` if their names change;
then `scaffold sync`. Nothing else changes: the assembly follows `New`. A
worker taking `app.Settings` moves the same way, to `Settings` in
`adapter/worker`, read from `<MODULE>_WORKER_<FIELD>` or its `env` tag.

## Files (object storage)

With `enable storage`, modules keep files (exports, uploads, attachments) in
an S3-compatible object store: AWS S3, Garage, MinIO, R2. The root opens one
client per process (`storage.Open`) and gives each module with an `objects`
adapter a **handle** on it (`*storage.Bucket`, in `Resources.Storage`), as
with PostgreSQL.

- **The handle builds every key:** `<module>/<name>`, and with tenancy
  `<module>/<tenant>/<name>` from the context's tenant. A module names its
  objects (`exports/2026-12.csv`); it cannot reach another module's or
  another tenant's. `List` stays inside the prefix; `DeletePrefix` deletes
  every object under a name ending in `/`; `DeleteAll` (tenancy) deletes
  every object of the context's tenant, for a deleted workspace or
  retention. Both abort the uploads in parts left open there.
- **Objects:** `Put` (replaces) and `Create` (only where nothing is:
  `storage.ErrExists`) stream a body of a known size, up to
  `storage.MaxObjectSize` (5 GiB); `Get` and `GetRange` (an HTTP `Range`,
  for playback: answer 206 with the `Reader`'s `ContentRange`) read one;
  `Stat`, `List`, `Delete`. Errors are `storage.ErrNotFound`, `ErrExists`,
  `ErrRange`, `ErrInvalidParts`, `ErrLimit`, `ErrName`, `ErrNoTenant`.
- **Uploads in parts,** for a file over 5 GiB or one that must survive a
  broken connection: `StartUpload`, then each part (`UploadPart`, or a
  client sends it through `PresignPart`), `ListParts`, `CompleteUpload`
  (only where nothing is; completing again finds the object) or
  `AbortUpload`. Every part but the last holds `storage.MinPartSize`
  (5 MiB).
- **Objects of no tenant are declared,** in `adapter/objects/global.go`,
  which `sync` creates, like `GlobalTables`: their keys are
  `<module>/_global/<name>`. An undeclared object with no tenant in the
  context is an error (`storage.ErrNoTenant`). Objects stored before tenancy
  was enabled keep their keys, `<module>/<name>`, which no handle builds any
  more: copy them to their new keys in the store.
- **Large files skip the service:** `PresignGet`, `PresignPut` and
  `PresignPart` give a client a `storage.Link` (URL, method, the headers
  to send) to that one key, for at most an hour
  (`storage.MaxPresignExpiry`), and never past the credentials that sign
  it. A GET link can name the download (`GetOptions.DownloadName`: one
  that is not UTF-8 text, or holds a control character, is
  `storage.ErrName`, since a link without it would play the file) and
  serves ranges; a PUT link signs its exact size and type, and stores only
  where nothing is unless `PutOptions.Replace`. A link is a credential:
  log `link.String()`, which hides its signature, never its URL.
- **The bucket's settings are the deployment's:** keep versioning off (in
  a versioned bucket a delete only hides an object, and its data stays)
  and add a lifecycle rule over the whole bucket that aborts incomplete
  uploads in parts after a day or more (`AbortIncompleteMultipartUpload`),
  so a client's abandoned upload stops costing its parts. The service
  reads both at start (`Client.Audit`) and logs a warning for each that is
  not so; reading them needs `s3:GetBucketVersioning` and
  `s3:GetLifecycleConfiguration`. A module whose checks depend on them
  reads them through its handle (`Bucket.Audit`): one that must erase what
  it deletes refuses a versioned bucket.
- **`STORAGE_URL`** is `s3://[key:secret@]host[:port]/bucket[/prefix]`, with
  `?region=…` unless `AWS_REGION` is set, `s3+http://` for a store on plain
  http, and `?public=https://files.example.com` when browsers reach the
  store at another address than the service does. Without `key:secret`, the
  provider's default credentials (an IAM role, workload identity); static
  keys are for local stores and tests. A host under `amazonaws.com` is AWS;
  any other is addressed path-style.
- **Isolation is in the code, not the store:** the store's credentials reach
  every key. So only `internal/platform/storage` may import an
  object-storage SDK (archtest's generated `objectsStayInStorage`, and the
  Libraries table).
- **Tests** store through `storagetest.New(t, module, global)`: a prefix of
  the test's own in a test bucket, emptied when the test ends, its open
  uploads in parts aborted. The store is
  `TEST_STORAGE_URL` (a `STORAGE_URL` with static keys: any S3-compatible
  server, a local Garage or MinIO, a bucket of the CI's own), or else a
  Garage container (`storagetest.Image`, named `storagetest.Container()`)
  with a bucket of its own, with the rule dropping abandoned uploads,
  which the first test starts with Docker and
  later runs, of every service on the machine, reuse. **Without either,
  the test fails**: a passing run stored its objects. `STORAGETEST_SKIP=1`
  skips such tests instead, on a machine without Docker; storagetest
  refuses it when `CI` is set.

## Configuration

The service reads its configuration from environment variables only, once,
when it starts, and nowhere but in the root. `scaffold env` lists every
variable it reads, as an env file.

- **The platform's:** `HTTP_ADDR` (default `:8080`), `LOG_FORMAT` (`json`,
  the default, or `text`) and `LOG_LEVEL` (`debug`, `info`, the default,
  `warn` or `error`; see [Errors and logging](#errors-and-logging)),
  `PROBLEM_TYPES_URL` (unset by default; see
  [Errors and logging](#errors-and-logging)), `HTTP_READ_TIMEOUT`, `HTTP_WRITE_TIMEOUT` and `HTTP_IDLE_TIMEOUT` (below),
  `HTTP_TRUSTED_TRACES` (see [Observability](#observability-opentelemetry)),
  `SHUTDOWN_DELAY` and `SHUTDOWN_TIMEOUT` (see
  [Processes](#processes-api-and-worker)), `HTTP_TRUSTED_PROXIES` (the
  load balancers in front of the service, whose `X-Forwarded-For`
  `httpjson.ClientAddr(r)` believes; unset, a client's address is its
  connection's),
  `PROCESS` (default
  `all`, see [Processes](#processes-api-and-worker)), `STANDINS` (see
  [Stand-ins](#stand-ins)), `DATABASE_URL` (with
  postgres, required: the service's login, see [Data](#data-postgresql)),
  `MIGRATE_DATABASE_URL` (with postgres, read by `cmd/migrate` only),
  `JOB_POLL_INTERVAL` (with postgres, default `1s`, see [Data](#data-postgresql)), the
  `OTEL_*` variables and `TELEMETRY_IN_REGION` (see
  [Observability](#observability-opentelemetry)) and, with auth, `AUTH_*`
  (see [Authentication](#authentication)): `AUTH_ISSUER`, `AUTH_AUDIENCE`
  and `AUTH_ALGORITHMS` required, one of `AUTH_JWKS_URL` and
  `AUTH_PUBLIC_KEY`, and `AUTH_SCOPE_CLAIM`, `AUTH_COOKIE` and
  `AUTH_TOKEN_TYPE`; with storage, `STORAGE_URL` (see
  [Files](#files-object-storage)); with sentry, `SENTRY_DSN`,
  `SENTRY_ENVIRONMENT`, `SENTRY_RELEASE` and `SENTRY_IN_REGION` (see
  [Errors in Sentry](#errors-in-sentry)); with tenancy, `AUTH_TENANT_CLAIM`,
  and `TICKET_KEYS` once a module seals tickets (see [Tenancy](#tenancy)).
- **Reserved names,** which no module setting may read, even when their
  capability is not enabled, so enabling it never takes a module's
  variable: every name above, the tests' `TEST_DATABASE_URL`,
  `POSTGRESTEST_SKIP`, `TEST_STORAGE_URL` and `STORAGETEST_SKIP`, every
  `OTEL_*` and `SENTRY_*` name, and the `AUTH_*` and tenancy names. A
  setting the scaffold would read from one (`Storage.URL` of a module named
  `storage`), or that names one in `env:"…"`, is refused: rename it. A
  shared setting may read the few the platform shares (below).
- **A module's own settings** are the fields of the `Settings` struct in its
  `app/settings.go`, added with `scaffold setting` or by hand. Each is read
  from `<MODULE>_<FIELD>` in upper snake case: `SMTPHost` of `notifications`
  is `NOTIFICATIONS_SMTP_HOST`. A setting read from a variable another
  system sets names it: ``PodIP string `env:"POD_IP"` ``. A setting is a `string`, `bool`, `int`,
  `int64`, `float64`, `time.Duration` (`30s`, `5m`) or `[]string`
  (comma-separated). It is required unless it has a default:
  ``Timeout time.Duration `default:"30s"` ``. An empty value counts as unset.
- **An optional setting** has an empty default, for a `string` or a
  `[]string`: ``SMTPUser string `default:""` `` (`scaffold setting
  notifications SMTPUser string ""`) is empty when the variable is unset or
  empty, and the code reads empty as none. A number, a duration or a bool
  has a default of its own (`default:"0"`), which is a value.
- **A client cannot keep a connection for ever.** It has
  `HTTP_READ_TIMEOUT` (`30s`) to send its request and `HTTP_WRITE_TIMEOUT`
  (`2m`) to have its answer; a connection waits `HTTP_IDLE_TIMEOUT` (`2m`)
  for its next request. `0` is no limit. Event streams (`sse.Serve`) go on
  as long as they move. So does a large body read with
  `httpjson.BodyReader`, for an hour at most, or until the deadline of its
  request's context (`r.WithContext`); the route then has
  `HTTP_WRITE_TIMEOUT` from the body's end to answer. Any
  other route that takes longer (a large download through the service)
  moves its own deadline, which `BodyReader` keeps:
  `http.NewResponseController(w).SetWriteDeadline(…)`.
- **A setting that takes a few values lists them:**
  ``Mode string `oneof:"fast,slow"` ``, or each item of a `[]string`. Another
  value stops the service at start, and `scaffold env` prints the list.
- **A secret's value is never logged.** A setting is one when its variable's
  name says so (it ends in `_KEY`, `_TOKEN` or `_DSN`, or has `SECRET`,
  `PASSWORD` or `CREDENTIALS` in it, but not `PUBLIC_KEY`) or it says
  `secret:"true"`, as a webhook's address with a code in it must;
  `secret:"false"` is for one that only looks it. `scaffold env` marks them.
- **A process logs what it runs with,** once, as it starts: one record at
  INFO, `settings`, with every variable it read, under `set` or, left at
  its default, under `default`. A secret is `[secret]`, or empty when it has
  no value; a URL is without its user, password and query, whatever the
  setting says. A command logs none.
- **One variable, one reader, unless shared.** A value the whole deployment
  has once (the mail server, the web app's address), read by several
  modules or by a gateway and a worker of one, is a setting in each that
  says it is shared: ``Addr string `env:"SMTP_ADDR" shared:"true"` ``.
  Every setting reading the variable says `shared:"true"`, with the same
  type (and `oneof`), all required or all with the same default, and all
  secret or none; `scaffold env` lists
  it once, with its readers. A shared setting may also read the platform's
  own value of a variable a module issuing the service's tokens must write
  as the platform checks it: `AUTH_ISSUER`, `AUTH_AUDIENCE`,
  `AUTH_RESOURCE`, `AUTH_COOKIE`, `AUTH_SCOPE_CLAIM`, `AUTH_TOKEN_TYPE`
  (with auth) and `AUTH_TENANT_CLAIM` (with tenancy), declared as the
  platform reads it (``Issuer string `env:"AUTH_ISSUER" shared:"true"` ``,
  required). Any other platform variable, a URL with a password or a key,
  stays the platform's.
- **`Validate`** on `Settings` checks the settings together (a minimum below
  its maximum), after each one is read.
- **The app reads its settings as `s.ports.Settings`.** Gateways, the
  worker and the HTTP API have settings of their own instead, read only
  where they are built (see [Outside services](#outside-services-gateways) and [Processes](#processes-api-and-worker)): a
  `Settings` struct in their package, which their `New` takes
  (`New(svc, settings Settings, logger)`). The HTTP API's, such as the
  origins a browser may call it from, are read, and the API built, only in
  a process that serves routes (`api`, `all`), from
  `<MODULE>_HTTPAPI_<FIELD>`. They may still take the module's in `New`, as
  before they had their own. Other
  modules never see them: a module that needs another module's setting asks
  it through its contract.
- **Every problem at once, before anything starts:** a missing or invalid
  variable, or a failing `Validate`, stops the service with one message that
  lists all of them, by name: `config: NOTIFICATIONS_SMTP_HOST is not set;
  ORDERS_MAX_ITEMS: not an integer`. A message never repeats a value, which
  may be a secret. `cmd/migrate` needs `MIGRATE_DATABASE_URL` and
  `DATABASE_URL` only (the second for the service login's name).
- **`sync` refuses** a field of another type, two fields on one line, an
  unexported field, a tag other than `default`, `env`, `shared`, `secret` and `oneof`, a
  default that does not parse, an `env` name not in upper snake case, two
  settings (of any modules) read from one variable unless both are shared
  and read it alike, and a variable of the platform's, but those it shares.
- **In tests of the whole service** (`internal/root`), each module's
  settings come from its `<m>test.Env(t)`, written with the module's first
  setting and yours from then on: the variables, as the service reads them.
  A gateway or worker that connects when the service starts gets a fake
  started there (`httptest.NewServer`) and its address. A required variable
  `Env` leaves out fails those tests, naming it; add a setting, add it there.
  A shared variable two modules' `Env` give different values fails them
  too; a platform variable a module shares is the platform's test value
  (`root.ConfigForTest` gives it), and no `Env` gives it.
- The service does not read `.env` files. Locally, `scaffold env > .env`,
  fill it in (a value with a space, a quote or a `$` in single quotes, as the
  file writes such defaults), and load it into the shell (`set -a; source .env; set +a`, or
  direnv); in production, the platform sets the variables.

## Processes: api and worker

One binary, and by default one process runs everything: the modules' routes
and their background work. `PROCESS` splits them, so that heavy background
work stays away from requests and each side scales on its own:

| `PROCESS` | Serves | Runs background work |
|---|---|---|
| `all` (default) | the modules' routes, `GET /healthz` and `GET /readyz` | yes |
| `api` | the modules' routes, `GET /healthz` and `GET /readyz` | no |
| `worker` | `GET /healthz` and `GET /readyz` only, on `HTTP_ADDR`, for probes | yes |

**A process builds what it needs.** An `api` process builds the modules with
routes; a `worker` process, those with background work; each with the modules
they call, and those that handle the events it delivers. The others are not
built there: their settings are not read, so need not be set, their gateways
not connected, nor asked by `GET /readyz`. So one service can be a worker for
one module and an API for another, from one image, and neither is held up by
what only the other uses. `starting`, the first record a process logs, names
its `modules`; `all` builds every one. A gateway is its module's: where the
module is built, all its gateways are, whichever its routes or its jobs use. A
command builds its own module, with those it calls.

**Alive and ready.** `GET /healthz` says the process is alive: a deployment
restarts it when it fails (a liveness probe). `GET /readyz` says it can do
its work now: a deployment sends it nothing while it fails (a readiness
probe), without restarting it. Its checks are the database (with postgres),
the object store (with storage), the `Ready` of each gateway it builds, and
that of every worker the process runs (`Ready(ctx context.Context) error` on its
`Worker`: its connection to a broker, its consumers running); they run at
once, each for at most 2 seconds, so give the probe a timeout of 3 seconds
or more. It answers 200, or 503 `not_ready` with a problem naming the failed checks;
their errors go to the log, once when a check starts failing and once when
it recovers. Both are public.

**Commands.** With arguments, the service's binary runs one module's command
instead of the service: `shop orders import -file orders.csv`. Its module,
and those it needs, are built as for serving (configuration, pool, gateways), nothing is served,
no background work runs, and everything is closed when the command returns.
A module's commands are its `cli` adapter (`scaffold adapter <m> cli`):
`Commands()` maps each name to a function that parses its arguments (a
`flag.FlagSet`), calls the app, and writes its result to `out`, as a handler
does for a request; the logic stays in the app. A command may read the
files it is given (`os.ReadFile(*file)`; `os` is allowed in `cli`
adapters), and passes their contents to the app. It reads what is piped to it
from `in` (`io.ReadAll(in)`): a secret comes that way or from a setting, never
as an argument, which others on the machine see. An adapter whose commands are
`func(ctx, args, out)`, with no `in`, works too. Use one to try a use case
locally, or for an operator's one-off task (`kubectl exec … shop orders
reindex`). The binary exits with 1 when the command fails, or with the code
`exitcode.With(2, err)` (`internal/platform/exitcode`) gives the error, so
that a checker's caller can tell "it is wrong" from "it could not look";
`exitcode.With(1, nil)`, for a result `out` already tells, logs nothing. It
exits with 2, listing
every command, when it names none or an unknown one; that list, and a
command's flags (`shop orders import -h`), need no configuration. For `-h`,
the binary runs the command with no service (`c.svc` is nil), so a command
parses its arguments before it calls the service. A failed command is
logged as `command failed`, with `command=orders import`, not as a
process. `STANDINS` runs a command with stand-ins for some gateways,
without their outside services or their settings (see
[Stand-ins](#stand-ins)).

**Background work** is every module's `Run`: the outbox relay, which
delivers its events; its inbox, the deliveries of other modules' events; its
jobs, periodic ones included; and its `worker` adapter. A module's worker
adapter is background work, so it runs in the worker process.

**The worker is built only where it runs:** in a `worker` or `all` process
serving without stand-ins, never in an `api` process or for a command. Its
package declares its own `Settings` (and `Validate() error`), and `New(svc
*app.Service, settings Settings, logger *slog.Logger)` gets them. Each is read
from `<MODULE>_WORKER_<FIELD>` (`Addr` of `orders`' worker is
`ORDERS_WORKER_ADDR`), or the variable its `env:"…"` tag names, with the
types and tags of a module's settings, and only in a process that builds the
worker: the address it advertises to others is not required to run a
command. Its `New` may instead take the module's settings, `New(svc,
settings app.Settings, logger)`, or none, `New(svc, logger)`; then the
module's settings stay required everywhere. A `New` that returns an error,
and a `Close() error`, work as a gateway's; a `Ready(ctx) error` is one of
`GET /readyz`'s checks, in a process that runs the worker.

**Messages from outside** (a broker shared with other services: NATS,
Kafka, RabbitMQ, SQS) come in through a module's worker, and go out through
a gateway. The scaffold picks no broker: its client is a platform package
of the service's own, `internal/platform/<broker>`, the only package a
`Libraries` entry lets import it, with tests that run against a test broker
(`TEST_<BROKER>_URL`) and skip without one. What every broker needs, the
platform gives:
- **Once per message.** A broker delivers a message again when its
  acknowledgement is lost after its handling committed. The app handles one
  inside `s.ports.Once.Do(ctx, consumer, id, fn)`: `fn` runs in one
  transaction with recording the message's ID for that consumer, and a
  message recorded already is skipped (`Do` returns nil). Acknowledge it
  once `Do` returns nil. IDs are kept for `postgres.ReceivedFor` (7 days),
  in the platform's `received_messages` table of the module's schema,
  forgotten as new ones arrive. Every module with a database has the `Once`
  port. With tenancy, call it in the tenant the message is for (a ticket
  it carries, see [Tenancy](#tenancy)).
- **The trace in its headers.** Publishing,
  `telemetry.Inject(ctx, propagation.HeaderCarrier(headers))` writes the
  trace into the message's headers; consuming, `telemetry.Extract(ctx,
  carrier)` continues it, so a consumer's span is the producer's child.
- **Its settings, shared.** A gateway that publishes and a worker that
  consumes declare the broker's address in their own Settings, each
  `shared:"true"` (see [Configuration](#configuration)): read where each
  is built, the worker's in worker processes only.
- **Readiness.** The worker's `Ready` reports its connection and its
  consumers, so `GET /readyz` fails while they are down.

**The HTTP API is built where routes are served,** when its package declares
its own `Settings`: in an `api` or `all` process, never in a `worker` process
or for a command. `New(svc <module>.Service, settings Settings, logger
*slog.Logger)` gets them, read from `<MODULE>_HTTPAPI_<FIELD>` (or its
`env:"…"` tag) only there: the origins a browser may call the API from are
not required to run the worker. Its `New` may return `(*Handler, error)`.

- An api process still **queues** jobs (`Enqueue…`) and writes events to the
  outbox, in the request's transaction; a worker process works them. With
  postgres, **a deployment with only api processes never delivers events or
  runs jobs**, periodic ones included: run at least one worker (or all).
- **Without postgres** there is no outbox or job: events are delivered where
  they are published, in the api process, and only the `worker` adapters
  move to the worker process.
- A periodic job runs on one worker at a time, whatever the number of
  worker processes.
- Any other value of `PROCESS` stops the service at start, reported with
  every other configuration problem in one log record.

**Stopping.** On SIGTERM (or SIGINT) the process stops in this order:

1. Every module's `Run` is told to stop (its context is cancelled), and `GET
   /readyz` fails from now on. The HTTP server goes on serving for
   `SHUTDOWN_DELAY` (none by default): behind a load balancer, give it the
   time that one needs to see `/readyz` fail (`5s`, say), or it sends
   requests to a process that is gone. Then open streams (`sse.Serve`) end
   at once, told to reconnect; other requests get `SHUTDOWN_TIMEOUT` (**10
   seconds**) to finish. Those still running then have their context
   cancelled, and 2 seconds to answer. A connection a handler took over (a
   **WebSocket**) is given the same time, then closed: the process waits until
   it is closed and its handler has returned. A session that lasts asks to be
   told, so it can say goodbye at once, and its client reconnects elsewhere:

   ```go
   defer drain.OnStop(r.Context(), func() { // internal/platform/drain
   	ws.Close(websocket.StatusGoingAway, "the service is restarting")
   })()
   ```
2. Running **jobs** get `SHUTDOWN_TIMEOUT` too, then their context is
   cancelled; River runs an unfinished job again later.
3. The process **waits, with no limit, for every module's `Run`** to return,
   its `worker` adapter's included. A worker that needs time to wind down
   (finish the file it is converting, upload what it buffered) takes it from a context of its own
   (`context.WithTimeout(context.WithoutCancel(ctx), …)`), bounded by one
   of its settings.
4. Every module is closed (its gateways' `Close`), then telemetry and
   Sentry are flushed (up to 10 seconds each).

So the deployment's grace period (Kubernetes'
`terminationGracePeriodSeconds`, 30 seconds by default) must cover the
longest of these: a worker that drains for a minute needs more than a
minute, or it is killed mid-way.

## Observability (OpenTelemetry)

Traces, metrics and log records are exported over OTLP/HTTP when
`OTEL_EXPORTER_OTLP_ENDPOINT` is set (and `OTEL_SDK_DISABLED` is not
`true`); the standard `OTEL_EXPORTER_OTLP_*` variables configure the
exporters, and `OTEL_SERVICE_NAME` names the service (by default, its
binary). Unset, nothing is exported, and the instrumentation costs next to
nothing.

- **Traced already:** every HTTP request, as a span named after its route
  (`GET /orders/{id}`), with the standard HTTP metrics, by route (`http.route`); every query, named
  after its sqlc query (`GetOrder`); every event handler (`handle
  orders.OrderPaid`); every outbox delivery; and every job (`job
  notifications.SendReceipt`), inbox deliveries included. The outbox carries the trace
  context with the event, so a request, the events it published and what
  their subscribers did form one trace.
- **No credential in a span:** a request's span records its query with the
  value of each credential replaced by `REDACTED`: the parameters `token`,
  `access_token`, `refresh_token`, `id_token`, `code`, `key`, `api_key`,
  `apikey`, `client_secret`, `secret`, `password` and `signature`, without
  case and with `-` read as `_`, besides the presigned URLs' signatures
  OpenTelemetry redacts itself. The span starts so, so no sampler or
  processor sees the value; the route still gets the query as sent. The
  span of a call made with `telemetry.HTTPClient` or `publichttp.Client` has
  its query redacted the same way; the error of a call that fails still
  holds its whole URL, in the service's own log, so send an API's key in a
  header when it takes one. A
  route that must take a token in the query (a browser's `<video src>`
  sends no header) calls the parameter `token`.
- **A request begins a trace of its own,** linked to the one its
  `traceparent` names: a caller from outside chooses neither the trace's ID
  nor whether it is recorded, and its `baggage` is dropped.
  `HTTP_TRUSTED_TRACES` names the networks of the deployment's own services,
  whose trace a request continues (the client's address is
  `httpjson.ClientAddr`'s, behind `HTTP_TRUSTED_PROXIES`).
- **Metrics the platform records,** besides OpenTelemetry's of the requests,
  each with what to look at:

  | Metric | By | Says |
  |---|---|---|
  | `http.server.problems` | `code`, `http.response.status_code`, `http.route` | error answers |
  | `job.run.duration` (its count: runs) | `module`, `job`, `outcome` (`completed`, `failed`: tried again, `discarded`: failed for good, `snoozed`, `cancelled`, `stopped`) | `discarded` over 0 is work lost |
  | `job.queue.jobs` | `module`, `job`, `state` (`waiting`, `scheduled`, `running`, `retrying`, `discarded`) | what the queues hold |
  | `job.queue.oldest_wait` (s) | `module`, `job` | how long a job ready to run has waited: workers fall behind as it grows |
  | `outbox.events`, `outbox.oldest_wait` (s) | `module` | events not delivered yet |
  | `outbox.parked` | `module` | events that failed every attempt: over 0 is an event not delivered until you send it again |
  | `db.client.connection.count`, `db.client.connection.max` | `pool.part` (`requests`, `background`), `state` (`used`, `idle`) | the pool |
  | `db.client.connection.waits`, `db.client.connection.wait_duration` (s) | `pool.part` | work that waited for a connection or its turn to begin a transaction: the pool is too small |

  The queues and the outbox are read from the database by every worker
  process, each time it exports: take the greatest of what they say, not the
  sum.
- **Logs** carry `trace_id` and `span_id` when logged with a context
  (`logger.ErrorContext(ctx, …)`), so a log line leads to its trace.
- **Logs are exported too,** with traces and metrics, besides the lines
  written to stderr, which stay as they are for `kubectl logs` and a log
  agent: each record the service's logger writes, at the same level, with
  the same message and attributes (a duration as `11s`, as the lines write
  it), and its trace and span as the record's own, so a log backend links
  it to its trace. The SDK's own warnings (an export that failed) are
  written but not exported. The exporter reads the same variables
  (`OTEL_EXPORTER_OTLP_LOGS_ENDPOINT` to send logs elsewhere). What a record
  exported may say is below ([What leaves the region](#what-leaves-the-region)).
- **The process:** every log record has `process=all|api|worker`, and the
  telemetry resource has `app.process`, so an api span and a worker span of
  the same service are told apart. (`service.*` and `process.*` belong to
  OpenTelemetry's conventions, so the attribute is under `app.`.)
- **The build:** the binary knows its version. Go records the git tag
  (`v1.4.2`, or a pseudo-version between tags, with `+dirty` for uncommitted
  changes) and the commit when it builds from a git checkout; no Makefile or
  `-ldflags` is needed. The service logs it when it starts (`starting`,
  `version`, `commit`), the telemetry resource has it as `service.version`,
  Sentry takes it as its release, and `<service> -version` prints it. A
  build without the `.git` folder (a Docker build that copies only the
  source) records none and says `(devel)`: copy `.git` into the build stage,
  or set the version at link time: `go build -ldflags "-X
  <module>/internal/platform/buildinfo.version=$(git describe --tags)"
  ./cmd/<service>`.
- The core (domain, app) does not trace; an adapter traces a step of its own
  with `otel.Tracer`, and records a metric of its own with `otel.Meter`.
- **Metrics in Prometheus and Grafana:** the service pushes its metrics over
  OTLP; it serves no `/metrics`. Point `OTEL_EXPORTER_OTLP_ENDPOINT` at what
  stores them: Grafana Alloy or an OpenTelemetry Collector in front of
  Prometheus, Prometheus 3 itself (`--web.enable-otlp-receiver`), or Grafana
  Cloud's OTLP endpoint. No code imports a Prometheus client library.

### What leaves the region

The service takes the collector, and Sentry, to be outside the region its
data stays in, unless told otherwise, so what it sends them carries no
customer content and no personal data. It is an allow-list: what is not known
to be safe is withheld. Lines on stderr are not touched, and are the only
place with the whole error: **keep them in the region**, and find one by the
`trace_id` or `request_id` an event or a span has.

- **An error** is sent as the Go types of its chain, never its text, each
  with the facts known to be safe: a refusal's code and HTTP status, an
  SQLSTATE, `context canceled` and `context deadline exceeded`, `EOF`,
  `timeout`, and the text of an error of Go's runtime or the operating
  system (`connection refused`):
  `*fmt.wrapError > *pgconn.PgError (SQLSTATE 23505)`. An error of an
  adapter's own says more with a method `HTTPStatus() int`,
  `ProblemCode() problem.Code` or `ProblemReason() problem.Reason`. On a
  span, it is `exception.chain`; the span's status has no description.
- **An attribute** of a log record, a span or a span's event is sent when it
  is a boolean, a duration, a `problem.Code` or a `problem.Reason`, or when
  its key is on the list; else its value becomes `[text]`, `[number]`,
  `[uuid]` or `[time]`. A struct, a map, a slice, a `[]byte` and a
  `fmt.Stringer` never are, under any key. A metric drops the attributes
  withheld.
- **The list:** `method`, `route`, `pattern`, `status`, `request_id`,
  `module`, `job`, `kind`, `event`, `attempt`, `max_attempts`, `process`,
  `code`, `reason`, `check`, `outcome`, `state`, `stack`, `panic_type`,
  `version`, `commit`, and OpenTelemetry's names for the same, for the
  database, for messaging, and for a model's name, operation and tokens
  (`gen_ai.*`). `code`, `reason`, `kind`, `event`, `module`, `job` and
  `check` send only a short identifier: a letter, then letters, digits, `_`,
  `-` and `.`, 64 at most. `request_id` sends only a UUID or a trace ID, as a
  client may choose it.
- **Your own keys** go in `safeKeys`, in `internal/root/telemetry.go`: those
  of attributes that never hold personal data or a customer's words. The ID
  of a thing (`order_id`) is one; the ID of a person (`user_id`) is not.
- **Removed, and refused in `safeKeys`:** a request's path, query and URL,
  its client's address and user agent, and what a model was told and said
  (`gen_ai.input.messages`, `gen_ai.output.messages`, its instructions, its
  tools' arguments and results), even when the service sets them. The host
  is sent for the calls the service makes, not for the requests it serves,
  whose client chose it.
- **A log message, a span's name and a span event's are sent as they are,**
  so they are constants (archtest's generated `constantNames`): what varies
  is an attribute. The messages of libraries (`net/http`'s server, River,
  whatever writes through the `log` package) become `net/http log`,
  `river log` and `library log`.
- **`TELEMETRY_IN_REGION=true`** says the collector is in the region, every
  one of them when signals go to several; `SENTRY_IN_REGION=true`, that the
  Sentry server is. Texts are then sent whole but for credentials, emails
  and the paths and queries of URLs: `Get "https://api.example.com/[redacted]":
  EOF`. A path is never sent, the service's own neither: nothing tells a
  token in it from an ID, and the route says which request it was. The path
  of a file is taken for one.

The list trusts its keys: a name logged under `reason` is sent when it is one
word. Log what a person wrote under a key that is not on it.

## Errors and logging

Wrap errors with context (`fmt.Errorf("save order: %w", err)`) as they cross
a boundary, and log each error once, where it is handled.

- **A refusal a client acts on has a kind and a code.** The kind says how
  every transport answers it (over HTTP, its status); the code is a stable
  `snake_case` name clients switch on and word for people; the detail is
  English for developers. A module declares its refusals in its contract,
  as sentinels made by their kind, and the codes of its input's fields as
  constants, each with a comment saying what it means:

  ```go
  // ErrNotFound is returned when the order does not exist.
  var ErrNotFound = problem.NotFound("order_not_found", "the order does not exist")

  const CodeOutOfStock problem.Code = "out_of_stock" // there is not enough of the product
  ```

  | Kind | Constructor | HTTP |
  |---|---|---|
  | invalid | `problem.Invalid` | 422 |
  | not found | `problem.NotFound` | 404 |
  | conflict | `problem.Conflict` | 409 |
  | forbidden | `problem.Forbidden` | 403 |
  | unauthenticated | `problem.Unauthenticated` | 401 |
  | payment required | `problem.PaymentRequired` | 402 |
  | rate limited | `problem.RateLimited` | 429 |
  | unavailable | `problem.Unavailable` | 503 |

  Contracts name kinds, never statuses, so another transport answers the
  same refusals its own way. A kernel package may declare codes several
  modules share; `internal/kernel/problem` has the platform's and the
  common ones of fields (`required`, `too_long`, `invalid_format`, …). A
  refusal several modules share is a kernel package's sentinel, which a
  contract gives its own name: `var ErrNotFound = refusal.ErrWorkspaceNotFound`,
  one value, which `errors.Is` finds under either name.
- **The app returns them**, wrapped or not (`errors.Is` finds a sentinel
  however deep). Invalid input is refused field by field with
  `problem.Fields(…)`, each field a JSON Pointer into the input and a code,
  which is `nil` when no field is at fault. A refusal whose clients read
  more than its code (when a limit renews) carries members of its own:
  `problem.With(orders.ErrLimitReached, map[string]any{"renews_at": t})`.
  A refusal to try again later (`RateLimited`, `Unavailable`) says when
  with `problem.RetryAfter(err, d)`, which HTTP answers in `Retry-After`.
- **An HTTP adapter answers every error with `httpjson.Fail`**: a refusal
  gets its kind's status and its code, invalid input 422 `invalid_input`
  with the fields at fault in `errors`, and anything else is logged with
  the request and answered 500 `internal`, without its details. A request
  that fails because its client went away (`context.Canceled`) is no
  failure of the service: it is logged at INFO, and measured as 499.
  `httpjson.Decode`'s errors are among them: 415 `unsupported_media_type`
  for a body that is not `application/json` (or a `+json` type: a form of
  another site cannot then send one with a user's cookie), 400
  `malformed_body`, 413 `body_too_large` over 1 MiB, and an unknown field
  or a value of the wrong type, or a text its field cannot read (a date, a
  UUID), or a text holding U+0000, a field at fault (`unknown_field`,
  `invalid_type`, `invalid_format`, `invalid_characters`). Names are matched exactly (`"Name"` is not `"name"`), so
  every field of the struct has a `json` tag, and a body naming a field
  twice is malformed; with `enable openapi`, every field the operation's
  schema does not take (see [API specs](#api-specs-openapi)). A route
  whose body is optional (its spec's `requestBody` not required) uses
  `httpjson.DecodeOptional`, which leaves the value as it is when no body
  came. A route taking another body (an image, a CSV file) reads it with
  `httpjson.ReadBody(w, r, limit, "image/jpeg")`, for the same 413 and
  415; a larger file goes to storage through an upload link. A client
  that cannot use one (a server sending an upload's parts) sends it
  through the service with `httpjson.BodyReader(w, r, limit, types...)`:
  the body as a reader of its declared length, which the objects port
  hands to `Bucket.UploadPart` or `Put` without holding it (400
  `malformed_body` for a body cut off before its end). A body sent with no
  declared length (chunked) is read whole first, up to the limit, since
  the store needs the size. A body over the limit, declared or found while
  reading, by `Decode`, `ReadBody` or `BodyReader`, is
  `httpjson.ErrBodyTooLarge` (`errors.Is`), for a route that answers it
  with a code of its own rather than 413 `body_too_large`.
- **No module checks that a text can be stored.** PostgreSQL refuses a text
  holding U+0000 (`\u0000`, `%00`) or bytes that are not UTF-8 (`%ff`), and
  anyone can send one. A request whose path or query holds one is answered
  400 `malformed_request` before its route runs; in a header, such bytes
  become U+FFFD; a JSON body's is `httpjson.Decode`'s, above. What a module
  reads itself (a form's field, a file's name, text it decodes from base64)
  fails its query, and `httpjson.Fail` answers that 400 too, logged at WARN:
  it is no failure of the service. Any other character is a module's to
  allow or refuse. A body meant to hold U+0000 is read with
  `httpjson.ReadBody`, and kept as `bytea` or an object. A job or an event's
  handler has no request: text it takes from outside (a file's, another
  service's) is its own to clean.
- **A handler that panics** is answered 500 `internal` when it has sent
  nothing yet, else its answer is cut off. The panic is logged once, at
  ERROR, with its stack and the request.
- **Every error response is an RFC 9457 problem detail**
  (`application/problem+json`, `Cache-Control: no-store`), the platform's
  own included (auth's 401
  and 403, `GET /readyz`'s 503, and a request no route matches: 404
  `route_not_found`, or 405 `method_not_allowed` with `Allow` when the
  path has routes for other methods):

  ```json
  {"type": "about:blank", "title": "Unprocessable Entity", "status": 422,
   "detail": "the input has invalid fields", "code": "invalid_input", "request_id": "6f1c…",
   "errors": [{"pointer": "/lines/0/quantity", "code": "too_small", "detail": "at least 1"}]}
  ```

  `type` is `about:blank` unless `PROBLEM_TYPES_URL` names where the
  service documents its problems (`https://docs.example.com/problems/`):
  then it is that, followed by the code.
- **Every request has an ID**: the client's `X-Request-ID` when it is safe
  to log, else the trace ID, else a random one. It is sent back in
  `X-Request-ID`, is every problem's `request_id`, and is the `request_id`
  of every record logged with the request's context, so a client's report
  leads to the request's logs. A job the request queued logs its trace, not
  its ID.
- **`api/errors.yaml` lists every code** the service answers with, with its
  status, its kind, whether it is a problem's own code or a field's, who
  declares it and what it means, for the service's clients (a web app's
  messages, an API's documentation). `scaffold sync` writes it from the
  declarations; a code has one status everywhere, and sync refuses one
  declared with two. So that the list is complete, archtest refuses a code
  made any other way: written where it is used, converted from a string,
  a refusal made outside a contract, or an adapter answering with
  `httpjson.Error`, which is for the platform's own answers.
- **A reason is declared as a code is.** Why something ended as it did,
  kept in a row or sent in an event (`failure_reason`), is no answer's code,
  but clients act on it too. The contract declares each value:

  ```go
  // Why an order was not sent.
  const (
  	ReasonNoStock problem.Reason = "no_stock" // the product ran out before it was packed
  )
  ```

  and `sync` lists them in `api/errors.yaml` under `reasons`, by module.
  Where it is used, archtest refuses a reason that is written or an untyped
  constant; `""` is none, and `problem.Reason(row.Reason)` reads a stored one
  back. Constants of type `string` are left alone, and not listed.
- `httpjson.Write` and `httpjson.Fail` take the request: a value that cannot
  be encoded is answered with a 500 instead of a broken body, and a failed
  encode or write is recorded on the request's span.
- Event handler errors are logged by the bus.
- The domain never logs and does no I/O. The app does no I/O; it logs, through
  `s.ports.Logger` and with the context, only a failure it handles and
  carries on from (a status it could not record during a long job). Every
  other error it returns, and its caller logs it or answers with it.
- **Log records** go to stderr through `log/slog`, as one JSON object per
  line by default, for a log collector; `LOG_FORMAT=text` writes `key=value`
  lines, easier to read in a terminal. `LOG_LEVEL` sets the least severe
  level written (`info` by default; `debug` for what only helps debugging).
  Every record names the process, and one logged with a traced context
  carries `trace_id` and `span_id`, and a request's its `request_id`. Log with the context
  (`logger.InfoContext(ctx, …)`) so it does. A `time.Duration` is written
  as people read it (`"retry_in":"11s"`) in both formats.
- **Nothing else writes plain text.** The service's logger is the process's
  default, so a library writing through the `log` package produces one of
  its records, at INFO. OpenTelemetry's own errors, such as an export the
  collector did not take, are records at WARN: not errors of the service,
  so not sent to Sentry.

### Errors in Sentry

With `enable sentry`, every record logged at ERROR or above is also sent to
Sentry when `SENTRY_DSN` is set (unset, nothing is sent, as in local
development and tests). Each event has the record's message; the types and
safe facts of the first error among its attributes, with its chain and the
stack it was logged from; its attributes (in its `log` context); the trace
and span of the context it was logged with, so it links to its trace; and
the tags `service` and `process`. `SENTRY_ENVIRONMENT` and `SENTRY_RELEASE`
name where it runs and the build (by default, the binary's version: see
[Observability](#observability-opentelemetry)).
A bad DSN stops the service at start, with every other configuration
problem; events not sent yet are sent before the process exits.

What an event may carry is what may leave the region ([What leaves the
region](#what-leaves-the-region)): no error's text, and no attribute whose
key is not known to be safe. The whole error is in the service's own log,
under the event's `trace_id` or `request_id`. `SENTRY_IN_REGION=true`, for a
Sentry server in the region, sends the texts, scrubbed.

Events are one issue when they have the same message, the same route, job or
event, and the same types and facts of errors: two customers' failures alike
are one, and two jobs' are two.

So reporting an error is logging it, once, where it is handled, as above:
a failed request (`httpjson.ServerError`), an event handler failing on the
in-process bus, a job (or an inbox delivery) River gives up on, a panic in a
request or a job, and the service stopping are reported already. A job's
failed attempt that River will retry is logged at WARN only, so a short
outage is not reported once per attempt; the last attempt, after which River
discards the job, is logged at ERROR, with the trace the job was queued in. Only
`internal/platform/sentry` imports the Sentry SDK (archtest's generated
`errorsReachSentryByLogging`): no module captures errors of its own. The
platform builds its own client, so there is no global hub (`sentry.Init`).

## API specs (OpenAPI)

With `enable openapi`, the service's API is written down, as OpenAPI 3.1
documents in `api/openapi/`, one file per API (`app.yaml`, `public.yaml`),
and the service and archtest keep it true. A spec is written first and by
hand, as the contract a client builds against; clients generate their own
code from it, and from `api/errors.yaml` for the codes. The service does not
generate handlers or types from it: a handler decodes into its own struct.

- **Paths are the routes' full paths.** An operation `POST /orders/{id}` is
  the route `mux.Handle("POST /orders/{id}", …)`; a wildcard `{path...}` or
  `{$}` in a pattern is the same path without them. A `servers` URL names a
  host alone, since the paths carry any version or prefix (`/app/v1/…`).
- **A write that stays open in a read-only tenant** (`scaffold
  tenant-gate`) is marked in its operation: `x-tenant-read-only: allowed`
  (see [Tenancy](#tenancy)); archtest refuses another value, and the mark
  on a `GET`.
- **Every route is an operation, and every operation a route.** archtest
  (`scaffold-openapi routes`) reads each route a module registers on a
  ServeMux and finds it in exactly one spec, and finds a route for every
  operation. A pattern must be a constant: a string, or a `const` base
  followed by the path (`"GET "+base+"/{id}"`). The root's own routes
  (`/healthz`, `/readyz`) are in no spec.
- **Every body is checked against its operation's schema.**
  `httpjson.Decode` checks a request body against the JSON schema of its
  route's operation (`application/json`, or another JSON type such as
  `application/merge-patch+json`) before decoding it, so the handler only
  sees a body the spec takes. It does so after auth: a request without a
  token gets 401 whatever its body. A body the schema refuses gets 422
  `invalid_input`, with every field at fault in `errors`, each a JSON
  Pointer, a code and a detail written from the schema, never from the
  request's values:

  | Schema keyword | Code |
  |---|---|
  | `required`, `dependentRequired` | `required` |
  | `additionalProperties: false` | `unknown_field` |
  | `type` | `invalid_type` |
  | `minLength`, `minItems`, `minProperties` | `too_short` |
  | `maxLength`, `maxItems`, `maxProperties` | `too_long` |
  | `minimum`, `exclusiveMinimum` | `too_small` |
  | `maximum`, `exclusiveMaximum` | `too_large` |
  | `pattern`, `format` | `invalid_format` |
  | `enum`, `const`, `multipleOf`, `uniqueItems`, `anyOf`, `oneOf`, … | `invalid_value` |

  A length is in characters, not bytes. `format` is checked (`email`,
  `date-time`, `uuid`). A value that matches none of `anyOf` or `oneOf`
  gets one `invalid_value`, at the value. Rules that need the service's
  data (a title already taken) stay in the app, as `problem.Fields`.
- **The specs keep the conventions** (`scaffold-openapi specs`): OpenAPI
  3.1 or 3.2; every operation has an `operationId`, unique among every
  spec's; and its `default` response is a problem
  (`application/problem+json`): the first spec's `Problem` response. A
  `$ref` points inside its own spec (`#/components/…`); a path item that
  is a `$ref` is not supported. Every schema compiles: a `pattern` is a
  Go regular expression (RE2), which has no lookahead or lookbehind.
- **`scaffold sync` embeds the specs** as JSON, in
  `internal/wire/apispec` (generated), which the service checks bodies
  against: run it after editing a spec. CI's `scaffold sync && git diff
  --exit-code` fails when a spec and its JSON differ.
- **A handler's test checks bodies as the service does**, with the specs:
  `httpjson.Handler(mux, httpjson.Options{Schemas: specs})`, where
  `specs, err := openapi.Load(apispec.Specs())`.

## Tests

Unit tests sit next to the code they test: domain rules with plain values,
app use cases with hand-written fakes of the ports, stores against a real
PostgreSQL (`postgrestest`), objects against a real object store
(`storagetest`). End-to-end HTTP tests go in `internal/root`,
through `root.NewHandler`, one file per module named after it
(`internal/root/orders_test.go`): `scaffold sync` writes the `TestFiles`
entry rule 16 asks for, as no file of `internal/root` has that name.
`go test ./...` runs your tests, archtest, and the root's test that builds
every module with `ConfigForTest` and starts the service. A test changes a
variable for itself: `root.ConfigForTest(t, root.Set("SMTP_ADDR", addr),
root.Set("PROCESS", "worker"))`, a module's setting or one of the service's
own; what nothing reads fails it. With `PROCESS` or `STANDINS` set, the
modules are built as that process builds them: an `api` has no worker, and its
`GET /readyz` waits for none. The platform's
and the kernel's own tests are Trellis's: it runs them in its own
repository, as you trust the standard library's, and a project does not
carry them; a project that ejects gets them, with the code it then owns.

- **A test file is named after the file it tests** (`orders.go` →
  `orders_test.go`, rule 16). A test of behaviour that spans a package's
  files, with no one file to name, gets a `TestFiles` entry in `own`, with
  why.
- **What only some machines have** (an outside service's key for a test that
  calls it, a model too large for the repository) comes from the environment:
  a test may read `os.Getenv`, as rule 10 is for the service's code, not its
  tests. Skip without it, and say what is missing
  (`t.Skip("SPEECH_MODEL is not set")`). The service's own configuration a test
  sets with `root.Set`.
- **Servers for tests.** With Docker running, `go test ./...` needs no
  set-up: `postgrestest` and `storagetest` start their containers on
  first use and keep them for later runs. `TEST_DATABASE_URL` and
  `TEST_STORAGE_URL` name servers of your own instead, which is how any
  other tool provides them: docker compose that starts them and sets the
  variables, CI's service containers, or a harness of
  the repository's own (Testcontainers in a `TestMain`). The tests only
  read the URLs. In the dev container `scaffold devcontainer` writes,
  Docker runs inside the container, so the tests start their servers
  there, as on a laptop, and the variables stay unset.
- **Test helpers** go in a test-support package beside the package they
  help, named after it with `test` (`internal/platform/storage/storagetest`,
  `internal/modules/orders/orderstest`), or under `test/` at the root for
  helpers of the whole service. Both are test code: they may import
  `testing` and fakes, and code that is not a test never imports them
  (rule 15).
- **Settings in tests of the whole service** come from each module's
  `<m>test.Env(t)` (see [Configuration](#configuration)); a module's own
  tests build `Settings` values directly.
- **The time a test sets.** The app reads the time only through its
  `now` field (see [Where to put what](#where-to-put-what)); a test sets it
  to a clock it moves, so a rule about dates ("the trial ends after 14
  days") is tested at a fixed date:

  ```go
  svc := app.NewService(ports)
  t0 := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
  now := t0
  svc.now = func() time.Time { return now }   // in package app's own tests
  // … act …
  now = t0.Add(15 * 24 * time.Hour)
  // … assert the trial has ended …
  ```

  Code that only waits (a timer, a timeout, a retry's back-off) can instead
  run in a `testing/synctest` bubble, whose clock moves only when every
  goroutine in it is blocked; it starts at a fixed date of its own, and
  real network I/O does not run in it.
- **A value a test changes** (a poll interval it shortens) is better a field
  of what it configures, set by the constructor's caller. A package-level
  variable a test assigns needs a `Globals` entry with `Mutable: true` and
  why (rule 12).
- **Spans and metrics:** `telemetrytest.Record(t)` makes the process record
  them in memory until the test ends. Call it before building what the test
  runs, and do not run such a test in parallel (it changes process-wide
  state). Its types are plain Go, so the test imports no OpenTelemetry
  package:

  ```go
  rec := telemetrytest.Record(t)
  gw := mailer.New(settings, logger)        // built after Record
  // … exercise it …
  send := rec.Span(t, "send receipt")       // the last finished span of that name
  if send.Kind != "client" || send.Error { … }
  // send.Attributes, send.Events, send.Links (to spans of other traces), send.ParentID
  if n := rec.Value(t, "receipts.sent", "outcome", "ok"); n != 1 { … }
  ```

## Checking the rules

Every project requires the archtest module (developed in `archtest/`, like
the scaffold) and runs every rule in one test:

```
internal/archtest/archtest_test.go     yours: TestArchitecture, your own entries (own) and checks
internal/archtest/tables_gen_test.go   the entries the scaffold's code needs, and its checks (generated)
internal/archtest/routes_gen_test.go   with auth: every route says who may call it (generated)
```

Every sync rewrites the generated tables from what the repository holds: a
`Layers` entry for each layer that has a package, a `Modules` entry per
module, the `Libraries` entries of the outside packages the scaffold's code
imports (only where it imports them, so none is stale) and the `Generators`
entries of scaffold and sqlc; with auth, the `Restricted` entries fencing
`caller.With` and the check that routes say who may call them
(`generatedChecks`, which `archtest_test.go` passes to `archtest.Run`).
Anything your own code needs beyond that, a library, a goroutine, a config
read, goes in `own`, with why. To allow a library the generated tables
already list somewhere else (`os` in a gateway, say), add an `own` entry with
the same `Path`, the same `IO`, and only your patterns: `archtest.Merge`
joins it with the generated one.

**A module's own platform package** (`internal/modules/<m>/internal/platform/<name>/`)
is in the `platform` layer, but the generated `Libraries` entries list only
where the scaffold's code imports a library: none of them names it. Every
outside package it imports (a browser driver, `os/exec`, otel) needs an
`own` entry whose `In` is that package, with why, for example:

```go
{Path: "github.com/boombuler/barcode/...", In: []string{"internal/modules/orders/internal/platform/labels"},
	IO: false, Why: "draws the barcodes on the order's shipping labels"},
```

`go run github.com/rdmnl/trellis/archtest/tools/describe` lists every rule and table. A
finding names its rule and says how to fix it.

CI runs, with `GOWORK=off`:

```sh
go test -count=1 ./internal/archtest
go tool scaffold lint
```

`scaffold lint` runs `golangci-lint`, which must be on `PATH` at the version
in archtest's `golangci/VERSION`, with archtest's configuration, once for each
`Builds` entry: with its `GOOS`, `GOARCH`, `CGO_ENABLED` and `--build-tags`, so
that code behind a tag (`//go:build eval`) is linted as the rest is (none
listed: `linux/amd64` without cgo, as archtest). A build with cgo is linted on
its own system only; elsewhere it says so and goes on.

In CI, `go tool scaffold sync && git diff --exit-code` fails when a generated
file, sqlc's code included, is out of date.

## Not covered yet

- **The event bus is in-process.** When a module moves to its own service,
  its relay publishes to a broker instead, and there is no broker adapter
  kind yet.
- **The only transport is HTTP.** There is no gRPC adapter kind yet.
- **Without postgres, events are published directly,** at the moment the
  app calls `Publish…`, a failing handler is only logged, and there is no
  `Tx` port and no jobs.
- **No purge of a tenant** ("delete every row of tenant X", per module)
  yet.
- **Only gateways, the worker and `httpapi` take settings** among the
  adapters; `store` takes none yet.
- **No retries or circuit breaking around gateways.** A call that must
  succeed eventually goes in a job, which River retries.
- **No binary codec for pgvector** yet: vectors go as text.
- **The API specs check request bodies only** (`enable openapi`): not
  path or query parameters, which a handler checks, nor responses. Specs
  are written by hand; no server or client code is generated from them.
  Without `enable openapi`, a handler or the app checks its input and
  refuses it with `problem.Fields`.

## Developing the scaffold

`scaffold/` is its own Go module: the generator (package `main`) and the
**overlay**, `overlay/base`, the code every service shares, as real Go
packages laid out like a service (`overlay/base/internal/root/`,
`overlay/base/internal/platform/postgres/`), compiled and tested here. The
directories a capability owns (postgres, auth, tenancy, storage, sentry) are written only to
a service that enables it. The generator embeds the overlay, and writes each
file into a service as a generated `_gen.go` file with its imports
rewritten. Files already named `_gen.go` in the overlay stand in for what
`sync` generates, so the overlay compiles. A test checks they match.

Code that differs with tenancy is in files constrained to `//go:build
tenancy` or `//go:build !tenancy`: a service gets one of the two, without the
constraint. The kernel package `internal/kernel/tenant` is written under the
service's word for a tenant, and so are the imports and references of it.

**This README is the guide** `scaffold docs` prints: it is embedded in the
binary, each `## ` section a topic named in `topicNames` (`docs.go`). A
new section needs a name there, and a test checks that every section has
one and every link to a heading resolves. An error or a generated check
that refuses something names the topic explaining it (`seeDocs`, or `(go
tool scaffold docs <topic>)` in a check's fix).

`go test ./...` in `scaffold/` runs the overlay's tests (PostgreSQL ones
through `postgrestest`, object-store ones through `storagetest`),
and the generator's, which create services in temporary directories, build
them and run their tests. Those services get `../archtest` from a temporary
module proxy (rule 18 forbids a local `replace`), at a version made from its
content that `SCAFFOLD_ARCHTEST_VERSION` passes to the generator, so they
are checked by this working tree's rules. A generated service gets the
platform's own tests only with `SCAFFOLD_PLATFORM_TESTS=1`, which the tests
of tenancy and of a declared extension set, to run the copies as a service
has them. `go test -tags tenancy
./overlay/...` runs the overlay's tests as a service with tenancy has them;
lint both ways (`golangci-lint run --build-tags tenancy`).

`make perf` (`TestPerf`, skipped unless `TRELLIS_PERF=1`) measures what the
background machinery costs as a service's modules grow: it generates a
service of 5, 10 and 25 modules, each with a store, a job, an event and a
subscription, runs it against a PostgreSQL recording its statements, and
reports the queries a second and the database time while idle, the
connections held, an event's latency (recorded in the process and in
another), and, during a burst of jobs, jobs a second and how long a request
waits for a connection. `PERF_MODULES`, `PERF_PROCESS`, `PERF_POOL` and
`PERF_IDLE` choose what it measures. Run it before and after a change to the
pool, the relays or the job queue, on the same machine, back to back.
