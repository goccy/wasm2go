package pass

import (
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
)

// ComputeMasks turns each phi of nothing but the constants -1 and 0 into one of
// the constants 0 and 1, from which 1 is taken:
//
//	m = phi(-1, 0)          // ==> p = phi(0, 1); m = p + -1
//
// The Go compiler makes one instruction for arm64, CSETM, of an if that
// assigns -1 or 0. Where something else depends on whether that is zero, it
// takes the instruction for a condition, and panics or emits a CSEL that the
// assembler rejects ("illegal combination"). Of 0 and 1 it makes a CSET, with
// which it does not.
//
// What is done with the mask does not matter: m & x is m itself if the Go
// compiler finds that x is m, too, or -1.
func ComputeMasks(f *ssa.Func) {
	for _, b := range f.Blocks {
		if !slices.ContainsFunc(b.Values, isMask) {
			continue
		}
		n := len(b.Values)
		for b.Values[n-1].Op != ssa.OpPhi {
			n--
		}
		rest := b.Values[n:]
		b.Values = b.Values[:n:n]
		for i, v := range b.Values[:n] {
			if !isMask(v) {
				continue
			}
			typ, constant, add := ssa.TypeI32, ssa.OpConst32, ssa.OpAdd32
			if v.Type == ssa.TypeI64 {
				typ, constant, add = ssa.TypeI64, ssa.OpConst64, ssa.OpAdd64
			}
			args := v.Args
			for k, x := range args {
				c, _ := intConst(x)
				pred := b.Preds[k].Block
				args[k] = pred.NewValueBefore(f, len(pred.Values), constant, typ, c+1, nil)
			}
			ones := b.NewValueBefore(f, len(b.Values), constant, typ, -1, nil)
			phi := b.NewValueBefore(f, len(b.Values), ssa.OpPhi, typ, 0, nil, args...)
			// The new phi gets the place of the old value, which comes after all phis.
			b.Values[i], b.Values[len(b.Values)-1] = phi, v
			v.Op, v.Type, v.Args = add, typ, []*ssa.Value{phi, ones}
		}
		b.Values = append(b.Values, rest...)
	}
}

// isMask reports whether v is a phi with the constant -1 for some of its
// arguments, and the constant 0 for all others.
func isMask(v *ssa.Value) bool {
	var has [2]bool
	for _, x := range v.Args {
		c, ok := intConst(x)
		if !ok || c != 0 && c != -1 {
			return false
		}
		has[-c] = true
	}
	return v.Op == ssa.OpPhi && has[0] && has[1]
}
