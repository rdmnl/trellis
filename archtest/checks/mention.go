package checks

import "go/types"

// mentions calls fn for every named type t mentions, as rules.md
// Definitions give "Mention": through signatures, field types, embedded
// types, type arguments and constraints, stopping at each named type.
// Aliases stand for the type they denote.
func mentions(t types.Type, fn func(*types.Named)) {
	walkMentions(t, fn, map[types.Type]bool{})
}

func walkMentions(t types.Type, fn func(*types.Named), seen map[types.Type]bool) {
	if t == nil || seen[t] {
		return
	}
	seen[t] = true
	switch t := t.(type) {
	case *types.Alias:
		walkMentions(types.Unalias(t), fn, seen)
	case *types.Named:
		fn(t)
		if args := t.TypeArgs(); args != nil {
			for i := 0; i < args.Len(); i++ {
				walkMentions(args.At(i), fn, seen)
			}
		}
	case *types.Pointer:
		walkMentions(t.Elem(), fn, seen)
	case *types.Slice:
		walkMentions(t.Elem(), fn, seen)
	case *types.Array:
		walkMentions(t.Elem(), fn, seen)
	case *types.Chan:
		walkMentions(t.Elem(), fn, seen)
	case *types.Map:
		walkMentions(t.Key(), fn, seen)
		walkMentions(t.Elem(), fn, seen)
	case *types.Signature:
		if tps := t.TypeParams(); tps != nil {
			for i := 0; i < tps.Len(); i++ {
				walkMentions(tps.At(i).Constraint(), fn, seen)
			}
		}
		walkMentions(t.Params(), fn, seen)
		walkMentions(t.Results(), fn, seen)
	case *types.Tuple:
		if t == nil {
			return
		}
		for i := 0; i < t.Len(); i++ {
			walkMentions(t.At(i).Type(), fn, seen)
		}
	case *types.Struct:
		for i := 0; i < t.NumFields(); i++ {
			walkMentions(t.Field(i).Type(), fn, seen)
		}
	case *types.Interface:
		for i := 0; i < t.NumExplicitMethods(); i++ {
			walkMentions(t.ExplicitMethod(i).Type(), fn, seen)
		}
		for i := 0; i < t.NumEmbeddeds(); i++ {
			walkMentions(t.EmbeddedType(i), fn, seen)
		}
	case *types.Union:
		for i := 0; i < t.Len(); i++ {
			walkMentions(t.Term(i).Type(), fn, seen)
		}
	case *types.TypeParam:
		walkMentions(t.Constraint(), fn, seen)
	}
}

// typeParamsOf walks the constraints of a named type's type parameters.
func typeParamConstraints(n *types.Named, fn func(*types.Named)) {
	tps := n.TypeParams()
	if tps == nil {
		return
	}
	for i := 0; i < tps.Len(); i++ {
		mentions(tps.At(i).Constraint(), fn)
	}
}
