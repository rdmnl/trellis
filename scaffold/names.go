package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	moduleName  = regexp.MustCompile(`^[a-z][a-z0-9]*$`)
	eventName   = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
	serviceName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// reserved are names a module cannot take: the structure's own package
// names, the packages generated code imports, catch-all names, and Go's
// keywords and common predeclared identifiers. A gateway takes none either.
var reserved = map[string]bool{}

func init() {
	for _, n := range strings.Fields(`
		assembly internal domain app adapter kernel platform root cmd modules tools test
		httpapi store worker publisher events client sqlcdb outbox migrate jobs
		eventbus httpjson lifecycle postgres jobqueue river http slog context errors fmt json uuid time
		env settings gateway tx telemetry auth authtest caller logger ticket tickettest scopes
		util utils common misc helper helpers base shared lib types model models
		vendor testdata public extensions main init objects cli io fs os embed maps strings slices
		break case chan const continue default defer else fallthrough for func go goto
		if import interface map package range return select struct switch type var
		any bool byte error string rune int len cap new make nil true false iota`) {
		reserved[n] = true
	}
}

// reservedModule are names only a module cannot take: generated code uses
// them for something else beside the module's package. No generated file that
// imports a gateway's package does.
var reservedModule = map[string]bool{"append": true, "ctx": true, "deliver": true, "int64": true}

func checkModuleName(n string) error {
	switch {
	case !moduleName.MatchString(n):
		return fmt.Errorf("module name %q: use lower-case letters and digits, starting with a letter (orders, billing)", n)
	case reserved[n] || reservedModule[n]:
		return fmt.Errorf("module name %q is reserved by the structure; name the module after what it does", n)
	case appTypes[exported(n)]:
		return fmt.Errorf("module name %q: the port of a module that calls it would be %s, the name of a type the app has, or gets with a capability; name the module after what it does in the business", n, exported(n))
	case strings.HasSuffix(n, "client") || strings.HasSuffix(n, "events"):
		return fmt.Errorf("module name %q: a module name does not end in client or events, the suffixes of adapter packages", n)
	}
	pkgs, err := overlayPackages()
	if err != nil {
		return err
	}
	if pkgs[n] {
		return fmt.Errorf("module name %q is a package the platform or the kernel has (internal/platform/%s or internal/kernel/%s): generated files would import both under one name; name the module after what it does in the business (files, not storage)", n, n, n)
	}
	return nil
}

func checkEventName(n string) error {
	if !eventName.MatchString(n) || n == "Service" {
		return fmt.Errorf("event name %q: use an exported Go name in the past tense (OrderPaid)", n)
	}
	return nil
}

// exported turns a module name into the exported name of its port and Deps
// field: billing → Billing.
func exported(n string) string {
	if n == "" {
		return n
	}
	return strings.ToUpper(n[:1]) + n[1:]
}

// unexported lower-cases the first letter of an exported name.
func unexported(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// appTypes are the types the structure declares in a module's app: the
// Service, its settings, and the ports scaffold generates or adds.
var appTypes = map[string]bool{
	"Settings": true, "Service": true, "Ports": true, "Events": true, "Jobs": true, "JobStats": true, "Limits": true,
	"Objects": true, "Once": true, "Store": true, "Tickets": true, "Tx": true,
}

// declaredIn returns where a file of the package in dir declares one of
// names at its top level, or "" when none does.
func declaredIn(dir string, names ...string) (string, error) {
	files, err := filesIn(dir, "*.go")
	if err != nil {
		return "", err
	}
	for _, file := range files {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			return "", err
		}
		if strings.HasSuffix(f.Name.Name, "_test") {
			continue
		}
		for _, id := range topLevel(f) {
			if slices.Contains(names, id.Name) {
				at := fset.Position(id.Pos())
				return fmt.Sprintf("%s:%d", filepath.Base(at.Filename), at.Line), nil
			}
		}
	}
	return "", nil
}

// topLevel are the names f declares at its top level, methods left out.
func topLevel(f *ast.File) []*ast.Ident {
	var out []*ast.Ident
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				out = append(out, d.Name)
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					out = append(out, s.Name)
				case *ast.ValueSpec:
					out = append(out, s.Names...)
				}
			}
		}
	}
	return out
}

var jobName = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)

func checkJobName(n string) error {
	switch {
	case !jobName.MatchString(n):
		return fmt.Errorf("job name %q: use an exported Go name saying what it does (SendReceipt, ExpireInvoices)", n)
	case strings.HasSuffix(n, "Every"):
		return fmt.Errorf("job name %q: a job name does not end in Every, the suffix of its schedule", n)
	case strings.HasSuffix(n, "PerTenant"):
		return fmt.Errorf("job name %q: a job name does not end in PerTenant, the suffix of the constant making it per-tenant", n)
	case strings.HasSuffix(n, "Attempts"), strings.HasSuffix(n, "RetryAfter"), strings.HasSuffix(n, "Timeout"),
		strings.HasSuffix(n, "UniqueFor"), strings.HasSuffix(n, "UniqueWhileQueued"), strings.HasSuffix(n, "Delayed"), strings.HasSuffix(n, "MaxRunning"), strings.HasSuffix(n, "SharedLimit"):
		return fmt.Errorf("job name %q: a job name does not end in Attempts, RetryAfter, Timeout, UniqueFor, UniqueWhileQueued, Delayed, MaxRunning or SharedLimit, the suffixes of its constants", n)
	case appTypes[n]:
		return fmt.Errorf("job name %q is the name of a type the app has, or gets with a capability; name the job after what it does", n)
	}
	return nil
}

// checkJobNames refuses two jobs of module m whose options make generated
// code declare one name twice: with SyncDelayed, Sync has EnqueueSyncAt, which
// is SyncAt's Enqueue too; a per-tenant Sync has a syncEachWorker, SyncEach's.
func checkJobNames(m string, jobs []jobInfo, tenant, registry string) error {
	by := map[string]string{} // a generated name: the job it is for
	for _, j := range jobs {
		n := unexported(j.Name)
		names := []string{"Enqueue" + j.Name, n + "Args", n + "Worker"}
		if j.Delayed {
			names = append(names, "Enqueue"+j.Name+"At")
		}
		if j.PerTenant {
			names = append(names, "Enqueue"+j.Name+"ForEvery"+exported(tenant), n+"EachArgs", n+"EachWorker")
			if m != registry {
				by["tenantAddedWorker"], by["tenantRemovedWorker"] = "the module's list of "+tenant+"s", "the module's list of "+tenant+"s"
			}
		}
		for _, name := range names {
			if other, ok := by[name]; ok && other != j.Name {
				return fmt.Errorf("module %s: job %s and %s would both have %s in generated code; rename the job", m, j.Name, other, name)
			}
			by[name] = j.Name
		}
	}
	return nil
}

// checkGatewayName checks the name of a gateway of module m: a lower-case
// word, which names its package (adapter/gateway/<name>) and, exported, its
// port (Mailer for mailer), when the developer gave no other (gatewayPort).
func checkGatewayName(n string) error {
	switch {
	case !moduleName.MatchString(n):
		return fmt.Errorf("gateway name %q: use lower-case letters and digits, starting with a letter, saying what it does for the module (mailer, payments)", n)
	case reserved[n]:
		return fmt.Errorf("gateway name %q is reserved by the structure; name the gateway after what it does for the module", n)
	case appTypes[exported(n)]:
		return fmt.Errorf("gateway name %q: its port would be %s, the name of a type the app has, or gets with a capability; name the gateway after what it does for the module", n, exported(n))
	case strings.HasSuffix(n, "client") || strings.HasSuffix(n, "events"):
		return fmt.Errorf("gateway name %q: a gateway name does not end in client or events, the suffixes of other adapters", n)
	}
	return nil
}

// overlayPackages are the names of the packages the overlay writes under
// internal/platform and internal/kernel, their test helpers included
// (storage, storagetest, problem): a module of one of those names would be
// imported by generated files beside the platform's package of that name.
func overlayPackages() (map[string]bool, error) {
	names := map[string]bool{}
	for _, root := range []string{"overlay/base/internal/platform", "overlay/base/internal/kernel"} {
		err := fs.WalkDir(overlay, root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && path != root {
				names[d.Name()] = true
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return names, nil
}
