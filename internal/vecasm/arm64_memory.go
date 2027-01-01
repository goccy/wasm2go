package vecasm

import (
	"fmt"
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
)

// memoryOp is a load or a store of size bytes.
type memoryOp struct {
	size uint64
	name string
	// The encodings with an address in two registers, and with one in a register
	// and an offset, if Go's assembler has no name for these.
	indexed, offset uint32
	store           bool
}

var (
	loads = map[ssa.Op]memoryOp{
		ssa.OpLoad8U: {size: 1, name: "MOVBU"}, ssa.OpLoad8S: {size: 1, name: "MOVB"}, ssa.OpLoad16U: {size: 2, name: "MOVHU"},
		ssa.OpLoad16S: {size: 2, name: "MOVH"}, ssa.OpLoad32: {size: 4, name: "MOVWU"}, ssa.OpLoad32U: {size: 4, name: "MOVWU"},
		ssa.OpLoad32S: {size: 4, name: "MOVW"}, ssa.OpLoad64: {size: 8, name: "MOVD"},
		ssa.OpLoadF32: {size: 4, name: "FMOVS"}, ssa.OpLoadF64: {size: 8, name: "FMOVD"},
	}
	// Those that extend the sign to 32 bits.
	loads32 = map[ssa.Op]memoryOp{
		ssa.OpLoad8S: {size: 1, indexed: 0x38E06800, offset: 0x39C00000}, ssa.OpLoad16S: {size: 2, indexed: 0x78E06800, offset: 0x79C00000},
	}
	stores = map[ssa.Op]memoryOp{
		ssa.OpStore8: {size: 1, name: "MOVB", store: true}, ssa.OpStore16: {size: 2, name: "MOVH", store: true},
		ssa.OpStore32: {size: 4, name: "MOVW", store: true}, ssa.OpStore64: {size: 8, name: "MOVD", store: true},
		ssa.OpStoreF32: {size: 4, name: "FMOVS", store: true}, ssa.OpStoreF64: {size: 8, name: "FMOVD", store: true},
	}
	vectorLoad  = memoryOp{size: 16, name: "FMOVQ", indexed: 0x3CE06800}
	vectorStore = memoryOp{size: 16, name: "FMOVQ", indexed: 0x3CA06800, store: true}
)

// reaches reports whether an instruction can add off to the address in a
// register.
func (op memoryOp) reaches(off uint64) bool { return off%op.size == 0 && off/op.size < 1<<12 }

// location is where an instruction accesses the memory: at the sum of what its
// registers have and of off.
type location struct {
	regs []*value
	off  uint64
}

// locate returns how op gets to what is off bytes from addr, an address of the
// program.
func (s *selector) locate(addr *ssa.Value, op memoryOp, off uint64) location {
	k, isConst := constantOf(addr)
	if isConst {
		off += k.lo
	}
	// What is near each other is reached from one base.
	near := off
	if !op.reaches(off) {
		if near = off & (1<<12 - 1); !op.reaches(near) {
			near = 0
		}
	}
	switch {
	case isConst:
		return location{[]*value{s.place(off - near)}, near}
	case near == 0:
		return location{[]*value{s.place(off), s.use(addr)}, 0}
	}
	return location{[]*value{s.base(s.use(addr), off-near)}, near}
}

// place returns the value with the address of what is off bytes from the start of
// the memory.
func (s *selector) place(off uint64) *value {
	if off == 0 {
		return s.memory
	}
	v := s.places[off]
	if v == nil {
		v = s.out.newValue(ssa.TypeI64)
		v.origin = s.memory
		v.remake = func(w *writer, d, from reg) {
			if from == noReg {
				s.memory.remake(w, d, noReg)
				from = d
			}
			w.add(d, from, off)
		}
		s.places[off] = v
	}
	return v
}

// access writes op for r, with the registers of the location first in a.
func (w *writer) access(op memoryOp, r reg, p location, a []reg) {
	there := fmt.Sprintf("%d(%s)", p.off, a[0])
	if len(p.regs) > 1 {
		if op.indexed != 0 {
			w.word(op.indexed, r, a[0], a[1])
			return
		}
		there = fmt.Sprintf("(%s)(%s)", a[0], a[1])
	} else if op.offset != 0 {
		w.word(op.offset|uint32(p.off/op.size)<<10, r, a[0], 0)
		return
	}
	if op.store {
		w.op(op.name, r.String(), there)
	} else {
		w.op(op.name, there, r.String())
	}
}

// base is the address of what is off bytes from an address of the program, which
// several instructions of a block use.
type base struct {
	*inst
	of    *value
	off   uint64
	first int // the place among the instructions of the block of the first use
}

// base returns the value with the address of what is off bytes from of, for the
// instruction that is selected next.
func (s *selector) base(of *value, off uint64) *value {
	for _, b := range s.bases[of] {
		if b.off == off {
			b.first = len(s.insts)
			return b.dst
		}
	}
	// An instruction can add the lowest 12 bits.
	low := off & (1<<12 - 1)
	b := &base{of: of, off: off, first: len(s.insts)}
	b.inst = &inst{dst: s.out.newValue(ssa.TypeI64), args: []*value{s.place(off - low), of}, write: func(w *writer, d reg, a []reg) {
		w.op("ADD", a[1].String(), a[0].String(), d.String())
		if low != 0 {
			w.add(d, d, low)
		}
	}}
	b.dst.def = b.inst
	s.bases[of] = append(s.bases[of], b)
	s.made = append(s.made, b)
	return b.dst
}

// ordered returns the instructions of the block from the first to the last one,
// with what makes each base before its first use.
func (s *selector) ordered() []*inst {
	slices.SortStableFunc(s.made, func(x, y *base) int { return y.first - x.first })
	out := make([]*inst, 0, len(s.insts)+len(s.made))
	for i, in := range slices.Backward(s.insts) {
		for len(s.made) > 0 && s.made[0].first == i {
			out = append(out, s.made[0].inst)
			s.made = s.made[1:]
		}
		out = append(out, in)
	}
	return out
}

// add writes what adds off to n, for an address.
func (w *writer) add(d, n reg, off uint64) {
	if off < 1<<24 {
		w.op("ADD", imm(off), n.String(), d.String())
		return
	}
	w.op("MOVD", imm(off), scratch.String())
	w.op("ADD", scratch.String(), n.String(), d.String())
}

// load selects the load op for v, and then the instruction of that encoding for
// its result, if it is not 0.
func (s *selector) load(v *ssa.Value, op memoryOp, off uint64, then uint32) {
	p := s.locate(v.Args[0], op, off)
	s.add(&inst{dst: s.result(v), args: p.regs, write: func(w *writer, d reg, a []reg) {
		w.access(op, d, p, a)
		if then != 0 {
			w.word(then, d, d, 0)
		}
	}})
}

func (s *selector) store(v, what *ssa.Value, op memoryOp, off uint64) {
	p := s.locate(v.Args[0], op, off)
	if k, ok := constantOf(what); ok && k.lo == 0 && op.size <= 8 {
		switch k.kind {
		case ssa.TypeF32:
			op = stores[ssa.OpStore32]
		case ssa.TypeF64:
			op = stores[ssa.OpStore64]
		}
		s.add(&inst{args: p.regs, write: func(w *writer, _ reg, a []reg) { w.access(op, zero, p, a) }})
		return
	}
	n := len(p.regs)
	s.add(&inst{args: append(p.regs, s.operand(what)), write: func(w *writer, _ reg, a []reg) { w.access(op, a[n], p, a) }})
}

// pointer returns a value with the address of what is off bytes from addr, for
// an instruction that adds nothing to it.
func (s *selector) pointer(addr *ssa.Value, off uint64) *value {
	if k, ok := constantOf(addr); ok {
		return s.place(k.lo + off)
	}
	return s.base(s.use(addr), off)
}
