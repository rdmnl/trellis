package checks

import (
	"fmt"
	"go/types"
)

// marshalPairs are the method pairs that make a marshal pair (rule 4 (data test)).
var marshalPairs = [][2]string{
	{"MarshalJSON", "UnmarshalJSON"},
	{"MarshalText", "UnmarshalText"},
	{"MarshalBinary", "UnmarshalBinary"},
}

// marshalMethods are every method of a marshal pair.
var marshalMethods = map[string]bool{
	"MarshalJSON": true, "UnmarshalJSON": true, "MarshalText": true,
	"UnmarshalText": true, "MarshalBinary": true, "UnmarshalBinary": true,
}

var errorType = types.Universe.Lookup("error").Type()

// declaredMethods are the names of the methods declared with n (T or *T) as
// receiver, not promoted.
func declaredMethods(n *types.Named) map[string]bool {
	n = n.Origin()
	out := map[string]bool{}
	for i := 0; i < n.NumMethods(); i++ {
		out[n.Method(i).Name()] = true
	}
	return out
}

// hasMarshalPair reports whether t is a named type with a marshal pair, or
// only with the Text pair when textOnly is set.
func hasMarshalPair(t types.Type, textOnly bool) bool {
	n, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}
	ms := declaredMethods(n)
	for _, p := range marshalPairs {
		if textOnly && p[0] != "MarshalText" {
			continue
		}
		if ms[p[0]] && ms[p[1]] {
			return true
		}
	}
	return false
}

// implementsError reports whether T or *T implements error.
func implementsError(t types.Type) bool {
	it := errorType.Underlying().(*types.Interface)
	return types.Implements(t, it) || types.Implements(types.NewPointer(t), it)
}

// dataTest is rule 4 (data test)'s data test. It returns "" when t passes, or why it
// fails, naming where on the walk the failure is.
func dataTest(t types.Type) string {
	return walkData(t, nil, typeString(t))
}

func walkData(t types.Type, path []types.Type, where string) string {
	t = types.Unalias(t)
	if _, ok := t.(*types.TypeParam); ok {
		return ""
	}
	for _, p := range path {
		if types.Identical(p, t) {
			return ""
		}
	}
	path = append(path, t)

	if hasMarshalPair(t, false) {
		return ""
	}
	u := t.Underlying()
	switch u := u.(type) {
	case *types.Chan:
		return where + " is a chan"
	case *types.Signature:
		return where + " is a func"
	case *types.Interface:
		return where + " is an interface"
	case *types.Basic:
		switch {
		case u.Kind() == types.UnsafePointer:
			return where + " is an unsafe.Pointer"
		case u.Info()&types.IsComplex != 0:
			return where + " is a complex number"
		}
		return ""
	case *types.Struct:
		if m := promotedMarshal(t); m != "" {
			return fmt.Sprintf("%s gets %s through an embedded field, so an encoder would use it and drop the other fields", where, m)
		}
		for i := 0; i < u.NumFields(); i++ {
			if f := u.Field(i); !f.Exported() {
				return fmt.Sprintf("%s has the unexported field %s", where, f.Name())
			}
		}
		for i := 0; i < u.NumFields(); i++ {
			f := u.Field(i)
			if types.Identical(f.Type(), errorType) && implementsError(t) {
				continue
			}
			if why := walkData(f.Type(), path, where+"."+f.Name()); why != "" {
				return why
			}
		}
		return ""
	case *types.Map:
		k := types.Unalias(u.Key())
		kb, isBasic := k.Underlying().(*types.Basic)
		stringOrInteger := isBasic && kb.Info()&(types.IsString|types.IsInteger) != 0
		if !stringOrInteger && !hasMarshalPair(k, true) {
			return fmt.Sprintf("%s is a map whose key %s is neither a string or integer kind nor has MarshalText and UnmarshalText", where, typeString(k))
		}
		if why := walkData(u.Key(), path, where+" key"); why != "" {
			return why
		}
		return walkData(u.Elem(), path, where+" value")
	case *types.Pointer:
		return walkData(u.Elem(), path, where)
	case *types.Slice:
		return walkData(u.Elem(), path, where+"[]")
	case *types.Array:
		return walkData(u.Elem(), path, where+"[]")
	}
	return ""
}

// promotedMarshal returns a marshal method that the method set of struct
// type t (T or *T) gets through an embedded field, or "".
func promotedMarshal(t types.Type) string {
	for _, typ := range []types.Type{t, types.NewPointer(t)} {
		ms := types.NewMethodSet(typ)
		for i := 0; i < ms.Len(); i++ {
			sel := ms.At(i)
			if marshalMethods[sel.Obj().Name()] && len(sel.Index()) > 1 {
				return sel.Obj().Name()
			}
		}
	}
	return ""
}

// typeString prints t with package paths shortened to their last element.
func typeString(t types.Type) string {
	return types.TypeString(t, func(p *types.Package) string { return p.Name() })
}
