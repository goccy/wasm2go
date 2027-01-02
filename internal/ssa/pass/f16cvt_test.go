package pass

import (
	"testing"

	"github.com/goccy/wasm2go/internal/ssa"
)

// TestConvertToF16 puts the call in place of the conversion of an f32, of one
// that is only there as its bits, and in place of other forms of it. It leaves
// alone what looks like it but has another limit or takes the other branch: the
// smaller exponent instead of the greater, or the bits of a NaN for a number.
func TestConvertToF16(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(t *testing.T, f *ssa.Func, or *ssa.Value)
		want   bool
	}{
		{"f32", func(*testing.T, *ssa.Func, *ssa.Value) {}, true},
		{"operands in the other order", func(_ *testing.T, _ *ssa.Func, or *ssa.Value) {
			or.Args[0], or.Args[1] = or.Args[1], or.Args[0]
		}, true},
		{"bits", func(t *testing.T, f *ssa.Func, _ *ssa.Value) {
			w := f16TestValue(t, f, ssa.OpHelperCall, "i32_reinterpret_f32")
			x := w.Args[0]
			w.Op, w.Aux = ssa.OpSimdCall, "simd_i32x4_extract_lane"
			x.Op, x.Aux, w.Args, x.Args = ssa.OpHelperCall, "f32_reinterpret_i32", x.Args, []*ssa.Value{w}
		}, true},
		{"the smaller exponent", func(t *testing.T, f *ssa.Func, _ *ssa.Value) {
			v := f16TestValue(t, f, ssa.OpLeU32, nil)
			v.Args[0], v.Args[1] = v.Args[1], v.Args[0]
		}, false},
		{"the bits of a NaN for a number", func(t *testing.T, f *ssa.Func, _ *ssa.Value) {
			v := f16TestValue(t, f, ssa.OpLtU32, nil)
			v.Args[0], v.Args[1] = v.Args[1], v.Args[0]
		}, false},
		{"another limit for a NaN", func(t *testing.T, f *ssa.Func, _ *ssa.Value) {
			f16TestValue(t, f, ssa.OpLtU32, nil).Args[0].AuxInt = -16777215
		}, false},
		{"the exponent compared by <", func(t *testing.T, f *ssa.Func, _ *ssa.Value) {
			f16TestValue(t, f, ssa.OpLeU32, nil).Op = ssa.OpLtU32
		}, true},
		{"another smallest exponent", func(t *testing.T, f *ssa.Func, _ *ssa.Value) {
			phi := f16TestValue(t, f, ssa.OpPhi, nil)
			smallest := *phi.Args[0]
			smallest.AuxInt = 0x72000000
			phi.Args[0] = &smallest
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, stores := buildF16StoreFunc(t, []int{2})
			or := stores[0].Args[1]
			tt.change(t, f, or)
			if got := ConvertToF16(f); got != tt.want {
				t.Fatalf("ConvertToF16 = %v, want %v", got, tt.want)
			}
			if name, _ := or.Aux.(string); (or.Op == ssa.OpHelperCall && name == "f32_to_f16_bits") != tt.want {
				t.Fatalf("the conversion is %v %v", or.Op, or.Aux)
			}
			if !tt.want {
				return
			}
			if len(or.Args) != 1 || or.Args[0].Type != ssa.TypeF32 {
				t.Fatalf("the operands of the call are %v", or.Args)
			}
			DCE(f)
			for FoldEmptyDiamonds(f) {
				DCE(f)
			}
			for _, b := range f.Blocks {
				for _, v := range b.Values {
					if v.Op == ssa.OpPhi || v.Op == ssa.OpAdd32 {
						t.Errorf("%v of the conversion is left", v.Op)
					}
				}
			}
		})
	}
}

// f16TestValue returns the first value of f with op and aux.
func f16TestValue(t *testing.T, f *ssa.Func, op ssa.Op, aux any) *ssa.Value {
	t.Helper()
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if v.Op == op && v.Aux == aux {
				return v
			}
		}
	}
	t.Fatalf("no %v %v", op, aux)
	return nil
}
