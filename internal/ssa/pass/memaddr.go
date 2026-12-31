package pass

import "github.com/goccy/wasm2go/internal/ssa"

// HideMemAddends gives the loads and stores at an address x + c, c a constant,
// a sum of their own with a c that gc does not see (OpHiddenConst32), where c
// or c plus the static offset of an access is large. gc sometimes knows an x
// that is no constant here. It then writes the whole address into the
// instruction, and Go's arm64 assembler refuses some instructions with a large
// one ("constant is not in pool"). The emitter keeps a large static offset from
// gc in the same way, from the same threshold on.
//
// It has to run after every pass that looks for a constant in an address, and
// before a DCE, which removes the sums that lost their last use.
func HideMemAddends(f *ssa.Func, threshold int64) {
	accesses := map[*ssa.Value][]*ssa.Value{} // by the sum that is their address
	large := map[*ssa.Value]bool{}
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if !isLinearLoad(v.Op) && !isLinearStore(v.Op) {
				continue
			}
			sum := peelCopies(v.Args[0])
			_, c, ok := constAddend(sum)
			if !ok {
				continue
			}
			accesses[sum] = append(accesses[sum], v)
			if v.AuxInt < threshold && (c <= -threshold || c+v.AuxInt >= threshold) {
				large[sum] = true
			}
		}
	}
	for _, b := range f.Blocks {
		for i := 0; i < len(b.Values); i++ {
			sum := b.Values[i]
			if !large[sum] {
				continue
			}
			x, c, _ := constAddend(sum)
			hidden := b.NewValueBefore(f, i, ssa.OpHiddenConst32, ssa.TypeI32, c, nil)
			addr := b.NewValueBefore(f, i+1, ssa.OpAdd32, ssa.TypeI32, 0, nil, x, hidden)
			i += 2
			for _, v := range accesses[sum] {
				v.Args[0] = addr
			}
		}
	}
}

// constAddend returns the operands of v = x + c.
func constAddend(v *ssa.Value) (x *ssa.Value, c int64, ok bool) {
	if v.Op != ssa.OpAdd32 {
		return nil, 0, false
	}
	for k, arg := range v.Args {
		if a := peelCopies(arg); a.Op == ssa.OpConst32 {
			return v.Args[1-k], int64(int32(a.AuxInt)), true
		}
	}
	return nil, 0, false
}

// peelCopies follows OpCopy chains to the underlying value. Simplify
// dissolves most copies before this pass runs, but the fixpoint order
// does not guarantee it, so match through them.
func peelCopies(v *ssa.Value) *ssa.Value {
	for v != nil && v.Op == ssa.OpCopy && len(v.Args) == 1 {
		v = v.Args[0]
	}
	return v
}
