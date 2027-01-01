package vecasm

import (
	"fmt"
	"math/bits"

	"github.com/goccy/wasm2go/internal/ssa"
)

// The operations that are one instruction of Go's assembler.
var (
	binaryOps = map[ssa.Op]string{
		ssa.OpAdd32: "ADDW", ssa.OpAdd64: "ADD", ssa.OpSub32: "SUBW", ssa.OpSub64: "SUB", ssa.OpMul32: "MULW", ssa.OpMul64: "MUL",
		ssa.OpAnd32: "ANDW", ssa.OpAnd64: "AND", ssa.OpOr32: "ORRW", ssa.OpOr64: "ORR", ssa.OpXor32: "EORW", ssa.OpXor64: "EOR",
		ssa.OpShl32: "LSLW", ssa.OpShl64: "LSL", ssa.OpShrS32: "ASRW", ssa.OpShrS64: "ASR", ssa.OpShrU32: "LSRW", ssa.OpShrU64: "LSR",
	}
	binaryHelpers = map[any]string{
		"i32_rotr": "RORW", "i64_rotr": "ROR", "i64_mul_hi_s": "SMULH", "i64_mul_hi_u": "UMULH",
		"f32_add": "FADDS", "f64_add": "FADDD", "f32_sub": "FSUBS", "f64_sub": "FSUBD",
		"f32_mul": "FMULS", "f64_mul": "FMULD", "f32_div": "FDIVS", "f64_div": "FDIVD",
		"f32_min": "FMINS", "f64_min": "FMIND", "f32_max": "FMAXS", "f64_max": "FMAXD",
	}
	unaryHelpers = map[any]string{
		"i32_clz": "CLZW", "i64_clz": "CLZ", "i32_wrap_i64": "MOVWU",
		"i32_extend8_s": "SXTBW", "i32_extend16_s": "SXTHW", "i64_extend8_s": "SXTB", "i64_extend16_s": "SXTH",
		"i64_extend32_s": "SXTW", "i64_extend_i32_s": "SXTW",
		"f32_abs": "FABSS", "f64_abs": "FABSD", "f32_neg": "FNEGS", "f64_neg": "FNEGD",
		"f32_sqrt": "FSQRTS", "f64_sqrt": "FSQRTD", "f32_nearest": "FRINTNS", "f64_nearest": "FRINTND",
		"f32_ceil": "FRINTPS", "f64_ceil": "FRINTPD", "f32_floor": "FRINTMS", "f64_floor": "FRINTMD",
		"f32_trunc": "FRINTZS", "f64_trunc": "FRINTZD", "f64_promote_f32": "FCVTSD", "f32_demote_f64": "FCVTDS",
		"i32_reinterpret_f32": "FMOVS", "f32_reinterpret_i32": "FMOVS", "i64_reinterpret_f64": "FMOVD", "f64_reinterpret_i64": "FMOVD",
		"f32_convert_i32_s": "SCVTFWS", "f32_convert_i32_u": "UCVTFWS", "f32_convert_i64_s": "SCVTFS", "f32_convert_i64_u": "UCVTFS",
		"f64_convert_i32_s": "SCVTFWD", "f64_convert_i32_u": "UCVTFWD", "f64_convert_i64_s": "SCVTFD", "f64_convert_i64_u": "UCVTFD",
		"i32_trunc_sat_f32_s": "FCVTZSSW", "i32_trunc_sat_f32_u": "FCVTZUSW", "i32_trunc_sat_f64_s": "FCVTZSDW", "i32_trunc_sat_f64_u": "FCVTZUDW",
		"i64_trunc_sat_f32_s": "FCVTZSS", "i64_trunc_sat_f32_u": "FCVTZUS", "i64_trunc_sat_f64_s": "FCVTZSD", "i64_trunc_sat_f64_u": "FCVTZUD",
	}
)

// operand returns the value for v, of whose register an instruction reads 32 bits
// if v is an i32: they may be the lower ones of an i64.
func (s *selector) operand(v *ssa.Value) *value {
	if v.Type == ssa.TypeI32 {
		v = resolve(v)
		for s.only(v) && (v.Op == ssa.OpTrunc64To32 || v.Op == ssa.OpHelperCall && v.Aux == "i32_wrap_i64") {
			v = resolve(v.Args[0])
		}
	}
	return s.use(v)
}

// binary selects op for v. Its last operand comes first in the text.
func (s *selector) binary(v *ssa.Value, op string) { s.shifted(v, op, v.Args[0], v.Args[1], "") }

// shifted selects op for v with the operands x and y, of which the last one is
// shifted as shift says.
func (s *selector) shifted(v *ssa.Value, op string, x, y *ssa.Value, shift string) {
	s.add(&inst{dst: s.result(v), args: []*value{s.operand(x), s.operand(y)}, write: func(w *writer, d reg, a []reg) {
		w.op(op, a[1].String()+shift, a[0].String(), d.String())
	}})
}

// unary selects what write writes for v, which has one argument that counts.
func (s *selector) unary(v, x *ssa.Value, write func(w *writer, d, n reg)) {
	s.add(&inst{dst: s.result(v), args: []*value{s.operand(x)}, write: func(w *writer, d reg, a []reg) { write(w, d, a[0]) }})
}

// immediate returns the instruction and the operand for op with the constant k,
// of size bits, as the last argument, if there is one that the assembler writes
// as one instruction.
func immediate(op ssa.Op, k uint64, size int) (string, uint64, bool) {
	switch op {
	case ssa.OpAdd32, ssa.OpAdd64, ssa.OpSub32, ssa.OpSub64:
		if isAddend(k) {
			return binaryOps[op], k, true
		}
		k = -k << (64 - size) >> (64 - size)
		contrary := map[ssa.Op]ssa.Op{ssa.OpAdd32: ssa.OpSub32, ssa.OpAdd64: ssa.OpSub64, ssa.OpSub32: ssa.OpAdd32, ssa.OpSub64: ssa.OpAdd64}[op]
		return binaryOps[contrary], k, isAddend(k)
	case ssa.OpAnd32, ssa.OpAnd64, ssa.OpOr32, ssa.OpOr64, ssa.OpXor32, ssa.OpXor64:
		return binaryOps[op], k, isMask(k, size)
	case ssa.OpShl32, ssa.OpShl64, ssa.OpShrS32, ssa.OpShrS64, ssa.OpShrU32, ssa.OpShrU64:
		return binaryOps[op], k % uint64(size), true
	}
	return "", 0, false
}

// isAddend reports whether an instruction can add, subtract or compare with k.
func isAddend(k uint64) bool { return k < 1<<12 || k < 1<<24 && k&(1<<12-1) == 0 }

// isMask reports whether k, of size bits, can be an operand of a logical
// instruction: one run of ones, also around the end, or the same one again and
// again.
func isMask(k uint64, size int) bool {
	for ; size > 2 && k>>(size/2) == k&(1<<(size/2)-1); size /= 2 {
		k >>= size / 2
	}
	all := ^uint64(0) >> (64 - size)
	run := func(k uint64) bool { return k&(k+k&-k) == 0 }
	return k != 0 && k != all && (run(k) || run(^k&all))
}

// ones returns the integer of type t with all bits set.
func ones(t ssa.Type) uint64 { return ^uint64(0) >> (64 - bitsOf(t)) }

// bitsOf returns the size of an integer of type t.
func bitsOf(t ssa.Type) int {
	if t == ssa.TypeI64 {
		return 64
	}
	return 32
}

// constantArg returns the constant among the two arguments of v, and the other
// one. The last one may be any if the operation is none that lets them change
// places.
func constantArg(v *ssa.Value) (x *ssa.Value, k uint64, ok bool) {
	if c, ok := constantOf(v.Args[1]); ok {
		return v.Args[0], c.lo, true
	}
	switch v.Op {
	case ssa.OpAdd32, ssa.OpAdd64, ssa.OpMul32, ssa.OpMul64, ssa.OpAnd32, ssa.OpAnd64, ssa.OpOr32, ssa.OpOr64, ssa.OpXor32, ssa.OpXor64:
		if c, ok := constantOf(v.Args[0]); ok {
			return v.Args[1], c.lo, true
		}
	}
	return nil, 0, false
}

// withShift returns the argument and the bits of v, which is a shift that an
// instruction for the type t can do with its last operand.
func (s *selector) withShift(v *ssa.Value, t ssa.Type) (x *ssa.Value, shift string, ok bool) {
	v = resolve(v)
	sign, ok := map[ssa.Op]string{
		ssa.OpShl32: "<<", ssa.OpShl64: "<<", ssa.OpShrU32: ">>", ssa.OpShrU64: ">>", ssa.OpShrS32: "->", ssa.OpShrS64: "->",
	}[v.Op]
	if !ok || v.Type != t || !s.only(v) {
		return nil, "", false
	}
	k, ok := constantOf(v.Args[1])
	return v.Args[0], fmt.Sprintf("%s%d", sign, k.lo%uint64(bitsOf(t))), ok
}

// integer selects the instruction of an operation on two integers, which can do
// the work of one that an operand comes from, too.
func (s *selector) integer(v *ssa.Value) {
	if x, k, ok := constantArg(v); ok && s.withConstant(v, x, k) {
		return
	}
	op := binaryOps[v.Op]
	combined, ok := combinations[v.Op]
	if !ok {
		s.binary(v, op)
		return
	}
	for i, y := range v.Args {
		x := v.Args[1-i]
		if i == 0 && (v.Op == ssa.OpSub32 || v.Op == ssa.OpSub64) {
			if k, ok := constantOf(y); ok && k.lo == 0 {
				s.named(v, x, "NEG"+sizeOf(v.Type))
				return
			}
			continue
		}
		if z, shift, ok := s.withShift(y, v.Type); ok {
			s.shifted(v, op, x, z, shift)
			return
		}
		if y = resolve(y); y.Type != v.Type || !s.only(y) {
			continue
		}
		switch y.Op {
		case ssa.OpMul32, ssa.OpMul64:
			if combined.product != "" {
				s.add(&inst{dst: s.result(v), args: []*value{s.operand(y.Args[0]), s.operand(y.Args[1]), s.operand(x)}, write: func(w *writer, d reg, a []reg) {
					w.op(combined.product, a[1].String(), a[2].String(), a[0].String(), d.String())
				}})
				return
			}
		case ssa.OpXor32, ssa.OpXor64:
			if z, k, ok := constantArg(y); ok && combined.not != "" && k == ones(v.Type) {
				s.shifted(v, combined.not, x, z, "")
				return
			}
		}
	}
	s.binary(v, op)
}

// combinations has the operations whose last operand can be shifted, and the
// instructions for those whose last operand is a product, or has all its bits
// inverted.
var combinations = map[ssa.Op]struct{ product, not string }{
	ssa.OpAdd32: {product: "MADDW"}, ssa.OpAdd64: {product: "MADD"}, ssa.OpSub32: {product: "MSUBW"}, ssa.OpSub64: {product: "MSUB"},
	ssa.OpAnd32: {not: "BICW"}, ssa.OpAnd64: {not: "BIC"}, ssa.OpOr32: {not: "ORNW"}, ssa.OpOr64: {not: "ORN"},
	ssa.OpXor32: {not: "EONW"}, ssa.OpXor64: {not: "EON"},
}

// withConstant selects the instruction of an operation on x and the constant k,
// and reports whether there is one.
func (s *selector) withConstant(v, x *ssa.Value, k uint64) bool {
	size := uint64(bitsOf(v.Type))
	switch v.Op {
	case ssa.OpXor32, ssa.OpXor64:
		if k == ones(v.Type) {
			s.named(v, x, "MVN"+sizeOf(v.Type))
			return true
		}
	case ssa.OpMul32, ssa.OpMul64:
		if bits.OnesCount64(k) != 1 {
			return false
		}
		s.named(v, x, "LSL"+sizeOf(v.Type), imm(uint64(bits.TrailingZeros64(k))))
		return true
	case ssa.OpAnd32, ssa.OpAnd64:
		// A field of bits.
		y := resolve(x)
		if (y.Op == ssa.OpShrU32 || y.Op == ssa.OpShrU64) && y.Type == v.Type && s.only(y) && k != 0 && k&(k+1) == 0 {
			width := uint64(bits.Len64(k))
			if n, ok := constantOf(y.Args[1]); ok && n.lo%size+width <= size {
				s.unary(v, y.Args[0], func(w *writer, d, x reg) {
					w.op("UBFX"+sizeOf(v.Type), imm(n.lo%size), x.String(), imm(width), d.String())
				})
				return true
			}
		}
	}
	op, k, ok := immediate(v.Op, k, int(size))
	if ok {
		s.named(v, x, op, imm(k))
	}
	return ok
}

// compute selects the instructions of an operation that neither calls nor uses
// a global.
func (s *selector) compute(v *ssa.Value) {
	if op, ok := loads[v.Op]; ok {
		if narrow, ok := loads32[v.Op]; ok && v.Type == ssa.TypeI32 {
			op = narrow
		}
		s.load(v, op, uint64(v.AuxInt), 0)
		return
	}
	if op, ok := stores[v.Op]; ok {
		s.store(v, v.Args[1], op, uint64(v.AuxInt))
		return
	}
	if _, ok := binaryOps[v.Op]; ok {
		s.integer(v)
		return
	}
	if _, ok := comparisons[v.Op]; ok {
		s.set(v)
		return
	}
	switch v.Op {
	case ssa.OpExtend32To64S:
		s.named(v, v.Args[0], "SXTW")
	case ssa.OpTrunc64To32:
		s.named(v, v.Args[0], "MOVWU")
	case ssa.OpHelperCall:
		s.scalar(v)
	case ssa.OpSimdCall:
		s.vector(v)
	case ssa.OpSimdMemCall:
		s.vectorMemory(v)
	default:
		s.fail("%v", v.Op)
	}
}

// named selects the instruction op for v, with the operands first, and then x.
func (s *selector) named(v, x *ssa.Value, op string, first ...string) {
	s.unary(v, x, func(w *writer, d, n reg) { w.op(op, append(first[:len(first):len(first)], n.String(), d.String())...) })
}

// set selects the instructions that make the condition v an integer.
func (s *selector) set(v *ssa.Value) {
	t, _ := s.comparison(v)
	s.add(&inst{dst: s.result(v), args: t.args, write: func(w *writer, d reg, a []reg) {
		t.set(w, a)
		w.op("CSET", t.cond.String(), d.String())
	}})
}

// scalar selects the instructions of a helper that works on integers or floats.
func (s *selector) scalar(v *ssa.Value) {
	if op, ok := unaryHelpers[v.Aux]; ok {
		s.named(v, v.Args[0], op)
		return
	}
	if _, ok := floatComparisons[v.Aux]; ok {
		s.set(v)
		return
	}
	size := sizeOf(v.Type)
	switch v.Aux {
	case "i32_rotl", "i64_rotl", "i32_rotr", "i64_rotr":
		left := v.Aux == "i32_rotl" || v.Aux == "i64_rotl"
		if k, ok := constantOf(v.Args[1]); ok {
			n := k.lo
			if left {
				n = -n
			}
			n %= uint64(bitsOf(v.Type))
			s.unary(v, v.Args[0], func(w *writer, d, x reg) { w.op("ROR"+size, imm(n), x.String(), d.String()) })
			return
		}
		if left {
			s.add(&inst{dst: s.result(v), args: []*value{s.use(v.Args[0]), s.use(v.Args[1])}, write: func(w *writer, d reg, a []reg) {
				w.op("NEG"+size, a[1].String(), scratch.String())
				w.op("ROR"+size, scratch.String(), a[0].String(), d.String())
			}})
			return
		}
	case "i32_ctz", "i64_ctz":
		s.unary(v, v.Args[0], func(w *writer, d, n reg) {
			w.op("RBIT"+size, n.String(), d.String())
			w.op("CLZ"+size, d.String(), d.String())
		})
		return
	case "i32_popcnt", "i64_popcnt":
		s.unary(v, v.Args[0], func(w *writer, d, n reg) {
			w.op(moveOp(v.Type, vecScratch), n.String(), vecScratch.String()) // clears the rest
			w.op("VCNT", "V31.B8", "V31.B8")
			w.op("VUADDLV", "V31.B8", "V31")
			w.op("FMOVS", vecScratch.String(), d.String())
		})
		return
	case "f32_copysign", "f64_copysign":
		sign := uint64(1) << 63
		if v.Type == ssa.TypeF32 {
			sign = 1 << 31
		}
		s.add(&inst{dst: s.result(v), args: []*value{s.use(v.Args[0]), s.use(v.Args[1])}, tied: true, write: func(w *writer, d reg, a []reg) {
			w.op("MOVD", imm(sign), scratch.String())
			w.op("FMOVD", scratch.String(), vecScratch.String())
			w.op("VBIT", vecScratch.bytes(), a[1].bytes(), d.bytes())
		}})
		return
	}
	if d, ok := divisions[v.Aux]; ok {
		s.divide(v, d, size)
		return
	}
	if op, ok := binaryHelpers[v.Aux]; ok {
		s.binary(v, op)
		return
	}
	s.fail("%v", v.Aux)
}

type division struct{ signed, rem bool }

var divisions = map[any]division{
	"i32_div_s": {signed: true}, "i64_div_s": {signed: true}, "i32_div_u_s": {}, "i64_div_u_s": {},
	"i32_rem_s": {signed: true, rem: true}, "i64_rem_s": {signed: true, rem: true}, "i32_rem_u_s": {rem: true}, "i64_rem_u_s": {rem: true},
}

func (s *selector) divide(v *ssa.Value, div division, size string) {
	k, isConst := constantOf(v.Args[1])
	if isConst && !div.signed && bits.OnesCount64(k.lo) == 1 {
		n, op := uint64(bits.TrailingZeros64(k.lo)), "LSR"
		if div.rem {
			n, op = k.lo-1, "AND"
		}
		if n == 0 && div.rem {
			s.unary(v, v.Args[0], func(w *writer, d, _ reg) { w.op("MOVD", "ZR", d.String()) })
			return
		}
		s.unary(v, v.Args[0], func(w *writer, d, x reg) { w.op(op+size, imm(n), x.String(), d.String()) })
		return
	}
	minusOne := ^uint64(0) >> (64 - bitsOf(v.Type))
	var zero, overflow Callee
	if !isConst || k.lo == 0 {
		zero = s.helper("wasm_trap_div_zero")
	}
	if div.signed && !div.rem && (!isConst || k.lo == minusOne) {
		overflow = s.helper("wasm_trap_int_overflow")
	}
	op := "UDIV"
	if div.signed {
		op = "SDIV"
	}
	s.add(&inst{dst: s.result(v), args: []*value{s.use(v.Args[0]), s.use(v.Args[1])}, write: func(w *writer, d reg, a []reg) {
		x, y := a[0].String(), a[1].String()
		if zero.Helper {
			w.op("CBZ"+size, y, w.trap(zero))
		}
		if overflow.Helper {
			// x-1 overflows for the smallest integer alone.
			w.op("CMN"+size, "$1", y)
			w.op("CCMP"+size, "EQ", x, "$1", "$0")
			w.op("BVS", w.trap(overflow))
		}
		if !div.rem {
			w.op(op+size, y, x, d.String())
			return
		}
		w.op(op+size, y, x, scratch.String())
		w.op("MSUB"+size, y, x, scratch.String(), d.String())
	}})
}
