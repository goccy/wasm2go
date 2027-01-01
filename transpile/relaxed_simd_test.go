package transpile_test

import (
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/transpile"
)

// TestRelaxedSIMD: the relaxed instructions give what the deterministic profile
// of the specification prescribes, at every CPU level, except for the sign of a
// NaN. The operands are those for which another result is allowed too.
func TestRelaxedSIMD(t *testing.T) {
	type vectors = [][2]uint64
	nan, negZero := math.Float64frombits(0x7ff8<<48), math.Copysign(0, -1) // the canonical NaN
	nan32, negZero32 := float32(nan), float32(negZero)
	// The squares of these are rounded, unless they are fused with the sum.
	const x32, x64 = 1 + 1.0/(1<<12), 1 + 1.0/(1<<27)
	ones := vector[int64](-1, -1)
	cases := []struct {
		name     string
		operands vectors
		want     [2]uint64
	}{ // by their opcodes
		{"i8x16.relaxed_swizzle", vectors{
			vector[int8](10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25),
			vector[int8](0, 15, 16, 31, 127, -128, -113, -1, 1, 2, 3, 4, 5, 6, 7, 8),
		}, vector[int8](10, 25, 0, 0, 0, 0, 0, 0, 11, 12, 13, 14, 15, 16, 17, 18)},
		{"i32x4.relaxed_trunc_f32x4_s", vectors{vector(nan32, 3e9, -3e9, -1.5)},
			vector[int32](0, math.MaxInt32, math.MinInt32, -1)},
		{"i32x4.relaxed_trunc_f32x4_u", vectors{vector(nan32, 5e9, -1, 4e9)},
			vector[uint32](0, math.MaxUint32, 0, 4e9)},
		{"i32x4.relaxed_trunc_f64x2_s_zero", vectors{vector(nan, -3e9)},
			vector[int32](0, math.MinInt32, 0, 0)},
		{"i32x4.relaxed_trunc_f64x2_u_zero", vectors{vector[float64](-1, 5e9)},
			vector[uint32](0, math.MaxUint32, 0, 0)},
		{"f32x4.relaxed_madd", vectors{
			vector[float32](x32, 2, 3, -4), vector[float32](x32, 5, 6, 7), vector[float32](-1, 1, 2, 3),
		}, vector[float32](1.0/(1<<11), 11, 20, -25)},
		{"f32x4.relaxed_nmadd", vectors{
			vector[float32](x32, 2, 3, -4), vector[float32](x32, 5, 6, 7), vector[float32](1, 1, 2, 3),
		}, vector[float32](-1.0/(1<<11), -9, -16, 31)},
		{"f64x2.relaxed_madd", vectors{vector[float64](x64, 2), vector[float64](x64, 5), vector[float64](-1, 1)},
			vector[float64](1.0/(1<<26), 11)},
		{"f64x2.relaxed_nmadd", vectors{vector[float64](x64, 2), vector[float64](x64, 5), vector[float64](1, 1)},
			vector[float64](-1.0/(1<<26), -9)},
		{"i8x16.relaxed_laneselect", vectors{ones, {}, vector[int64](0x0ff0_7f80_01ff_0081, 0x55)},
			vector[int64](0x0ff0_7f80_01ff_0081, 0x55)},
		{"i16x8.relaxed_laneselect", vectors{{}, ones, vector[int64](0x0ff0_7f80_01ff_0081, 0x55)},
			vector[int64](^0x0ff0_7f80_01ff_0081, ^0x55)},
		{"i32x4.relaxed_laneselect", vectors{ones, {}, vector[int64](0x7ff0_7f80_81ff_0081, 0x55)},
			vector[int64](0x7ff0_7f80_81ff_0081, 0x55)},
		{"i64x2.relaxed_laneselect", vectors{ones, {}, vector[int64](0x7ff0_7f80_81ff_0081, -0x55)},
			vector[int64](0x7ff0_7f80_81ff_0081, -0x55)},
		{"f32x4.relaxed_min", vectors{vector(0, negZero32, nan32, 1), vector(negZero32, 0, 1, nan32)},
			vector(negZero32, negZero32, nan32, nan32)},
		{"f32x4.relaxed_max", vectors{vector(0, negZero32, nan32, 1), vector(negZero32, 0, 1, nan32)},
			vector(0, 0, nan32, nan32)},
		{"f64x2.relaxed_min", vectors{vector(negZero, 1), vector(0, nan)}, vector(negZero, nan)},
		{"f64x2.relaxed_max", vectors{vector[float64](0, 1), vector(negZero, nan)}, vector(0, nan)},
		{"i16x8.relaxed_q15mulr_s", vectors{
			vector[int16](-32768, -32768, 32767, 16384, 1, 2, 3, 4),
			vector[int16](-32768, 32767, 32767, 16384, 16384, 16384, 16384, 0),
		}, vector[int16](32767, -32767, 32766, 8192, 1, 1, 2, 0)},
		{"i16x8.relaxed_dot_i8x16_i7x16_s", vectors{
			vector[int8](-128, -128, -128, -128, 127, 127, 127, 127, 0, 1, 2, 3, 4, 5, 6, 7),
			vector[int8](-128, -128, -127, -127, -128, -128, -1, -1, 0, 1, 2, 3, 4, 5, 6, 7),
		}, vector[int16](-32768, 32512, -32512, -254, 1, 13, 41, 85)},
		{"i32x4.relaxed_dot_i8x16_i7x16_add_s", vectors{
			vector[int8](-128, -128, -128, -128, -128, -128, -128, -128, 127, 127, 127, 127, 1, 2, 3, 4),
			vector[int8](-128, -128, -128, -128, -127, -127, -127, -127, -128, -128, -128, -128, 5, 6, 7, 8),
			vector[int32](1, 2, 3, 4),
		}, vector[int32](-65535, 65026, -65021, 74)},
	}

	// The module, in bytes since the versions of wabt do not agree on the names
	// of the dot products: a function for each instruction, which is there again
	// after the return.
	const v128 = 0x7b
	types := []byte{3, 0x60, 1, v128, 1, v128, 0x60, 2, v128, v128, 1, v128, 0x60, 3, v128, v128, v128, 1, v128}
	funcs, exports, bodies := []byte{byte(len(cases))}, []byte{byte(len(cases))}, []byte{byte(len(cases))}
	var calls strings.Builder
	for i, c := range cases {
		var code []byte
		var operands []string
		for n, v := range c.operands {
			code = append(code, 0x20, byte(n)) // local.get
			operands = append(operands, fmt.Sprintf("%#v", v))
		}
		code = append(code, 0xfd, 0x80|byte(i), 2) // the opcode 0x100+i
		body := slices.Concat([]byte{0}, code, []byte{0x0f}, code, []byte{0x0b})
		funcs = append(funcs, byte(len(c.operands)-1))
		exports = append(exports, 1, 'a'+byte(i), 0, byte(i))
		bodies = append(append(bodies, byte(len(body))), body...)
		signs := uint64(0)
		if 0x0d <= i && i <= 0x10 { // min and max give NaNs in the second half
			signs = 1<<63 | 1<<31
		}
		fmt.Fprintf(&calls, "\trequire(%q, $CALL{%c}(%s), %#v, %#x)\n", c.name, 'A'+i, strings.Join(operands, ", "), c.want, signs)
	}
	bin := []byte("\x00asm\x01\x00\x00\x00")
	for _, s := range []struct {
		id      byte
		content []byte
	}{{1, types}, {3, funcs}, {7, exports}, {10, bodies}} {
		bin = append(binary.AppendUvarint(append(bin, s.id), uint64(len(s.content))), s.content...)
	}
	requireSameAsPure(t, bin, transpile.Options{}, `package main

import (
	"fmt"

	"prog/pkg"
)

// A NaN can have either sign: signs are the bits of got[1] that can differ.
func require(name string, got, want [2]uint64, signs uint64) {
	got[1] &^= signs
	if got != want {
		panic(fmt.Sprintf("%s gives %#x, not %#x", name, got, want))
	}
}

func main() {
	m := pkg.New()
`+calls.String()+"}\n")
}

// vector returns the vector of lanes.
func vector[T int8 | int16 | int32 | uint32 | int64 | float32 | float64](lanes ...T) [2]uint64 {
	b, err := binary.Append(nil, binary.LittleEndian, lanes)
	if err != nil {
		panic(err)
	}
	return [2]uint64{binary.LittleEndian.Uint64(b), binary.LittleEndian.Uint64(b[8:])}
}
