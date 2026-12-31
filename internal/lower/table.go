package lower

import (
	"fmt"
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/wasm"
)

// tableOp lowers an instruction on the table that its immediate names, or on
// the two that table.copy names, to op. It takes n operands and leaves a value
// of the type result, or none if that is TypeMem.
func (ls *lowerState) tableOp(op ssa.Op, r *wasm.InstrReader, n int, result ssa.Type) error {
	table, err := ls.readTable(r)
	if err != nil {
		return err
	}
	aux := int64(table)
	if op == ssa.OpTableCopy {
		src, err := ls.readTable(r)
		if err != nil {
			return err
		}
		aux = ssa.PackIndexes(table, src)
	}
	at := len(ls.stack) - n
	if at < 0 {
		return fmt.Errorf("%v: stack underflow", op)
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

// ChangesTables reports whether mod has an instruction that changes a table.
func ChangesTables(mod *wasm.Module) bool { return analyzeModuleForInline(mod).changesTables }
