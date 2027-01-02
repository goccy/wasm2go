package codegen

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"

	"github.com/goccy/wasm2go/internal/lower"
	"github.com/goccy/wasm2go/internal/wasm"
)

// Function references at the border of an instance.
//
// Inside of an instance a reference to one of its functions is the translated
// function, a func(*Module, params) results. Outside it is a *funcRef, whose
// method Func returns the function bound to the instance, a
// func(params) results: the host and other instances call that. leaveRef makes
// the one of the other where a reference leaves the instance, and enterRef
// where it comes back.
//
// A reference to a function of others is a *funcRef of their package, or a
// func(params) results of the host. It stays what it is inside of the instance,
// and callee makes a func(*Module, params) results of it where a call finds it
// in a table.

// mayBeFunc reports whether a value of type typ can be a function: a funcref,
// or a typed reference, which is either a function or a value of the host.
func mayBeFunc(typ wasm.ValType) bool { return typ == wasm.ValFuncref || typ.IsTypedRef() }

// hasTypedRef reports whether a function of type ft takes or returns a typed
// reference. Whether that is a function is not known, so it cannot leave or
// enter the instance.
func hasTypedRef(ft wasm.FuncType) bool {
	return slices.ContainsFunc(slices.Concat(ft.Params, ft.Results), wasm.ValType.IsTypedRef)
}

// findFuncrefs sets t.funcrefsLeave and t.funcrefsEnter. A funcref leaves the
// instance or enters it by an export that the host can call, by an import that
// a function of the output uses, and by the functions whose references leave.
func (t *translator) findFuncrefs() error {
	cross := func(leave, enter []wasm.ValType) {
		t.funcrefsLeave = t.funcrefsLeave || slices.ContainsFunc(leave, mayBeFunc)
		t.funcrefsEnter = t.funcrefsEnter || slices.ContainsFunc(enter, mayBeFunc)
	}
	for _, exp := range t.mod.Exports {
		if t.opts.EntryExports != nil && !slices.Contains(t.opts.EntryExports, exp.Name) {
			continue
		}
		switch exp.Kind {
		case wasm.ExportFunc:
			if exp.Index >= t.mod.NumImportedFuncs && t.funcReachable(exp.Index) { // else see hostCall
				ft := t.mod.FuncTypeOf(exp.Index)
				cross(ft.Results, ft.Params)
			}
		case wasm.ExportGlobal:
			// It has an accessor only if it is an entry export.
			if exp.Index >= t.mod.NumImportedGlobals && t.opts.EntryExports != nil {
				cross([]wasm.ValType{t.mod.Globals[exp.Index-t.mod.NumImportedGlobals].Type.Type}, nil)
			}
		}
	}
	for _, g := range t.importedGlobals {
		typ := []wasm.ValType{g.Global.Type}
		cross(nil, typ)
		if g.Global.Mutable {
			cross(typ, nil)
		}
	}
	for _, tab := range t.mod.TableSpace() {
		if tab.Shared {
			typ := []wasm.ValType{tab.ElemType}
			cross(typ, typ)
		}
	}

	if slices.ContainsFunc(t.mod.Imports, func(imp wasm.Import) bool {
		if imp.Kind != wasm.ImportFunc {
			return false
		}
		ft := t.mod.Types[imp.TypeIdx]
		return slices.ContainsFunc(slices.Concat(ft.Params, ft.Results), mayBeFunc)
	}) {
		used, err := t.usedFuncs()
		if err != nil {
			return err
		}
		for _, funcIdx := range used {
			imp, ok := t.mod.FuncImport(funcIdx)
			if !ok {
				continue
			}
			ft := t.mod.Types[imp.TypeIdx]
			if hasTypedRef(ft) {
				return fmt.Errorf("import %q %q: a typed reference as parameter or result is not supported", imp.Module, imp.Name)
			}
			cross(ft.Params, ft.Results)
		}
	}

	if t.funcrefsLeave {
		for i := range t.mod.Functions {
			cross(nil, t.mod.FuncTypeOf(t.mod.NumImportedFuncs+uint32(i)).Params)
		}
	}
	return nil
}

// usedFuncs returns the indexes of the functions, imported ones included, that
// the element segments, the initial values of the globals and the code of the
// output name.
func (t *translator) usedFuncs() ([]uint32, error) {
	var used []uint32
	for _, seg := range t.mod.Elements {
		used = append(used, seg.FuncIdxs...)
	}
	for _, g := range t.mod.Globals {
		if funcIdx, ok := g.InitFunc(); ok {
			used = append(used, funcIdx)
		}
	}
	for i, fn := range t.mod.Functions {
		if !t.funcReachable(t.mod.NumImportedFuncs + uint32(i)) {
			continue
		}
		funcs, err := scanDirectCalls(fn.Body, t.mod.NumImportedFuncs)
		if err != nil {
			return nil, err
		}
		used = append(used, funcs...)
	}
	return used, nil
}

// callsOthers reports whether a call through a table can find a function of
// others there. A function with such a call keeps its Go body: assembly has no
// names for generic functions such as callee.
func (t *translator) callsOthers() bool { return t.funcrefsEnter && lower.ChangesTables(t.mod) }

// callee returns the expression of the function that a call of type typeIdx
// makes through elem, an element of the table at the given table index. It
// panics if elem is no function of that type.
func (t *translator) callee(table uint32, elem ast.Expr, typeIdx uint32) ast.Expr {
	typ := t.funcSignatureUnnamed(t.mod.Types[typeIdx], true)
	if !t.callsOthers() {
		return &ast.TypeAssertExpr{X: elem, Type: typ}
	}
	return &ast.CallExpr{Fun: &ast.IndexExpr{X: t.refFunc("callee"), Index: typ}, Args: []ast.Expr{t.fromTable(table, elem)}}
}

// leave returns the expression of e, a value of type typ, as others than the
// instance have it, and enter that of one they give it.
func (t *translator) leave(e ast.Expr, typ wasm.ValType) ast.Expr {
	return t.convertRef("leaveRef", e, typ)
}

func (t *translator) enter(e ast.Expr, typ wasm.ValType) ast.Expr {
	return t.convertRef("enterRef", e, typ)
}

func (t *translator) convertRef(fn string, e ast.Expr, typ wasm.ValType) ast.Expr {
	if typ != wasm.ValFuncref {
		return e
	}
	return &ast.CallExpr{Fun: t.refFunc(fn), Args: []ast.Expr{newID("m"), e}}
}

// refFunc names one of the functions of emitRefFuncs.
func (t *translator) refFunc(name string) ast.Expr { return t.baseRef(t.fieldName(name)) }

// returnCall returns the statements that return the results of call, a call of
// a function of type ft, each one converted, after those of trap.
func returnCall(call ast.Expr, ft wasm.FuncType, trap []ast.Stmt, convert func(ast.Expr, wasm.ValType) ast.Expr) []ast.Stmt {
	switch {
	case len(ft.Results) == 0:
		return append([]ast.Stmt{&ast.ExprStmt{X: call}}, trap...)
	case trap == nil && len(ft.Results) == 1:
		return []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{convert(call, ft.Results[0])}}}
	case trap == nil && !slices.Contains(ft.Results, wasm.ValFuncref):
		return []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{call}}}
	}
	var vars, results []ast.Expr
	for i, typ := range ft.Results {
		v := newID(fmt.Sprintf("r%d", i))
		vars, results = append(vars, v), append(results, convert(v, typ))
	}
	stmts := append([]ast.Stmt{&ast.AssignStmt{Tok: token.DEFINE, Lhs: vars, Rhs: []ast.Expr{call}}}, trap...)
	return append(stmts, &ast.ReturnStmt{Results: results})
}

// emitRefFuncs emits, into the package of the Module, the type and the
// functions that convert references, if any crosses the border.
func (t *translator) emitRefFuncs() ([]ast.Decl, error) {
	if !t.funcrefsLeave && !t.funcrefsEnter {
		return nil, nil
	}
	src := fmt.Sprintf(`package p

// %[1]s is a function of m as others than m have it.
type %[1]s struct {
	m     *Module
	f     any // the translated function
	bound any // f as a function of its parameters without m
}

// Func returns the function: a func with the parameters and the results of the
// WebAssembly function.
func (f *%[1]s) Func() any { return f.bound }

// %[2]s returns v, a funcref that others give m, as m has it.
func %[2]s(m *Module, v any) any {
	if f, ok := v.(*%[1]s); ok && f.m == m {
		return f.f
	}
	return v
}

// %[3]s returns v, a funcref of m, as others have it.
func %[3]s(m *Module, v any) any {
	return v
}

// %[4]s returns the function v for a call of type F.
func %[4]s[F any](v any) F {
	if f, ok := v.(F); ok {
		return f
	}
	return foreignFunc(v).(F)
}

// foreignFunc returns the function v of others as a function that m calls. Any
// other value is returned as it is.
func foreignFunc(v any) any {
	if f, ok := v.(interface{ Func() any }); ok {
		v = f.Func()
	}
	return v
}

// %[5]s is tableCopy with each element converted for m.
func %[5]s(m *Module, convert func(*Module, any) any, dst []any, d uint32, src []any, s, n uint32) {
	%[6]s(dst, d, src, s, n)
	for i, v := range dst[d:][:n] {
		dst[d:][i] = convert(m, v)
	}
}
`, t.fieldName("funcRef"), t.fieldName("enterRef"), t.fieldName("leaveRef"), t.fieldName("callee"), t.fieldName("copyRefs"), t.fieldName("tableCopy"))
	f, err := parser.ParseFile(t.fset, "refs.go", src, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("wasm2go: emitting the functions for references: %w", err)
	}

	var leaving, foreign []ast.Stmt // a case for each type of function
	for _, ft := range goFuncTypes(t.mod.Types) {
		var given, passed []ast.Expr
		for i, typ := range ft.Params {
			l := newID(fmt.Sprintf("l%d", i))
			given, passed = append(given, t.enter(l, typ)), append(passed, t.leave(l, typ))
		}
		var trap []ast.Stmt
		if t.throwSet.AnyThrows() {
			trap = []ast.Stmt{t.trapPending()}
		}
		call := &ast.CallExpr{Fun: newID("f"), Args: append([]ast.Expr{newID("m")}, given...)}
		leaving = append(leaving, &ast.CaseClause{
			List: []ast.Expr{t.funcSignatureUnnamed(ft, true)},
			Body: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{&ast.UnaryExpr{Op: token.AND, X: &ast.CompositeLit{
				Type: newID(t.fieldName("funcRef")),
				Elts: []ast.Expr{newID("m"), newID("v"), &ast.FuncLit{
					Type: t.funcSignature(ft, false),
					Body: &ast.BlockStmt{List: append(t.propagatingEntryStmts(), returnCall(call, ft, trap, t.leave)...)},
				}},
			}}}}},
		})
		body := append(t.takeFromTable(), returnCall(&ast.CallExpr{Fun: newID("f"), Args: passed}, ft, nil, t.enter)...)
		if t.tailNodes() != nil {
			body = append([]ast.Stmt{t.setTailCall(0)}, body...) // see tailPrologue
		}
		foreign = append(foreign, &ast.CaseClause{
			List: []ast.Expr{t.funcSignatureUnnamed(ft, false)},
			Body: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{
				&ast.FuncLit{Type: t.funcSignature(ft, true), Body: &ast.BlockStmt{List: body}},
			}}},
		})
	}
	// convertIn puts `switch f := v.(type) { cases }` before the last statement
	// of fn.
	convertIn := func(fn ast.Decl, cases []ast.Stmt) {
		if len(cases) == 0 { // Go refuses an f that no case uses
			return
		}
		body := fn.(*ast.FuncDecl).Body
		body.List = slices.Insert(body.List, len(body.List)-1, ast.Stmt(&ast.TypeSwitchStmt{
			Assign: &ast.AssignStmt{Tok: token.DEFINE, Lhs: []ast.Expr{newID("f")}, Rhs: []ast.Expr{&ast.TypeAssertExpr{X: newID("v")}}},
			Body:   &ast.BlockStmt{List: cases},
		}))
	}
	convertIn(f.Decls[3], leaving)
	if !t.callsOthers() {
		return f.Decls[:4], nil
	}
	convertIn(f.Decls[5], foreign)
	if !t.sharesFuncTable() {
		return f.Decls[:6], nil
	}
	return f.Decls, nil
}

// goFuncTypes returns types without those that are one with another in the
// output, where every reference is an any. The one that is left has a funcref
// wherever one of them may have a function.
func goFuncTypes(types []wasm.FuncType) []wasm.FuncType {
	same := func(a, b wasm.ValType) bool { return a == b || a.IsRef() && b.IsRef() }
	merge := func(into, from []wasm.ValType) {
		for i, typ := range from {
			if mayBeFunc(typ) {
				into[i] = wasm.ValFuncref
			}
		}
	}
	var out []wasm.FuncType
	for _, ft := range types {
		i := slices.IndexFunc(out, func(other wasm.FuncType) bool {
			return slices.EqualFunc(ft.Params, other.Params, same) && slices.EqualFunc(ft.Results, other.Results, same)
		})
		if i < 0 {
			i = len(out)
			out = append(out, wasm.FuncType{Params: slices.Clone(ft.Params), Results: slices.Clone(ft.Results)})
		}
		merge(out[i].Params, ft.Params)
		merge(out[i].Results, ft.Results)
	}
	return out
}
