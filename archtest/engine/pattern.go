package engine

import (
	"fmt"
	"strings"
)

// ValidPattern checks a pattern as rules.md Definitions give it.
func ValidPattern(p string, allowStar bool) error {
	switch {
	case p == "":
		return fmt.Errorf("empty pattern")
	case p == "*":
		if !allowStar {
			return fmt.Errorf("the pattern * is allowed only in Libraries")
		}
		return nil
	case p == ".":
		return nil
	case strings.HasPrefix(p, "./") || strings.HasPrefix(p, "/"):
		return fmt.Errorf("pattern %q: write it relative to the Go module root, without ./ or /", p)
	}
	elems := strings.Split(p, "/")
	for i, e := range elems {
		switch {
		case e == "":
			return fmt.Errorf("pattern %q has an empty path element", p)
		case e == "." || e == "..":
			return fmt.Errorf("pattern %q: %q is not a path element", p, e)
		case e == "...":
			if i != len(elems)-1 || i == 0 {
				return fmt.Errorf("pattern %q: \"...\" appears only as a trailing /... element", p)
			}
		case strings.Contains(e, "..."):
			return fmt.Errorf("pattern %q: \"...\" appears only as a trailing /... element", p)
		case strings.Contains(e, "*") && e != "*":
			return fmt.Errorf("pattern %q: * stands for a whole path element, never part of one", p)
		}
	}
	return nil
}

// Match reports whether pattern p matches the package at rel, a path relative
// to the Go module root ("." for the root package).
func Match(p, rel string) bool {
	if p == "*" {
		return true
	}
	if p == "." || rel == "." {
		return p == rel
	}
	pe := strings.Split(p, "/")
	re := strings.Split(rel, "/")
	if pe[len(pe)-1] == "..." {
		pe = pe[:len(pe)-1]
		if len(re) < len(pe) {
			return false
		}
		re = re[:len(pe)]
	} else if len(re) != len(pe) {
		return false
	}
	for i := range pe {
		if pe[i] != "*" && pe[i] != re[i] {
			return false
		}
	}
	return true
}

// ValidDir checks a Modules Dir: an exact path, no pattern.
func ValidDir(d string) error {
	if d == "" || d == "." || strings.Contains(d, "*") || strings.Contains(d, "...") {
		return fmt.Errorf("module dir %q: give an exact directory, not a pattern or the root", d)
	}
	return ValidPattern(d, false)
}

// Under reports whether rel is dir or inside it.
func Under(rel, dir string) bool {
	return rel == dir || strings.HasPrefix(rel, dir+"/")
}
