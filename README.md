# trellis

One shape for every Go service: a generator that builds the structure, and
architecture tests that keep it.

- **scaffold** writes a modular monolith of ports and adapters (modules,
  adapters, events, jobs, settings) and all of its wiring. PostgreSQL, auth,
  tenancy, object storage and Sentry are each one command away, and
  OpenTelemetry is built in.
- **archtest** checks every rule in [`rules.md`](archtest/rules.md) with a
  single `go test`, so neither people nor agents can drift from the shape.

## Opinions

trellis makes these choices for you, so that every service looks the same:

| Concern | Choice |
| --- | --- |
| Architecture | Modular monolith: ports and adapters, one binary (`PROCESS=api\|worker\|all`) |
| Data | PostgreSQL with pgx, goose migrations and sqlc; a schema per module, UUIDv7 IDs |
| Jobs and events | River, for both background jobs and event inboxes, fed by a transactional outbox |
| Transport | HTTP |
| Auth | JWT verification only; tokens are issued elsewhere |
| Files | S3-compatible object storage |
| Observability | OpenTelemetry over OTLP (no Prometheus endpoint), `log/slog`, optional Sentry |
| Configuration | Environment variables only, all checked at startup; no `.env` files |
| Lint | One shared golangci-lint configuration, at a pinned version |

If a choice doesn't fit, `go tool scaffold eject` hands the code over to you
for good.

## Quick start

```sh
mkdir shop && cd shop
go mod init github.com/acme/shop
go get -tool github.com/rdmnl/trellis/scaffold@latest

go tool scaffold init github.com/acme/shop shop
go tool scaffold module orders
go tool scaffold adapter orders httpapi
go test ./...
```

`go tool scaffold docs` prints the guide for the version you pinned.

## Install

Besides `go get -tool` (see the quick start), each
[release](https://github.com/rdmnl/trellis/releases) includes prebuilt
`scaffold` binaries. Run `scaffold init` from one in an empty
directory, and it pins itself as the project's tool:

```sh
gh release download -R rdmnl/trellis --pattern '*darwin_arm64*'
```

## Layout

| Path | What it holds |
| --- | --- |
| [`scaffold/`](scaffold) | The generator, and the guide it prints ([`README.md`](scaffold/README.md)) |
| [`archtest/`](archtest) | The checks, the shared lint configuration, and the rules ([`rules.md`](archtest/rules.md)) |

## Development

See [`CONTRIBUTING.md`](CONTRIBUTING.md).

```sh
lefthook install   # once: format, tidy and lint before each commit, every test before each push
make lint          # both modules, with the shared lint configuration
make test          # both modules; the tests start PostgreSQL and Garage (S3-compatible) in Docker
make check         # all of the above
```

CI runs the format, tidy and lint checks and the archtest tests. The
scaffold's full test suite needs Docker, so it runs on your machine instead,
before every push (lefthook).

Linting needs the golangci-lint version in
[`archtest/golangci/VERSION`](archtest/golangci/VERSION); `make` says how to
install it. `make stop-store` removes the test store's container.

## Versioning

Both modules follow [semantic versioning](https://semver.org). Every release
is listed in the [changelog](CHANGELOG.md).

- **archtest**: anything that could make a passing project fail (a new or
  stricter check, a new linter or Go version) is a new major version with a
  new import path, as [`rules.md`](archtest/rules.md#changing-a-rule)
  requires. Minor and patch releases never break a build, so `sync` raises
  them on its own.
- **scaffold**: its public surface is its commands and arguments, the
  generated code your own code calls (`LoadSettings`, `Ports`, `Settings`),
  the environment variables a service reads, and the shape of the files you
  own. Before v1, an incompatible change to any of these bumps the minor
  version; from v1, the major version. Patch releases never break anything.
  Every breaking change comes with a **Migrate by hand** entry.

## Releasing

`archtest` and `scaffold` are separate Go modules, so each gets its own tags:

1. Add a section for each tag to [`CHANGELOG.md`](CHANGELOG.md).
2. Tag `archtest/vX.Y.Z`.
3. Set `archtestVersion` in `scaffold/archtest.go` to `vX.Y.Z`.
4. Tag `scaffold/vA.B.C`.

Pushing a tag runs every test first (lefthook), then CI publishes it as a
GitHub release, with its changelog section as the notes. For a scaffold tag, CI first checks that the archtest tag exists, and
attaches the binaries.

## Security

To report a vulnerability, see [`SECURITY.md`](SECURITY.md).

## License

trellis is licensed under the [Apache License 2.0](LICENSE).

The code that `scaffold` writes into your project is yours: you may use,
change and license it however you like, with no attribution required. The
Apache License still covers trellis itself, including the `archtest` module
your project imports.