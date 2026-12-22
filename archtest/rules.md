# Shared Go architecture rules

The rules every Go repository built with trellis follows. They are the
standard: a repository that breaks one changes its code, never the rule.

Version 1, frozen on 2026-12-11. A change is made only as [Changing a
rule](#changing-a-rule) says.

The architecture is **ports and adapters inside a modular monolith**. Code is
cut into modules, each a vertical slice that could become a service of its own,
and inside each module into layers whose imports point inward. A module offers
what it does through an interface in its contract; another module reaches it
only through one of its own adapters. Of its own Go module, a contract imports
only `kernel`. When a module is taken out, its contract becomes a library Go
module with a client package that implements the contract's interface remotely,
and the repository's `kernel` becomes a library Go module too. The shared
`platform` and `wire` packages its adapters use, which import nothing of any
module, become library Go modules as well, or are copied. The composition root
builds the client in place of the module's assembly, and every other caller
changes only import paths. These rules keep every module ready for that. How
they treat a contract or kernel once it is outside the Go module is not part of
this version: it comes as a new major version, written at the first extraction.

Each rule says what passes and what fails, and names **one** tool that checks
it: the archtest module or the shared golangci-lint configuration. Good
practice that no tool can check is under [Review, not
checks](#review-not-checks): it is not a rule.

## How the rules are applied

- **The rules live in one shared Go module, the archtest module.** It holds
  every check, the shared golangci-lint configuration and the linter's version.
  A repository requires it in `go.mod` and runs every shared check in one test.
- **CI runs**, with `GOWORK=off` and `GOTOOLCHAIN` set to the pinned release
  (rule 18) for every step, the architecture test, uncached; and, once per
  `Builds` entry, with `GOOS`, `GOARCH` and `CGO_ENABLED` set and
  `--build-tags` given, the linter of the version in `golangci/VERSION`, where
  `<archtest module>` is the module's path with its `/vN` suffix:

  ```sh
  go test -count=1 ./internal/archtest
  go mod download <archtest module>
  golangci-lint run --build-tags <tags> \
    --config "$(go list -mod=readonly -m -f '{{.Dir}}' <archtest module>)/golangci/config.yml"
  ```

- **A repository configures the shared checks only through tables.** A table
  says what the repository is allowed, each entry with why. The tables are one
  `archtest.Tables` value in `_test.go` files of the repository's
  `internal/archtest`, so the compiler checks them and they are test code. A
  repository's own checks are in `_test.go` files there too.
- **Allowed nothing by default.** What no entry allows fails.
- **Stale entries fail.** An entry, or a pattern inside one, that allows
  nothing in any build fails, so exceptions do not outlive their reason. What
  "allows nothing" means is given per table under [Tables](#tables).
- **Shared checks cannot be switched off.** The archtest module offers no
  option to skip one. A table can only allow named things; it cannot turn a
  rule off.
- **A repository may add stricter checks of its own,** built on the same
  engine.

## Scope

- A Go module with a `cmd/` directory at its root is a **service**: every rule
  applies. A library's helper binary is development code under `tools/`, or a
  repository of its own.
- Any other Go module is a **library**: rules 1 to 7 and rule 9 do not apply;
  every other rule does. A library has no `root` and no `cmd`, so rule 11's
  process-ending calls are never allowed in it, and rule 12's process-wide
  changes only by a `Setters` entry. In a library, `package main` outside test
  code fails (archtest `cmd`), an entry in `Layers`, `Modules` or
  `Constructors` fails, and build coverage (Definitions, Build) applies as in a
  service (archtest `builds`).
- The archtest module is a library whose non-test code may import `testing`
  (its `Run` takes a `*testing.T`), through a `Libraries` entry: rule 15
  accepts such an entry only in the Go module whose path, without its `/vN`
  suffix, is the archtest module's; the rest of rule 15 applies to it.

## Definitions

Every rule uses these words in exactly this sense.

- **Go module.** One `go.mod`. The checks run once per Go module with
  `GOWORK=off`. A nested Go module is not part of it and runs its own checks.
  Code of any other Go module, the standard library, a `replace`d module and a
  `go.work` sibling included, is **outside**. A package of the Go module that
  `./...` does not load, one in any `testdata/` or in a directory whose name
  starts with `_` or `.`, is neither in it nor outside: no check sees its
  code, so importing one fails (archtest `libraries`), and no `Libraries`
  entry allows it.
- **Module.** A vertical slice of a service, listed in the `Modules` table by
  its directory (rule 2).
- **Contract.** A module's contract package (rule 2), the only package of a
  module other modules may import.
- **Pattern.** A package path relative to the Go module's root, without `./`:
  `internal/modules/billing` that package, `internal/modules/billing/...` it
  and every package under it, `.` the root package. `...` appears only as a
  trailing `/...`. `*` stands for exactly one whole path element, never part of
  one (`internal/modules/*/internal/adapter/...`). A pattern that is only `*`
  means every package and is allowed only in `Libraries`. `ConfigReaders` takes
  exact paths.
- **Test code.** `_test.go` files, of `package p` and of `package p_test`, both
  counted as package `p`; **test-support packages**, a directory named after
  the last element of package `P`'s import path with `test` added, directly
  inside `P`'s directory (`internal/platform/obs/obstest` inside
  `internal/platform/obs`), counted as their own path; every package in `test/`
  or `tools/` at the root and under them (`tools/` holds development code:
  generators and helper binaries); and every package whose directory holds only
  `_test.go` files (such as `internal/archtest`). Test code is in no layer and
  no module, and wins over every other placement. Rules 2 to 7 and 9 to 13 do
  not apply to it.
- **Generated file.** A file of the Go module for which `go/ast.IsGenerated`
  is true (a line matching `^// Code generated .* DO NOT EDIT\.$` before its
  package clause) **and** whose generator is trusted where the file is: the
  generator its header names, the first word after `Code generated by` without
  quotes and trailing punctuation (`scaffold`, `sqlc`, `oapi-codegen`), is the
  `Name` of a `Generators` entry with an `In` pattern that matches the file's
  package. A file with the header and no such entry is an ordinary file for
  every rule, and archtest `generators` reports it: anyone can write the
  header, so only the tools a repository runs, where they write, earn the
  exemption. golangci-lint cannot read the table and skips every file with the
  header, but a file it skips wrongly still fails archtest `generators`, so the
  repository does not pass. A file outside the Go module is generated when
  `go/ast.IsGenerated` is true for it. Rules 6, 10, 11, 12, 13, 14, 16, 19, 20
  and 22 do not apply to a generated file; every other rule does. Whether a
  finding is in a generated file is decided on the file of `GoFiles` its
  position maps to, never on cgo's output. A **generated package** is one whose
  non-test `.go` files are all generated.
- **Reference.** A use the type checker resolves to a function, a method or a
  package-level variable: a call, a function or method value, a method
  expression, a method promoted through embedding. A call of a built-in
  function of the universe scope (`panic`, `print`, `println`, a
  `*types.Builtin`) is a reference to it. The function or method a use resolves
  to is the `*types.Func` that `types.Info.Uses` or `types.Info.Selections`
  gives for it: a call through an interface value is a reference to the
  interface method declared in the source, so a method an interface gets by
  embedding another resolves to the embedded interface's method, never to the
  methods that implement it. Struct fields, parameters and local variables are
  never referenced in this sense. An instance of a generic function or of a
  method of a generic type counts as its origin.
- **Declaration key.** How a table names code: the pattern of its package, a
  dot, and the name, with type parameters left out: `internal/x.Func`,
  `internal/x.(*T).Method`, `internal/x.T.Method`, `internal/x.Var`; in the
  root package `.Func`. Outside code is named by its full import path:
  `golang.org/x/sync/errgroup.(*Group).Go`. A function literal counts as part
  of the declaration it is written in.
- **Changing a variable.** The variable, written as `v` or `pkg.V`, is the root
  operand (through selectors, index, slice, dereference, type-assertion and
  parenthesised expressions) of: the left side of an assignment, `op=` and a
  `range` clause with `=` included; an `++`/`--` statement; `delete` or
  `clear`; the operand of `&`; an array being sliced; or an addressable
  receiver of type `T` on which a method with receiver `*T` is called or taken
  as a method value.
- **Mention.** A declaration mentions every type that appears in its signature,
  type definition or field types: through signatures, field types, embedded
  types, type arguments and constraints, stopping at each named type. Function
  bodies are not looked at. Predeclared types (`error`, `string`, `any`…)
  belong to no package and may always be mentioned.
- **Alias.** An alias stands for the type it denotes (`types.Unalias`); an
  alias declaration declares no type.
- **Declared in the Go module.** A type is declared in the Go module when it is
  a named type declared there, a pointer to one, or an instance of a generic
  one.
- **Build.** One `GOOS`, `GOARCH`, `CGO_ENABLED` and set of build tags the
  `Builds` table lists; `linux/amd64` without cgo and tags when it is empty
  (the linter then runs once with `GOOS=linux GOARCH=amd64 CGO_ENABLED=0`).
  `go1.N` constraints are met by the toolchain running the checks; a file whose
  constraint needs a newer toolchain is not counted as outside every build.
  Every `.go` file is in at least one listed build, or it fails, except files
  in `vendor/`, in any `testdata/`, in directories whose name starts with `_`
  or `.`, in a nested Go module, or marked `//go:build ignore`. A build that
  cannot be loaded on the host (a cgo build for another platform without its C
  compiler) fails the run with that reason. A violation found in several builds
  is reported once.
- **Imports** are read from each file's import declarations as written, not
  from the compiled package, so cgo's `import "C"` is seen and cgo's own
  imports are not. Packages are loaded with their tests (`go/packages` with
  `Tests: true`, test variants counted once). Imports are read from `GoFiles`;
  rules that need types use the typed syntax of `CompiledGoFiles`, and keep a
  finding only when its position, before or after `//line` directives, is in a
  file of `GoFiles`: so findings in hand-written cgo files and in checked-in
  generated files (goyacc) are kept, and cgo's own output is not checked. A
  finding is reported at its position after `//line` directives. Build coverage
  is checked by archtest `builds`. Tool dependencies use the `go.mod` `tool`
  directive; a `//go:build tools` file is in no build.

## The rules

### Layers and modules

**1. Every package is in one layer, and imports point inward.** (archtest `layers`)

The `Layers` table puts every package that is not test code in exactly one
layer. A package that no pattern matches, or that two patterns match, fails.
Three layers are given without an entry: every package under `cmd/` is in
`cmd`, and each module's contract and assembly packages (rule 2) are in
`contract` and `assembly`; a `Layers` pattern that matches one of them, or that
names one of these three layers, fails.

| Layer | What it holds | May import |
|---|---|---|
| `domain` | A module's business types and rules, with no I/O | `domain`, `contract`, `kernel` |
| `app` | A module's services: what it does, through interfaces (ports) it declares | `domain`, `app`, `contract`, `kernel` |
| `adapter` | A module's code that talks to the outside: HTTP, gRPC, databases, queues, vendor APIs, other modules | `domain`, `app`, `platform`, `wire`, `contract`, `kernel` |
| `contract` | What a module offers: types, constants, sentinel errors, events, and the interfaces it implements for other modules (rules 3, 4) | `kernel` |
| `assembly` | A module's constructor: builds the module from what the composition root gives it | `domain`, `app`, `adapter`, `contract`, `platform`, `wire`, `kernel` |
| `kernel` | Value types every module may use, with no I/O: IDs, money, pagination | `kernel` |
| `platform` | Technical code adapters share: a transaction helper, HTTP middleware, building telemetry providers | `platform`, `wire`, `kernel` |
| `wire` | Wire formats adapters share, generated or written: protobuf, OpenAPI types | `wire`, `kernel` |
| `root` | The composition root: builds the modules, installs process-wide state, wires them | `contract`, `assembly`, `platform`, `wire`, `kernel`, `root` |
| `cmd` | `package main` in `cmd/<name>/` | `root` |

A package may also import a generated package that the same `Layers` entry
matches and whose directory is under its own: an adapter and the code generated
for it. Any other import between packages of the Go module fails. So an adapter
never imports another adapter: two adapters that must work together do it
through a service, and what they share technically is in `platform` or `wire`.
A type two modules' contracts both need is in `kernel`. A `kernel` package
declares no interface type with methods, and every non-interface type it
declares passes rule 4's data test. Test code may import any package of the Go
module except a `cmd` package, where Go's `internal/` rule lets it.

**2. Every module has the same shape.** (archtest `modules`)

A service's `Modules` table lists each module by its directory, at least one;
module directories do not nest. Every `domain`, `app`, `adapter`, `contract`
and `assembly` package is inside exactly one module's directory; `kernel` and
`root` packages are inside none; a `platform` or `wire` package is inside none,
or under one module's `internal/` for that module alone.

Every Go package inside a module's directory is one of:

- its **contract package**, the package of the directory itself (required);
- its **assembly package**, `<module>/assembly`, which declares at least one
  exported function for the composition root to call (required);
- a package under `<module>/internal/`, so the Go compiler refuses it to code
  outside the module;
- test code.

The exported constants, variables, functions, types, fields and methods of an
assembly package mention only predeclared types and types declared in the
assembly package itself (whose exported fields and methods follow this same
rule; its unexported fields may mention anything rule 1 lets an assembly
import, and still count for rule 5, but an embedded field counts as exported
whatever its type's name, since the type's exported fields and methods are the
struct's own), in contracts, in `kernel` packages, in
`platform` and `wire` packages that are not under a module's `internal/`, and
in outside packages: the module's service reaches the composition root as a
contract interface. An exported method of an assembly type mentions a contract
type only among its results, and only a contract's interface type.

What an assembly receives, the parameters of its exported functions and methods
and the exported fields of every struct type the assembly package declares,
does not **hold behaviour**. A type holds behaviour when it is a func type, a
chan type, a type parameter, or an interface type, except:

- `error` and `context.Context` (`types.Identical`);
- an interface type declared in a contract;
- an interface type declared in a `platform` package not under a module's
  `internal/`.

A type is looked at through pointer, slice, array, map key and value types;
through the fields of unnamed struct types; and, for a named struct type
declared in the Go module, through its exported fields; a type already on the
current path passes. Any other named type is replaced by its underlying type
and looked at the same way, except that the fields of a named struct type
declared outside the Go module are never looked at. So `*http.Client`,
`*slog.Logger` and `*pgxpool.Pool` pass, while `http.Handler`,
`http.HandlerFunc`, `io.Writer`, `any`, `trace.TracerProvider`, a functional
option `func(*Config)` and a `platform` struct with an exported func field
fail; outside interfaces such as telemetry providers reach a module wrapped in
a `platform` type.

What an assembly gives, the results of its exported functions and methods and,
recursively, the exported and embedded fields of the struct types declared in
the assembly package that these mention, mentions no type declared in a
`platform` package.
A function or method value whose function is declared in an assembly package is
never converted to a type declared in a `platform` package. Every package-level
type that is not test code, not an interface type and not generic, and
implements (`types.Implements`, as `T` or `*T`) a `platform` interface type
that some assembly receives, is declared in a `platform` package
or outside the Go module. A module's lifecycle is a method of its own assembly
type (`Run(ctx context.Context) error`), which the root hands to a `platform`
helper as a `func(context.Context) error`. So behaviour reaches a module from
the composition root only as a contract interface or as a `platform` interface
no module implements, and the root is free in how it is written; an outside
struct one module's assembly returns (`*http.ServeMux`) reaching another is a
review item.

**3. A module uses another only through its contract and its own adapters.** (archtest `module_imports`)

A package of module A imports nothing of module B but B's contract. No
reference in a package of A other than its adapter packages resolves to a
method of an interface type declared in another module's contract, and none in
a `root` or `cmd` package resolves to a method of an interface type declared in
any contract: modules are wired there, never used.

Outside module M's directory, an expression whose type is an interface type
declared in M's contract is assigned, passed, returned, sent and stored only as
a value of that same type (`types.Identical`, against a parameter's type after
instantiation) or of another interface type declared in M's contract, and is
never converted, explicitly or implicitly, type-asserted or type-switched to
any other type; comparing it with, or setting it to, `nil` is allowed. An
interface type declared in M's contract is never a type argument, written or
inferred, of a generic function or type declared in the Go module outside M
(generics of the standard library or other Go modules may take it). So no
adapter hands B's interface to its `app` as one of A's ports: it forwards.

In A's assembly, an expression whose type is an interface type declared in
another module's contract is further used only as an argument, or as a field
value of a composite literal that is itself such an argument, in a call of a
function or method declared in one of A's adapter packages; as a field value of
a composite literal of a type declared in one of A's adapter packages; as an
argument of a function declared in A's assembly package whose parameter is used
only these ways; or compared with `nil`; or assigned to a local variable used
only these ways. A call through a local variable is a call of the functions
the variable is set to: each is one of these, or a function literal in the
assembly. A function that cannot be seen this way is none of these: a
parameter, a field, a package-level variable, an element of a map, slice
or array, a call's result.

Only module M makes values of M's contract interfaces: outside M's directory,
no expression whose type is not an interface type declared in M's contract is
converted, explicitly or implicitly (assigned, passed, returned, sent or stored
where the interface type is expected), or type-asserted, to an interface type
declared in M's contract; the untyped `nil` is not converted in this sense. So
a contract declares no interface for other modules to implement; an event
reaches other modules through a `platform` event bus that their adapters
subscribe to.

So to have B do something, A's `app` declares a port, and one of A's adapters
implements it by calling B's interface; the composition root gives A's assembly
B's implementation, typed as B's interface, and the assembly hands it only to
that adapter.

**4. A contract can be served remotely.** (archtest `contracts`)

A contract package declares no function, except `func _()` in a generated file.
A method declared with a receiver in a contract package is one of `Error`,
`String`, `Format`, `GoString`, `LogValue`, `IsZero`, `Equal`, `Is`, `As`,
`Unwrap`, `MarshalJSON`, `UnmarshalJSON`, `MarshalText`, `UnmarshalText`,
`AppendText`, `MarshalBinary`, `UnmarshalBinary`, `AppendBinary`.

A type has a **marshal pair** when `MarshalJSON` and `UnmarshalJSON`, or
`MarshalText` and `UnmarshalText`, or `MarshalBinary` and `UnmarshalBinary` are
both declared with that type (`T` or `*T`) as receiver, not promoted through an
embedded field. A type passes the **data test** when the walk from it, starting
at the type itself, finds nothing that fails. The walk goes through the Go
module and outside alike; a type already on the current path passes (this only
breaks cycles); and the first of these that applies to a type decides:

- a type with a marshal pair passes and is not walked further (`time.Time`,
  `big.Int`, `netip.Addr`);
- a field of type `error` in a struct type `T` where `T` or `*T` implements
  `error` passes, decided at that field;
- a `chan`, a `func`, an `unsafe.Pointer` or an interface type fails;
- a struct type whose method set, of `T` or `*T`, holds a `MarshalJSON`,
  `UnmarshalJSON`, `MarshalText`, `UnmarshalText`, `MarshalBinary` or
  `UnmarshalBinary` promoted through an embedded field fails (the encoder would
  use it and drop the other fields);
- any other struct type fails if it has an unexported field, a blank `_` field
  included, and otherwise is walked through its fields, embedded ones included
  (so `sync.Mutex` and `slog.Logger` fail);
- a map fails unless its key type is a string or integer kind or has a marshal
  pair of `MarshalText` and `UnmarshalText`;
- pointers, slices, arrays and maps are walked through their element, key and
  target types; any other named type through its underlying type; complex kinds
  fail; other basic types pass.

A type parameter passes; each instantiation the walk reaches is walked with its
type arguments.

Every non-interface type a contract declares passes the data test. Every method
in the method set of an interface type a contract declares, those from embedded
interfaces included, has a first parameter of type `context.Context` and a last
result of the predeclared type `error` (`types.Identical`), and its other
parameters and results pass the data test, but for a **stream**: at most one
parameter may be `io.Reader`, and at most one result `io.ReadCloser`, each the
type itself, not inside another. What is large then crosses the contract
without being held: a remote client sends the one as a request's body, and
gives the other as a response's.

**5. Modules do not depend on each other in a cycle.** (archtest `module_cycles`)

Module A depends on another module B (B ≠ A) when a reference in a package of A
resolves to a method of an interface type declared in B's contract, or when a
declaration of A's assembly, exported or not, mentions such an interface type.
Importing B's contract only for its data types, constants, errors or events is
not a dependency: contracts import only `kernel`, so it cannot form an import
cycle. The graph of these dependencies has no cycle. A cycle is broken by
replacing one call with an event that the calling module publishes, declared in
its own contract, and the other module's adapter subscribes to on a `platform`
event bus; or by moving the port to the module that owns the data.

**6. Only a module's assembly builds its services and adapters.** (archtest `composition`)

A **constructor** is an exported package-level function, not in a generated
file, of an `app` or `adapter` package, named `New` or `New` followed by an
upper-case letter, a digit or `_`, whose first result is an interface type
other than `error`, or a struct type declared in that package (its origin, if
generic) that has at least one method in the method set of its pointer type and
at least one field whose type fails rule 4's data test (it holds what it
depends on: a port, a pool, a client), or a pointer to one. A plain value type
with methods is not a constructor's result. A reference to a constructor, or a
composite literal or `new` of the struct type its first result is or points to,
fails unless it is in the constructor's own package or in its module's assembly
package, or the constructor is a `Constructors` entry (declaration key), with
why, which allows both.

**7. A `cmd` package only starts the program.** (archtest `cmd`)

Every package under `cmd/` that is not test code is exactly `cmd/<name>` and is
`package main`; no `.go` file is directly in `cmd/`. The Go files of
`cmd/<name>/` are `main.go` and `main_test.go` only. `main.go` declares no
function, type, constant or variable other than `func main`, except
package-level `string` variables with no initializer (set at link time with
`-ldflags -X`), each a `Globals` entry. `package main` outside `cmd/` fails,
except in test code. What a `cmd` package imports is ruled by rule 1 (only
`root` packages of the Go module) and rule 8 (outside packages).

### Libraries

**8. Every outside package is imported only where an entry allows it.** (archtest `libraries`)

Every import of an outside package is allowed by an entry of `Libraries`, or by
the archtest module's built-in entry. The archtest module classifies every
standard library package of the Go releases it supports as computing or as I/O;
importing a standard library package it has not classified fails with "not
classified: needs a newer archtest". The built-in entry allows anywhere every
computing package except `unsafe` and rule 15's packages; allows in test code
every standard library package except `unsafe`; and allows the archtest module
in test code of `internal/archtest`. Every import counts, blank (`_`) and dot
imports included; `unsafe` and cgo's `C` need entries. An import of a package
of the Go module that `./...` does not load (Definitions, Go module) fails, in
test code too; a `Libraries` entry whose `Path` names one, or that would apply
to such an import, fails.

| Field | Meaning |
|---|---|
| `Path` | The import path: `github.com/x/y` that package, `github.com/x/y/...` it and every package under it; a standard library `Path` is always exact |
| `In` | Patterns of the packages whose code may import it; their test code may too |
| `File` | Optional: only in non-test files of those packages whose base name matches it (`path.Match`, `*_http.go`); their test code may import it whatever its file name |
| `Tests` | Optional: patterns of further packages whose test code alone may import it (`test/...` for the root `test/` folder) |
| `IO` | Whether the package does I/O (rule 9) |
| `Config` | Whether the package exists to load configuration for its caller: from the environment, flags or config files (rule 10). A package that reads an environment variable only to tune itself is `Config: false`. `Config: true` requires `IO: true` |
| `Why` | The reason |

An import passes when the built-in entry allows it, or when the `Libraries`
entry that applies to it allows it through `In` (and `File`) or through
`Tests`; an import only a `Tests` pattern allows fails outside test code. Of
the `Libraries` entries matching an import, one applies: an exact `Path` before
a `/...` one, and among `/...` ones the one with the most path elements. Two
`Libraries` entries with the same `Path` fail (`archtest.Merge` joins those of
different `Tables` values into one); the built-in entry takes part in neither
choice. For a standard library `Path`, `IO` is the archtest module's
classification and `Config` is false; for `C`, `IO` is true; an entry that says
otherwise fails. An entry that allows only what the built-in entry already
allows fails.

**9. I/O stays out of `domain`, `app`, `contract`, `kernel` and `wire`, except generated `wire` under a module's `internal/`.** (archtest `io`)

Every package that is not test code and that an `In` pattern of an `IO: true`
entry matches is in `platform`, `adapter`, `assembly`, `root` or `cmd`, or is a
generated `wire` package under a module's `internal/`; an `In` pattern `*` on
an `IO: true` entry fails (`Tests` patterns are not checked by this rule). So a
shared `wire` package holds message types only. An outside package that is not
in the standard library is `IO: true` when its own code, as its exported API is
meant to be used, reads or writes the network, files, devices, environment
variables, signals, subprocesses or the process's own state; what it imports
has entries of its own, and reading `crypto/rand`, the clock, or an environment
variable only to tune itself does not count; a package that only computes in
memory, such as an ID, decimal or `errgroup` library, is `IO: false`, and may
be allowed anywhere with why. The OpenTelemetry API
(`go.opentelemetry.io/otel/...` except `/sdk/...` and `/exporters/...`) is `IO:
false`, and an entry with `IO: true` that applies to an import of it fails; an
entry with `IO: false` that applies to an import under
`go.opentelemetry.io/otel/sdk` or `go.opentelemetry.io/otel/exporters` fails.

The archtest module holds two lists, and changing either is a change of this
rule. `log/slog` is a computing package; only its functions below are I/O.

The **I/O packages** of the standard library: `os`, `os/exec`, `os/signal`,
`os/user`, `io/ioutil`, `log`, `log/syslog`, `net`, `net/http`, `net/http/cgi`,
`net/http/cookiejar`, `net/http/fcgi`, `net/http/httputil`, `net/http/pprof`,
`net/rpc`, `net/rpc/jsonrpc`, `net/smtp`, `crypto/tls`, `database/sql`,
`database/sql/driver`, `expvar`, `go/build`, `go/importer`, `plugin`,
`syscall`, `syscall/js`, `runtime/coverage`, `runtime/pprof`, `runtime/trace`.

The **I/O functions**, of standard library packages that otherwise only compute
and of the OpenTelemetry API, which fail when referenced in `domain`, `app`,
`contract`, `kernel` or `wire` packages, except generated `wire` packages under
a module's `internal/`:

- `fmt.Print`, `Printf`, `Println`, `Scan`, `Scanf`, `Scanln`; the built-ins
  `print` and `println`;
- `log/slog.Debug`, `DebugContext`, `Info`, `InfoContext`, `Warn`,
  `WarnContext`, `Error`, `ErrorContext`, `Log`, `LogAttrs`, `With`, `Default`,
  `SetDefault`, `SetLogLoggerLevel`: such a package logs through a
  `*slog.Logger` it is given;
- `go.opentelemetry.io/otel.Tracer`, `Meter`, `GetTracerProvider`,
  `GetMeterProvider`, `GetTextMapPropagator`: it traces and measures through
  providers it is given, which reach its module wrapped in a `platform` type;
- `path/filepath.Abs`, `EvalSymlinks`, `Glob`, `Walk`, `WalkDir`;
- `ParseFiles` and `ParseGlob` of `text/template` and `html/template`, as
  functions and as methods;
- `archive/zip.OpenReader`; `Open` and `ReadFile` of every `debug/...` package;
  `go/parser.ParseFile`, `go/parser.ParseDir`;
- `mime.TypeByExtension`, `mime.ExtensionsByType`;
  `(*mime/multipart.Reader).ReadForm`, `(*mime/multipart.FileHeader).Open`;
- `crypto/x509.SystemCertPool`; `time.LoadLocation`; `net/textproto.Dial`;
- `runtime/debug.WriteHeapDump`, `SetTraceback`, `SetGCPercent`,
  `SetMemoryLimit`, `SetMaxStack`, `SetMaxThreads`, `SetPanicOnFault`,
  `SetCrashOutput`, `FreeOSMemory`, `PrintStack`.

`crypto/rand` is not I/O for this rule.

### Process

Rules 10 to 13 are for the code the service runs: test code and generated files
are exempt (a test may read an environment variable).

**10. Configuration is read only where the table allows.** (archtest `config`)

A reference to `os.Getenv`, `os.LookupEnv`, `os.Environ`, `os.ExpandEnv`,
`os.Setenv`, `os.Unsetenv`, `os.Clearenv`, `os.UserHomeDir`,
`os.UserConfigDir`, `os.UserCacheDir`, `syscall.Getenv`, `syscall.Setenv`,
`syscall.Unsetenv`, `syscall.Clearenv`, `syscall.Environ` or `os.Args`, an
import of `flag`, or an import a `Config: true` entry allows, is allowed only
in the packages the `ConfigReaders` table names.

**11. Only `main` ends the process.** (archtest `exit`)

A reference to `os.Exit`, `syscall.Exit`, `runtime.Goexit`, `log.Fatal`,
`log.Fatalf`, `log.Fatalln`, `log.Panic`, `log.Panicf`, `log.Panicln`, the same
methods of `*log.Logger`, or any function or method of an outside package named
`Fatal`, `Fatalf`, `Fatalln`, `Fatalw`, `Panic`, `Panicf`, `Panicln`, `Panicw`,
`DPanic`, `Exit` or `Exitf`, is allowed only in `cmd`; an outside declaration
of such a name that does not end the process is an `Exits` entry, with why,
allowed in the packages its `In` matches. A `Fatal` reached through an
interface the Go module declares is not caught. The built-in `panic` (the one
of Go's universe scope, not a local name) is called only in a declaration a
`Panics` entry names, with why: a `Must…` helper, a state the code cannot
reach, re-panicking after `recover`. Everything else returns an error.

**12. No hidden state.** (archtest `globals`)

No `init` functions, and no `//go:linkname` directive outside generated files.
No package-level variable, each name of a grouped `var (…)` counted on its own,
except:

- a **sentinel error**: its name matches `^[Ee]rr[A-Z0-9]`, of a type that
  implements `error`, set by a call to the standard library's `errors.New`, or
  to `fmt.Errorf` with a constant format whose other arguments are sentinel
  errors or package-level variables of type `error` of outside packages
  (`io.EOF`), or to a function (not a method) of a `kernel` package of the Go
  module whose arguments are all constants (`problem.NotFound("order_not_found",
  "…")`): a kernel package does no I/O and holds no state, so the value is the
  same every time; or set to another sentinel, the same value under this
  package's name: a sentinel error of a `kernel` package of the Go module or
  of the package itself (`var ErrNotFound = refusal.ErrNotFound`), or a
  package-level variable of type `error` of an outside package
  (`var ErrClosed = net.ErrClosed`);
- an **interface assertion**: `var _ I = x` where `I` is an interface type and
  `x` is a conversion of `nil` (`(*T)(nil)`) or of a constant (`Status(0)`), a
  composite literal with no elements (`T{}`), or its address (`&T{}`);
- a **compiled pattern**: set by `regexp.MustCompile` with a constant argument;
- an **embedded file system or text**: an `//go:embed` variable of type
  `embed.FS` or `string`, which nothing changes through (changing the
  variable itself is refused below);
- a `Globals` entry (declaration key), with why: an `//go:embed` variable of
  another type (`[]byte`), a read-only lookup table, a variable set at link
  time. An entry for a sentinel set to another sentinel, or for an embedded
  file system or text, is not stale: they needed one before archtest v0.4.0.

No package-level variable of the Go module is changed outside its declaration
by code that is not test code, except one whose `Globals` entry has `Mutable:
true` and says what changes it; a variable of a contract or `kernel` package
cannot be `Mutable`.

Process-wide state is set only by the composition root. Outside `root` and
`cmd`:

- no package-level variable of an outside package is changed
  (`http.DefaultClient.Timeout = …`);
- no package-level function of an outside package, nor method called on a
  package-level variable of an outside package, whose name matches
  `^(Must)?(Set|Register|Publish|Handle)([A-Z0-9_]|$)` is referenced
  (`slog.SetDefault`, `otel.SetTracerProvider`, `http.HandleFunc`,
  `http.DefaultServeMux.Handle`, `gob.Register`, `prometheus.MustRegister`),
  unless that outside function is declared in a generated file (a generated
  `RegisterFooServer(srv, impl)` registers on the server it is given);
- none of these is referenced: `os/signal.Notify`, `NotifyContext`, `Ignore`,
  `Reset`; `os.Chdir`; `runtime.GOMAXPROCS`; `mime.AddExtensionType`;
  `syscall.Umask`, `Setrlimit`, `Setuid`, `Setgid`, `Setsid`; `os.Setenv`,
  `os.Unsetenv`, `os.Clearenv`, `syscall.Setenv`, `syscall.Unsetenv`,
  `syscall.Clearenv`; `math/rand.Seed`; `go.uber.org/zap.ReplaceGlobals`; every
  package-level function of
  `github.com/prometheus/client_golang/prometheus/promauto` except `With`;
  `expvar.NewInt`, `NewFloat`, `NewMap`, `NewString`;
- no outside package other than `embed` is imported blank (`_`), since its
  `init` registers process-wide state (a SQL driver, `net/http/pprof`);

except by a `Setters` entry (a declaration key, or a package path for a blank
import), with why, allowed in the packages its `In` matches. These change no
process-wide state and pass without an entry: `runtime.SetFinalizer`,
`runtime.AddCleanup`, `net/http.SetCookie`, `google.golang.org/grpc.SetHeader`,
`SetTrailer` and `SetSendCompressor`,
`google.golang.org/protobuf/proto.SetExtension`,
`go.opentelemetry.io/otel.Handle`. Changing either list is a change of this
rule.

**13. Goroutines start only where the table allows.** (archtest `goroutines`)

A `go` statement, or a reference to a function or method of an outside package
named `Go`, `TryGo` or `AfterFunc` (`sync.(*WaitGroup).Go`,
`golang.org/x/sync/errgroup.(*Group).Go`, `time.AfterFunc`,
`context.AfterFunc`), is allowed only in a declaration a `Goroutines` entry
names. Its `Why` says who owns the goroutine and how it is stopped.

**14. Context is passed, never kept.** (golangci-lint)

When a function takes a `context.Context`, it is the first parameter, after a
`*testing.T`, `*testing.B`, `*testing.F` or `testing.TB` (`revive`, with only
`context-as-argument` enabled and `allowTypesBefore` set); a `context.Context`
is never a struct field (`containedctx`); and a function that has one passes it
on rather than starting again from `context.Background()` (`contextcheck`).

### Tests

**15. Test code stays in tests.** (archtest `test_code`)

`testing`, `testing/...` and `net/http/httptest` are imported only by test
code, and, in the archtest module itself, by the packages a `Libraries` entry
allows. Any test code of the Go module may import a test-support package or a
package of `test/` or `tools/`; code that is not test code never imports test
code.

**16. Test files are named after the file they test.** (archtest `test_names`)

For a test file, strip `_test.go` and then an optional `_<GOOS>`, `_<GOARCH>`
or `_<GOOS>_<GOARCH>` suffix to get `x`. It passes when a non-test `.go` file
of the same directory gives the same `x` after stripping `.go` and then an
optional `_<GOOS>`, `_<GOARCH>` or `_<GOOS>_<GOARCH>` suffix (`x_linux_test.go`
beside `x.go` or `x_linux.go`). Without an entry, these pass too:
`export_test.go`; `example_test.go` and `example_*_test.go`; `<x>_test.go`
where `<x>` is the last element of the package's import path; `main_test.go`
that declares only `TestMain`; every file of a package whose directory holds
only `_test.go` files; every file in `test/` or `tools/` and under them. Any
other test file is a `TestFiles` entry, with why.

### Names

**17. No catch-all packages.** (archtest `package_names`)

No package clause, and no last element of a package's import path, is
`util`, `utils`, `common`, `misc`, `helper`, `helpers`, `base`, `shared`,
`lib`, `types`, `model` or `models`; the clause `p_test` counts as `p`, and
for the root package the last element is the module path's, without its `/vN`
suffix. A package is named after what it does.

### Go module

**18. `go.mod` is tidy, pinned and builds anywhere.** (archtest `go_mod`)

`go mod tidy -diff` reports nothing. The `go` directive is at least `1.25`. The
repository's toolchain is its `toolchain` directive, or, when there is none,
`go` followed by its `go` directive, which then has three parts (`go 1.25.4`);
either way it names an exact release (`go1.25.4`). The check fails when
`runtime.Version()`, up to its first space, is an older release or not a
release at all (`devel …`, a pre-release such as `go1.26rc1`); CI sets
`GOTOOLCHAIN` to exactly that release, so the `go` command that runs `go mod
tidy -diff` is the same one. Raising the pinned toolchain is the repository's
own change; when the pinned linter does not support the new release, a new
major version of the archtest module comes first.

A `replace` directive points to a local path only to a copy of a Go module not
published yet, committed under the repository's `third_party/`: `replace
example.com/acme => ./third_party/acme`, the directory's own `go.mod` declaring
`example.com/acme`, and no link on the way leading out of `third_party/`. Any
other local path builds only where it exists, and fails. The copy is a nested
Go module: outside, as any other (an import of it takes a `Libraries` entry,
rule 8), and its own code is not checked; replace it by a published version
once there is one.

### Lint

**19. Errors are never dropped.** (golangci-lint `errcheck`, `errorlint`)

Every returned error is handled or returned; `_ = f()` counts as dropped
(`check-blank`). The only exclusion preset is `std-error-handling`, as the
pinned golangci-lint version defines it: among others it lets unchecked
`Close`, `Flush`, `os.Remove`, `os.RemoveAll` and print calls pass, deferred or
not, so reviewers watch for a `Close` whose error matters. Errors are compared
with `errors.Is` and `errors.As`, and wrapped with `%w`; an error made opaque
on purpose with `%v` is a `//nolint:errorlint` with why.

**20. The code is formatted and passes the standard analysers.** (golangci-lint)

Formatters `gofmt` and `gci` (sections `standard`, `default`, `localmodule`);
linters `linters.default: standard` (`errcheck`, `govet`, `ineffassign`,
`staticcheck`, `unused`) plus those rules 14, 19 and 22 name.
`linters.exclusions.generated` and `formatters.exclusions.generated` are
`strict`.

**21. The lint configuration is the shared one.** (archtest `lint_config`)

No file named `.golangci.yml`, `.golangci.yaml`, `.golangci.toml` or
`.golangci.json` exists anywhere in the Go module. The archtest module's own
tests check that its configuration uses golangci-lint's v2 format and
`run.relative-path-mode: gomod`.

**22. A lint suppression is narrow and says why.** (golangci-lint `nolintlint`)

A `//nolint` names its linters and gives a reason, and one that suppresses
nothing fails; a suppression only one build needs is in a file of that build.
It is the only exception to a lint rule a repository adds, as a table entry is
for archtest. Formatter findings are fixed, never suppressed.

### Restricted code

**23. Restricted code is used only where an entry allows it.** (archtest `restricted`)

A declaration of the Go module that a `Restricted` entry names (its `Key`, a
declaration key) is restricted: it is referenced outside its own package only

- in code that is not test code, by a declaration that one of its entries'
  `In` patterns matches: a package pattern, or a declaration key (an `In`
  pattern whose last element has a dot), so that an exception covers only
  the function or method that needs it;
- in test code, in a package that one of its entries' `Tests` patterns
  matches.

Marking and allowing are separate entries. An entry with no `In` and no
`Tests` marks the declaration: restricted, allowed nowhere. An entry with
`In` or `Tests` allows one use, with why; several entries may name the same
declaration. So a declaration is fenced from the moment it is marked, before
its first allowed use. A reference is any use of the declaration: a call, a
method value or expression, or the function used as a value. This is how a
repository fences code that is dangerous outside a few places, such as
setting or bypassing a request's tenant.

## Tables

`archtest.Tables` holds every table. Every entry has a `Why`.

| Table | Entry | Rules | Stale when |
|---|---|---|---|
| `Layers` | `Pattern`, `Layer` | 1 | it matches no package that is not test code |
| `Modules` | `Dir` (an exact path) | 2 | never: a module without its contract package fails rule 2 |
| `Constructors` | declaration key | 6 | neither the constructor nor its struct type is used where rule 6 would refuse it |
| `Libraries` | `Path`, `In`, `File`, `Tests`, `IO`, `Config` | 8, 9, 10, 15 | the entry, or one of its patterns, allows no import |
| `ConfigReaders` | package path | 10 | the package does nothing rule 10 restricts |
| `Panics` | declaration key | 11 | the declaration calls no `panic` |
| `Exits` | declaration key (outside), `In` | 11 | it is referenced in no package one of its `In` patterns matches, per pattern |
| `Globals` | declaration key, `Mutable` | 7, 12 | the variable does not exist or needs no entry (but a sentinel set to another sentinel, or an embedded `embed.FS` or `string`, which needed one before v0.4.0), or `Mutable` is set and it is never changed |
| `Setters` | declaration key (outside) or package path, `In` | 12 | it is referenced, or imported blank, in no package one of its `In` patterns matches, per pattern |
| `Goroutines` | declaration key | 13 | the declaration has no `go` statement and references no `Go`, `TryGo` or `AfterFunc` |
| `Generators` | `Name`, `In` | Definitions ("Generated file") | no file the generator wrote is in a package one of its `In` patterns matches, per pattern |
| `TestFiles` | file path from the Go module's root | 16 | the file does not exist or passes without it |
| `Restricted` | declaration key (of the Go module), `In` (package patterns or declaration keys), `Tests`; neither marks it, allowed nowhere | 23 | the declaration does not exist; or, for an entry with `In` or `Tests`, it is referenced in nothing one of them matches, per pattern |
| `Builds` | `GOOS`, `GOARCH`, `CGO`, `Tags` | all | never |

## The archtest module

```
<archtest module>/
├── go.mod
├── archtest.go          Run(t, Tables, own checks...): runs every shared check; Merge
├── engine/              loads the Go module once per build; Repo, Check, Violation
├── checks/              one file per check, named as above, and its _test.go
├── stdlib/              the classification of every standard library package
├── testdata/
│   ├── <check>/<case>/  a small Go module that breaks that check, with want.txt
│   ├── lint/<rule>/     a small Go module that breaks that lint rule, with want.txt
│   ├── clean/           uses everything the rules allow; passes every check and lint rule
│   └── proxy/           the outside modules fixtures use, as a module proxy
├── describe.go          prints every rule, list and entry, for the docs
├── tools/               describe, and the generators of stdlib/ and testdata/proxy/
├── golangci/
│   ├── config.yml       the shared configuration
│   └── VERSION          the golangci-lint version
└── README.md
```

Every check, and every lint rule (14, 19, 20, 22), has at least one fixture
that breaks it; the lint fixtures are run by the pinned golangci-lint with
`golangci/config.yml`. A fixture is its own Go module with a committed
`go.sum`, loaded from its directory with `GOPROXY=file://…/testdata/proxy`,
`GOFLAGS=-mod=readonly`, `GOSUMDB=off`, `GOWORK=off`, `GOTOOLCHAIN=local` and
no network; the tables every fixture runs with are declared in one
`fixtures_test.go` of the archtest module, keyed by `<check>/<case>`, `clean`
and `lint/<rule>`. Every fixture is run against every check, so a fixture that
breaks another check than its own fails too. A violation names the rule, the
package, the file and line, and what to do.

In a repository:

```go
// internal/archtest/archtest_test.go
func TestArchitecture(t *testing.T) { archtest.Run(t, Tables) }
```

`archtest.Merge` joins several `Tables` values, table by table, so that
entries a generator writes and the repository's own can live in separate
files of `internal/archtest`. `Libraries` entries of different values with the
same `Path` become one, so a repository widens a generated entry with an entry
of its own: `In` and `Tests` are the union of both and both `Why`s are kept.
Entries that disagree on `IO`, `Config` or `File`, and two entries of one
value, stay apart and fail.

A repository may add its own checks, stricter than the shared ones:
`archtest.Run(t, Tables, checks...)`, each an `engine.Check`, a
`func(*engine.Repo) []engine.Violation`. They run once per build, after the
shared checks, and see every package's layer and module and the tables. Their
violations name the repository's own rule, not one of these. A repository can
add checks, never switch a shared one off or loosen it.

## Changing a rule

Go selects the highest version of the archtest module that any dependency
requires, so a dependency can raise a repository's version without the
repository asking. The versions are cut so that this never turns a build red:

- A **patch** release only fixes a crash, or changes nothing any check reports
  (documentation, `describe.go` output).
- A **minor** release only adds what cannot turn a passing repository red: a
  new optional field, a new helper, the classification of a standard library
  package that a newer Go release adds, in rule 9's I/O packages list too when
  it does I/O (importing it failed until then). Rule 9's I/O functions are
  reviewed for each Go release; adding one is a major change.
- Any other change to what a check reports, in either direction, is a **new
  major version** (a new `/vN` import path): a new or stricter rule, a check
  that now finds what it used to miss, a check that stops refusing what its
  rule allows (the entries that worked around it would turn stale), a change to
  an existing classification or to rule 9's or rule 12's lists other than the
  minor case above, a new linter version, a change to the shared lint
  configuration, raising the archtest module's own `go` directive, raising a
  requirement in its `go.mod` to a version whose `go` directive is above the
  archtest module's. Go treats it as a different module, so no dependency moves
  a repository onto it.
- A repository moves to a new major version by changing its import in
  `internal/archtest` and its `go.mod`, in the change that fixes its code. It
  adds an entry only when the exception is real, with why, never to get the
  move through.

## Review, not checks

Good practice no tool checks reliably. Reviewers look for it; it is not a rule
of the archtest module.

- A module owns its data: no module reads or writes another's tables, joins
  across them or holds a foreign key into them. A repository with a database
  may add its own check for this.
- A transaction never crosses a port that another module's adapter implements,
  so no transaction spans two modules; within one module, one port may run
  several repository calls in one transaction.
- Bulk data crosses a contract as a reference (an object key, a URL), or, when
  it must pass through, as a stream (rule 4), never inline. A method reads its
  `io.Reader` only during the call, once and from the start (a call that is
  tried again gets a new one), and says in another parameter how long it is,
  when it matters. The caller closes the `io.ReadCloser` it gets, whatever it
  read of it.
- What crosses a contract would survive the network: values are not kept or
  changed after the call, errors are the contract's own sentinels and types,
  and no context value is relied on except what `platform` carries remotely
  (deadline, trace, identity).
- Identity and other request values reach `app` as parameters, or through
  context accessors declared in `kernel`.
- `kernel` holds value types and such accessors only, and stays small: a type
  one module owns belongs in that module's contract.
- A contract exposes nothing of its module's internals.
- The adapter that implements a port by calling another module only forwards
  and converts.
- `platform` declares no business types.
- A read-only `Globals` variable is not passed to a function that changes it
  (`sort.Strings`, `copy`).
- `main` only calls the composition root and handles its error.
- Configuration is loaded once at start, checked, and passed to what needs it.
- CI runs the lint command as written, without `--disable` or `--new-from-rev`.
- Work that must outlive its caller's cancellation uses
  `context.WithoutCancel`.
- Interfaces are defined by the package that uses them, and only when they
  decouple something real; a contract's interfaces, which its module implements
  for others, are the exception.
- Every resource (pool, server, consumer, file) has one owner that closes it,
  also when start-up fails halfway.
- Beyond what rule 2 checks, a value one module's assembly returns reaches
  another module's assembly only as a contract interface: an outside struct
  (`*http.ServeMux` with handlers registered) never carries one module's
  behaviour to another. Middleware the root takes from one module and installs
  for all is a dependency of every module on it, which an extraction must
  replace.
- `platform` offers modules no request/reply dispatch: between modules there
  are only contract interfaces (synchronous) and events (asynchronous).
- A module publishes only events declared in its own contract, and an event
  handler never relies on running synchronously, in the publisher's
  transaction, or exactly once: the bus may become a broker.
- Every goroutine has a way to stop and to be waited for, and ends before what
  owns it.
- Errors are wrapped with useful context when they cross a boundary, and logged
  once, where they are handled.
- `IO: false` and `Config: false` on an outside library are true.
- Packages are small and focused; nothing is exported without a reason.
