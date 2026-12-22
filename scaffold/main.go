// Command scaffold creates and wires the structure of this repository, so
// that every project has the same shape whatever it does. It writes the
// files you fill in, once, and regenerates every _gen.go file, which you
// never edit, from the modules' directories.
//
// Run it from anywhere inside the repository:
//
//	go tool scaffold <command> [arguments]
package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

const usage = `usage: scaffold <command> [arguments]   (in a project: go tool scaffold)

  init <module-path> <service>       start a project in this directory: its go.mod, its binary (once, first)
  enable postgres                    keep the modules' data in PostgreSQL (before any store)
  enable auth                        verify each request's token; every route says who may call it
  enable tenancy <name>              keep tenants (<name>: workspace, org) apart in the database (after postgres and auth)
  enable storage                     keep modules' files in an S3-compatible object store (STORAGE_URL)
  enable sentry                      report every error logged to Sentry (SENTRY_DSN)
  enable openapi                     API specs in api/openapi: request bodies checked against them, routes kept in step
  module <name>                      add a module: contract, assembly, domain, app
  adapter <module> httpapi|store|objects|worker|cli
                                     give a module an HTTP API, a store, files in the object store, background work
                                     or commands (<service> <module> <command>)
  dep <from> <to>                    let module <from> call module <to>
  event <module> <Event>             declare an event the module publishes
  subscribe <module> <from> <Event>  let <module> react to <from>'s event
  job <module> <Job> [<every>] [--per-tenant]
                                     add a background job, run on River; with <every> (1h), also periodic;
                                     with --per-tenant (tenancy), run once for every tenant the registry lists
  tenants <module>                   make the module the registry, listing the tenants per-tenant jobs run for
  tickets <module>                   let the module seal tickets: strings handed outside that bring work back to its tenant (TICKET_KEYS)
  tenant-gate                        refuse writes to a read-only tenant, which the registry says, but those the API spec keeps open
  job-stats <module>                 let the module read what every module's job queue holds (a health page)
  postgres-image <image>             the test PostgreSQL server's image, with a tag or digest (pgvector/pgvector:0.8.1-pg18)
  postgres-extension <name> <version>  declare an extension the service needs, at version or later (vector 0.8)
  gateway <module> <name>            let the module reach an outside service (mailer, payments): a port and its adapter;
                                     its port's name as given when it has capitals (OpenAI)
  standin <module> <gateway>         a local stand-in for the gateway, which STANDINS=<module>/<gateway> puts in its place
  setting <module> <Name> <type> [<default>]
                                     add a setting, read from <MODULE>_<NAME>; required without a default
  scope <module> <name>              declare a scope, <module>:<name>, which routes can require (auth)
  scopes [-v|--json]                 list every scope of the service and what it allows, for the issuer's configuration;
                                     -v: every doc in full; --json: all of it for tools and agents (file, constants, doc)
  env                                list every environment variable the service reads, as an env file
  lint                               run golangci-lint with archtest's configuration, once for each build archtest checks (its tags too)
  devcontainer                       a dev container (VS Code, Codespaces): the pinned Go and golangci-lint, Docker for the tests
  sync                               regenerate every _gen.go file
  eject [--confirm]                  stop depending on the scaffold and archtest, for good (says what it does first)
  docs [<topic>|all]                 print the guide to this scaffold version: where code goes, how each part works
  version                            print this scaffold's release (and archtest's it pins)
  help                               print this list

Each command creates the files you fill in, then regenerates the wiring.
Read the guide first: go tool scaffold docs
`

// interrupt is done once the process is asked to stop (Ctrl-C, SIGTERM):
// the go commands a command runs stop, and the command, failing, leaves the
// project as it found it. A second Ctrl-C stops the scaffold at once.
var interrupt = context.Background()

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // the second signal is not caught
	interrupt = ctx
	err := run(os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "scaffold:", err)
		os.Exit(1)
	}
}

func run(args []string) (err error) {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	switch args[0] { // they need no project
	case "docs":
		return docs(os.Stdout, args[1:])
	case "help", "-h", "-help", "--help":
		fmt.Print(usage)
		return nil
	case "version", "-version", "--version":
		fmt.Printf("scaffold %s (archtest %s)\n", cmp.Or(releaseVersion(), "(not a release: built from source)"), archtestVersion)
		return nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	cmd, rest := args[0], args[1:]
	root := wd // init makes the current directory the project, never one above it
	if cmd != "init" {
		if root, err = findRoot(wd); err != nil {
			return err
		}
	} else if !exists(filepath.Join(wd, "go.mod")) {
		var gomod []byte
		if gomod, err = newGoMod(wd); err != nil {
			return err
		}
		// An init that fails takes back the go.mod it began with, so it
		// can be run again as the first time.
		defer func() {
			name := filepath.Join(wd, "go.mod")
			if now, readErr := os.ReadFile(name); err != nil && readErr == nil && bytes.Equal(now, gomod) {
				err = errors.Join(err, os.Remove(name))
			}
		}()
	}
	p, err := openProject(root)
	if err != nil {
		return err
	}
	if p.modPath == selfModule {
		return fmt.Errorf("%s is the scaffold's own module, not a project: run scaffold in a project's directory", root)
	}
	if p.ejected() {
		return fmt.Errorf("the service left the scaffold (scaffold eject): it is changed by hand now, as docs/architecture.md describes")
	}
	if cmd == "eject" {
		switch {
		case len(rest) == 0:
			fmt.Print(ejectNotice)
			return nil
		case len(rest) == 1 && rest[0] == "--confirm":
			if err := p.atomically(p.eject); err != nil {
				return err
			}
			for _, c := range p.changes {
				fmt.Println(c)
			}
			return nil
		default:
			return fmt.Errorf("eject takes only --confirm\n\n%s", usage)
		}
	}
	want := map[string]int{"init": 2, "enable": 1, "module": 1, "adapter": 2, "dep": 2, "event": 2, "subscribe": 3, "job": 2, "tenants": 1, "tickets": 1, "postgres-image": 1, "postgres-extension": 2, "setting": 3, "gateway": 2, "standin": 2, "scope": 2, "scopes": 0, "env": 0, "lint": 0, "devcontainer": 0, "tenant-gate": 0, "job-stats": 1, "sync": 0}
	n, ok := want[cmd]
	if !ok {
		return fmt.Errorf("unknown command %q\n\n%s", cmd, usage)
	}
	perTenant := false
	if cmd == "job" {
		if i := slices.Index(rest, "--per-tenant"); i >= 0 {
			perTenant = true
			rest = slices.Delete(slices.Clone(rest), i, i+1)
		}
	}
	if (cmd == "job" || cmd == "setting") && len(rest) == n+1 {
		n++ // the optional interval or default
	}
	if cmd == "scopes" && len(rest) > 0 {
		if len(rest) > 1 || (rest[0] != "-v" && rest[0] != "--json") {
			return fmt.Errorf("scopes takes -v (every doc in full) or --json, or neither\n\n%s", usage)
		}
		n++ // the output's form
	}
	if cmd == "enable" && len(rest) == 2 && rest[0] == "tenancy" {
		n++ // the word for a tenant
	}
	if len(rest) != n {
		return fmt.Errorf("%s takes %s\n\n%s", cmd, argCount(cmd, want[cmd]), usage)
	}
	command := func() error { return p.command(cmd, rest, perTenant) }
	switch cmd {
	case "scopes", "env", "lint":
		// They write nothing.
		err = command()
	default:
		err = p.atomically(command)
	}
	for _, c := range p.changes {
		fmt.Println(c)
	}
	return err
}

// command runs cmd, a command that takes a project, with its arguments.
func (p *project) command(cmd string, rest []string, perTenant bool) error {
	var err error
	switch cmd {
	case "init":
		if err = p.initRepo(rest[0], rest[1]); err == nil {
			err = p.pinSelf()
		}
	case "enable":
		if len(rest) == 2 {
			err = p.enableTenancy(rest[1])
		} else {
			err = p.enable(rest[0])
		}
	case "module":
		err = p.newModule(rest[0])
	case "adapter":
		err = p.addAdapter(rest[0], rest[1])
	case "dep":
		err = p.addDep(rest[0], rest[1])
	case "event":
		err = p.addEvent(rest[0], rest[1])
	case "subscribe":
		err = p.addSubscription(rest[0], rest[1], rest[2])
	case "job":
		every := ""
		if len(rest) == 3 {
			every = rest[2]
		}
		err = p.addJob(rest[0], rest[1], every, perTenant)
	case "tenants":
		err = p.setTenantRegistry(rest[0])
	case "tickets":
		err = p.addTickets(rest[0])
	case "devcontainer":
		err = p.addDevcontainer()
	case "tenant-gate":
		err = p.enableTenantGate()
	case "job-stats":
		err = p.watchJobs(rest[0])
	case "postgres-image":
		err = p.setPostgresImage(rest[0])
	case "postgres-extension":
		err = p.addPostgresExtension(rest[0], rest[1])
	case "setting":
		def, hasDefault := "", len(rest) == 4
		if hasDefault {
			def = rest[3]
		}
		err = p.addSetting(rest[0], rest[1], rest[2], def, hasDefault)
	case "gateway":
		err = p.addGateway(rest[0], rest[1])
	case "standin":
		err = p.addStandin(rest[0], rest[1])
	case "scope":
		err = p.addScope(rest[0], rest[1])
	case "scopes":
		form := ""
		if len(rest) == 1 {
			form = rest[0]
		}
		err = p.printScopes(form)
	case "env":
		err = p.printEnv()
	case "lint":
		err = p.lint(os.Stdout, os.Stderr)
	case "sync":
		err = p.sync()
	}
	return err
}

// selfModule is the scaffold's own module path.
const selfModule = "github.com/rdmnl/trellis/scaffold"

// version is the scaffold's release, which the release build sets with
// -ldflags "-X main.version=vX.Y.Z". go install …@vX.Y.Z records it in the
// build info instead.
var version string

// releaseVersion is the release this scaffold was built from, or "" for a
// build of uncommitted or untagged source.
func releaseVersion() string {
	if version != "" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Path == selfModule &&
		semver.IsValid(bi.Main.Version) && !strings.Contains(bi.Main.Version, "+") {
		return bi.Main.Version
	}
	return ""
}

// pinSelf makes the project run this scaffold as a Go tool, which the
// guide, the errors and the generated code call (go tool scaffold): init run
// by an installed binary adds the tool at the binary's release.
func (p *project) pinSelf() error {
	name := p.file("go.mod")
	src, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	f, err := modfile.Parse(name, src, nil) // ParseLax skips tool directives
	if err != nil {
		return err
	}
	for _, t := range f.Tool {
		if t.Path == selfModule {
			return nil
		}
	}
	v := releaseVersion()
	if v == "" {
		fmt.Fprintf(os.Stderr, "scaffold: this build has no release version; pin the scaffold yourself: go get -tool %s@latest\n", selfModule)
		return nil
	}
	if err := p.goCmd("get", "-tool", selfModule+"@"+v); err != nil {
		return err
	}
	if err := p.goCmd("mod", "tidy"); err != nil {
		return err
	}
	p.note("updated", name)
	return nil
}

// newGoMod starts a go.mod in dir, for init to name, on the Go version
// installed, and returns what it wrote.
func newGoMod(dir string) ([]byte, error) {
	out, err := exec.CommandContext(interrupt, "go", "env", "GOVERSION").Output()
	if err != nil {
		return nil, fmt.Errorf("go env GOVERSION: %w", err)
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "go1.") {
		return nil, fmt.Errorf("go env GOVERSION: unexpected %q", out)
	}
	gomod := []byte("module example.com/app\n\ngo " + strings.TrimPrefix(fields[0], "go") + "\n")
	return gomod, os.WriteFile(filepath.Join(dir, "go.mod"), gomod, 0o644)
}

// argCount says how many arguments cmd takes, of n required, for an error:
// with the optional ones its usage names.
func argCount(cmd string, n int) string {
	switch cmd {
	case "job":
		return "2 or 3 arguments: <module> <Job> [<every>], and --per-tenant"
	case "setting":
		return "3 or 4 arguments: <module> <Name> <type> [<default>]"
	case "scopes":
		return "no argument, or one: -v or --json"
	case "enable":
		return "1 argument, or tenancy and its <name>"
	}
	if n == 1 {
		return "1 argument"
	}
	return fmt.Sprintf("%d arguments", n)
}
