package checks

import (
	"go/ast"
	"go/token"
	"go/types"
)

// site is one place where a value of type src meets type target: it is
// assigned, passed, returned, sent or stored where target is expected,
// converted to target explicitly, or type-asserted to target (rules.md
// Definitions, "Conversion"). expr is the expression that gives the value;
// for a multi-valued call it is the call, and src is one of its results.
type site struct {
	expr   ast.Expr
	src    types.Type
	target types.Type
	how    string // assigned, passed, returned, sent, stored, converted, used as a map key, type-asserted, type-switched
}

func (s site) assertion() bool { return s.how == "type-asserted" || s.how == "type-switched" }

// conversion reports whether the site converts its value: a type assertion
// always does; otherwise the types differ and the value is not the untyped
// nil.
func (s site) conversion() bool {
	if s.assertion() {
		return true
	}
	return !isUntypedNil(s.src) && !types.Identical(s.src, s.target)
}

func isUntypedNil(t types.Type) bool {
	b, ok := t.(*types.Basic)
	return ok && b.Kind() == types.UntypedNil
}

// sites calls fn for every site in f.
func sites(f *File, fn func(site)) {
	info := f.Info
	if info == nil {
		return
	}
	emit := func(e ast.Expr, src, target types.Type, how string) {
		if e == nil || src == nil || target == nil {
			return
		}
		fn(site{expr: e, src: src, target: target, how: how})
	}
	// pair matches values to the types they meet, a single multi-valued
	// value spreading over several targets.
	pair := func(values []ast.Expr, targets []types.Type, how string) {
		if len(values) == 1 && len(targets) > 1 {
			if tup, ok := info.TypeOf(values[0]).(*types.Tuple); ok {
				for i := 0; i < tup.Len() && i < len(targets); i++ {
					emit(values[0], tup.At(i).Type(), targets[i], how)
				}
			}
			return
		}
		for i, v := range values {
			if i < len(targets) {
				emit(v, info.TypeOf(v), targets[i], how)
			}
		}
	}

	var sigs []*types.Signature
	var stack []ast.Node
	ast.Inspect(f.AST, func(n ast.Node) bool {
		if n == nil {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			switch top.(type) {
			case *ast.FuncDecl, *ast.FuncLit:
				sigs = sigs[:len(sigs)-1]
			}
			return true
		}
		stack = append(stack, n)
		switch n := n.(type) {
		case *ast.FuncDecl:
			var sig *types.Signature
			if obj, ok := info.Defs[n.Name].(*types.Func); ok {
				sig, _ = obj.Type().(*types.Signature)
			}
			sigs = append(sigs, sig)
		case *ast.FuncLit:
			sig, _ := info.TypeOf(n).(*types.Signature)
			sigs = append(sigs, sig)
		case *ast.AssignStmt:
			if n.Tok != token.ASSIGN && n.Tok != token.DEFINE {
				return true // op=: arithmetic on basic types
			}
			targets := make([]types.Type, len(n.Lhs))
			for i, l := range n.Lhs {
				if id, ok := l.(*ast.Ident); ok && id.Name == "_" {
					continue
				}
				targets[i] = info.TypeOf(l)
			}
			pair(n.Rhs, targets, "assigned")
		case *ast.ValueSpec:
			if n.Type == nil {
				return true
			}
			targets := make([]types.Type, len(n.Names))
			for i, id := range n.Names {
				if id.Name != "_" {
					if obj := info.Defs[id]; obj != nil {
						targets[i] = obj.Type()
					}
				} else {
					targets[i] = info.TypeOf(n.Type)
				}
			}
			pair(n.Values, targets, "assigned")
		case *ast.RangeStmt:
			if n.Tok != token.ASSIGN {
				return true // := gives each variable its element's own type
			}
			key, value := rangeTypes(info.TypeOf(n.X))
			for _, v := range []struct {
				to  ast.Expr
				src types.Type
			}{{n.Key, key}, {n.Value, value}} {
				if id, ok := v.to.(*ast.Ident); v.to == nil || ok && id.Name == "_" {
					continue
				}
				emit(n.X, v.src, info.TypeOf(v.to), "assigned")
			}
		case *ast.ReturnStmt:
			if len(sigs) == 0 || sigs[len(sigs)-1] == nil || len(n.Results) == 0 {
				return true
			}
			res := sigs[len(sigs)-1].Results()
			targets := make([]types.Type, res.Len())
			for i := range targets {
				targets[i] = res.At(i).Type()
			}
			pair(n.Results, targets, "returned")
		case *ast.SendStmt:
			if ch, ok := coreType(info.TypeOf(n.Chan)).(*types.Chan); ok {
				emit(n.Value, info.TypeOf(n.Value), ch.Elem(), "sent")
			}
		case *ast.CallExpr:
			callSites(info, n, emit, pair)
		case *ast.CompositeLit:
			litSites(info, n, emit)
		case *ast.IndexExpr:
			if m, ok := coreType(info.TypeOf(n.X)).(*types.Map); ok {
				emit(n.Index, info.TypeOf(n.Index), m.Key(), "used as a map key")
			}
		case *ast.TypeAssertExpr:
			if n.Type != nil {
				emit(n.X, info.TypeOf(n.X), info.TypeOf(n.Type), "type-asserted")
			}
		case *ast.TypeSwitchStmt:
			var x ast.Expr
			switch a := n.Assign.(type) {
			case *ast.ExprStmt:
				if ta, ok := a.X.(*ast.TypeAssertExpr); ok {
					x = ta.X
				}
			case *ast.AssignStmt:
				if len(a.Rhs) == 1 {
					if ta, ok := a.Rhs[0].(*ast.TypeAssertExpr); ok {
						x = ta.X
					}
				}
			}
			if x == nil {
				return true
			}
			for _, st := range n.Body.List {
				cc, ok := st.(*ast.CaseClause)
				if !ok {
					continue
				}
				for _, e := range cc.List {
					if tv := info.Types[e]; tv.IsNil() || !tv.IsType() {
						continue
					}
					emit(x, info.TypeOf(x), info.TypeOf(e), "type-switched")
				}
			}
		}
		return true
	})
}

// rangeTypes are the types of the values a range over a value of type t
// gives, nil for one it does not give. An integer's is left out: no
// interface is among them.
func rangeTypes(t types.Type) (key, value types.Type) {
	u := coreType(t)
	if p, ok := u.(*types.Pointer); ok { // to an array
		u = coreType(p.Elem())
	}
	switch u := u.(type) {
	case *types.Slice:
		return types.Typ[types.Int], u.Elem()
	case *types.Array:
		return types.Typ[types.Int], u.Elem()
	case *types.Map:
		return u.Key(), u.Elem()
	case *types.Chan:
		return u.Elem(), nil
	case *types.Signature: // func(yield func(K, V) bool)
		if u.Params().Len() != 1 {
			return nil, nil
		}
		yield, ok := coreType(u.Params().At(0).Type()).(*types.Signature)
		if !ok {
			return nil, nil
		}
		if yield.Params().Len() > 0 {
			key = yield.Params().At(0).Type()
		}
		if yield.Params().Len() > 1 {
			value = yield.Params().At(1).Type()
		}
	}
	return key, value
}

// callSites emits the sites of a call: an explicit conversion, the
// arguments of a function or method, and the elements append stores.
func callSites(info *types.Info, call *ast.CallExpr, emit func(ast.Expr, types.Type, types.Type, string), pair func([]ast.Expr, []types.Type, string)) {
	tv := info.Types[call.Fun]
	if tv.IsType() {
		if len(call.Args) == 1 {
			emit(call.Args[0], info.TypeOf(call.Args[0]), tv.Type, "converted")
		}
		return
	}
	if tv.IsBuiltin() {
		if id, ok := unparen(call.Fun).(*ast.Ident); ok && id.Name == "append" && len(call.Args) > 1 && !call.Ellipsis.IsValid() {
			if s, ok := coreType(info.TypeOf(call.Args[0])).(*types.Slice); ok {
				for _, a := range call.Args[1:] {
					emit(a, info.TypeOf(a), s.Elem(), "stored")
				}
			}
		}
		return
	}
	sig, ok := coreType(tv.Type).(*types.Signature)
	if !ok {
		return
	}
	n := len(call.Args)
	if n == 1 {
		if tup, ok := info.TypeOf(call.Args[0]).(*types.Tuple); ok {
			n = tup.Len()
		}
	}
	params := sig.Params()
	targets := make([]types.Type, 0, n)
	for i := 0; i < n; i++ {
		switch {
		case sig.Variadic() && i >= params.Len()-1 && !call.Ellipsis.IsValid():
			if s, ok := params.At(params.Len() - 1).Type().(*types.Slice); ok {
				targets = append(targets, s.Elem())
			}
		case i < params.Len():
			targets = append(targets, params.At(i).Type())
		}
	}
	pair(call.Args, targets, "passed")
}

// litSites emits the elements a composite literal stores.
func litSites(info *types.Info, lit *ast.CompositeLit, emit func(ast.Expr, types.Type, types.Type, string)) {
	t := info.TypeOf(lit)
	if t == nil {
		return
	}
	if p, ok := coreType(t).(*types.Pointer); ok { // &T{} elided in a literal of *T
		t = p.Elem()
	}
	switch u := coreType(t).(type) {
	case *types.Struct:
		for i, el := range lit.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				if id, ok := kv.Key.(*ast.Ident); ok {
					for j := 0; j < u.NumFields(); j++ {
						if u.Field(j).Name() == id.Name {
							emit(kv.Value, info.TypeOf(kv.Value), u.Field(j).Type(), "stored")
						}
					}
				}
				continue
			}
			if i < u.NumFields() {
				emit(el, info.TypeOf(el), u.Field(i).Type(), "stored")
			}
		}
	case *types.Slice:
		elemSites(info, lit, nil, u.Elem(), emit)
	case *types.Array:
		elemSites(info, lit, nil, u.Elem(), emit)
	case *types.Map:
		elemSites(info, lit, u.Key(), u.Elem(), emit)
	}
}

func elemSites(info *types.Info, lit *ast.CompositeLit, key, elem types.Type, emit func(ast.Expr, types.Type, types.Type, string)) {
	for _, el := range lit.Elts {
		v := el
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			v = kv.Value
			if key != nil {
				emit(kv.Key, info.TypeOf(kv.Key), key, "used as a map key")
			}
		}
		if _, ok := v.(*ast.CompositeLit); ok && info.TypeOf(v) != nil && types.Identical(info.TypeOf(v), elem) {
			continue // an elided literal of the element type itself
		}
		emit(v, info.TypeOf(v), elem, "stored")
	}
}

// coreType is t's underlying type, or nil for a type parameter.
func coreType(t types.Type) types.Type {
	if t == nil {
		return nil
	}
	if _, ok := types.Unalias(t).(*types.TypeParam); ok {
		return nil
	}
	return t.Underlying()
}

func unparen(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}
