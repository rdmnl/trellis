# Changelog

Each release of `scaffold` and `archtest` has its own section, newest first,
headed by its tag. A section has up to four parts:

- **Added**: new commands, capabilities and checks.
- **Fixed**: what did not work as the guide says, and now does.
- **Changed**: behaviour that differs, with nothing for you to do.
- **Migrate by hand**: what to change in your own files after
  `go tool scaffold sync`. Every breaking change has an entry here (see
  [Versioning](README.md#versioning)).

The first release of each module describes what it is and includes, rather
than what changed.

## scaffold/v0.27.1

### Fixed

- **A test that waits for Docker to download an image says so.** On a
  machine without it, the first test to need PostgreSQL or the object store
  hung, with no output, for as long as the download took. `postgrestest` and
  `storagetest` now say they download it, and fail after 5 minutes with the
  `docker pull` to run by hand; any other answer of Docker's gets a minute.
- **River's report that the platform's own panic handler panicked is logged
  again.** v0.27.0 dropped it with River's report of the job's panic, which
  the platform logs itself.

## scaffold/v0.27.0

**The default changes what existing services send.** The collector and
Sentry are now taken to be outside the region the service's data stays in,
and get neither errors' texts nor attributes not known to be safe. The whole
error is then only in the service's own log, on stderr: **keep those logs, in
the region.** See [What leaves the
region](scaffold/README.md#what-leaves-the-region).

### Added

- **`TELEMETRY_IN_REGION` and `SENTRY_IN_REGION`** (`false` by default) say
  the collector, or the Sentry server, is in the region: it then gets the
  texts, without credentials, emails or the paths and queries of URLs.
- **`internal/root/telemetry.go`**, yours, written once by `sync`: `safeKeys`
  lists the attributes of your own that may leave the region.
- **`constantNames`**, a generated archtest check: a log message, a span's
  name and a span event's are constants.
- **`internal/platform/redact`**, which decides what is sent, for Sentry,
  traces, logs and metrics alike.

### Fixed

- **What a customer wrote no longer leaves with an error or an attribute.**
  Sentry got free text, such as a name; the collector got errors, attributes,
  requests' paths, queries, hosts, clients' addresses and user agents as they
  were, and a caller's `tracestate`.
- **A job's panic is reported with its error and stack**, by the platform;
  River's report of it had neither.

### Changed

- An error is sent as the types of its chain and safe facts (a code, an
  SQLSTATE, an HTTP status); on a span, as `exception.chain`, with no
  `exception.message` and no status description. A span whose handler's panic
  reached it has `app.panicked`.
- An attribute whose key is not known to be safe is sent as `[text]`,
  `[number]`, `[uuid]` or `[time]`, and dropped from metrics.
- Sentry groups events by message, route, job or event, and types of errors.
- A path is never sent, in the region either.
- What the service writes to stderr is as before, but a panic's record also
  says `panic_type`, and a job's is `job panicked`.

### Migrate by hand

- **Keep stderr's logs in the region**, for as long as you look into errors:
  nothing else has an error's text now.
- **Set `TELEMETRY_IN_REGION=true`, or `SENTRY_IN_REGION=true`**, where that
  destination is in the region (every OTLP endpoint, when signals have one
  each). Leave them unset otherwise.
- **Add your keys to `safeKeys`** in the new `internal/root/telemetry.go`, and
  commit the file: the IDs of things you look for in Sentry or in traces
  (`order_id`), not of people. The service does not start with a key that
  never leaves the region.
- **Fix what `constantNames` reports** in `go test ./internal/archtest`: write
  the message, or the span's name, as a constant, and what varies as an
  attribute (`logger.ErrorContext(ctx, "order failed", "order_id", id)`).
- **Look at your dashboards, alerts and saved searches** for what is no
  longer sent: errors' texts, `exception.message`, spans' status
  descriptions, `url.*`, `client.address`, `user_agent.original`,
  `db.query.text`, a served request's `server.address`, and attributes of
  your own.
- **Sentry's issues are grouped anew, once**: each open one comes back as a
  new one. Rules and assignments tied to the old ones stay with them.
- **An error of your own adapters** that should say more gets a method
  `HTTPStatus() int`, `ProblemCode() problem.Code` or
  `ProblemReason() problem.Reason`.
- If you took over `internal/root/root_gen.go`, `internal/root/process_gen.go`,
  `internal/platform/telemetry` or `internal/platform/sentry`, compare them
  with what the scaffold writes: `telemetry.LogHandler` and `newLogger` now
  take a `redact.Policy`, and `telemetry.Config` and `sentry.Config` have one.
- If you have a package `internal/platform/redact`, rename it before `sync`.

## scaffold/v0.26.2

### Changed

- **`sync` raises archtest to v0.8.0**, whose checks find what they used to
  miss and stop refusing code the rules allow.

### Migrate by hand

- If `go test ./internal/archtest` now fails, see the same part of
  [archtest/v0.8.0](#archtestv080).

Requires `archtest/v0.8.0`.

## archtest/v0.8.0

The fixes below make checks find what they used to miss, and stop refusing
code the rules allow. As in
[v0.7.0](#archtestv070), this release is a minor one instead of the new major
version that [Changing a rule](archtest/rules.md#changing-a-rule) asks for:
only code that broke a rule unnoticed turns red.

### Migrate by hand

- If `go test ./internal/archtest` now fails on a package in a directory
  named `<x>.test`, or on code the fixes below say is now found, fix the code
  as the failure says.
- If it says that an assembly uses another module's interface where the call
  goes through a map, a slice, a parameter, a field, a package-level variable
  or a call's result (`constructors[kind](b)`), call each adapter's
  constructor by its name, in a `switch`.
- If it says that a variable of a `var (…)` group is changed, by `&x`, a slice
  of an array or a method on its address in a neighbour's value, write the
  value in place, or, outside contracts and kernel, mark the variable's
  `Globals` entry `Mutable`.
- If it says that a `Restricted` pattern matches nothing, or that a `Mutable`
  variable is never changed, only a false finding needed it: remove the
  pattern, or `Mutable`.

### Fixed

- **A package in a directory named `<x>.test` is checked.** It was taken for
  the test program that go generates for package `<x>`: one without tests of
  its own was left out, so no rule looked at its code.
- **Rule 3 sees what a `range` converts.** `for _, port = range services`
  gives each element the variable's type, as `port = service` does, so an
  adapter could turn another module's contract interface into its app's port.
- **Rule 3 follows a function held in a variable.** In an assembly,
  `keep := app.Keep; keep(b)` handed another module's interface to the app. A
  variable set only to adapters' and the assembly's own functions, or to
  function literals, still passes.
- **Rule 2 looks into embedded fields.** An assembly type that embeds an
  unexported struct, or a type under an unexported alias, has its exported
  fields and methods, and could give the root the app service, or a platform
  type, through them.
- **Rule 12 takes each variable of a `var (…)` group on its own.** One changed
  in a neighbour's value passed, and its `Globals` entry was called stale
  for being `Mutable`.
- **Rule 12 knows which methods change a variable.** One promoted through an
  embedded pointer (`*strings.Builder`) leaves the variable alone; one whose
  receiver is an alias of a pointer changes it.
- **Rule 12 accepts an `//go:embed` followed by a blank line** or by other
  comments, as go does.
- **Rule 3 accepts an adapter's constructor with several type arguments**
  (`payments.New[A, B](b)`), as it did one with a single one.
- **Rule 23 tells a struct field from a function of the same name.** Using
  the field `All` of a type counted as using the restricted function `All` of
  its package.
- **Rule 10 accepts the root package, `.`, in `ConfigReaders`.**

## scaffold/v0.26.1

### Fixed

What v0.26.0 broke:

- **A module that only publishes events gets a schema and an outbox only
  when another module handles its events.** v0.26.0 gave one to every such
  module. A service that runs no worker then kept each event for good, and
  a worker needed the module's settings for events nobody handles.
- **Such a module may declare a `Tx`, `Once` or `Limits` of its own.**
  `sync` declared ports of those names beside it, and the build failed.
- **A key in use that the issuer serves broken keeps verifying tokens,**
  when it has a key ID of its own, until 24 hours after it last came whole.
  The keys left out are logged when they change. A key the service cannot
  use in `AUTH_PUBLIC_KEY` stops it at start again.
- **A gateway may be named `append`, `ctx`, `deliver` or `int64`.** Only a
  module of those names can fail to build.
- **A subscriber package's helper may be named `convert` or `converted…`,**
  and take any type of the publisher's `events.go`.
- With tenancy, an objects adapter may declare `Global` as a variable.
- The commands work when `tools` or `tools/sqlc` is a file.
- A failed command leaves a link that led nowhere as it was.
- Errors reported to Sentry have the stack they had before v0.26.0, so that
  they stay in their issues.

### Migrate by hand

- With postgres, when a module that has no store, job or subscription
  publishes events that another module handles: run `cmd/migrate` before the
  new version, and give the worker processes the settings of that module and
  of the modules it calls. Without them a worker does not start. A worker
  must run for the events to be delivered. This replaces v0.26.0's note.
- From v0.26.0, when no other module handles such a module's events: it no
  longer has the ports `Tx`, `Once` and `Limits`. If its app uses one, the
  build fails: give it a store (`go tool scaffold adapter <module> store`).
- From v0.26.0, events recorded for such a module and not yet relayed stay
  in its schema's `outbox` table, and are delivered if another module
  handles its events later. Delete them if they should not be.
- A set in `AUTH_PUBLIC_KEY` may hold no key the service cannot use, as
  before v0.26.0.

## scaffold/v0.26.0

### Fixed

- **With postgres, no event of a module without a store is lost.** A module
  that published events but had no store, job or subscription of its own
  published them in-process, without the ID its subscribers' inboxes need:
  each refused the event, which was logged and never delivered, while the
  publisher saw no error. Such a module now has a schema and an outbox, as
  every other that publishes.
- **A command that fails keeps what you saved while it ran.** It put every
  file of the project back as it was when the command began, so an edit
  saved meanwhile was reverted, and a new file deleted. It now takes back
  only what the command wrote. A file that you and the command both wrote
  stays as you saved it, and the error names it.
- **A message handled with `Once` holds up no other.** `Once.Do` deletes a
  few of its consumer's expired records before the handler runs, in the
  handler's transaction. Every other message of that consumer waited to
  delete the same rows, so once a consumer had records over 7 days old, its
  messages were handled one at a time, and could time out behind a slow
  handler. Each now skips the rows another is deleting.
- **`Limits.Take` counts every use.** Each call also deletes a few keys whose
  window ended over an hour ago. A key used again at that moment could be
  deleted with its new count, so the use was not counted against its limit.
  The deletion now leaves out a key that is in use.
- **One key the service cannot use no longer costs it the issuer's others.**
  When the key set of `AUTH_JWKS_URL` had a key of an unsupported curve
  (Ed448, secp256k1) or a broken one, the whole set was refused: a service
  starting then answered every token 503, and one running did not see new
  keys and stopped trusting its old ones after a day. That key is now left
  out.
- **Logging a nil pointer as an error does not panic with Sentry enabled.**
  A record at ERROR whose error was a nil `*T` in an `error`, alone or
  wrapped, panicked in the reporter, and so in the code that logged it. It is
  now reported as `<nil>`, as `slog` logs it.
- **A registry module that was removed or renamed can be replaced.** With
  the tenant gate on, every command failed to open the missing module's
  contract, `scaffold tenants <module>` too, which makes another module the
  registry. The commands now say what to do, and the new registry gets
  `ReadOnly`, so the gate stays on.
- **A subscriber package may have helpers named `convert…`.** Any
  `convert<Name>` function beside an event's converter, such as
  `convertMoney`, was taken for the converter of an event `<Name>`, and the
  generated `Subscribe` did not compile. Only the events the other module
  declares count now. A converter whose name matches no event is refused by
  `sync`, naming the event it takes.
- **The commands work inside a Go workspace.** With a `go.work` in or above
  the project that did not list its modules, `tools/sqlc` among them, `enable
  postgres`, `sync` and every other command that runs `go` failed. They now
  run it with `GOWORK=off`, as `lint` and CI do.
- **Smaller fixes in the commands:**
  - A project whose path holds a `[` is read like any other;
    before, its modules' settings, jobs and queries were not found.
  - A link to nothing at the project's root (an editor's lock file) no
    longer fails every command that syncs.
  - Generated files with CRLF line ends, as a checkout on Windows may give
    them, are still the scaffold's; `sync` took them for files you had
    taken over, and left them out of date.
  - `append`, `ctx`, `deliver` and `int64` are refused as names of a module,
    and so is a pair of jobs whose generated code would declare one name
    twice (`Sync`, delayed, and `SyncAt`). Both failed at build.
  - `standin` writes code that compiles for a port's method with a parameter
    or a result named `s`.
- **Tenancy can be enabled after an objects adapter.** The adapter had no
  `global.go`, which the module's generated assembly calls, so the project no
  longer compiled (`undefined: objects.Global`). `sync` now creates it, as it
  does a store's.

### Changed

- **A failed request's path stays out of Sentry.** The `path` of a failed or
  panicked request, which may hold an email or a token, is sent as
  `/[redacted]`, and so is an attribute `path` of any other record at ERROR.
  The record now has the request's `route` too (`/orders/{id}`), in Sentry
  and in the service's own logs, which keep the path.
- **The commands ignore `go.work`.** A project that finds an unpublished
  module only through its workspace names it in `go.mod`, as CI already
  needs.
- **`AUTH_PUBLIC_KEY` may be a set with a key the service cannot use.** That
  key is left out, as one of `AUTH_JWKS_URL` is; a set with no other key
  still stops the service at start.

### Migrate by hand

- With postgres, when a module publishes events and has no store, job or
  subscription: run `cmd/migrate` before the new version of the service, as
  it creates the module's role, schema and outbox. An event lost before is
  not sent again.

## scaffold/v0.25.4

### Changed

- **Error reports sent to Sentry are scrubbed of personal data.** Before an
  event is sent, its message, every error in the exception's chain and every
  text in its `log` context lose what could identify a customer: a URL keeps
  only its scheme, host and port (`https://zoom.us/[redacted]`), with its
  user info, path, query and fragment dropped; an email address becomes
  `[email]`; a bearer token or a JWT becomes `[token]`. A value of another
  kind than a string, a number, a boolean, a duration or a time (a struct,
  a `fmt.Stringer`, a `[]byte`) is sent as scrubbed text. What the service
  logs itself is unchanged. See [Errors in
  Sentry](scaffold/README.md#errors-in-sentry).

## scaffold/v0.25.3

### Fixed

- **A `worker` process is ready again with `AUTH_JWKS_URL`.** Since
  v0.25.0 its `/readyz` waited for signing keys that only a process serving
  the routes fetches, and answered 503 `not ready: auth` for as long as it
  ran, stalling rolling updates. The `auth` check is now only in the
  readiness of `api` and `all` processes, which verify tokens.

## scaffold/v0.25.0

### Added

- **`version` and `help`**: `go tool scaffold version` prints the
  scaffold's release and the archtest it pins; `help`, `-h` and `--help`
  print the commands.
- **Taking one generated file over**: remove its header, and `sync` keeps
  it (`kept`), never removes it, and no longer updates it.
- **`outbox.parked`**: the events that failed every delivery, by module.
- **`sync` says which release you upgraded from**: it records the release
  that ran it (`internal/root/scaffold_gen.go`), and after an upgrade
  points to the changelog's Migrate by hand entries since.
- **A fast test tier**: `go test -short` (`make test-short`) runs the
  scaffold's tests that build no project, with no Docker and no archtest
  proxy.

### Fixed

- **An event that cannot be delivered no longer stops its module's
  outbox for good.** It is tried again after a wait that doubles each time
  (1 s up to 10 minutes), with its error in `last_error`, the events after
  it waiting so the order holds; after 20 failures it is parked, logged at
  ERROR, and the events after it go on. `cmd/migrate` adds the outbox's
  new columns.
- **`/readyz` checks the signing keys are loaded** (`auth`), so an
  instance takes no traffic it would answer 503.
- **Fetched signing keys are trusted for a day at most** while the
  issuer's key set cannot be fetched: a key revoked meanwhile is not
  accepted for ever.
- **The token cookie (`AUTH_COOKIE`) is not read on a cross-site request
  that may write** (`Sec-Fetch-Site: cross-site`, not `GET`, `HEAD` or
  `OPTIONS`).
- **A PUT link with no content type stores `application/octet-stream`**:
  the uploader no longer chooses the type the object is served with.
- **A command interrupted (Ctrl-C, SIGTERM) or that panics leaves the
  project as it was**, and can be run again; before, an interrupted
  `enable postgres` left a project that said postgres was enabled and did
  not build.
- **`init` and `sync` are all or nothing**: a failed `init` takes back
  everything, the go.mod it began with included, and can be run again; a
  `sync` that fails partway changes nothing.
- **`init` renames the module in any go.mod go accepts** (a quoted path, a
  comment, CRLF line ends), and checks the module path as go does; and
  every command reads a module path with a comment after it.
- **Adding a store adapter again keeps the `Store` port left in
  `ports.go`**, and a command that would declare a name a second time is
  refused, rather than leaving a project that does not build.
- **Argument errors name the optional arguments** (`job takes 2 or 3
  arguments`).

### Changed

- **`/readyz` answers from the last round of checks for a second**, so
  probes cost the database and the object store one round a second at
  most.
- **Recording events sends one `pg_notify` per transaction**, however many
  events it records.

Requires `archtest/v0.7.0`.

## scaffold/v0.24.0

The initial public release of the scaffold: the generator that writes a Go
service as a modular monolith of ports and adapters, and all of its wiring.
`go tool scaffold docs` prints the guide for the version a project pins.

### Added

- **Project and structure**: `init` names the Go module and the binary and
  writes the code every service shares; `module`, `adapter` (`httpapi`,
  `store`, `objects`, `worker`, `cli`), `dep`, `event` and `subscribe`
  create modules, their adapters, calls between modules and events. One
  binary runs as `PROCESS=api|worker|all`.
- **Data**: `enable postgres` keeps each module's data in its own
  PostgreSQL schema, with pgx, goose migrations, sqlc and UUIDv7 IDs.
  Background jobs and event inboxes run on River, fed by a transactional
  outbox. `job` adds a background job (optionally periodic, with limits,
  timeouts, uniqueness and delayed runs); `job-stats` gives a module a view
  of every job queue; `postgres-image` and `postgres-extension` set the
  test server's image and the extensions the service needs.
- **Auth and tenancy**: `enable auth` verifies JWTs (tokens are issued
  elsewhere), and every route says who may call it; `scope` and `scopes`
  declare and list scopes. `enable tenancy <name>` keeps tenants apart in
  the database, with `tenants` (the registry), per-tenant jobs, `tickets`
  and `tenant-gate` for read-only tenants.
- **Outside the service**: `enable storage` for an S3-compatible object
  store; `gateway` for a port and adapter to an outside service, and
  `standin` for a local stand-in of it; `enable sentry` to report logged
  errors.
- **HTTP and errors**: problem responses with stable codes and a generated
  `api/errors.yaml`; paginated lists; `enable openapi` keeps OpenAPI 3.1
  specs, checks request bodies against them and keeps them in step with the
  routes.
- **Observability and operation**: OpenTelemetry traces, metrics and logs
  over OTLP, `log/slog` with request IDs, `GET /readyz`, graceful shutdown
  and settings logged at start. Configuration is environment variables
  only, all checked at startup; `setting` adds a module's own, and `env`
  lists them all.
- **Development**: `lint` runs golangci-lint with archtest's configuration;
  `devcontainer` writes a dev container; `docs` prints the guide; `sync`
  rewrites every file the scaffold owns; tests start their own PostgreSQL
  and object store in Docker.
- **Leaving**: `eject` makes a service stop depending on the scaffold and
  on archtest, for good.
- Prebuilt `scaffold` binaries for macOS, Linux and Windows (amd64 and
  arm64), with checksums, are attached to the release.

Requires `archtest/v0.6.0`.

## archtest/v0.7.0

The fixes below to cgo files, packages `./...` skips and generics in rule 3
make checks find what they used to miss. [Changing a
rule](archtest/rules.md#changing-a-rule) asks a new major version for that;
this release is a minor one instead, as only code that broke a rule
unnoticed turns red.

### Migrate by hand

- If `go test ./internal/archtest` now fails on a cgo file, on an import of
  a package under `testdata/`, `_x/` or `.x/`, or on another module's
  contract interface given to a generic of your own, fix the code as the
  failure says.

### Fixed

- **cgo files are checked.** In a `Builds` entry with `CGO: true`, a
  hand-written file that imports `"C"` was compiled from cgo's rewrite of
  it and left out, so no rule looked at it. It is now checked as written:
  its findings point at its own lines, and its `import "C"` is seen by
  rules 8 and 9.
- **A package of the project that `./...` skips is not an outside
  library.** Importing a package of the project's own Go module under
  `testdata/`, or under a directory whose name starts with `_` or `.`,
  passed with a `Libraries` entry, though no check saw its code. The
  import now fails (rule 8), and a `Libraries` entry naming such a package
  fails too: move the package where `./...` loads it.
- **Generics no longer carry another module's interface past rule 3.**
  Outside module M, an interface of M's contract used as a type argument
  of a generic the project declares outside M (`app.Direct(ctx,
  billingService)` with `func Direct[T charger](…)`) now fails: the
  generic could call M's methods through its own constraint. Generics of
  the standard library or other Go modules (`slices.Contains`,
  `atomic.Pointer`) may still take it.

### Changed

- The builds of the `Builds` table load concurrently, and `go mod tidy
  -diff` runs alongside them; findings and their order are unchanged.

## archtest/v0.6.0

The initial public release of archtest: the architecture checks of
[`rules.md`](archtest/rules.md), the shared golangci-lint configuration and
the linter's pinned version, as one Go module. A project runs every shared
check with one `go test`; the scaffold sets this up in every project.

### Added

- **Architecture checks**: 23 rules, each checked by one tool.
  - Layers and modules (rules 1 to 7): every package is in one layer and
    imports point inward; every module has the same shape; modules reach
    each other only through contracts and their own adapters, never in a
    cycle; a contract can be served remotely (one `io.Reader` parameter and
    one `io.ReadCloser` result are allowed as a stream); only a module's
    assembly builds its services; a `cmd` package only starts the program.
  - Libraries (rules 8 and 9): outside packages and I/O are used only where
    a table allows.
  - Process (rules 10 to 13): configuration is read only where allowed,
    only `main` ends the process, no hidden global state, goroutines start
    only where allowed.
  - Tests and names (rules 15 to 17), Go module (rule 18) and restricted
    code (rule 23).
- **Lint** (rules 14 and 19 to 22): one shared golangci-lint configuration
  at the pinned version (`golangci/VERSION`), checked to be the one in use,
  with narrow, explained suppressions.
- **Tables**: a project configures the checks only through `archtest.Tables`;
  nothing is allowed by default, every entry says why, and stale entries
  fail. A project may add stricter checks of its own on the same engine.
- **Tools**: `tools/describe` prints every rule, list and table;
  `tools/archcheck` runs the checks from outside, with tables as JSON.
