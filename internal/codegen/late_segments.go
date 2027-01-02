package codegen

import (
	"fmt"
	"go/ast"
	"go/token"
	"slices"

	"github.com/goccy/wasm2go/internal/wasm"
)

// useLateSegmentHelpers registers the helpers of placeLateSegments, which runs
// when those of a multi-package output are fixed.
func (t *translator) useLateSegmentHelpers() {
	for _, seg := range t.mod.Elements {
		if seg.Late() {
			t.useHelper("tableCopy")
			if t.mod.TableSpace()[seg.TableIdx].Limits.Is64 {
				t.useHelper("tableIndex")
			}
		}
	}
	if slices.ContainsFunc(t.mod.Datas, wasm.DataSegment.Late) {
		t.useHelper(t.memoryInit())
	}
}

// memoryInit returns the name of the helper of memory.init.
func (t *translator) memoryInit() string {
	if t.mod.Memory64() {
		return "memoryInit64"
	}
	return "memoryInit"
}

// placeLateSegments returns the statements of a constructor that copy the late
// segments (see wasm.ElementSegment) and drop them. A snapshot has the data in
// its memory. The statements data copy the data segments that are not late, if
// they must come after all elements: those trap before they change the memory.
func (t *translator) placeLateSegments(mode newMode, data []ast.Stmt) ([]ast.Stmt, error) {
	var out []ast.Stmt
	drop := func(seg ast.Expr) {
		out = append(out, &ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{seg}, Rhs: []ast.Expr{newID("nil")}})
	}
	for i, seg := range t.mod.Elements {
		if !seg.Late() {
			continue
		}
		typ, is64 := "uint32", t.mod.TableSpace()[seg.TableIdx].Limits.Is64
		if is64 {
			typ = "int64"
		}
		off, err := t.segmentOffset(seg.Offset, typ)
		if err != nil {
			return nil, fmt.Errorf("wasm2go: element segment %d: %w", i, err)
		}
		if is64 {
			off = &ast.CallExpr{Fun: t.helperRef("tableIndex"), Args: []ast.Expr{off}}
		}
		elems := t.passiveElementsRef(uint32(i))
		out = append(out, &ast.ExprStmt{X: t.copyElems(seg.TableIdx, off, elems, false, intLit(0), intLit(int64(len(seg.FuncIdxs))))})
		if len(seg.FuncIdxs) > 0 {
			drop(elems)
		}
	}
	out = append(out, data...)
	addrType := "int32"
	if t.mod.Memory64() {
		addrType = "int64"
	}
	for i, seg := range t.mod.Datas {
		if !seg.Late() {
			continue
		}
		off, err := t.segmentOffset(seg.Offset, addrType)
		if err != nil {
			return nil, fmt.Errorf("wasm2go: data segment %d: %w", i, err)
		}
		if mode != newFromSnapshot {
			out = append(out, &ast.ExprStmt{X: &ast.CallExpr{
				Fun:  t.helperRef(t.memoryInit()),
				Args: []ast.Expr{newID("m"), intLit(int64(i)), off, intLit(0), intLit(int64(len(seg.Bytes)))},
			}})
		}
		drop(&ast.IndexExpr{X: t.fieldRef("dataSegs"), Index: intLit(int64(i))})
	}
	return out, nil
}

// segmentOffset returns the offset of a segment as a value of the Go type typ,
// which has the size that the offset has.
func (t *translator) segmentOffset(expr []byte, typ string) (ast.Expr, error) {
	if wasm.ReadsGlobal(expr) {
		off, err := t.constExpr(expr)
		return &ast.CallExpr{Fun: newID(typ), Args: []ast.Expr{off}}, err
	}
	v, err := evalConstExprI64(expr, t.mod)
	if typ == "uint32" {
		return uintLit(uint64(uint32(v))), err
	}
	return intLit(v), err
}
