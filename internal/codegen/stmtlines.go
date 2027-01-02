package codegen

import (
	"cmp"
	"debug/dwarf"
	"errors"
	"fmt"
	"go/ast"
	"io"
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/wasm"
)

// Source lines (Options.DWARFLines). Each SSA value has the offset of its
// instruction (ssa.Value.Offset), the emitter records which value each
// statement is for (stmtOffsets), and Result.Lines has what the module's DWARF
// says of the statements that are printed, for the caller to put into the
// files.

// SourceLine is a place in the source the wasm was compiled from. The zero
// value is none.
type SourceLine struct {
	File      string
	Line, Col int
}

// accessesHaveLines reports whether a memory access that traps is to be on the
// line of its instruction. Accesses are then not merged, and none is tested
// together with others or before its turn.
func (t *translator) accessesHaveLines() bool { return t != nil && t.lineTable != nil }

// markStmts records that stmts are for the value v.
func (em *ssaEmitter) markStmts(v *ssa.Value, stmts ...ast.Stmt) {
	if v != nil {
		em.markOffset(v.Offset, stmts...)
	}
}

// markOffset records that stmts are for the instruction at that offset in the
// code section.
func (em *ssaEmitter) markOffset(offset uint32, stmts ...ast.Stmt) {
	if !em.t.accessesHaveLines() {
		return
	}
	for _, s := range stmts {
		em.t.stmtOffsets[s] = offset
	}
}

// markLike records that stmts, which replace s, are for the instruction s is
// for.
func (em *ssaEmitter) markLike(s ast.Stmt, stmts ...ast.Stmt) {
	if em.t != nil {
		em.markOffset(em.t.stmtOffsets[s], stmts...)
	}
}

// trapStmts returns the statements that end blk, a BlockUnreachable.
func (em *ssaEmitter) trapStmts(blk *ssa.Block) []ast.Stmt {
	trap := em.unreachable()
	em.markOffset(blk.Offset, trap)
	// The helper never returns, but Go's termination analysis only trusts
	// panic/for{} — keep the function well-formed.
	return []ast.Stmt{trap, &ast.ForStmt{Body: &ast.BlockStmt{}}}
}

// unreachable returns the trap of an unreachable instruction. It is a helper's
// call, which keeps the cold panic constructor out of hot function bodies.
func (em *ssaEmitter) unreachable() ast.Stmt {
	const name = "wasm_trap_unreachable"
	if em.t != nil {
		em.t.useHelper(name)
	}
	return &ast.ExprStmt{X: &ast.CallExpr{Fun: em.helperRef(name)}}
}

// endValue returns the value that the end of blk reads last: what a branch
// depends on, or a returned value. It is nil if there is none.
func endValue(f *ssa.Func, blk *ssa.Block) *ssa.Value {
	if blk.Kind != ssa.BlockRet {
		return blk.Control
	}
	if len(f.Sig.Results) == 0 || len(blk.Values) == 0 {
		return nil
	}
	v := blk.Values[len(blk.Values)-1]
	if v.Op == ssa.OpCopy {
		v = v.Args[0]
	}
	return v
}

// PositionedStmts calls f for each statement of body that can have a source
// line, in an order that printing the body and parsing it again keeps.
// The others do nothing, and the parser may leave them out or add them: a
// block, a declaration, and the empty statement after a label.
func PositionedStmts(body *ast.BlockStmt, f func(ast.Stmt)) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt, *ast.ExprStmt, *ast.IfStmt, *ast.ReturnStmt, *ast.SwitchStmt, *ast.CaseClause,
			*ast.ForStmt, *ast.LabeledStmt, *ast.BranchStmt, *ast.IncDecStmt, *ast.DeferStmt:
			f(s.(ast.Stmt))
		case ast.Expr:
			_, isFunc := s.(*ast.FuncLit)
			return isFunc || containsFunc(s)
		}
		return true
	})
}

func containsFunc(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			found = true
		}
		return !found
	})
	return found
}

// recordLines adds the source lines of the functions decls declares, which
// the current function became, to t.lines.
func (t *translator) recordLines(decls []ast.Decl) {
	if t.lineTable == nil {
		return
	}
	for _, d := range decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
			t.recordFuncLines(fd)
		}
	}
	clear(t.stmtOffsets)
}

// recordFuncLines adds a source line for each of the PositionedStmts of fd,
// the zero value for one without. A statement that is for no instruction has
// the line of the last one before it that has always run when it does: none in
// a branch before it, and none after a label, where a jump may come from
// anywhere. The label itself has that line: only what runs into it is there.
func (t *translator) recordFuncLines(fd *ast.FuncDecl) {
	before := []uint32{0} // what has run before the current node, and those around it
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		last := len(before) - 1
		if n == nil {
			before = before[:last]
			return true
		}
		if s, ok := n.(ast.Stmt); ok {
			if own := t.stmtOffsets[s]; own != 0 {
				before[last] = own
			}
			t.stmtOffsets[s] = before[last]
		}
		if _, ok := n.(*ast.LabeledStmt); ok {
			before[last] = 0
		}
		before = append(before, before[last])
		return true
	})
	var lines []SourceLine
	known := false
	PositionedStmts(fd.Body, func(s ast.Stmt) {
		line := t.lineTable.at(t.stmtOffsets[s])
		known = known || line != SourceLine{}
		lines = append(lines, line)
	})
	if known {
		name := fd.Name.Name
		if t.multiPackage {
			name = fmt.Sprintf("p%d/%s", t.currentChunk, name)
		}
		t.lines[name] = lines
	}
}

// lineTable has the source lines of a module's code, in the order of their
// offsets in the code section.
type lineTable []lineRow

type lineRow struct {
	offset uint64     // past the code for that of a function the linker dropped
	line   SourceLine // zero where a sequence ends
}

// newLineTable reads the line number programs of the module's DWARF.
func newLineTable(m *wasm.Module) (lineTable, error) {
	if m.DWARF == nil {
		return nil, errors.New("the module was not read with ParseDWARF")
	}
	if m.DWARF[".debug_info"] == nil {
		return nil, errors.New("the module has no debugging information")
	}
	data, err := dwarf.New(m.DWARF[".debug_abbrev"], nil, nil, m.DWARF[".debug_info"], m.DWARF[".debug_line"],
		nil, m.DWARF[".debug_ranges"], m.DWARF[".debug_str"])
	if err != nil {
		return nil, err
	}
	for _, name := range []string{".debug_line_str", ".debug_str_offsets", ".debug_addr", ".debug_rnglists"} {
		if section := m.DWARF[name]; section != nil {
			if err := data.AddSection(name, section); err != nil {
				return nil, err
			}
		}
	}
	var table lineTable
	for units := data.Reader(); ; units.SkipChildren() {
		unit, err := units.Next()
		if err != nil {
			return nil, err
		}
		if unit == nil {
			break
		}
		lines, err := data.LineReader(unit)
		if err != nil {
			return nil, err
		}
		if lines == nil {
			continue
		}
		if table, err = appendLines(table, lines); err != nil {
			return nil, err
		}
	}
	if len(table) == 0 {
		return nil, errors.New("the module has no line numbers")
	}
	slices.SortStableFunc(table, func(a, b lineRow) int { return cmp.Compare(a.offset, b.offset) })
	return table, nil
}

func appendLines(table lineTable, lines *dwarf.LineReader) (lineTable, error) {
	begin := len(table)
	for {
		var e dwarf.LineEntry
		if err := lines.Next(&e); errors.Is(err, io.EOF) {
			return table, nil
		} else if err != nil {
			return nil, err
		}
		row := lineRow{offset: e.Address}
		if !e.EndSequence && e.File != nil && e.Line > 0 {
			row.line = SourceLine{File: e.File.Name, Line: e.Line, Col: e.Column}
		}
		table = append(table, row)
		if e.EndSequence {
			if table[begin].offset == 0 {
				// The code of a function dropped by a linker that puts such
				// at the start, and not past the end.
				table = table[:begin]
			}
			begin = len(table)
		}
	}
}

// at returns the source line of the instruction at offset, or none.
func (t lineTable) at(offset uint32) SourceLine {
	if offset == 0 {
		return SourceLine{}
	}
	i, _ := slices.BinarySearchFunc(t, uint64(offset)+1, func(r lineRow, o uint64) int { return cmp.Compare(r.offset, o) })
	if i == 0 {
		return SourceLine{}
	}
	return t[i-1].line
}

// setUpLines has the translator record source lines.
func (t *translator) setUpLines() error {
	if !t.opts.DWARFLines {
		return nil
	}
	table, err := newLineTable(t.mod)
	if err != nil {
		return fmt.Errorf("wasm2go: Options.DWARFLines: %w", err)
	}
	t.lineTable, t.lines, t.stmtOffsets = table, map[string][]SourceLine{}, map[ast.Stmt]uint32{}
	return nil
}
