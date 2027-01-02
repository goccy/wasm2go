package codegen

import (
	"fmt"
	"go/ast"
	"go/token"
	"iter"
	"slices"

	"github.com/goccy/wasm2go/internal/lower"
	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/wasm"
)

// emitTableOp returns the expression of an instruction on tables other than
// table.set.
func (em *ssaEmitter) emitTableOp(v *ssa.Value, emit func(*ssa.Value) (ast.Expr, error)) (ast.Expr, error) {
	var args []ast.Expr
	for _, a := range v.Args {
		e, err := emit(a)
		if err != nil {
			return nil, err
		}
		args = append(args, e)
	}
	call := func(helper string, args ...ast.Expr) ast.Expr {
		em.useHelper(helper)
		return &ast.CallExpr{Fun: em.helperRef(helper), Args: args}
	}
	u32 := func(i int) ast.Expr {
		if v.Args[i].Type == ssa.TypeI64 { // of a 64-bit table
			return call("tableIndex", args[i])
		}
		return em.unsignedInt(v.Args[i], args[i])
	}
	switch dst, src := v.Indexes(); v.Op {
	case ssa.OpTableCopy:
		return em.t.copyElems(dst, u32(0), em.t.tableRef(src), em.t.holdsLeft(src), u32(1), u32(2)), nil
	case ssa.OpTableInit:
		return em.t.copyElems(dst, u32(0), em.t.passiveElementsRef(src), false, u32(1), u32(2)), nil
	}
	idx := uint32(v.AuxInt)
	table := em.t.tableRef(idx)
	switch v.Op {
	case ssa.OpTableGet:
		return em.t.fromTable(idx, em.tableElem(idx, v.Args[0], args[0])), nil
	case ssa.OpTableSize:
		return &ast.CallExpr{Fun: goTypeForSSAType(v.Type), Args: []ast.Expr{&ast.CallExpr{Fun: newID("len"), Args: []ast.Expr{table}}}}, nil
	case ssa.OpTableGrow:
		old := call("tableGrow", &ast.UnaryExpr{Op: token.AND, X: table}, em.t.tableMax(idx), em.t.toTable(idx, args[0]), u32(1))
		if v.Type == ssa.TypeI64 {
			old = &ast.CallExpr{Fun: newID("int64"), Args: []ast.Expr{old}}
		}
		return old, nil
	case ssa.OpTableFill:
		return call("tableFill", table, u32(0), em.t.toTable(idx, args[1]), u32(2)), nil
	}
	return nil, fmt.Errorf("ssa emit: %v is no instruction on tables", v.Op)
}

// tableElem returns the expression of an element of the table at the given
// index: that at v, emitted as e.
func (em *ssaEmitter) tableElem(table uint32, v *ssa.Value, e ast.Expr) ast.Expr {
	if c, _, ok := inlineIntConst(v, e); ok && c < 0 { // Go refuses it as a constant index
		e = em.unsignedInt(v, e)
	}
	return &ast.IndexExpr{X: em.t.tableRef(table), Index: e}
}

// elemExpr returns the value of an element of a segment, one of its FuncIdxs.
func (t *translator) elemExpr(fn uint32) ast.Expr {
	if fn == wasm.NullElem {
		return newID("nil")
	}
	if global, ok := wasm.ElemGlobal(fn); ok {
		return t.globalRef(global)
	}
	return t.funcRef(fn)
}

// passiveElements returns the indexes of the element segments that have
// elements for table.init, and those elements.
func (t *translator) passiveElements() iter.Seq2[int, []uint32] {
	return func(yield func(int, []uint32) bool) {
		for i, seg := range t.mod.Elements {
			if elems := seg.ForInit(); len(elems) > 0 && !yield(i, elems) {
				return
			}
		}
	}
}

// passiveElementsRef returns the elements that table.init takes from the
// segment at the given index: the field that elem.drop sets to nil, or nil.
func (t *translator) passiveElementsRef(seg uint32) ast.Expr {
	if len(t.mod.Elements[seg].ForInit()) == 0 {
		return newID("nil")
	}
	return t.fieldRef(fmt.Sprintf("e%d", seg))
}

// initPassiveElements returns the constructors' statements that set the fields
// of the passive element segments. All instances share the elements, in
// variables that it declares if emitDefs is set, unless one is the value of a
// global.
func (t *translator) initPassiveElements(emitDefs bool) []ast.Stmt {
	var out []ast.Stmt
	for i, elems := range t.passiveElements() {
		name := newID(fmt.Sprintf("elements%d", i))
		list := &ast.CompositeLit{Type: &ast.ArrayType{Elt: newID("any")}}
		for _, fn := range elems {
			list.Elts = append(list.Elts, t.elemExpr(fn))
		}
		set := &ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{t.passiveElementsRef(uint32(i))}, Rhs: []ast.Expr{name}}
		if t.mod.Elements[i].ReadsGlobals() {
			set.Rhs[0] = list
		} else if emitDefs {
			t.elemInitChunks = append(t.elemInitChunks, &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{
				&ast.ValueSpec{Names: []*ast.Ident{name}, Values: []ast.Expr{list}},
			}})
		}
		out = append(out, set)
	}
	return out
}

// copyTables returns the statements that give the Module dst tables of its
// own, copies of those of src, if the module changes tables, and what src has
// of the passive element segments.
func (t *translator) copyTables(dst, src string) []ast.Stmt {
	if !lower.ChangesTables(t.mod) {
		return nil
	}
	t.use("slices")
	var out []ast.Stmt
	t.eachTable(func(idx uint32, name string, tab wasm.TableType) {
		field := newID(t.fieldName(name))
		to, from := &ast.SelectorExpr{X: newID(dst), Sel: field}, ast.Expr(&ast.SelectorExpr{X: newID(src), Sel: field})
		limit := &ast.SelectorExpr{X: from, Sel: newID("Max")}
		if tab.Shared {
			from = &ast.SelectorExpr{X: from, Sel: newID("Elems")}
		}
		out = append(out, &ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{to}, Rhs: []ast.Expr{newTable(tab, &ast.CallExpr{
			Fun:  &ast.SelectorExpr{X: newID("slices"), Sel: newID("Clone")},
			Args: []ast.Expr{from},
		}, limit)}})
		if t.holdsLeft(idx) { // a function of src is one of dst in the copy
			elems := &ast.SelectorExpr{X: to, Sel: newID("Elems")}
			out = append(out, t.convertElems(src, "enterRef", elems), t.convertElems(dst, "leaveRef", elems))
		}
	})
	for i := range t.passiveElements() {
		field := newID(t.fieldName(fmt.Sprintf("e%d", i)))
		out = append(out, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{&ast.SelectorExpr{X: newID(dst), Sel: field}},
			Rhs: []ast.Expr{&ast.SelectorExpr{X: newID(src), Sel: field}},
		})
	}
	return out
}

// withThreadTables returns fn, the helper that starts a thread, with the
// statements that give the thread's Module tables of its own (copyTables).
func (t *translator) withThreadTables(fn *ast.FuncDecl) *ast.FuncDecl {
	tables := t.copyTables("child", "m")
	if len(tables) == 0 {
		return fn
	}
	start := slices.IndexFunc(fn.Body.List, func(stmt ast.Stmt) bool {
		_, ok := stmt.(*ast.GoStmt)
		return ok
	})
	with := *fn
	with.Body = &ast.BlockStmt{List: slices.Insert(slices.Clone(fn.Body.List), start, tables...)}
	return &with
}
