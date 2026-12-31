package codegen

import (
	"fmt"
	"go/ast"
	"go/token"
	"slices"

	"github.com/goccy/wasm2go/internal/lower"
	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/wasm"
)

// Recorded tail calls (see internal/lower/tailcall.go).
//
// A function f of a cycle of tail calls returns with the next call recorded in
// the Module: where it leads in tailCall, its operands in tailArgs. The loop
// that makes the recorded calls is started by the first call of f, which is
// recorded like the others:
//
//	func f(m *Module, l0 int32) int32 {
//		if m.tailCall == 0 {
//			m.tailArgs[0] = uint64(uint32(l0))
//			m.tailCall = 3
//			return tailCalls0(m)
//		}
//		m.tailCall = 0
//		...
//	}
//
// The loop, tailCalls<n>, ends when a function returns with no call recorded;
// n is the first type with its results. It leaves tailCall set as it calls,
// which is how f knows that it has to run its body. A function that is in no
// cycle but in a table, where the loop may find it, only resets tailCall.

// tailNodes returns the nodes that recorded calls lead to, as lower.TailCalls
// numbers them. In tailCall they count from 1.
func (t *translator) tailNodes() []uint32 {
	var out []uint32
	for node, cycle := range lower.TailCallsOf(t.mod).Cycle {
		if cycle != 0 {
			out = append(out, uint32(node))
		}
	}
	return out
}

// tailReached reports whether the loop of the recorded calls may call the
// defined function funcIdx.
func (t *translator) tailReached(funcIdx uint32) bool {
	return lower.TailCallsOf(t.mod).Reached[funcIdx-t.mod.NumImportedFuncs]
}

// tailOperands returns the results of the calls that lead to node, and the
// types of their operands: the parameters and, for a call through a table, the
// index.
func (t *translator) tailOperands(node uint32) (operands, results []wasm.ValType) {
	nFuncs := uint32(len(t.mod.Functions))
	if node < nFuncs {
		ft := t.mod.FuncTypeOf(t.mod.NumImportedFuncs + node)
		return ft.Params, ft.Results
	}
	ft := t.mod.Types[lower.TailCallsOf(t.mod).Indirect[node-nFuncs].Type]
	return append(slices.Clone(ft.Params), wasm.ValI32), ft.Results
}

// tailSlots returns the places of operands, and how many elements they take of
// tailArgs, where a number has one and a vector two, and of tailRefs.
func (t *translator) tailSlots(operands []wasm.ValType) (slots []ast.Expr, n, refs int64) {
	args := t.fieldRef("tailArgs")
	for _, typ := range operands {
		if typ.IsRef() {
			slots = append(slots, &ast.IndexExpr{X: t.fieldRef("tailRefs"), Index: intLit(refs)})
			refs++
			continue
		}
		if typ == wasm.ValV128 {
			slots = append(slots, &ast.StarExpr{X: &ast.CallExpr{
				Fun:  &ast.ParenExpr{X: &ast.StarExpr{X: goTypeOf(typ)}},
				Args: []ast.Expr{&ast.SliceExpr{X: args, Low: intLit(n), High: intLit(n + 2)}},
			}})
			n += 2
			continue
		}
		slots = append(slots, &ast.IndexExpr{X: args, Index: intLit(n)})
		n++
	}
	return slots, n, refs
}

// tailFields returns the fields of the Module that hold a recorded call.
func (t *translator) tailFields() []*ast.Field {
	nodes := t.tailNodes()
	if nodes == nil {
		return nil
	}
	size, refSize := int64(0), int64(0)
	for _, node := range nodes {
		operands, _ := t.tailOperands(node)
		_, n, refs := t.tailSlots(operands)
		size, refSize = max(size, n), max(refSize, refs)
	}
	fields := []*ast.Field{
		{Names: []*ast.Ident{newID(t.fieldName("tailCall"))}, Type: newID("uint32")},
		{Names: []*ast.Ident{newID(t.fieldName("tailArgs"))}, Type: &ast.ArrayType{Len: intLit(size), Elt: newID("uint64")}},
	}
	if refSize > 0 {
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID(t.fieldName("tailRefs"))},
			Type:  &ast.ArrayType{Len: intLit(refSize), Elt: newID("any")},
		})
	}
	return fields
}

// setTailCall returns the assignment of n to tailCall.
func (t *translator) setTailCall(n uint32) ast.Stmt {
	return &ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{t.fieldRef("tailCall")}, Rhs: []ast.Expr{intLit(int64(n))}}
}

// tailCallUnset returns the condition that no call is recorded.
func (t *translator) tailCallUnset() ast.Expr {
	return &ast.BinaryExpr{X: t.fieldRef("tailCall"), Op: token.EQL, Y: intLit(0)}
}

// recordTailCall returns the statements that record the call that leads to
// node with args, the expressions of the values vals.
func (em *ssaEmitter) recordTailCall(node uint32, vals []*ssa.Value, args []ast.Expr) []ast.Stmt {
	var out []ast.Stmt
	operands, _ := em.t.tailOperands(node)
	slots, _, _ := em.t.tailSlots(operands)
	for i, slot := range slots {
		arg := args[i]
		if vals[i].Type != ssa.TypeV128 && vals[i].Type != ssa.TypeRef {
			arg = em.widenToExcSlot(vals[i], arg)
		}
		out = append(out, &ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{slot}, Rhs: []ast.Expr{arg}})
	}
	return append(out, em.t.setTailCall(node+1))
}

// tailPrologue returns what the function funcIdx starts with where the loop of
// the recorded calls may call it.
func (t *translator) tailPrologue(funcIdx uint32) []ast.Stmt {
	if !t.tailReached(funcIdx) {
		return nil
	}
	node := funcIdx - t.mod.NumImportedFuncs
	if lower.TailCallsOf(t.mod).Cycle[node] == 0 {
		return []ast.Stmt{t.setTailCall(0)}
	}
	ft := t.mod.FuncTypeOf(funcIdx)
	var vals []*ssa.Value
	var args []ast.Expr
	for i, p := range ft.Params {
		vals = append(vals, &ssa.Value{Op: ssa.OpParam, Type: ssaTypeOf(p)})
		args = append(args, newID(fmt.Sprintf("l%d", i)))
	}
	first := newSSAEmitter(t).recordTailCall(node, vals, args)
	run := &ast.CallExpr{Fun: t.tailLoopRef(ft.Results), Args: []ast.Expr{newID("m")}}
	if len(ft.Results) > 0 {
		first = append(first, &ast.ReturnStmt{Results: []ast.Expr{run}})
	} else {
		first = append(first, &ast.ExprStmt{X: run}, &ast.ReturnStmt{})
	}
	return []ast.Stmt{&ast.IfStmt{Cond: t.tailCallUnset(), Body: &ast.BlockStmt{List: first}}, t.setTailCall(0)}
}

// tailLoopName returns the name of the loop that makes the recorded calls with
// the given results.
func (t *translator) tailLoopName(results []wasm.ValType) string {
	return fmt.Sprintf("tailCalls%d", slices.IndexFunc(t.mod.Types, func(ft wasm.FuncType) bool { return slices.Equal(ft.Results, results) }))
}

// tailLoopRef names the loop for a call in the current package.
func (t *translator) tailLoopRef(results []wasm.ValType) ast.Expr {
	name := t.tailLoopName(results)
	if t.multiPackage {
		t.registerLinknameSymbol(t.currentChunk, name, chunkMain, t.funcSignature(wasm.FuncType{Results: results}, true))
	}
	return newID(name)
}

// emitTailLoops emits the loops that make the recorded calls. In multi-package
// output they are in the main package, which refers to the functions of every
// other.
func (t *translator) emitTailLoops() []ast.Decl {
	cases := map[string][]ast.Stmt{} // by the name of the loop
	var loops []wasm.FuncType
	em := newSSAEmitter(t)
	nFuncs := uint32(len(t.mod.Functions))
	var done []ast.Stmt // what a loop does before it returns
	for _, node := range t.tailNodes() {
		if node < nFuncs && !t.funcReachable(t.mod.NumImportedFuncs+node) {
			continue
		}
		operands, results := t.tailOperands(node)
		name := t.tailLoopName(results)
		if cases[name] == nil {
			loops = append(loops, wasm.FuncType{Results: results})
		}
		slots, _, refs := t.tailSlots(operands)
		if refs > 0 {
			// The references that the calls passed on are kept until a loop
			// ends, though later calls may pass on fewer. (After a trap that
			// is the next loop.)
			done = []ast.Stmt{&ast.ExprStmt{X: &ast.CallExpr{
				Fun: newID("clear"), Args: []ast.Expr{&ast.SliceExpr{X: t.fieldRef("tailRefs")}},
			}}}
		}
		for i, typ := range operands {
			if typ != wasm.ValV128 && !typ.IsRef() {
				slots[i] = em.narrowExcSlot(slots[i], ssaTypeOf(typ))
			}
		}
		var body []ast.Stmt
		var callee ast.Expr
		if node < nFuncs {
			callee = t.funcRef(t.mod.NumImportedFuncs + node)
		} else {
			// The lookup may trap, which must not leave the call recorded.
			indirect := lower.TailCallsOf(t.mod).Indirect[node-nFuncs]
			callee = newID("f")
			index := slots[len(slots)-1]
			slots = slots[:len(slots)-1]
			body = append(body, t.setTailCall(0), &ast.AssignStmt{
				Tok: token.DEFINE,
				Lhs: []ast.Expr{callee},
				Rhs: []ast.Expr{&ast.TypeAssertExpr{
					X:    &ast.IndexExpr{X: t.tableRef(indirect.Table), Index: index},
					Type: t.funcSignatureUnnamed(t.mod.Types[indirect.Type], true),
				}},
			}, t.setTailCall(node+1))
		}
		call := &ast.CallExpr{Fun: callee, Args: append([]ast.Expr{newID("m")}, slots...)}
		if len(results) > 0 {
			body = append(body, &ast.AssignStmt{Tok: token.ASSIGN, Lhs: resultVars(results), Rhs: []ast.Expr{call}})
		} else {
			body = append(body, &ast.ExprStmt{X: call})
		}
		cases[name] = append(cases[name], &ast.CaseClause{List: []ast.Expr{intLit(int64(node) + 1)}, Body: body})
	}
	var decls []ast.Decl
	for _, ft := range loops {
		name := t.tailLoopName(ft.Results)
		var body []ast.Stmt
		for i, v := range resultVars(ft.Results) {
			body = append(body, &ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{
				&ast.ValueSpec{Names: []*ast.Ident{v.(*ast.Ident)}, Type: goTypeOf(ft.Results[i])},
			}}})
		}
		body = append(body,
			&ast.SwitchStmt{Tag: t.fieldRef("tailCall"), Body: &ast.BlockStmt{List: cases[name]}},
			&ast.IfStmt{Cond: t.tailCallUnset(), Body: &ast.BlockStmt{
				List: append(slices.Clone(done), &ast.ReturnStmt{Results: resultVars(ft.Results)}),
			}},
		)
		decls = append(decls, &ast.FuncDecl{
			Name: newID(name),
			Type: t.funcSignature(ft, true),
			Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ForStmt{Body: &ast.BlockStmt{List: body}}}},
		})
	}
	return decls
}

func resultVars(results []wasm.ValType) []ast.Expr {
	var out []ast.Expr
	for i := range results {
		out = append(out, newID(fmt.Sprintf("r%d", i)))
	}
	return out
}

func ssaTypeOf(typ wasm.ValType) ssa.Type {
	switch typ {
	case wasm.ValI64:
		return ssa.TypeI64
	case wasm.ValF32:
		return ssa.TypeF32
	case wasm.ValF64:
		return ssa.TypeF64
	case wasm.ValV128:
		return ssa.TypeV128
	case wasm.ValFuncref, wasm.ValExternref, wasm.ValExnref:
		return ssa.TypeRef
	default:
		return ssa.TypeI32
	}
}
