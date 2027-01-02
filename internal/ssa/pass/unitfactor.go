package pass

import (
	"math"

	"github.com/goccy/wasm2go/internal/ssa"
)

// HideUnitFactors hides a 1 or -1 that a floating-point number is multiplied
// with or divided by from gc (OpHiddenConst32, OpHiddenConst64). gc leaves such
// an operation out, though it makes a signaling NaN a quiet one.
func HideUnitFactors(f *ssa.Func) {
	for _, b := range f.Blocks {
		for i := 0; i < len(b.Values); i++ {
			v := b.Values[i]
			if v.Op != ssa.OpHelperCall {
				continue
			}
			first := 0
			switch v.Aux {
			case "f32_mul", "f64_mul":
			case "f32_div", "f64_div":
				first = 1
			default:
				continue
			}
			for k, arg := range v.Args[first:] {
				op, c := ssa.OpHiddenConst32, peelCopies(arg)
				switch {
				case c.Op == ssa.OpConstF32 && math.Abs(float64(math.Float32frombits(uint32(c.AuxInt)))) == 1:
				case c.Op == ssa.OpConstF64 && math.Abs(math.Float64frombits(uint64(c.AuxInt))) == 1:
					op = ssa.OpHiddenConst64
				default:
					continue
				}
				v.Args[first+k] = b.NewValueBefore(f, i, op, c.Type, c.AuxInt, nil)
				i++
			}
		}
	}
}
