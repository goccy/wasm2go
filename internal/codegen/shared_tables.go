package codegen

import (
	"fmt"
	"go/ast"
	"go/token"
	"math"
	"slices"
	"strconv"

	"github.com/goccy/wasm2go/internal/wasm"
)

// A table that others than the instance have is a *struct{ Elems []any; Max
// uint32 }, where Max is how many elements it can have: a type that is the same
// in every package. The host's implementation of an import module has a method
// that returns the one of an imported table, and a table that the entry exports
// name has an accessor that does. So one instance can have the table of
// another. The functions in it are as others than the instance have them (see
// leave).

// shareTables marks the tables that others than the instance have: those of
// imported, which are the imported ones that the module uses, and those that
// the entry exports name. It returns an error for one that the host cannot
// give.
func (t *translator) shareTables(imported map[uint32]bool) error {
	shared := func(idx uint32) bool {
		return imported[idx] || slices.ContainsFunc(t.mod.Exports, func(exp wasm.Export) bool {
			return exp.Kind == wasm.ExportTable && exp.Index == idx && slices.Contains(t.opts.EntryExports, exp.Name)
		})
	}
	idx := uint32(0)
	for i := range t.mod.Imports {
		imp := &t.mod.Imports[i]
		if imp.Kind != wasm.ImportTable {
			continue
		}
		imp.Table.Shared = shared(idx)
		idx++
		if !imp.Table.Shared {
			continue
		}
		if servedByWASI(imp.Module) {
			return fmt.Errorf("import %s.%s: the wasi runtime has no tables", imp.Module, imp.Name)
		}
		if slices.ContainsFunc(t.mod.Imports, importHandledInternally) {
			// Each thread has a table of its own, and the host gives one.
			return fmt.Errorf("import %q %q: an imported table is not supported in a module that starts threads", imp.Module, imp.Name)
		}
	}
	for i := range t.mod.Tables {
		t.mod.Tables[i].Shared = shared(idx + uint32(i))
	}
	if t.sharesFuncTable() {
		t.useHelper("tableCopy") // see emitRefFuncs
	}
	return nil
}

// holdsLeft reports whether the table at the given table index holds functions
// as others than the instance have them.
func (t *translator) holdsLeft(idx uint32) bool { return isSharedFuncTable(t.mod.TableSpace()[idx]) }

func (t *translator) sharesFuncTable() bool {
	return slices.ContainsFunc(t.mod.TableSpace(), isSharedFuncTable)
}

func isSharedFuncTable(tab wasm.TableType) bool {
	return tab.Shared && tab.ElemType == wasm.ValFuncref
}

// toTable returns e, a reference of the instance, as the table at the given
// table index holds it, and fromTable one of that table as the instance has it.
func (t *translator) toTable(idx uint32, e ast.Expr) ast.Expr {
	if !t.holdsLeft(idx) {
		return e
	}
	return t.leave(e, wasm.ValFuncref)
}

func (t *translator) fromTable(idx uint32, e ast.Expr) ast.Expr {
	if !t.holdsLeft(idx) {
		return e
	}
	return t.enter(e, wasm.ValFuncref)
}

// copyElems returns the call that copies n elements of from, from s on, to the
// table at the given table index, from d on. left tells whether from has
// functions as others than the instance have them.
func (t *translator) copyElems(dst uint32, d, from ast.Expr, left bool, s, n ast.Expr) ast.Expr {
	args := []ast.Expr{t.tableRef(dst), d, from, s, n}
	if left == t.holdsLeft(dst) {
		t.useHelper("tableCopy")
		return &ast.CallExpr{Fun: t.helperRef("tableCopy"), Args: args}
	}
	convert := "leaveRef"
	if left {
		convert = "enterRef"
	}
	return t.copyRefs("m", convert, args...)
}

// copyRefs returns the call of the function copyRefs of emitRefFuncs that
// converts the references that it copies with convert, for the Module mod.
func (t *translator) copyRefs(mod, convert string, args ...ast.Expr) ast.Expr {
	return &ast.CallExpr{Fun: t.refFunc("copyRefs"), Args: append([]ast.Expr{newID(mod), t.refFunc(convert)}, args...)}
}

// convertElems returns the statement that converts all of elems, the elements
// of a table, in this way.
func (t *translator) convertElems(mod, convert string, elems ast.Expr) ast.Stmt {
	n := &ast.CallExpr{Fun: newID("uint32"), Args: []ast.Expr{&ast.CallExpr{Fun: newID("len"), Args: []ast.Expr{elems}}}}
	return &ast.ExprStmt{X: t.copyRefs(mod, convert, elems, intLit(0), elems, intLit(0), n)}
}

// tableType returns the type of the field of a table, which the host's
// implementations and the accessors return for one that others have.
func tableType(tab wasm.TableType) ast.Expr {
	elems := &ast.ArrayType{Elt: newID("any")}
	if !tab.Shared {
		return elems
	}
	return &ast.StarExpr{X: &ast.StructType{Fields: &ast.FieldList{List: []*ast.Field{
		{Names: []*ast.Ident{newID("Elems")}, Type: elems},
		{Names: []*ast.Ident{newID("Max")}, Type: newID("uint32")},
	}}}}
}

// newTable returns the value of the field of tab, a table with these elements
// that can have limit.
func newTable(tab wasm.TableType, elems, limit ast.Expr) ast.Expr {
	if !tab.Shared {
		return elems
	}
	typ := tableType(tab).(*ast.StarExpr).X
	return &ast.UnaryExpr{Op: token.AND, X: &ast.CompositeLit{Type: typ, Elts: []ast.Expr{elems, limit}}}
}

// eachTable calls f for each table of the module, other than the imported ones
// that it does not use, with its table index and the name of its field.
func (t *translator) eachTable(f func(idx uint32, field string, tab wasm.TableType)) {
	for i, tab := range t.mod.TableSpace() {
		if idx := uint32(i); idx >= t.mod.NumImportedTables || tab.Shared {
			f(idx, tableField(idx), tab)
		}
	}
}

// makeTables returns the statements of a constructor that make the tables and
// ask the host for the imported ones.
func (t *translator) makeTables() []ast.Stmt {
	var out []ast.Stmt
	t.eachTable(func(idx uint32, field string, tab wasm.TableType) {
		set := func(val ast.Expr) {
			out = append(out, &ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{t.fieldRef(field)}, Rhs: []ast.Expr{val}})
		}
		if idx >= t.mod.NumImportedTables {
			size := ast.Expr(uintLit(tab.Limits.Min))
			if tab.Limits.Min > math.MaxInt32 {
				size = t.constsIndexExpr(tab.Limits.Min) // no constant size on a 32-bit host
			}
			elems := &ast.CallExpr{Fun: newID("make"), Args: []ast.Expr{&ast.ArrayType{Elt: newID("any")}, size}}
			set(newTable(tab, elems, uintLit(maxElems(tab.Limits))))
			return
		}
		imp, _ := t.mod.TableImport(idx)
		set(t.importCall(imp, []ast.Expr{newID("m")}))
		var wrong ast.Expr
		if tab.Limits.Min > 0 {
			size := &ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{&ast.CallExpr{Fun: newID("len"), Args: []ast.Expr{t.tableRef(idx)}}}}
			wrong = &ast.BinaryExpr{X: size, Op: token.LSS, Y: uintLit(tab.Limits.Min)}
		}
		if tab.Limits.HasMax && tab.Limits.Max < math.MaxUint32 {
			more := &ast.BinaryExpr{X: t.tableMax(idx), Op: token.GTR, Y: uintLit(tab.Limits.Max)}
			if wrong == nil {
				wrong = more
			} else {
				wrong = &ast.BinaryExpr{X: wrong, Op: token.LOR, Y: more}
			}
		}
		if wrong != nil {
			msg := fmt.Sprintf("wasm2go: import %q %q: the table is not within the limits that the module declares", imp.Module, imp.Name)
			out = append(out, &ast.IfStmt{Cond: wrong, Body: &ast.BlockStmt{List: []ast.Stmt{
				&ast.ExprStmt{X: &ast.CallExpr{Fun: newID("panic"), Args: []ast.Expr{&ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(msg)}}}},
			}}})
		}
	})
	return out
}

// leaveElements returns the statements of a constructor that convert the
// functions of the active segments in the tables that others have.
func (t *translator) leaveElements() []ast.Stmt {
	var out []ast.Stmt
	t.eachTable(func(idx uint32, _ string, _ wasm.TableType) {
		if t.holdsLeft(idx) && slices.ContainsFunc(t.mod.Elements, func(seg wasm.ElementSegment) bool {
			return !seg.Passive && seg.TableIdx == idx && len(seg.FuncIdxs) > 0
		}) {
			out = append(out, t.convertElems("m", "leaveRef", t.tableRef(idx)))
		}
	})
	return out
}

// maxTableLen is how many elements a table that an instance makes may grow to,
// whatever limits it declares: the limit that the JavaScript API states for
// every engine.
const maxTableLen = 10_000_000

func maxElems(l wasm.Limits) uint64 {
	if l.HasMax {
		return min(maxTableLen, l.Max)
	}
	return maxTableLen
}

// tableMax returns the expression of how many elements the table at the given
// table index can have.
func (t *translator) tableMax(idx uint32) ast.Expr {
	if tab := t.mod.TableSpace()[idx]; !tab.Shared {
		return uintLit(maxElems(tab.Limits))
	}
	return &ast.SelectorExpr{X: t.fieldRef(tableField(idx)), Sel: newID("Max")}
}

func tableField(idx uint32) string { return fmt.Sprintf("t%d", idx) }

// tableRef returns the expression of the elements of the table at the given
// table index.
func (t *translator) tableRef(idx uint32) ast.Expr {
	field := t.fieldRef(tableField(idx))
	if !t.mod.TableSpace()[idx].Shared {
		return field
	}
	return &ast.SelectorExpr{X: field, Sel: newID("Elems")}
}
