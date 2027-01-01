package vecasm

import (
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

// memoryOp is a load or a store. Without a name, Go's assembler has none for it
// with an address in two registers.
type memoryOp struct {
	name string
	word uint32
}

var (
	loads = map[ssa.Op]memoryOp{
		ssa.OpLoad8U: {name: "MOVBU"}, ssa.OpLoad8S: {name: "MOVB"}, ssa.OpLoad16U: {name: "MOVHU"}, ssa.OpLoad16S: {name: "MOVH"},
		ssa.OpLoad32: {name: "MOVWU"}, ssa.OpLoad32U: {name: "MOVWU"}, ssa.OpLoad32S: {name: "MOVW"}, ssa.OpLoad64: {name: "MOVD"},
		ssa.OpLoadF32: {name: "FMOVS"}, ssa.OpLoadF64: {name: "FMOVD"},
	}
	// Those that extend the sign to 32 bits.
	loads32 = map[ssa.Op]memoryOp{ssa.OpLoad8S: {word: 0x38E06800}, ssa.OpLoad16S: {word: 0x78E06800}}
	stores  = map[ssa.Op]memoryOp{
		ssa.OpStore8: {name: "MOVB"}, ssa.OpStore16: {name: "MOVH"}, ssa.OpStore32: {name: "MOVW"}, ssa.OpStore64: {name: "MOVD"},
		ssa.OpStoreF32: {name: "FMOVS"}, ssa.OpStoreF64: {name: "FMOVD"},
	}
	vectorLoad, vectorStore = memoryOp{word: 0x3CE06800}, memoryOp{word: 0x3CA06800}
)

// address returns the two registers whose sum is the address of what is off
// bytes from base, which is an address of the program.
func (w *writer) address(base, memory reg, off uint64) (reg, reg) {
	switch {
	case off == 0:
		return memory, base
	case off < 1<<24:
		w.op("ADD", imm(off), base.String(), scratch.String())
	default:
		w.op("MOVD", imm(off), scratch.String())
		w.op("ADD", base.String(), scratch.String())
	}
	return memory, scratch
}

// load selects the load op for v, and then the instruction of that encoding for
// its result, if it is not 0.
func (s *selector) load(v *ssa.Value, op memoryOp, off uint64, then uint32) {
	s.add(&inst{dst: s.result(v), args: []*value{s.use(v.Args[0]), s.memory}, write: func(w *writer, d reg, a []reg) {
		x, y := w.address(a[0], a[1], off)
		if op.name == "" {
			w.word(op.word, d, x, y)
		} else {
			w.op(op.name, "("+x.String()+")("+y.String()+")", d.String())
		}
		if then != 0 {
			w.word(then, d, d, 0)
		}
	}})
}

func (s *selector) store(v, what *ssa.Value, op memoryOp, off uint64) {
	s.add(&inst{args: []*value{s.use(v.Args[0]), s.memory, s.use(what)}, write: func(w *writer, _ reg, a []reg) {
		x, y := w.address(a[0], a[1], off)
		if op.name == "" {
			w.word(op.word, a[2], x, y)
			return
		}
		w.op(op.name, a[2].String(), "("+x.String()+")("+y.String()+")")
	}})
}

// binary selects op for v. Its last operand comes first in the text.
func (s *selector) binary(v *ssa.Value, op string) {
	s.add(&inst{dst: s.result(v), args: []*value{s.use(v.Args[0]), s.use(v.Args[1])}, write: func(w *writer, d reg, a []reg) {
		w.op(op, a[1].String(), a[0].String(), d.String())
	}})
}

// unary selects what write writes for v, which has one argument that counts.
func (s *selector) unary(v, x *ssa.Value, write func(w *writer, d, n reg)) {
	s.add(&inst{dst: s.result(v), args: []*value{s.use(x)}, write: func(w *writer, d reg, a []reg) { write(w, d, a[0]) }})
}

// immediate returns the instruction and the operand for op with the constant k,
// of size bits, as the last argument, if there is one that the assembler writes
// as one instruction.
func immediate(op ssa.Op, k uint64, size int) (string, uint64, bool) {
	all := ^uint64(0) >> (64 - size)
	switch op {
	case ssa.OpAdd32, ssa.OpAdd64, ssa.OpSub32, ssa.OpSub64:
		if k < 1<<12 {
			return binaryOps[op], k, true
		}
		contrary := map[ssa.Op]ssa.Op{ssa.OpAdd32: ssa.OpSub32, ssa.OpAdd64: ssa.OpSub64, ssa.OpSub32: ssa.OpAdd32, ssa.OpSub64: ssa.OpAdd64}[op]
		return binaryOps[contrary], -k & all, -k&all < 1<<12
	case ssa.OpAnd32, ssa.OpAnd64, ssa.OpOr32, ssa.OpOr64, ssa.OpXor32, ssa.OpXor64:
		// One run of ones, or of zeros.
		run := func(k uint64) bool { return k != 0 && k != all && k&(k+k&-k) == 0 }
		return binaryOps[op], k, run(k) || run(^k&all)
	case ssa.OpShl32, ssa.OpShl64, ssa.OpShrS32, ssa.OpShrS64, ssa.OpShrU32, ssa.OpShrU64:
		return binaryOps[op], k % uint64(size), true
	}
	return "", 0, false
}

// bitsOf returns the size of an integer of type t.
func bitsOf(t ssa.Type) int {
	if t == ssa.TypeI64 {
		return 64
	}
	return 32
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
	if op, ok := binaryOps[v.Op]; ok {
		x, y := v.Args[0], v.Args[1]
		switch v.Op {
		case ssa.OpAdd32, ssa.OpAdd64, ssa.OpAnd32, ssa.OpAnd64, ssa.OpOr32, ssa.OpOr64, ssa.OpXor32, ssa.OpXor64:
			if _, ok := constantOf(x); ok {
				x, y = y, x
			}
		}
		if k, ok := constantOf(y); ok {
			if op, k, ok := immediate(v.Op, k.lo, bitsOf(v.Type)); ok {
				s.unary(v, x, func(w *writer, d, n reg) { w.op(op, imm(k), n.String(), d.String()) })
				return
			}
		}
		s.binary(v, op)
		return
	}
	if _, ok := comparisons[v.Op]; ok {
		s.set(v)
		return
	}
	switch v.Op {
	case ssa.OpExtend32To64S:
		s.named(v, "SXTW")
	case ssa.OpTrunc64To32:
		s.named(v, "MOVWU")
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

// named selects the instruction op, which has one argument, for v.
func (s *selector) named(v *ssa.Value, op string) {
	s.unary(v, v.Args[0], func(w *writer, d, n reg) { w.op(op, n.String(), d.String()) })
}

// set selects the instructions that make the condition v an integer.
func (s *selector) set(v *ssa.Value) {
	t, _ := s.comparison(v)
	s.add(&inst{dst: s.result(v), args: t.args, write: func(w *writer, d reg, a []reg) { t.set(w, d, a) }})
}

// scalar selects the instructions of a helper that works on integers or floats.
func (s *selector) scalar(v *ssa.Value) {
	if op, ok := unaryHelpers[v.Aux]; ok {
		s.named(v, op)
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
			w.op("FMOVD", n.String(), vecScratch.String())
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
