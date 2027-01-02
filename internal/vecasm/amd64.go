package vecasm

import (
	"encoding/binary"
	"fmt"

	"github.com/goccy/wasm2go/internal/ssa"
)

// The registers with a purpose of their own, and those that some instructions
// are bound to. SP is the stack pointer and BP the frame pointer.
const (
	regAX reg = 0
	regCX reg = 1
	regDX reg = 2
	regBX reg = 3
	regSP reg = 4
	regBP reg = 5

	// x64Scratch is for what one instruction of the form needs. In a shared library
	// the assembler uses it for the address of a constant in memory, so it has
	// nothing where an instruction takes one.
	x64Scratch reg = 15
	x64Vec     reg = vec0 + 15
	// x64Vec0 is a second one for vectors, which only the moves between blocks use
	// apart from that.
	x64Vec0 = x64Vec - 1
)

// The instructions for floats and vectors are those of AVX.
var amd64 = architecture{
	target:  target{regs: (1<<15-1)&^(1<<regSP|1<<regBP) | (1<<14-1)<<vec0, via: x64Vec0, parked: x64Vec},
	scratch: x64Scratch, stackPointer: "SP",
	instance: regDX, arguments: 1<<regAX | 1<<regBX | 0x3f<<6 | (1<<14-1)<<vec0, // neither CX nor R12 to R14
	lowering:     func(s *selector) lowering { return x64{s} },
	instructions: func(w *writer) instructions { return x64Writer{w} },
}

// x64 selects the instructions of amd64, and x64Writer writes them.
type (
	x64       struct{ *selector }
	x64Writer struct{ *writer }
)

func (w x64Writer) name(r reg) string {
	if r >= vec0 {
		return fmt.Sprintf("X%d", r-vec0)
	}
	return [...]string{"AX", "CX", "DX", "BX", "SP", "BP", "SI", "DI", "R8", "R9", "R10", "R11", "R12", "R13", "R14", "R15"}[r]
}

// on writes an instruction whose operands are registers.
func (w *writer) on(op string, rs ...reg) { w.with(op, nil, rs...) }

// with writes an instruction whose operands are first, and then registers.
func (w *writer) with(op string, first []string, rs ...reg) {
	operands := first[:len(first):len(first)]
	for _, r := range rs {
		operands = append(operands, w.name(r))
	}
	w.op(op, operands...)
}

// number returns the operand for an integer.
func number(k int64) string { return fmt.Sprintf("$%d", k) }

// x64Move returns the instruction that moves a value between memory and r, which
// may be a vector register for an integer that is on its way.
func x64Move(kind ssa.Type, r reg) string {
	switch vec := r >= vec0; {
	case kind == ssa.TypeV128:
		return "VMOVDQU"
	case kind == ssa.TypeF32:
		return "VMOVSS"
	case kind == ssa.TypeF64:
		return "VMOVSD"
	case kind == ssa.TypeI64 && vec:
		return "VMOVQ"
	case kind == ssa.TypeI64:
		return "MOVQ"
	case vec:
		return "VMOVD"
	}
	return "MOVL"
}

func (w x64Writer) reach(_ ssa.Type, there string) string { return there }

func (w x64Writer) load(kind ssa.Type, d reg, from string) { w.op(x64Move(kind, d), from, w.name(d)) }

func (w x64Writer) store(kind ssa.Type, to string, s reg) { w.op(x64Move(kind, s), w.name(s), to) }

func (w x64Writer) move(kind ssa.Type, d, s reg) {
	switch {
	case d >= vec0 && s >= vec0:
		w.on("VMOVAPS", s, d)
	case d >= vec0 || s >= vec0:
		w.on("VMOVQ", s, d)
	case kind == ssa.TypeI64:
		w.on("MOVQ", s, d)
	default:
		w.on("MOVL", s, d)
	}
}

func (w x64Writer) add(d, n reg, off uint64) {
	if off < 1<<31 {
		w.op("LEAQ", fmt.Sprintf("%d(%s)", off, w.name(n)), w.name(d))
		return
	}
	w.op("MOVQ", imm(off), w.name(x64Scratch))
	w.op("LEAQ", fmt.Sprintf("(%s)(%s*1)", w.name(n), w.name(x64Scratch)), w.name(d))
}

// each returns the operand for the vector whose halves both are x.
func (w *writer) each(x uint64) []string { return w.both(x, x) }

// both returns that for the one with these halves.
func (w *writer) both(lo, hi uint64) []string {
	return []string{w.data(binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint64(nil, lo), hi))}
}

func (w x64Writer) constant(c constant, d reg) {
	words := c.lo>>32 == c.lo&(1<<32-1)
	switch {
	case d < vec0 && c.lo == 0:
		w.on("XORL", d, d)
	case d < vec0 && c.lo>>32 == 0:
		w.op("MOVL", imm(c.lo), w.name(d))
	case d < vec0:
		w.op("MOVQ", imm(c.lo), w.name(d))
	case c.lo == 0 && c.hi == 0:
		w.on("VPXOR", d, d, d)
	case c.lo == ^uint64(0) && c.hi == c.lo:
		w.on("VPCMPEQD", d, d, d)
	case c.lo>>32 == 0 && c.hi == 0:
		w.with("VMOVD", []string{w.data(binary.LittleEndian.AppendUint32(nil, uint32(c.lo)))}, d)
	case c.hi == 0:
		w.with("VMOVQ", []string{w.data(binary.LittleEndian.AppendUint64(nil, c.lo))}, d)
	case c.hi == c.lo && words:
		w.with("VBROADCASTSS", []string{w.data(binary.LittleEndian.AppendUint32(nil, uint32(c.lo)))}, d)
	case c.hi == c.lo:
		w.with("VMOVDDUP", []string{w.data(binary.LittleEndian.AppendUint64(nil, c.lo))}, d)
	default:
		w.with("VMOVDQU", w.both(c.lo, c.hi), d)
	}
}

func (w x64Writer) ifZero(r reg, label string) {
	w.on("TESTQ", r, r)
	w.op("JEQ", label)
}

func (w x64Writer) from(n int, x reg, label string) {
	w.op("CMPL", w.name(x), number(int64(n)))
	w.op("JCC", label)
}

// list: the list has the distance to each block. Go's assembler only writes such a
// distance as a part of an instruction. XBEGIN, which begins a transaction, always
// has it in 4 bytes, the last ones of its 6. Nothing ever runs the list.
func (w x64Writer) list(x, temp reg, to []*block, def *block) {
	start, s, t := w.local(), w.name(x64Scratch), w.name(temp)
	w.op("CMPL", w.name(x), number(int64(len(to))))
	w.op("JCS", start)
	w.op("JMP", w.label(w.goal(def)))
	for _, b := range to {
		w.op("XBEGIN", w.label(w.goal(b)))
	}
	w.text(start + ":\n")
	// These 7 bytes are the LEA of the list, which ends right before them, to temp,
	// and not to R15: for a plugin, the assembler refuses to read R15 after it has
	// used it for something global, if it has seen nothing else written to it.
	w.op("BYTE", imm(uint64(0x48|temp>>3<<2)))
	w.op("WORD", imm(uint64(0x058D|uint32(temp&7)<<11)))
	w.op("LONG", imm(uint64(-uint32(7+6*len(to)))))
	w.op("LEAQ", fmt.Sprintf("(%s)(%[1]s*2)", w.name(x)), s)
	w.op("LEAQ", fmt.Sprintf("(%s)(%s*2)", t, s), t)
	w.op("MOVLQSX", fmt.Sprintf("2(%s)", t), s)
	w.op("LEAQ", fmt.Sprintf("6(%s)(%s*1)", t, s), s)
	w.op("JMP", s)
}

// x64Condition is one of the flags. That of c^1 is the contrary.
type x64Condition uint8

const (
	x64EQ x64Condition = iota
	x64NE
	x64LT
	x64GE
	x64LE
	x64GT
	x64CS
	x64CC
	x64LS
	x64HI
	// The flags after a comparison of floats that are equal, for which none of them
	// may be a NaN, and the contrary.
	x64Same
	x64Other
)

func (c x64Condition) String() string {
	return [...]string{"EQ", "NE", "LT", "GE", "LE", "GT", "CS", "CC", "LS", "HI"}[c]
}

// x64Swapped has the conditions for operands in the other order.
var x64Swapped = map[x64Condition]x64Condition{
	x64EQ: x64EQ, x64NE: x64NE, x64LT: x64GT, x64LE: x64GE, x64CS: x64HI, x64LS: x64CC,
}

// x64Test is a condition of the program.
type x64Test struct {
	args  []*value
	flags func(w *writer, a []reg) // sets the flags
	cond  x64Condition
}

// jump goes to the label if the flags are as c says.
func (c x64Condition) jump(w *writer, label string) {
	switch c {
	case x64Same:
		w.op("JPS", "2(PC)")
		w.op("JEQ", label)
	case x64Other:
		w.op("JNE", label)
		w.op("JPS", label)
	default:
		w.op("J"+c.String(), label)
	}
}

// set makes the condition an integer.
func (c x64Condition) set(w *writer, d reg) {
	switch c {
	case x64Same:
		w.on("SETEQ", d)
		w.on("SETPC", x64Scratch)
		w.on("ANDL", x64Scratch, d)
	case x64Other:
		w.on("SETNE", d)
		w.on("SETPS", x64Scratch)
		w.on("ORL", x64Scratch, d)
	default:
		w.on("SET"+c.String(), d)
	}
	w.on("MOVBLZX", d, d)
}

func (s x64) branch(cond *ssa.Value) ([]*value, func(w *writer, a []reg, not bool, label string)) {
	t := s.test(cond)
	return t.args, func(w *writer, a []reg, not bool, label string) {
		t.flags(w, a)
		cond := t.cond
		if not {
			cond ^= 1
		}
		cond.jump(w, label)
	}
}

func (s x64) choose(v, cond, then, els *ssa.Value) {
	t, dst := s.test(cond), s.result(v)
	isInt := dst.class() == intRegs
	x, xOK := constantOf(then)
	y, yOK := constantOf(els)
	if xOK && yOK && isInt && x.lo+y.lo == 1 && x.lo*y.lo == 0 {
		if y.lo == 1 {
			t.cond ^= 1
		}
		s.add(&inst{dst: dst, args: t.args, write: func(w *writer, d reg, a []reg) {
			t.flags(w, a)
			t.cond.set(w, d)
		}})
		return
	}
	// The result begins as what the second argument is, and the first one takes its
	// place if the condition holds. Two instructions do so for floats that are not
	// the same.
	if isInt && t.cond == x64Same {
		then, els, t.cond = els, then, x64Other
	}
	size := x64Size(v.Type)
	s.add(&inst{dst: dst, args: append([]*value{s.use(els), s.use(then)}, t.args...), tied: true, write: func(w *writer, d reg, a []reg) {
		t.flags(w, a[2:])
		switch {
		case !isInt:
			label := w.local()
			(t.cond ^ 1).jump(w, label)
			w.on("VMOVAPS", a[1], d)
			w.text(label + ":\n")
		case t.cond == x64Other:
			w.on("CMOV"+size+"NE", a[1], d)
			w.on("CMOV"+size+"PS", a[1], d)
		default:
			w.on("CMOV"+size+t.cond.String(), a[1], d)
		}
	}})
}

// x64Size returns the end of the instruction for an integer of type t.
func x64Size(t ssa.Type) string {
	if t == ssa.TypeI64 {
		return "Q"
	}
	return "L"
}

var x64Comparisons = map[ssa.Op]x64Condition{
	ssa.OpEq32: x64EQ, ssa.OpNe32: x64NE, ssa.OpLtS32: x64LT, ssa.OpLeS32: x64LE, ssa.OpLtU32: x64CS, ssa.OpLeU32: x64LS,
	ssa.OpEq64: x64EQ, ssa.OpNe64: x64NE, ssa.OpLtS64: x64LT, ssa.OpLeS64: x64LE, ssa.OpLtU64: x64CS, ssa.OpLeU64: x64LS,
}

// x64FloatComparisons has the helpers that compare floats. The flags of the
// instruction are those of a comparison of integers without a sign, for a NaN
// those of a smaller one: so the larger one is the first operand.
var x64FloatComparisons = map[any]struct {
	op   string
	cond x64Condition
	swap bool
}{
	"f32_eq": {"VUCOMISS", x64Same, false}, "f32_ne": {"VUCOMISS", x64Other, false}, "f32_lt": {"VUCOMISS", x64HI, true},
	"f32_le": {"VUCOMISS", x64CC, true}, "f32_gt": {"VUCOMISS", x64HI, false}, "f32_ge": {"VUCOMISS", x64CC, false},
	"f64_eq": {"VUCOMISD", x64Same, false}, "f64_ne": {"VUCOMISD", x64Other, false}, "f64_lt": {"VUCOMISD", x64HI, true},
	"f64_le": {"VUCOMISD", x64CC, true}, "f64_gt": {"VUCOMISD", x64HI, false}, "f64_ge": {"VUCOMISD", x64CC, false},
}

// signed returns k, a constant of type t, if an instruction can have it as an
// operand, whose sign it extends to 64 bits.
func signed(k uint64, t ssa.Type) (int64, bool) {
	if t != ssa.TypeI64 {
		return int64(int32(k)), true
	}
	return int64(k), int64(k) == int64(int32(k))
}

// test returns the condition that v is not zero.
func (s x64) test(v *ssa.Value) x64Test {
	v = resolve(v)
	size := x64Size(v.Type)
	if s.only(v) {
		if t, ok := s.comparison(v); ok {
			return t
		}
		if v.Op == ssa.OpAnd32 || v.Op == ssa.OpAnd64 {
			if x, k, ok := constantArg(v); ok {
				if k, ok := signed(k, v.Type); ok {
					return x64Test{args: []*value{s.operand(x)}, cond: x64NE, flags: func(w *writer, a []reg) { w.with("TEST"+size, []string{number(k)}, a[0]) }}
				}
			}
			return x64Test{args: []*value{s.operand(v.Args[0]), s.operand(v.Args[1])}, cond: x64NE, flags: func(w *writer, a []reg) { w.on("TEST"+size, a[1], a[0]) }}
		}
	}
	return x64Test{args: []*value{s.use(v)}, cond: x64NE, flags: func(w *writer, a []reg) { w.on("TEST"+size, a[0], a[0]) }}
}

// comparison returns the condition that v is, if it is one.
func (s x64) comparison(v *ssa.Value) (x64Test, bool) {
	if cond, ok := x64Comparisons[v.Op]; ok {
		x, y := v.Args[0], v.Args[1]
		if _, ok := constantOf(x); ok {
			x, y, cond = y, x, x64Swapped[cond]
		}
		size := x64Size(x.Type)
		if c, ok := constantOf(y); ok {
			k, ok := signed(c.lo, x.Type)
			switch {
			case k == 0 && cond <= x64NE:
				t := s.test(x)
				if cond == x64EQ {
					t.cond ^= 1
				}
				return t, true
			case k == 0:
				return x64Test{args: []*value{s.operand(x)}, cond: cond, flags: func(w *writer, a []reg) { w.on("TEST"+size, a[0], a[0]) }}, true
			case ok:
				return x64Test{args: []*value{s.operand(x)}, cond: cond, flags: func(w *writer, a []reg) { w.op("CMP"+size, w.name(a[0]), number(k)) }}, true
			}
		}
		return x64Test{args: []*value{s.operand(x), s.operand(y)}, cond: cond, flags: func(w *writer, a []reg) { w.on("CMP"+size, a[0], a[1]) }}, true
	}
	switch v.Op {
	case ssa.OpHelperCall:
		if c, ok := x64FloatComparisons[v.Aux]; ok {
			x, y := s.use(v.Args[0]), s.use(v.Args[1])
			if c.swap {
				x, y = y, x
			}
			return x64Test{args: []*value{x, y}, cond: c.cond, flags: func(w *writer, a []reg) { w.on(c.op, a[1], a[0]) }}, true
		}
	case ssa.OpSimdCall:
		if v.Aux == anyTrue {
			return x64Test{args: []*value{s.use(v.Args[0])}, cond: x64NE, flags: func(w *writer, a []reg) { w.on("VPTEST", a[0], a[0]) }}, true
		}
		if l, ok := allTrue[v.Aux]; ok {
			return x64Test{args: []*value{s.use(v.Args[0]), s.constant(constant{kind: ssa.TypeV128})}, cond: x64EQ, flags: func(w *writer, a []reg) {
				w.on("VPCMPEQ"+l.letter(), a[0], a[1], x64Vec) // whether any is zero
				w.on("VPTEST", x64Vec, x64Vec)
			}}, true
		}
	}
	return x64Test{}, false
}
