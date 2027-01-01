package vecasm

import (
	"fmt"
	"math/bits"

	"github.com/goccy/wasm2go/internal/ssa"
)

// Of a load of an integer, the second instruction is for one of 64 bits.
var (
	x64Loads = map[ssa.Op][2]string{
		ssa.OpLoad8U: {"MOVBLZX", "MOVBLZX"}, ssa.OpLoad8S: {"MOVBLSX", "MOVBQSX"},
		ssa.OpLoad16U: {"MOVWLZX", "MOVWLZX"}, ssa.OpLoad16S: {"MOVWLSX", "MOVWQSX"},
		ssa.OpLoad32: {"MOVL", "MOVL"}, ssa.OpLoad32U: {"MOVL", "MOVL"}, ssa.OpLoad32S: {"MOVL", "MOVLQSX"},
		ssa.OpLoad64: {"", "MOVQ"}, ssa.OpLoadF32: {"VMOVSS"}, ssa.OpLoadF64: {"VMOVSD"},
	}
	// bits is the size of what an integer is stored as.
	x64Stores = map[ssa.Op]struct {
		name string
		bits int
	}{
		ssa.OpStore8: {"MOVB", 8}, ssa.OpStore16: {"MOVW", 16}, ssa.OpStore32: {"MOVL", 32}, ssa.OpStore64: {"MOVQ", 64},
		ssa.OpStoreF32: {name: "VMOVSS"}, ssa.OpStoreF64: {name: "VMOVSD"},
	}
)

// The operations that are one instruction. That of a binary one changes its first
// argument into the result.
var (
	x64Binary = map[ssa.Op]string{
		ssa.OpSub32: "SUBL", ssa.OpSub64: "SUBQ", ssa.OpMul32: "IMULL", ssa.OpMul64: "IMULQ", ssa.OpAnd32: "ANDL", ssa.OpAnd64: "ANDQ",
		ssa.OpOr32: "ORL", ssa.OpOr64: "ORQ", ssa.OpXor32: "XORL", ssa.OpXor64: "XORQ",
	}
	x64Shifts = map[any]string{
		ssa.OpShl32: "SHLL", ssa.OpShl64: "SHLQ", ssa.OpShrS32: "SARL", ssa.OpShrS64: "SARQ", ssa.OpShrU32: "SHRL", ssa.OpShrU64: "SHRQ",
		"i32_rotl": "ROLL", "i64_rotl": "ROLQ", "i32_rotr": "RORL", "i64_rotr": "RORQ",
	}
	x64Unary = map[any]string{
		"i32_extend8_s": "MOVBLSX", "i32_extend16_s": "MOVWLSX", "i64_extend8_s": "MOVBQSX", "i64_extend16_s": "MOVWQSX",
		"i64_extend32_s": "MOVLQSX", "i64_extend_i32_s": "MOVLQSX", "i32_wrap_i64": "MOVL",
		"i32_popcnt": "POPCNTL", "i64_popcnt": "POPCNTQ",
		"i32_reinterpret_f32": "VMOVD", "f32_reinterpret_i32": "VMOVD", "i64_reinterpret_f64": "VMOVQ", "f64_reinterpret_i64": "VMOVQ",
	}
	x64FloatBinary = map[any]string{
		"f32_add": "VADDSS", "f64_add": "VADDSD", "f32_sub": "VSUBSS", "f64_sub": "VSUBSD",
		"f32_mul": "VMULSS", "f64_mul": "VMULSD", "f32_div": "VDIVSS", "f64_div": "VDIVSD",
	}
	// Those on a float whose result has the upper bits of a second argument.
	x64FloatUnary = map[any]x64Op{
		"f32_sqrt": {name: "VSQRTSS"}, "f64_sqrt": {name: "VSQRTSD"}, "f64_promote_f32": {name: "VCVTSS2SD"}, "f32_demote_f64": {name: "VCVTSD2SS"},
		"f32_nearest": {"VROUNDSS", "$8"}, "f64_nearest": {"VROUNDSD", "$8"}, "f32_floor": {"VROUNDSS", "$9"}, "f64_floor": {"VROUNDSD", "$9"},
		"f32_ceil": {"VROUNDSS", "$10"}, "f64_ceil": {"VROUNDSD", "$10"}, "f32_trunc": {"VROUNDSS", "$11"}, "f64_trunc": {"VROUNDSD", "$11"},
	}
	// Those from an integer. One of 32 bits without a sign is converted as one of
	// 64.
	x64FromInteger = map[any]string{
		"f32_convert_i32_s": "VCVTSI2SSL", "f32_convert_i32_u": "VCVTSI2SSQ", "f32_convert_i64_s": "VCVTSI2SSQ",
		"f64_convert_i32_s": "VCVTSI2SDL", "f64_convert_i32_u": "VCVTSI2SDQ", "f64_convert_i64_s": "VCVTSI2SDQ",
	}
	// The conversions to an integer that give the nearest one there is.
	x64ToInteger = map[any]struct{ double, signed bool }{
		"i32_trunc_sat_f32_s": {false, true}, "i32_trunc_sat_f32_u": {false, false}, "i32_trunc_sat_f64_s": {true, true}, "i32_trunc_sat_f64_u": {true, false},
		"i64_trunc_sat_f32_s": {false, true}, "i64_trunc_sat_f32_u": {false, false}, "i64_trunc_sat_f64_s": {true, true}, "i64_trunc_sat_f64_u": {true, false},
	}
)

// x64Op is an instruction with the constant that it begins with, if it has one.
type x64Op struct{ name, k string }

func (o x64Op) write(w *writer, rs ...reg) {
	if o.k != "" {
		w.with(o.name, []string{o.k}, rs...)
		return
	}
	w.on(o.name, rs...)
}

// locate returns how an instruction gets to what is off bytes from addr, an
// address of the program.
func (s x64) locate(addr *ssa.Value, off uint64) location {
	addr, off = s.split(addr, off)
	k, isConst := constantOf(addr)
	if isConst {
		off += k.lo
	}
	near := off & (1<<31 - 1)
	p := location{[]*value{s.place(off - near)}, near}
	if !isConst {
		p.regs = append(p.regs, s.use(addr))
	}
	return p
}

// there returns the operand for the location, whose registers are the first ones
// of a.
func (p location) there(w *writer, a []reg) string {
	if len(p.regs) == 1 {
		return fmt.Sprintf("%d(%s)", p.off, w.name(a[0]))
	}
	return fmt.Sprintf("%d(%s)(%s*1)", p.off, w.name(a[0]), w.name(a[1]))
}

func (s x64) load(v *ssa.Value, op string, off uint64) {
	p := s.locate(v.Args[0], off)
	s.add(&inst{dst: s.result(v), args: p.regs, write: func(w *writer, d reg, a []reg) { w.op(op, p.there(w, a), w.name(d)) }})
}

func (s x64) store(v, what *ssa.Value, op string, off uint64) {
	p := s.locate(v.Args[0], off)
	n := len(p.regs)
	s.add(&inst{args: append(p.regs, s.operand(what)), write: func(w *writer, _ reg, a []reg) { w.op(op, w.name(a[n]), p.there(w, a)) }})
}

// storeConstant selects the store of a constant that the instruction has, and
// reports whether there is one. It extends the sign of 32 bits.
func (s x64) storeConstant(v *ssa.Value) bool {
	op := x64Stores[v.Op]
	k, ok := constantOf(v.Args[1])
	if !ok || op.bits == 0 {
		return false
	}
	x := int64(k.lo) << (64 - op.bits) >> (64 - op.bits)
	if x != int64(int32(x)) {
		return false
	}
	p := s.locate(v.Args[0], uint64(v.AuxInt))
	s.add(&inst{args: p.regs, write: func(w *writer, _ reg, a []reg) { w.op(op.name, number(x), p.there(w, a)) }})
	return true
}

func (s x64) compute(v *ssa.Value) {
	if ops, ok := x64Loads[v.Op]; ok {
		op := ops[0]
		if v.Type == ssa.TypeI64 {
			op = ops[1]
		}
		s.load(v, op, uint64(v.AuxInt))
		return
	}
	if op, ok := x64Stores[v.Op]; ok {
		if !s.storeConstant(v) {
			s.store(v, v.Args[1], op.name, uint64(v.AuxInt))
		}
		return
	}
	if _, ok := x64Comparisons[v.Op]; ok {
		s.set(v)
		return
	}
	if op, ok := x64Shifts[v.Op]; ok {
		s.shift(v, op)
		return
	}
	switch v.Op {
	case ssa.OpAdd32, ssa.OpAdd64:
		s.sum(v)
	case ssa.OpSub32, ssa.OpSub64, ssa.OpMul32, ssa.OpMul64, ssa.OpAnd32, ssa.OpAnd64, ssa.OpOr32, ssa.OpOr64, ssa.OpXor32, ssa.OpXor64:
		s.integer(v)
	case ssa.OpExtend32To64S:
		s.one(v, x64Op{name: "MOVLQSX"}, v.Args[0])
	case ssa.OpTrunc64To32:
		s.one(v, x64Op{name: "MOVL"}, v.Args[0])
	case ssa.OpHelperCall:
		s.scalar(v)
	case ssa.OpSimdCall:
		s.vector(v)
	case ssa.OpSimdMemCall:
		s.vectorMemory(v)
	default:
		s.callGo(v)
	}
}

// one selects the instruction op for v, from x to the result.
func (s x64) one(v *ssa.Value, op x64Op, x *ssa.Value) {
	s.unary(v, x, func(w *writer, d, x reg) { op.write(w, x, d) })
}

// changed selects the instruction op for v, which changes x into the result, with
// the operands first.
func (s x64) changed(v, x *ssa.Value, op string, first ...string) {
	s.add(&inst{dst: s.result(v), args: []*value{s.operand(x)}, tied: true, write: func(w *writer, d reg, _ []reg) { w.with(op, first, d) }})
}

// set selects the instructions that make the condition v an integer.
func (s x64) set(v *ssa.Value) {
	t, _ := s.comparison(v)
	s.add(&inst{dst: s.result(v), args: t.args, write: func(w *writer, d reg, a []reg) {
		t.flags(w, a)
		t.cond.set(w, d)
	}})
}

// address selects the instruction that makes v the sum of x, of y multiplied by
// scale if it is not nil, and of k.
func (s x64) address(v, x, y *ssa.Value, scale int, k int64) {
	size := x64Size(v.Type)
	if y == nil {
		s.unary(v, x, func(w *writer, d, x reg) {
			if d == x {
				w.with("ADD"+size, []string{number(k)}, d)
				return
			}
			w.op("LEA"+size, fmt.Sprintf("%d(%s)", k, w.name(x)), w.name(d))
		})
		return
	}
	s.add(&inst{dst: s.result(v), args: []*value{s.operand(x), s.operand(y)}, write: func(w *writer, d reg, a []reg) {
		switch {
		case scale == 1 && d == a[0]:
			w.on("ADD"+size, a[1], d)
		case scale == 1 && d == a[1]:
			w.on("ADD"+size, a[0], d)
		default:
			w.op("LEA"+size, fmt.Sprintf("(%s)(%s*%d)", w.name(a[0]), w.name(a[1]), scale), w.name(d))
		}
	}})
}

// sum selects the instruction of an addition of integers.
func (s x64) sum(v *ssa.Value) {
	if x, k, ok := constantArg(v); ok {
		if k, ok := signed(k, v.Type); ok {
			s.address(v, x, nil, 0, k)
			return
		}
	}
	for i, y := range v.Args {
		if y = resolve(y); y.Type != v.Type || !s.only(y) || y.Op != ssa.OpShl32 && y.Op != ssa.OpShl64 {
			continue
		}
		if k, ok := constantOf(y.Args[1]); ok && k.lo > 0 && k.lo <= 3 {
			s.address(v, v.Args[1-i], y.Args[0], 1<<k.lo, 0)
			return
		}
	}
	s.address(v, v.Args[0], v.Args[1], 1, 0)
}

// integer selects the instruction of an operation on two integers but for an
// addition.
func (s x64) integer(v *ssa.Value) {
	op, size := x64Binary[v.Op], x64Size(v.Type)
	if x, k, ok := constantArg(v); ok && s.withConstant(v, x, k) {
		return
	}
	isSub := v.Op == ssa.OpSub32 || v.Op == ssa.OpSub64
	if k, ok := constantOf(v.Args[0]); ok && isSub {
		y := resolve(v.Args[1])
		switch {
		case k.lo < 1<<31 && s.only(y) && (y.Aux == "i32_clz" || y.Aux == "i64_clz"):
			s.highestBit(v, y, func(w *writer, d reg, n int64) {
				if n = int64(k.lo) - n; n != 0 {
					w.with("ADD"+size, []string{number(n)}, d)
				}
			})
			return
		case k.lo == 0:
			s.changed(v, y, "NEG"+size)
			return
		}
	}
	s.add(&inst{dst: s.result(v), args: []*value{s.operand(v.Args[0]), s.operand(v.Args[1])}, tied: true, commute: !isSub, write: func(w *writer, d reg, a []reg) {
		w.on(op, a[1], d)
	}})
}

// withConstant selects the instruction of an operation on x and the constant k,
// and reports whether there is one.
func (s x64) withConstant(v, x *ssa.Value, k uint64) bool {
	size := x64Size(v.Type)
	n, ok := signed(k, v.Type)
	switch v.Op {
	case ssa.OpSub32, ssa.OpSub64:
		if ok = ok && n != -1<<31; ok {
			s.address(v, x, nil, 0, -n)
		}
		return ok
	case ssa.OpMul32, ssa.OpMul64:
		switch {
		case bits.OnesCount64(k) == 1:
			s.shiftBy(v, x, "SHL"+size, uint64(bits.TrailingZeros64(k)))
			return true
		case k == 3 || k == 5 || k == 9:
			s.address(v, x, x, int(k-1), 0)
			return true
		case ok:
			s.unary(v, x, func(w *writer, d, x reg) { w.with("IMUL3"+size, []string{number(n)}, x, d) })
		}
		return ok
	case ssa.OpAnd32, ssa.OpAnd64:
		if op := map[uint64]string{1<<8 - 1: "MOVBLZX", 1<<16 - 1: "MOVWLZX", 1<<32 - 1: "MOVL"}[k]; op != "" {
			s.one(v, x64Op{name: op}, x)
			return true
		}
		if k>>32 == 0 {
			// That of 32 bits clears the others as well.
			s.changed(v, x, "ANDL", imm(k))
			return true
		}
	case ssa.OpXor32, ssa.OpXor64:
		if k == ones(v.Type) {
			s.changed(v, x, "NOT"+size)
			return true
		}
	}
	if ok {
		s.changed(v, x, x64Binary[v.Op], number(n))
	}
	return ok
}

// shiftBy selects the shift or rotation op for v by n bits.
func (s x64) shiftBy(v, x *ssa.Value, op string, n uint64) {
	switch {
	case n == 0:
		s.one(v, x64Op{name: "MOV" + x64Size(v.Type)}, x)
	case n == 1 && (op == "SHLL" || op == "SHLQ"):
		s.address(v, x, x, 1, 0)
	default:
		s.changed(v, x, op, imm(n))
	}
}

// shift selects a shift or a rotation. One by a register takes the number from CX,
// and as many bits of it as the program means.
func (s x64) shift(v *ssa.Value, op string) {
	if k, ok := constantOf(v.Args[1]); ok {
		s.shiftBy(v, v.Args[0], op, k.lo%uint64(bitsOf(v.Type)))
		return
	}
	s.add(&inst{dst: s.result(v), args: []*value{s.operand(v.Args[0]), s.operand(v.Args[1])}, tied: true, argIn: []regSet{0, 1 << regCX}, write: func(w *writer, d reg, _ []reg) {
		w.on(op, regCX, d)
	}})
}

// highestBit selects the instructions of v, which depends on zeros, the number of
// those above the highest bit of a value: what then writes for the register that
// has n less that number.
func (s x64) highestBit(v, zeros *ssa.Value, then func(w *writer, d reg, n int64)) {
	s.add(&inst{dst: s.result(v), args: []*value{s.use(zeros.Args[0])}, write: func(w *writer, d reg, a []reg) {
		if zeros.Type == ssa.TypeI64 {
			w.op("MOVQ", "$-1", w.name(x64Scratch))
			w.on("BSRQ", a[0], d)
			w.on("CMOVQEQ", x64Scratch, d)
			then(w, d, 63)
			return
		}
		// That of 2x+1, which is never zero.
		w.op("LEAQ", fmt.Sprintf("1(%s)(%s*1)", w.name(a[0]), w.name(a[0])), w.name(d))
		w.on("BSRQ", d, d)
		then(w, d, 32)
	}})
}

// scalar selects the instructions of a helper that works on integers or floats.
func (s x64) scalar(v *ssa.Value) {
	if op, ok := x64Unary[v.Aux]; ok {
		s.one(v, x64Op{name: op}, v.Args[0])
		return
	}
	if op, ok := x64FloatUnary[v.Aux]; ok {
		s.unary(v, v.Args[0], func(w *writer, d, x reg) { op.write(w, x, x, d) })
		return
	}
	if op, ok := x64FloatBinary[v.Aux]; ok {
		s.three(v, x64Op{name: op}, v.Args[0], v.Args[1])
		return
	}
	if op, ok := x64FromInteger[v.Aux]; ok {
		// What the upper bits come from is not to be waited for.
		s.add(&inst{dst: s.result(v), args: []*value{s.use(v.Args[0])}, write: func(w *writer, d reg, a []reg) {
			w.on("VXORPS", d, d, d)
			w.on(op, a[0], d, d)
		}})
		return
	}
	if op, ok := x64Shifts[v.Aux]; ok {
		s.shift(v, op)
		return
	}
	if _, ok := x64FloatComparisons[v.Aux]; ok {
		s.set(v)
		return
	}
	if d, ok := divisions[v.Aux]; ok {
		s.divide(v, d)
		return
	}
	if to, ok := x64ToInteger[v.Aux]; ok {
		s.truncate(v, to.double, to.signed)
		return
	}
	float := x64Floats{double: v.Type == ssa.TypeF64}
	switch v.Aux {
	case "i32_clz", "i64_clz":
		size := x64Size(v.Type)
		s.highestBit(v, v, func(w *writer, d reg, n int64) {
			w.on("NEG"+size, d)
			w.with("ADD"+size, []string{number(n)}, d)
		})
	case "i32_ctz":
		s.unary(v, v.Args[0], func(w *writer, d, x reg) {
			w.on("MOVL", x, x64Scratch)
			w.op("BTSQ", "$32", w.name(x64Scratch))
			w.on("BSFQ", x64Scratch, d)
		})
	case "i64_ctz":
		s.unary(v, v.Args[0], func(w *writer, d, x reg) {
			w.op("MOVL", "$64", w.name(x64Scratch))
			w.on("BSFQ", x, d)
			w.on("CMOVQEQ", x64Scratch, d)
		})
	case "i64_mul_hi_s", "i64_mul_hi_u":
		op := map[any]string{"i64_mul_hi_s": "IMULQ", "i64_mul_hi_u": "MULQ"}[v.Aux]
		s.add(&inst{dst: s.result(v), args: []*value{s.use(v.Args[0]), s.use(v.Args[1])}, dstIn: 1 << regDX, argIn: []regSet{1 << regAX, 0}, clobber: 1 << regAX,
			write: func(w *writer, _ reg, a []reg) { w.on(op, a[1]) }})
	case "f32_abs", "f64_abs":
		s.masked(v, "VANDPS", ^float.sign())
	case "f32_neg", "f64_neg":
		s.masked(v, "VXORPS", float.sign())
	case "f32_copysign", "f64_copysign":
		s.both(v, v.Args[0], v.Args[1], func(w *writer, d, x, y reg) {
			w.with("VANDPS", w.each(float.sign()), y, x64Vec)
			w.with("VANDPS", w.each(^float.sign()), x, d)
			w.on("VORPS", x64Vec, d, d)
		})
	case "f32_min", "f64_min", "f32_max", "f64_max":
		s.minMax(v, float, v.Aux == "f32_max" || v.Aux == "f64_max")
	case "f32_convert_i64_u", "f64_convert_i64_u":
		s.fromUnsigned(v, float)
	default:
		s.callGo(v)
	}
}

// fromUnsigned selects the conversion of an integer of 64 bits without a sign.
func (s x64) fromUnsigned(v *ssa.Value, float x64Floats) {
	convert, add := "VCVTSI2S"+float.letter()+"Q", "VADDS"+float.letter()
	s.add(&inst{dst: s.result(v), args: []*value{s.use(v.Args[0])}, temps: []regSet{intRegs}, write: func(w *writer, d reg, a []reg) {
		x, half, big, done := a[0], a[1], w.local(), w.local()
		w.on("VXORPS", d, d, d)
		w.on("TESTQ", x, x)
		w.op("JLT", big)
		w.on(convert, x, d, d)
		w.op("JMP", done)
		w.text(big + ":\n")
		// Half of it, whose last bit also stands for the one that is gone.
		w.on("MOVQ", x, half)
		w.with("SHRQ", []string{"$1"}, half)
		w.on("MOVL", x, x64Scratch)
		w.with("ANDL", []string{"$1"}, x64Scratch)
		w.on("ORQ", x64Scratch, half)
		w.on(convert, half, d, d)
		w.on(add, d, d, d)
		w.text(done + ":\n")
	}})
}

// truncate selects the conversion of a float to the nearest integer there is, and
// to 0 for a NaN. The instruction gives the smallest integer with a sign for what
// it has none for.
func (s x64) truncate(v *ssa.Value, double, isSigned bool) {
	letter := x64Floats{double: double}.letter()
	size := x64Size(v.Type)
	compare, toInt := "VUCOMIS"+letter, "VCVTTS"+letter+"2SI"
	s.add(&inst{dst: s.result(v), args: []*value{s.use(v.Args[0])}, write: func(w *writer, d reg, a []reg) {
		x, done := a[0], w.local()
		switch {
		case isSigned:
			if size == "Q" {
				toInt += "Q"
			}
			w.on(toInt, x, d)
			w.op("CMP"+size, w.name(d), "$1")
			w.op("JOC", done) // not the smallest integer
			w.on("XORL", d, d)
			w.on(compare, x, x)
			w.op("JPS", done)
			w.on("VXORPS", x64Vec, x64Vec, x64Vec)
			w.on(compare, x64Vec, x)
			w.on("SETCS", d)
			w.on("MOVBLZX", d, d)
			// 1 for a negative one: this makes 0 or -1 of it, and the upper bit the
			// other way is the smallest or the largest integer.
			w.with("ADD"+size, []string{"$-1"}, d)
			w.with("BTC"+size, []string{number(int64(bitsOf(v.Type) - 1))}, d)
		case size == "L":
			w.on(toInt+"Q", x, d)
			w.on("MOVL", d, x64Scratch)
			w.on("CMPQ", x64Scratch, d)
			w.op("JEQ", done)
			w.on("XORL", d, d)
			w.on("VXORPS", x64Vec, x64Vec, x64Vec)
			w.on(compare, x64Vec, x)
			w.op("JLS", done)
			w.with("MOVL", []string{"$-1"}, d)
		default:
			big := w.local()
			limit := w.each(0x43E0000000000000) // 2 to the power of 63
			if !double {
				limit = w.each(0x5F0000005F000000)
			}
			w.with("VMOVUPS", limit, x64Vec)
			w.on(compare, x64Vec, x)
			w.op("JCC", big)
			w.on(toInt+"Q", x, d)
			w.on("TESTQ", d, d)
			w.op("JGE", done)
			w.on("XORL", d, d)
			w.op("JMP", done)
			w.text(big + ":\n")
			w.on("VSUBS"+letter, x64Vec, x, x64Vec)
			w.on(toInt+"Q", x64Vec, d)
			w.with("BTCQ", []string{"$63"}, d)
			w.op("JCC", done)
			w.with("MOVQ", []string{"$-1"}, d) // the bit was set: too large again
		}
		w.text(done + ":\n")
	}})
}

func (s x64) divide(v *ssa.Value, div division) {
	size := x64Size(v.Type)
	k, isConst := constantOf(v.Args[1])
	if isConst && !div.signed && bits.OnesCount64(k.lo) == 1 {
		if !div.rem {
			s.shiftBy(v, v.Args[0], "SHR"+size, uint64(bits.TrailingZeros64(k.lo)))
			return
		}
		if (k.lo-1)>>32 == 0 {
			s.changed(v, v.Args[0], "ANDL", imm(k.lo-1))
			return
		}
	}
	zero, overflow := s.traps(v, div)
	// The instruction divides DX and AX by its operand, makes the quotient AX and
	// the remainder DX, and traps if the quotient is too large.
	in := &inst{dst: s.result(v), args: []*value{s.use(v.Args[0]), s.use(v.Args[1])}, dstIn: 1 << regAX, argIn: []regSet{1 << regAX, 0}, clobber: 1 << regDX}
	if div.rem {
		in.dstIn, in.clobber = 1<<regDX, 1<<regAX|1<<regDX
	}
	in.write = func(w *writer, _ reg, a []reg) {
		y := a[1]
		if zero.Helper {
			w.on("TEST"+size, y, y)
			w.op("JEQ", w.trap(zero))
		}
		if !div.signed {
			w.on("XORL", regDX, regDX)
			w.on("DIV"+size, y)
			return
		}
		minus := !isConst || k.lo == ones(v.Type) // whether y can be -1
		divide, done := "", ""
		if minus {
			divide, done = w.local(), w.local()
			w.op("CMP"+size, w.name(y), "$-1")
			w.op("JNE", divide)
			if div.rem {
				w.on("XORL", regDX, regDX)
			} else {
				w.on("NEG"+size, regAX)
				w.op("JOS", w.trap(overflow))
			}
			w.op("JMP", done)
			w.text(divide + ":\n")
		}
		w.op(map[string]string{"L": "CDQ", "Q": "CQO"}[size])
		w.on("IDIV"+size, y)
		if minus {
			w.text(done + ":\n")
		}
	}
	s.add(in)
}
