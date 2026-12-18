# archtest

The checks of [rules.md](rules.md), the shared Go architecture rules, as
one Go module, `github.com/rdmnl/trellis/archtest`. A repository requires
it and runs every shared check in one test; the scaffold sets this up in
every project.

```go
// internal/archtest/archtest_test.go
func TestArchitecture(t *testing.T) { archtest.Run(t, Tables) }
```

CI runs, with `GOWORK=off` and `GOTOOLCHAIN` set to the pinned release:

```sh
go test -count=1 ./internal/archtest
go mod download github.com/rdmnl/trellis/archtest
golangci-lint run --build-tags <tags> \
  --config "$(go list -mod=readonly -m -f '{{.Dir}}' github.com/rdmnl/trellis/archtest)/golangci/config.yml"
```

the linter once per `Builds` entry, with its `GOOS`, `GOARCH` and
`CGO_ENABLED`, at the version in `golangci/VERSION`.

## Tables

A repository configures the checks only through `archtest.Tables`, in
`_test.go` files of its `internal/archtest`. Allowed nothing by default; an
entry that allows nothing fails; every entry says why. `go run
./tools/describe` prints every rule, the lists the checks use and every
table.

## A repository's own checks

A repository may add stricter checks on the same engine: an
`engine.Check` is a `func(*engine.Repo) []engine.Violation`, run once per
build after the shared checks, with every package's `Layer` and `Module` and
the repository's `Tables` filled in.

```go
archtest.Run(t, Tables, noSQLInHandlers)
```

Its findings name the repository's own rule (`shop-1`), not one of rules.md's.
A shared check cannot be switched off.

## Layout

```
archtest.go        Run, Check, the table types
describe.go        Describe: every rule, list and table, as Markdown
engine/            Load (once per build), Repo, Package, File, Check, Violation, Tables
checks/            the shared checks, a file per check (process.go holds config,
                   exit, globals and goroutines, which share one walk)
stdlib/            the standard library classification (go run ./tools/genstdlib)
golangci/          config.yml and VERSION: the shared lint configuration
testdata/
  <check>/<case>/  a small Go module that breaks <check>, with want.txt
  clean/           breaks nothing, for every check and every linter
  lint/<rule>/     a small Go module that breaks lint rule <rule>, with want.txt
  proxy/           the outside modules fixtures use, as a file:// GOPROXY
  proxy-src/       their sources (go run ./tools/genproxy -src testdata/proxy-src -out testdata/proxy)
tools/             archcheck (run the checks from outside, tables as JSON),
                   describe, genproxy, genstdlib
```

The tables each fixture runs with are in `fixtures_test.go`, keyed by its
directory. Every fixture runs against every check, so a fixture that breaks
another check than its own fails too. The lint fixtures need the pinned
golangci-lint on `PATH`; without it they are skipped.
