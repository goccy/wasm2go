package vecasm

import (
	"fmt"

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

	stackPointer = "RSP"
	// outArgs is where the arguments of a call begin: after the return address.
	outArgs = 8
)

var arm64 = target{
	regs: (1<<27-1)&^(1<<18) | (1<<30-1)<<vec0,
	via:  vec0 + 30, parked: vecScratch,
}

// String returns the register as an operand for its whole width, or for the
// lowest lane of a vector.
func (r reg) String() string {
	if r >= vec0 {
		return fmt.Sprintf("F%d", r-vec0)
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

// reach returns the operand for what is in memory there. That of a vector may be
// no multiple of 16 bytes from the register. An instruction reaches only the near
// ones of these, and for a far one the assembler would use a pool of constants,
// which it may put between the jumps of a table.
func (w *writer) reach(kind ssa.Type, there string) string {
	if kind != ssa.TypeV128 {
		return there
	}
	w.op("MOVD", "$"+there, scratch.String())
	return "(" + scratch.String() + ")"
}

func (w *writer) load(kind ssa.Type, d reg, from string) { w.op(moveOp(kind, d), from, d.String()) }

func (w *writer) store(kind ssa.Type, to string, s reg) {
	op := moveOp(kind, s)
	if op == "MOVWU" {
		op = "MOVW"
	}
	w.op(op, s.String(), to)
}

// move copies s to d, of which one may be a vector register for an integer.
func (w *writer) move(kind ssa.Type, d, s reg) {
	switch {
	case d >= vec0 && s >= vec0:
		w.op("VMOV", s.bytes(), d.bytes())
	case d >= vec0 || s >= vec0:
		w.op("FMOVD", s.String(), d.String())
	default:
		w.op("MOVD", s.String(), d.String())
	}
}

// constant sets d to c.
func (w *writer) constant(c constant, d reg) {
	if d < vec0 {
		w.op("MOVD", imm(c.lo), d.String())
		return
	}
	w.op("MOVD", imm(c.lo), scratch.String())
	w.op("FMOVD", scratch.String(), d.String()) // clears the upper half
	if c.hi != 0 {
		w.op("MOVD", imm(c.hi), scratch.String())
		w.op("VMOV", scratch.String(), fmt.Sprintf("V%d.D[1]", d-vec0))
	}
}

// table goes to the block of to that x, an i32, counts, or to def if there is
// none. The jump to a register leads to one of the jumps that follow it, each of
// which is one instruction.
func (w *writer) table(x reg, to []*block, def *block) {
	n := imm(uint64(len(to)))
	if len(to) >= 1<<12 {
		w.op("MOVD", n, scratch.String())
		n = scratch.String()
	}
	w.op("CMPW", n, x.String())
	w.op("BHS", w.label(w.goal(def)))
	w.word(0x10000060, scratch, 0, 0) // ADR: the address of the third instruction from here
	w.op("ADD", x.String()+"<<2", scratch.String(), scratch.String())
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

// test is a condition of the program.
type test struct {
	args []*value
	// flags sets the flags. If it is nil, the condition is that the argument is
	// not zero.
	flags func(w *writer, a []reg)
	cond  condition // condNE without flags
	size  string    // without flags: "W" for an argument of 32 bits
}

// jump goes to the label if the condition holds, or if not it does not.
func (t test) jump(w *writer, a []reg, label string, not bool) {
	cond := t.cond
	if not {
		cond ^= 1
	}
	if t.flags == nil {
		w.op(map[condition]string{condEQ: "CBZ", condNE: "CBNZ"}[cond]+t.size, a[0].String(), label)
		return
	}
	t.flags(w, a)
	w.op("B"+cond.String(), label)
}

// set sets d to 1 if the condition holds, and to 0 otherwise.
func (t test) set(w *writer, d reg, a []reg) {
	if t.flags == nil {
		w.op("CMP"+t.size, "$0", a[0].String())
	} else {
		t.flags(w, a)
	}
	w.op("CSET", t.cond.String(), d.String())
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
func (s *selector) test(v *ssa.Value) test {
	if v = resolve(v); s.only(v) {
		if t, ok := s.comparison(v); ok {
			return t
		}
	}
	return test{args: []*value{s.use(v)}, cond: condNE, size: sizeOf(v.Type)}
}

// comparison returns the condition that v is, if it is one.
func (s *selector) comparison(v *ssa.Value) (test, bool) {
	if cond, ok := comparisons[v.Op]; ok {
		x, y := v.Args[0], v.Args[1]
		size := sizeOf(x.Type)
		// An immediate that does not fit into the instruction is not left to the
		// assembler, which could use a pool of constants for it.
		if k, ok := constantOf(y); ok && k.lo < 1<<12 {
			if k.lo == 0 && cond <= condNE {
				return test{args: []*value{s.use(x)}, cond: cond, size: size}, true
			}
			return test{args: []*value{s.use(x)}, cond: cond, flags: func(w *writer, a []reg) { w.op("CMP"+size, imm(k.lo), a[0].String()) }}, true
		}
		return test{args: []*value{s.use(x), s.use(y)}, cond: cond, flags: func(w *writer, a []reg) {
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
