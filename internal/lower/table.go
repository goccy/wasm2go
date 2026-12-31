package lower

import (
	"fmt"
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/wasm"
)

// tableOp lowers an instruction on the table that its immediate names to op.
// table.copy names two, and table.init an element segment before the table. It
// takes n operands and leaves a value of the type result, or none if that is
// TypeMem. TypeI32 is that of a number of elements: TypeI64 for a 64-bit table.
func (ls *lowerState) tableOp(op ssa.Op, r *wasm.InstrReader, n int, result ssa.Type) error {
	var src uint32
	var err error
	if op == ssa.OpTableInit {
		if src, err = ls.readSegment(r); err != nil {
			return err
		}
	}
	table, err := ls.readTable(r)
	if err != nil {
		return err
	}
	aux := int64(table)
	switch op {
	case ssa.OpTableCopy:
		if src, err = ls.readTable(r); err != nil {
			return err
		}
		fallthrough
	case ssa.OpTableInit:
		aux = ssa.PackIndexes(table, src)
	}
	at := len(ls.stack) - n
	if at < 0 {
		return fmt.Errorf("%v: stack underflow", op)
	}
	if result == ssa.TypeI32 && ls.mod.TableSpace()[table].Limits.Is64 {
		result = ssa.TypeI64
	}
	v := ls.b.NewValueAuxInt(op, result, aux, slices.Clone(ls.stack[at:])...)
	ls.stack = ls.stack[:at]
	if result != ssa.TypeMem {
		ls.push(v)
	}
	return nil
}

// readTable reads the index of a table that code uses.
func (ls *lowerState) readTable(r *wasm.InstrReader) (uint32, error) {
	table, err := r.ReadU32()
	if err != nil {
		return 0, err
	}
	return table, ls.mod.UsableTable(table)
}

// readSegment reads the index of an element segment.
func (ls *lowerState) readSegment(r *wasm.InstrReader) (uint32, error) {
	seg, err := r.ReadU32()
	if err == nil && seg >= uint32(len(ls.mod.Elements)) {
		err = fmt.Errorf("the module has no element segment %d", seg)
	}
	return seg, err
}

// ChangesTables reports whether mod has an instruction that changes a table.
func ChangesTables(mod *wasm.Module) bool { return analyzeModuleForInline(mod).changesTables }
