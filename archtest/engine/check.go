package engine

// Check is a repository's own check (rules.md: "A repository may add stricter
// checks of its own, built on the same engine"). It runs once per build, after
// the shared checks, on the Go module as that build loads it, and returns
// what it finds; a finding found in several builds is reported once. Its
// findings name their own Rule and Check (rules.md's numbers are the shared
// rules'), and say what to do in Fix.
//
//	func noSQLInHandlers(r *engine.Repo) []engine.Violation {
//		var vs []engine.Violation
//		for _, p := range r.SortedPkgs() {
//			if p.Layer != "adapter" || path.Base(p.Rel) != "httpapi" {
//				continue
//			}
//			for _, f := range p.NonTestFiles() {
//				for _, is := range f.ImportPaths() {
//					if is.Path == "database/sql" {
//						vs = append(vs, engine.Violation{Rule: "orders-1", Check: "handlers",
//							Pkg: p.Rel, Pos: r.Pos(is.Pos),
//							Msg: "an HTTP adapter imports database/sql", Fix: "call the app"})
//					}
//				}
//			}
//		}
//		return vs
//	}
type Check func(r *Repo) []Violation
