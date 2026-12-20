// Package checks holds every shared check of rules.md and runs them on a
// loaded Go module. Repositories use it through the archtest package.
package checks

import (
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"sync"

	"github.com/rdmnl/trellis/archtest/engine"
)

// Check loads the Go module at root once per build and returns every
// violation of rules.md's rules, sorted and reported once.
func Check(root string, tables Tables, own ...engine.Check) ([]Violation, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	builds := tables.Builds
	if len(builds) == 0 {
		builds = []Build{{GOOS: "linux", GOARCH: "amd64"}}
	}
	usage := newUsage(tables)
	usage.root = root
	modPath, err := engine.ReadModulePath(root)
	if err != nil {
		return nil, err
	}
	usage.modPath = modPath
	var all []Violation
	all = append(all, validateTables(tables)...)
	all = append(all, validateTestCode(modPath, tables)...)
	all = append(all, validateUnloadedEntries(modPath, tables)...)
	loads, gomod, wait := loadBuilds(root, builds)
	defer wait()
	for i := range builds {
		l := <-loads[i]
		if l.err != nil {
			return nil, l.err
		}
		r := l.repo
		all = append(all, checkBuild(r, tables, usage)...)
		r.Tables = tables
		for _, c := range own {
			all = append(all, c(r)...)
		}
	}
	g := <-gomod
	if g.err != nil {
		return nil, g.err
	}
	all = append(all, g.vs...)
	cover, err := checkBuilds(root, builds)
	if err != nil {
		return nil, err
	}
	all = append(all, cover...)
	lint, err := checkLintConfig(root)
	if err != nil {
		return nil, err
	}
	all = append(all, lint...)
	all = append(all, usage.stale(tables)...)
	return finish(all), nil
}

type loaded struct {
	repo *Repo
	err  error
}

type goModResult struct {
	vs  []Violation
	err error
}

// loadBuilds loads the Go module once per build, at most GOMAXPROCS builds
// at a time, and checks go.mod (rule 18, which runs go mod tidy -diff)
// alongside. Each build's Repo arrives on its own channel, so the checks run
// on the builds in the order the Builds table lists them, and a build is
// let go as soon as it has been checked. wait returns once every load is
// over, so that none outlives Check.
func loadBuilds(root string, builds []Build) ([]chan loaded, chan goModResult, func()) {
	var wg sync.WaitGroup
	gomod := make(chan goModResult, 1)
	wg.Go(func() {
		vs, err := checkGoMod(root)
		gomod <- goModResult{vs, err}
	})
	limit := make(chan struct{}, max(1, min(runtime.GOMAXPROCS(0), len(builds))))
	loads := make([]chan loaded, len(builds))
	for i, b := range builds {
		loads[i] = make(chan loaded, 1)
		wg.Go(func() {
			limit <- struct{}{}
			defer func() { <-limit }()
			r, err := engine.Load(root, b)
			loads[i] <- loaded{r, err}
		})
	}
	return loads, gomod, wg.Wait
}

// checkBuild runs every shared check that looks at one build.
func checkBuild(r *Repo, tables Tables, usage *usage) []Violation {
	var vs []Violation
	vs = append(vs, trustGenerated(r, tables, usage)...)
	vs = append(vs, checkTestCode(r, tables)...)
	vs = append(vs, checkTestNames(r, tables, usage)...)
	vs = append(vs, checkPackageNames(r)...)
	vs = append(vs, checkRestricted(r, tables, usage)...)
	if !r.Service && len(tables.Constructors) > 0 {
		vs = append(vs, Violation{Rule: "6", Check: "composition",
			Msg: "this Go module is a library, so its Constructors table must be empty",
			Fix: "remove the Constructors entries"})
	}
	if len(tables.Layers) == 0 && len(tables.Modules) == 0 && !r.Service {
		// A library: rule 7's "no package main", the Libraries table's own
		// checks, and rule 8 apply.
		vs = append(vs, checkCmd(r, nil)...)
		vs = append(vs, checkCoreIO(r, tables, nil, usage)...)
		vs = append(vs, checkLibraries(r, tables, nil, usage)...)
		vs = append(vs, checkProcess(r, tables, nil, usage)...)
		return vs
	}
	if !r.Service {
		vs = append(vs, Violation{Rule: "tables", Check: "tables",
			Msg: "this Go module has no cmd/ directory, so it is a library: its Layers and Modules tables must be empty",
			Fix: "remove the Layers and Modules entries, or add the service's cmd/<name>/main.go"})
		vs = append(vs, checkCmd(r, nil)...)
		return vs
	}
	asg, avs := assignLayers(r, tables, usage)
	vs = append(vs, avs...)
	for rel, a := range asg {
		p := r.Pkgs[rel]
		p.Layer = a.layer
		if a.module >= 0 {
			p.Module = tables.Modules[a.module].Dir
		}
	}
	vs = append(vs, checkLayers(r, tables, asg)...)
	vs = append(vs, checkModules(r, tables, asg)...)
	vs = append(vs, checkModuleImports(r, tables, asg)...)
	vs = append(vs, checkContracts(r, asg)...)
	vs = append(vs, checkModuleCycles(r, tables, asg)...)
	vs = append(vs, checkCmd(r, asg)...)
	vs = append(vs, checkCoreIO(r, tables, asg, usage)...)
	vs = append(vs, checkData(r, asg)...)
	vs = append(vs, checkAssemblies(r, tables, asg)...)
	vs = append(vs, checkFlow(r, tables, asg)...)
	vs = append(vs, checkAssemblyFlow(r, tables, asg)...)
	vs = append(vs, checkComposition(r, tables, asg, usage)...)
	vs = append(vs, checkLibraries(r, tables, asg, usage)...)
	vs = append(vs, checkIO(r, tables, asg)...)
	vs = append(vs, checkProcess(r, tables, asg, usage)...)
	return vs
}

func finish(vs []Violation) []Violation {
	seen := map[string]bool{}
	out := vs[:0]
	for _, v := range vs {
		if seen[v.Key()] {
			continue
		}
		seen[v.Key()] = true
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Rule != out[j].Rule {
			return out[i].Rule < out[j].Rule
		}
		if out[i].Pos != out[j].Pos {
			return out[i].Pos < out[j].Pos
		}
		return out[i].Msg < out[j].Msg
	})
	return out
}

// usage records, across every build, what each table entry allowed, so that
// stale entries fail.
type usage struct {
	root     string          // the Go module's root
	modPath  string          // the Go module's path
	layers   []bool          // per Layers entry: matched a package that is not test code
	libs     [][]bool        // per Libraries entry, per In pattern: allowed an import
	libTests [][]bool        // per Libraries entry, per Tests pattern: allowed an import
	libsBad  []bool          // per Libraries entry: applies to a package ./... does not load (wrong, not stale)
	ctors    []bool          // per Constructors entry: allowed a use rule 6 would refuse
	ctorKeys map[string]bool // every constructor's declaration key, in any build

	configReaders  []bool          // per ConfigReaders entry: the package does what rule 10 restricts
	exits          [][]bool        // per Exits entry, per In pattern: allowed a reference
	panics         []bool          // per Panics entry: allowed a panic
	panicDecls     map[string]bool // declarations that call panic
	globalsExist   []bool          // per Globals entry: the variable exists
	globalsNeeded  []bool          // per Globals entry: the variable needs the entry
	globalsChanged []bool          // per Globals entry: changed outside its declaration
	setters        [][]bool        // per Setters entry, per In pattern: allowed a change
	goroutines     []bool          // per Goroutines entry: allowed a goroutine
	goroutineDecls map[string]bool // declarations that start goroutines
	generators     [][]bool        // per Generators entry, per In pattern: matched a generated file

	testFilesNeeded []bool // per TestFiles entry: the file fails rule 16 without it

	restricted restrictedUsage
}

func newUsage(t Tables) *usage {
	u := &usage{layers: make([]bool, len(t.Layers)), libs: make([][]bool, len(t.Libraries)),
		libTests: make([][]bool, len(t.Libraries)), libsBad: make([]bool, len(t.Libraries)),
		ctors: make([]bool, len(t.Constructors)), ctorKeys: map[string]bool{}}
	for i, l := range t.Libraries {
		u.libs[i] = make([]bool, len(l.In))
		u.libTests[i] = make([]bool, len(l.Tests))
	}
	u.configReaders = make([]bool, len(t.ConfigReaders))
	u.exits = make([][]bool, len(t.Exits))
	for i, e := range t.Exits {
		u.exits[i] = make([]bool, len(e.In))
	}
	u.panics = make([]bool, len(t.Panics))
	u.panicDecls = map[string]bool{}
	u.globalsExist = make([]bool, len(t.Globals))
	u.globalsNeeded = make([]bool, len(t.Globals))
	u.globalsChanged = make([]bool, len(t.Globals))
	u.setters = make([][]bool, len(t.Setters))
	for i, s := range t.Setters {
		u.setters[i] = make([]bool, len(s.In))
	}
	u.goroutines = make([]bool, len(t.Goroutines))
	u.goroutineDecls = map[string]bool{}
	u.generators = make([][]bool, len(t.Generators))
	for i, g := range t.Generators {
		u.generators[i] = make([]bool, len(g.In))
	}
	u.testFilesNeeded = make([]bool, len(t.TestFiles))
	u.restricted = newRestrictedUsage(t)
	return u
}

func (u *usage) stale(t Tables) []Violation {
	var vs []Violation
	for i, used := range u.layers {
		if !used {
			l := t.Layers[i]
			vs = append(vs, Violation{Rule: "1", Check: "layers",
				Msg: fmt.Sprintf("stale Layers entry %q → %s: it matches no package that is not test code", l.Pattern, l.Layer),
				Fix: "remove the entry, or fix its pattern"})
		}
	}
	for i, used := range u.ctors {
		if used {
			continue
		}
		e := t.Constructors[i]
		msg := fmt.Sprintf("stale Constructors entry %q: neither the constructor nor its struct type is used where rule 6 would refuse it", e.Key)
		if !u.ctorKeys[e.Key] {
			msg = fmt.Sprintf("stale Constructors entry %q: no such constructor", e.Key)
		}
		vs = append(vs, Violation{Rule: "6", Check: "composition", Msg: msg,
			Fix: "remove the entry; an exception does not outlive its reason"})
	}
	vs = append(vs, u.staleProcess(t)...)
	vs = append(vs, u.staleC5(t)...)
	vs = append(vs, u.staleRestricted(t)...)
	for i, pats := range u.libs {
		l := t.Libraries[i]
		if u.libsBad[i] || unloadedPath(u.modPath, l.Path) {
			continue // reported as wrong instead
		}
		for j, used := range pats {
			if !used {
				vs = append(vs, Violation{Rule: "8", Check: "libraries",
					Msg: fmt.Sprintf("stale Libraries entry %q: its In pattern %q allows no import", l.Path, l.In[j]),
					Fix: "remove the pattern (or the entry); an exception does not outlive its reason"})
			}
		}
		for j, used := range u.libTests[i] {
			if !used {
				vs = append(vs, Violation{Rule: "8", Check: "libraries",
					Msg: fmt.Sprintf("stale Libraries entry %q: its Tests pattern %q allows no import", l.Path, l.Tests[j]),
					Fix: "remove the pattern; an exception does not outlive its reason"})
			}
		}
	}
	return vs
}

// assignment is a package's layer and the Layers entry that gave it (-1 for
// a built-in layer).
type assignment struct {
	layer  string
	entry  int
	module int // index into Modules, or -1
}

// assignLayers puts every package that is not test code in its layer (rule 1).
func assignLayers(r *Repo, t Tables, u *usage) (map[string]assignment, []Violation) {
	asg := map[string]assignment{}
	var vs []Violation
	for _, p := range r.SortedPkgs() {
		if p.TestCode {
			continue
		}
		mod := moduleOf(t, p.Rel)
		builtin := ""
		switch {
		case engine.Under(p.Rel, "cmd"):
			builtin = layerCmd
		case mod >= 0 && p.Rel == t.Modules[mod].Dir:
			builtin = layerContract
		case mod >= 0 && p.Rel == t.Modules[mod].Dir+"/assembly":
			builtin = layerAssembly
		}
		var matched []int
		for i, l := range t.Layers {
			if engine.Match(l.Pattern, p.Rel) {
				matched = append(matched, i)
				u.layers[i] = true
			}
		}
		pos := pkgPos(r, p)
		switch {
		case builtin != "":
			for _, i := range matched {
				vs = append(vs, Violation{Rule: "1", Check: "layers", Pkg: p.Rel, Pos: pos,
					Msg: fmt.Sprintf("Layers pattern %q matches this package, which is in the built-in layer %s", t.Layers[i].Pattern, builtin),
					Fix: "narrow the pattern so it matches no cmd, contract or assembly package"})
			}
			asg[p.Rel] = assignment{layer: builtin, entry: -1, module: mod}
		case len(matched) == 0:
			vs = append(vs, Violation{Rule: "1", Check: "layers", Pkg: p.Rel, Pos: pos,
				Msg: "no Layers pattern matches this package, so it is in no layer",
				Fix: "move the package to where a layer's pattern matches it, or add a Layers entry with why"})
		case len(matched) > 1:
			vs = append(vs, Violation{Rule: "1", Check: "layers", Pkg: p.Rel, Pos: pos,
				Msg: fmt.Sprintf("%d Layers patterns match this package (%q and %q); a package is in exactly one layer",
					len(matched), t.Layers[matched[0]].Pattern, t.Layers[matched[1]].Pattern),
				Fix: "make the patterns disjoint"})
		default:
			asg[p.Rel] = assignment{layer: t.Layers[matched[0]].Layer, entry: matched[0], module: mod}
		}
	}
	return asg, vs
}

func moduleOf(t Tables, rel string) int {
	for i, m := range t.Modules {
		if engine.Under(rel, m.Dir) {
			return i
		}
	}
	return -1
}

func pkgPos(r *Repo, p *Package) string {
	for _, f := range p.Files {
		if !f.Test {
			return r.Pos(f.AST.Package)
		}
	}
	return ""
}

var tableLayers = map[string]bool{
	layerDomain: true, layerApp: true, layerAdapter: true, layerKernel: true,
	layerPlatform: true, layerWire: true, layerRoot: true,
}

// validateTables checks what can be checked without loading code.
func validateTables(t Tables) []Violation {
	var vs []Violation
	bad := func(rule, check, msg, fix string) {
		vs = append(vs, Violation{Rule: rule, Check: check, Msg: msg, Fix: fix})
	}
	for _, l := range t.Layers {
		if err := engine.ValidPattern(l.Pattern, false); err != nil {
			bad("1", "layers", "Layers: "+err.Error(), "fix the pattern")
		}
		switch {
		case builtinLayers[l.Layer]:
			bad("1", "layers", fmt.Sprintf("Layers entry %q names the built-in layer %s", l.Pattern, l.Layer),
				"remove it: cmd, contract and assembly packages get their layer without an entry")
		case !tableLayers[l.Layer]:
			bad("1", "layers", fmt.Sprintf("Layers entry %q names unknown layer %q", l.Pattern, l.Layer),
				"use domain, app, adapter, kernel, platform, wire or root")
		}
		if l.Why == "" {
			bad("tables", "tables", fmt.Sprintf("Layers entry %q has no Why", l.Pattern), "say why")
		}
	}
	for i, m := range t.Modules {
		if err := engine.ValidDir(m.Dir); err != nil {
			bad("2", "modules", "Modules: "+err.Error(), "give the module's directory")
		}
		if engine.Under(m.Dir, "cmd") {
			bad("2", "modules", fmt.Sprintf("module dir %q is under cmd/", m.Dir), "modules live outside cmd/")
		}
		for j, o := range t.Modules {
			if i == j {
				continue
			}
			if m.Dir == o.Dir && i < j {
				bad("2", "modules", fmt.Sprintf("module dir %q is listed twice", m.Dir), "list it once")
			}
			if m.Dir != o.Dir && engine.Under(o.Dir, m.Dir) {
				bad("2", "modules", fmt.Sprintf("module dir %q is nested inside module dir %q", o.Dir, m.Dir),
					"module directories do not nest")
			}
		}
		if m.Why == "" {
			bad("tables", "tables", fmt.Sprintf("Modules entry %q has no Why", m.Dir), "say why")
		}
	}
	vs = append(vs, validateLibraries(t)...)
	vs = append(vs, validateConstructors(t)...)
	vs = append(vs, validateLibraryFields(t)...)
	vs = append(vs, validateProcess(t)...)
	vs = append(vs, validateRestricted(t)...)
	for _, b := range t.Builds {
		if b.GOOS == "" || b.GOARCH == "" {
			bad("tables", "tables", "Builds entry without GOOS or GOARCH", "give both")
		}
		if b.Why == "" {
			bad("tables", "tables", fmt.Sprintf("Builds entry %s has no Why", engine.BuildName(b)), "say why")
		}
	}
	return vs
}
