package vecasm

import (
	"fmt"
	"math/bits"

	"github.com/goccy/wasm2go/internal/ssa"
)

// The registers with a purpose of their own. R18 is the system's, R28 has the
// goroutine, R29 is the frame pointer and R30 the return address.
const (
	// scratch is for what one instruction of the form needs. The assembler uses
	// it, too, for an operand that it has to take apart, as that of a slot far from
	// the stack pointer: so it is never what a store stores.
	scratch    reg = 27
	vecScratch reg = vec0 + 31
	// zero is where an instruction reads 0, if it does not take it for the stack
	// pointer.
	zero reg = 31
)

var arm64 = architecture{
	target:  target{regs: (1<<27-1)&^(1<<18) | (1<<30-1)<<vec0, via: vec0 + 30, parked: vecScratch},
	scratch: scratch, stackPointer: "RSP",
	instance: 26, arguments: 1<<16 - 1 | (1<<16-1)<<vec0,
	outArgs:      8, // after the return address
	lowering:     func(s *selector) lowering { return a64{s} },
	instructions: func(w *writer) instructions { return a64Writer{w} },
}

// a64 selects the instructions of arm64, and a64Writer writes them.
type (
	a64       struct{ *selector }
	a64Writer struct{ *writer }
)

func (w a64Writer) name(r reg) string { return r.String() }

// String returns the register as an operand for its whole width, or for the
// lowest lane of a vector.
func (r reg) String() string {
	switch {
	case r >= vec0:
		return fmt.Sprintf("F%d", r-vec0)
	case r == zero:
		return "ZR"
	}
	return fmt.Sprintf("R%d", uint8(r))
}

// bytes returns the vector register as an operand.
func (r reg) bytes() string { return fmt.Sprintf("V%d.B16", r-vec0) }

func imm(k uint64) string { return fmt.Sprintf("$%#x", k) }

// word writes an instruction that Go's assembler does not know. op has zeros
// for the registers, which are d at bit 0, n at bit 5 and m at bit 16.
func (w *writer) word(op uint32, d, n, m reg) {
	num := func(r reg) uint32 { return uint32(r) % uint32(vec0) }
	w.op("WORD", imm(uint64(op|num(m)<<16|num(n)<<5|num(d))))
}

// moveOp returns the instruction that moves a value between memory and r, which
// may be a vector register for an integer that is on its way.
func moveOp(kind ssa.Type, r reg) string {
	switch vec := r >= vec0; {
	case kind == ssa.TypeV128:
		return "FMOVQ"
	case kind == ssa.TypeI64 || kind == ssa.TypeF64:
		if vec {
			return "FMOVD"
		}
		return "MOVD"
	case vec:
		return "FMOVS"
	}
	return "MOVWU"
}

// reach: a vector may be no multiple of 16 bytes from the register. An instruction
// reaches only the near ones of these, and for a far one the assembler would use a
// pool of constants, which it may put between the jumps of a table.
func (w a64Writer) reach(kind ssa.Type, there string) string {
	if kind != ssa.TypeV128 {
		return there
	}
	w.op("MOVD", "$"+there, scratch.String())
	return "(" + scratch.String() + ")"
}

func (w a64Writer) load(kind ssa.Type, d reg, from string) { w.op(moveOp(kind, d), from, d.String()) }

func (w a64Writer) store(kind ssa.Type, to string, s reg) {
	op := moveOp(kind, s)
	if op == "MOVWU" {
		op = "MOVW"
	}
	w.op(op, s.String(), to)
}

func (w a64Writer) move(kind ssa.Type, d, s reg) {
	switch {
	case d >= vec0 && s >= vec0:
		w.op("VMOV", s.bytes(), d.bytes())
	case d >= vec0 || s >= vec0:
		w.op("FMOVD", s.String(), d.String())
	default:
		w.op("MOVD", s.String(), d.String())
	}
}

func (w a64Writer) ifZero(r reg, label string) { w.op("CBZ", r.String(), label) }

func (w a64Writer) from(n int, x reg, label string) {
	k := imm(uint64(n))
	if n >= 1<<12 {
		w.op("MOVD", k, scratch.String())
		k = scratch.String()
	}
	w.op("CMPW", k, x.String())
	w.op("BHS", label)
}

// list: a list of jumps follows, each of which is one instruction. None of them is
// ever done: the jump to a register goes where the one for x would, whose lower 26
// bits say how many instructions away that is.
func (w a64Writer) list(x, temp reg, to []*block, def *block) {
	w.from(len(to), x, w.label(w.goal(def)))
	w.word(0x100000c0, scratch, 0, 0) // ADR: the address of the sixth instruction from here
	w.op("ADD", x.String()+"<<2", scratch.String(), scratch.String())
	w.op("MOVWU", "("+scratch.String()+")", temp.String())
	w.op("SBFIZ", "$2", temp.String(), "$26", temp.String())
	w.op("ADD", temp.String(), scratch.String(), scratch.String())
	w.op("JMP", "("+scratch.String()+")")
	for _, b := range to {
		w.op("JMP", w.label(w.goal(b)))
	}
}

// condition is one of the flags. That of c^1 is the contrary.
type condition uint8

const (
	condEQ condition = iota
	condNE
	condHS
	condLO
	condMI
	condPL
	condVS
	condVC
	condHI
	condLS
	condGE
	condLT
	condGT
	condLE
)

func (c condition) String() string {
	return [...]string{"EQ", "NE", "HS", "LO", "MI", "PL", "VS", "VC", "HI", "LS", "GE", "LT", "GT", "LE"}[c]
}

// swapped has the conditions for operands in the other order.
var swapped = map[condition]condition{
	condEQ: condEQ, condNE: condNE, condLT: condGT, condLE: condGE, condLO: condHI, condLS: condHS,
}

// test is a condition of the program.
type test struct {
	args []*value
	// flags sets the flags. If it is nil, the condition is whether the argument, or
	// only its bit that is set in bit if that is not zero, is not zero (condNE) or
	// is (condEQ).
	flags func(w *writer, a []reg)
	cond  condition
	size  string // without flags: "W" for an argument of 32 bits
	bit   uint64
}

// not returns the contrary of t.
func (t test) not() test {
	t.cond ^= 1
	return t
}

// jump goes to the label if the condition holds.
func (t test) jump(w *writer, a []reg, label string) {
	switch {
	case t.flags != nil:
		t.flags(w, a)
		w.op("B"+t.cond.String(), label)
	case t.bit != 0:
		w.op(map[condition]string{condEQ: "TBZ", condNE: "TBNZ"}[t.cond], imm(uint64(bits.TrailingZeros64(t.bit))), a[0].String(), label)
	default:
		w.op(map[condition]string{condEQ: "CBZ", condNE: "CBNZ"}[t.cond]+t.size, a[0].String(), label)
	}
}

// set sets the flags that the condition is for.
func (t test) set(w *writer, a []reg) {
	switch {
	case t.flags != nil:
		t.flags(w, a)
	case t.bit != 0:
		w.op("TST"+t.size, imm(t.bit), a[0].String())
	default:
		w.op("CMP"+t.size, "$0", a[0].String())
	}
}

func (s a64) branch(cond *ssa.Value) ([]*value, func(w *writer, a []reg, not bool, label string)) {
	t := s.test(cond)
	return t.args, func(w *writer, a []reg, not bool, label string) {
		if not {
			t.not().jump(w, a, label)
			return
		}
		t.jump(w, a, label)
	}
}

func (s a64) choose(v, cond, then, els *ssa.Value) {
	t, dst := s.test(cond), s.result(v)
	in := &inst{dst: dst, args: t.args}
	s.add(in)
	n := len(t.args)
	// operand returns the operand for v, which the zero register has if it is 0.
	operand := func(v *ssa.Value) func(a []reg) reg {
		if k, ok := constantOf(v); ok && k.lo == 0 && dst.class() == intRegs {
			return func([]reg) reg { return zero }
		}
		in.args = append(in.args[:len(in.args):len(in.args)], s.use(v))
		i := len(in.args) - 1
		return func(a []reg) reg { return a[i] }
	}
	x, xOK := constantOf(then)
	y, yOK := constantOf(els)
	if xOK && yOK && dst.class() == intRegs && x.lo+y.lo == 1 && x.lo*y.lo == 0 {
		if y.lo == 1 {
			t = t.not()
		}
		in.write = func(w *writer, d reg, a []reg) {
			t.set(w, a[:n])
			w.op("CSET", t.cond.String(), d.String())
		}
		return
	}
	op := "CSEL"
	switch dst.kind {
	case ssa.TypeF32:
		op = "FCSELS"
	case ssa.TypeF64:
		op = "FCSELD"
	}
	first, second := operand(then), operand(els)
	in.write = func(w *writer, d reg, a []reg) {
		t.set(w, a[:n])
		w.op(op, t.cond.String(), first(a).String(), second(a).String(), d.String())
	}
}

// sizeOf returns the end of the instruction for an integer of type t.
func sizeOf(t ssa.Type) string {
	if t == ssa.TypeI64 {
		return ""
	}
	return "W"
}

var comparisons = map[ssa.Op]condition{
	ssa.OpEq32: condEQ, ssa.OpNe32: condNE, ssa.OpLtS32: condLT, ssa.OpLeS32: condLE, ssa.OpLtU32: condLO, ssa.OpLeU32: condLS,
	ssa.OpEq64: condEQ, ssa.OpNe64: condNE, ssa.OpLtS64: condLT, ssa.OpLeS64: condLE, ssa.OpLtU64: condLO, ssa.OpLeU64: condLS,
}

// floatComparisons has the helpers that compare floats. Of the conditions, condNE
// alone holds if one of them is a NaN.
var floatComparisons = map[any]struct {
	op   string
	cond condition
}{
	"f32_eq": {"FCMPS", condEQ}, "f32_ne": {"FCMPS", condNE}, "f32_lt": {"FCMPS", condMI},
	"f32_le": {"FCMPS", condLS}, "f32_gt": {"FCMPS", condGT}, "f32_ge": {"FCMPS", condGE},
	"f64_eq": {"FCMPD", condEQ}, "f64_ne": {"FCMPD", condNE}, "f64_lt": {"FCMPD", condMI},
	"f64_le": {"FCMPD", condLS}, "f64_gt": {"FCMPD", condGT}, "f64_ge": {"FCMPD", condGE},
}

// test returns the condition that v is not zero.
func (s a64) test(v *ssa.Value) test {
	if v = resolve(v); s.only(v) {
		if t, ok := s.comparison(v); ok {
			return t
		}
		if v.Op == ssa.OpAnd32 || v.Op == ssa.OpAnd64 {
			return s.bitTest(v)
		}
	}
	return test{args: []*value{s.use(v)}, cond: condNE, size: sizeOf(v.Type)}
}

// bitTest returns the condition that v, which a logical and makes, is not zero.
func (s a64) bitTest(v *ssa.Value) test {
	size := sizeOf(v.Type)
	if x, k, ok := constantArg(v); ok && isMask(k, bitsOf(v.Type)) {
		if bits.OnesCount64(k) == 1 {
			return test{args: []*value{s.operand(x)}, cond: condNE, size: size, bit: k}
		}
		return test{args: []*value{s.operand(x)}, cond: condNE, flags: func(w *writer, a []reg) { w.op("TST"+size, imm(k), a[0].String()) }}
	}
	return test{args: []*value{s.operand(v.Args[0]), s.operand(v.Args[1])}, cond: condNE, flags: func(w *writer, a []reg) {
		w.op("TST"+size, a[1].String(), a[0].String())
	}}
}

// comparison returns the condition that v is, if it is one.
func (s a64) comparison(v *ssa.Value) (test, bool) {
	if cond, ok := comparisons[v.Op]; ok {
		x, y := v.Args[0], v.Args[1]
		if _, ok := constantOf(x); ok {
			x, y, cond = y, x, swapped[cond]
		}
		size := sizeOf(x.Type)
		if k, ok := constantOf(y); ok {
			if k.lo == 0 && cond <= condNE {
				t := s.test(x)
				if cond == condEQ {
					t = t.not()
				}
				return t, true
			}
			// An immediate that does not fit into the instruction is not left to the
			// assembler, which could use a pool of constants for it.
			op, n := "CMP", k.lo
			if !isAddend(n) {
				op, n = "CMN", -n&ones(x.Type)
			}
			if isAddend(n) {
				return test{args: []*value{s.operand(x)}, cond: cond, flags: func(w *writer, a []reg) { w.op(op+size, imm(n), a[0].String()) }}, true
			}
		}
		return test{args: []*value{s.operand(x), s.operand(y)}, cond: cond, flags: func(w *writer, a []reg) {
			w.op("CMP"+size, a[1].String(), a[0].String())
		}}, true
	}
	switch v.Op {
	case ssa.OpHelperCall:
		if c, ok := floatComparisons[v.Aux]; ok {
			return test{args: []*value{s.use(v.Args[0]), s.use(v.Args[1])}, cond: c.cond, flags: func(w *writer, a []reg) {
				w.op(c.op, a[1].String(), a[0].String())
			}}, true
		}
	case ssa.OpSimdCall:
		return s.laneTest(v)
	}
	return test{}, false
}
