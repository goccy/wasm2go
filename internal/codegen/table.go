package codegen

import (
	"fmt"
	"go/ast"
	"go/token"
	"slices"

	"github.com/goccy/wasm2go/internal/lower"
	"github.com/goccy/wasm2go/internal/ssa"
)

// maxTableLen is how many elements a table may grow to, whatever limits it
// declares: the limit that the JavaScript API states for every engine.
const maxTableLen = 10_000_000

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
	u32 := func(i int) ast.Expr { return em.unsignedInt(v.Args[i], args[i]) }
	call := func(helper string, args ...ast.Expr) ast.Expr {
		em.useHelper(helper)
		return &ast.CallExpr{Fun: em.helperRef(helper), Args: args}
	}
	idx := uint32(v.AuxInt)
	table := em.t.tableRef(idx)
	switch v.Op {
	case ssa.OpTableGet:
		return em.tableElem(idx, v.Args[0], args[0]), nil
	case ssa.OpTableSize:
		return &ast.CallExpr{Fun: newID("int32"), Args: []ast.Expr{&ast.CallExpr{Fun: newID("len"), Args: []ast.Expr{table}}}}, nil
	case ssa.OpTableGrow:
		limit := uint64(maxTableLen)
		if l := em.t.mod.Tables[idx-em.t.mod.NumImportedTables].Limits; l.HasMax {
			limit = min(limit, l.Max)
		}
		return call("tableGrow", &ast.UnaryExpr{Op: token.AND, X: table}, uintLit(limit), args[0], u32(1)), nil
	case ssa.OpTableFill:
		return call("tableFill", table, u32(0), args[1], u32(2)), nil
	case ssa.OpTableCopy:
		dst, src := v.Indexes()
		return call("tableCopy", em.t.tableRef(dst), u32(0), em.t.tableRef(src), u32(1), u32(2)), nil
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

// copyTables returns the statements that give the Module dst tables of its
// own, copies of those of src, if the module changes tables.
func (t *translator) copyTables(dst, src string) []ast.Stmt {
	if !lower.ChangesTables(t.mod) {
		return nil
	}
	t.use("slices")
	var out []ast.Stmt
	for i := range t.mod.Tables {
		field := newID(t.fieldName(fmt.Sprintf("t%d", i)))
		out = append(out, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{&ast.SelectorExpr{X: newID(dst), Sel: field}},
			Rhs: []ast.Expr{&ast.CallExpr{
				Fun:  &ast.SelectorExpr{X: newID("slices"), Sel: newID("Clone")},
				Args: []ast.Expr{&ast.SelectorExpr{X: newID(src), Sel: field}},
			}},
		})
	}
	return out
}

// withThreadTables returns fn, the helper that starts a thread, with the
// statements that give the thread's Module tables of its own.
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
