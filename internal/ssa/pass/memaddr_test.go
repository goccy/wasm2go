package pass

import (
	"testing"

	"github.com/goccy/wasm2go/internal/ssa"
)

// TestHideMemAddends: where the constant in the address of an access, or its
// sum with a static offset, is large, the accesses get an address with a hidden
// constant. What else uses the address keeps it.
func TestHideMemAddends(t *testing.T) {
	const threshold = 4096
	for _, tc := range []struct {
		name   string
		addend int32
		offset int64 // of the load; the store has the offset 0
		first  bool  // the constant is the first operand
		copies bool  // it and the sum go through copies
		hidden bool
	}{
		{name: "at the threshold", addend: 4096, hidden: true},
		{name: "below it", addend: 4095},
		{name: "with the offset at the threshold", addend: 100, offset: 3996, hidden: true},
		{name: "with the offset below it", addend: 100, offset: 3995},
		{name: "with an offset that is hidden itself", addend: 100, offset: 4096},
		{name: "negative", addend: -4096, hidden: true},
		{name: "small negative", addend: -4095},
		{name: "first operand", addend: 27325896, first: true, hidden: true},
		{name: "through copies", addend: 1 << 22, copies: true, hidden: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := ssa.NewFuncBuilder("f", ssa.FuncSig{Params: []ssa.Type{ssa.TypeI32}, Results: []ssa.Type{ssa.TypeI32}})
			entry := b.NewBlock(ssa.BlockRet)
			b.SetEntry(entry)
			b.SetCurrent(entry)
			x, c := b.Param(0, ssa.TypeI32), b.Const32(tc.addend)
			if tc.copies {
				c = b.NewValue(ssa.OpCopy, ssa.TypeI32, c)
			}
			args := []*ssa.Value{x, c}
			if tc.first {
				args = []*ssa.Value{c, x}
			}
			b.SetOffset(7) // where the instruction is, for its line in the source
			sum := b.NewValue(ssa.OpAdd32, ssa.TypeI32, args...)
			b.SetOffset(8)
			addr := sum
			if tc.copies {
				addr = b.NewValue(ssa.OpCopy, ssa.TypeI32, sum)
			}
			st := store(b, ssa.OpStore32, addr, 0, sum)
			l := load(b, ssa.OpLoad32, ssa.TypeI32, addr, tc.offset)
			b.FinishRet(l)
			f := b.Func()

			HideMemAddends(f, threshold)

			if err := ssa.Verify(f); err != nil {
				t.Fatal(err)
			}
			got := st.Args[0]
			if l.Args[0] != got || l.AuxInt != tc.offset || st.AuxInt != 0 {
				t.Error("the accesses got different addresses, or another offset")
			}
			if st.Args[1] != sum || sum.Args[0] != args[0] || sum.Args[1] != args[1] {
				t.Error("the value of the store changed")
			}
			if !tc.hidden {
				if got != addr {
					t.Errorf("the address became %v", got.Op)
				}
				return
			}
			if got.Op != ssa.OpAdd32 || got.Args[0] != x || got.Args[1].Op != ssa.OpHiddenConst32 || got.Args[1].AuxInt != int64(tc.addend) {
				t.Errorf("the address became %v %v", got.Op, got.Args)
			}
			if got.Offset != sum.Offset {
				t.Errorf("the new sum is at the offset %d, want %d", got.Offset, sum.Offset)
			}
		})
	}
}
