// Package vecasm is for functions that compute with vectors, which it writes as
// assembly. Go has no vector type, so the Go body of such a function keeps a
// v128 as two integers and calls a helper for each vector operation; here a
// v128 is a value like any other, and stays in a vector register for as long as
// there is one.
//
// The operations of a function become its machine form, whose instructions are
// those of the architecture but work on values (select.go and, for each
// architecture, what is named after it). The values get registers and stack slots
// (regalloc.go), with which the instructions are written (write.go).
package vecasm

import (
	"errors"
	"fmt"
	"math/bits"
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
)

// reg is a register: 0 to 31 are integer registers, 32 to 63 vector registers,
// by the number that the architecture gives them.
type reg int8

const (
	noReg   reg = -1
	vec0    reg = 32
	numRegs     = 64
)

// regSet is a set of registers.
type regSet uint64

const (
	intRegs regSet = 1<<32 - 1
	vecRegs regSet = intRegs << 32
)

func (s regSet) has(r reg) bool { return s>>r&1 != 0 }

// first is the lowest register of s, which is not empty.
func (s regSet) first() reg { return reg(bits.TrailingZeros64(uint64(s))) }

func (s regSet) count() int { return bits.OnesCount64(uint64(s)) }

// value is what an instruction or a phi defines.
type value struct {
	id   int32    // its place in function.values
	kind ssa.Type // TypeI32, TypeI64, TypeF32, TypeF64 or TypeV128
	// def is the instruction that defines the value. It is nil for a phi, and
	// for a value that is made where it is used.
	def *inst
	phi *phi
	// remake writes what makes a constant or a parameter in a register, which for
	// the argument of a phi may be a vector register for an integer, too. Such a
	// value is made again where it is used: it has no definition and is never
	// stored. With origin, that is less work if a register has the value there,
	// which from is then. It is noReg otherwise.
	remake func(w *writer, d, from reg)
	origin *value
}

// class is the set of the registers that can hold v.
func (v *value) class() regSet { return classOf(v.kind) }

// classOf is the set of the registers that can hold a value of type t.
func classOf(t ssa.Type) regSet {
	switch t {
	case ssa.TypeF32, ssa.TypeF64, ssa.TypeV128:
		return vecRegs
	}
	return intRegs
}

func (v *value) String() string {
	if v == nil {
		return "-"
	}
	return fmt.Sprintf("v%d:%v", v.id, v.kind)
}

// inst is an instruction of the architecture, or a few that belong together. What
// follows its result and its arguments is what the allocation has to respect. It
// may fail if there are not enough registers to have one for each argument, even
// for those with the same value, one for each temporary, those that the
// instruction changes, and one for the result.
type inst struct {
	dst  *value // nil if it defines nothing
	args []*value
	// write writes the instruction with the registers of the result, of the
	// arguments and of temps.
	write func(w *writer, d reg, args []reg)

	// tied: the result takes the register of the first argument, in which any other
	// argument with the same value may be, too. If that has to be a certain
	// register, dstIn and argIn say so instead. Not for a call.
	tied bool
	// commute: the first two arguments may change places. Only for tied ones,
	// whose argIn is nil.
	commute bool
	// early: the result is written before the last argument is read. Only if it is
	// neither tied nor in a certain register.
	early bool
	// call: every register is clobbered.
	call bool
	// dstIn has the register that the result has to be in. It is empty if that can
	// be any.
	dstIn regSet
	// argIn has the same for each argument, if it is not nil.
	argIn []regSet
	// clobber has the registers that the instruction changes besides that of the
	// result. It may do so before it reads the arguments, except for those that
	// argIn puts there.
	clobber regSet
	// temps asks for a register of each class for the instruction's own use. They
	// follow those of the arguments, and are none that the instruction changes
	// otherwise.
	temps []regSet
}

// in returns the registers that can have argument i.
func (in *inst) in(i int) regSet {
	if in.argIn != nil && in.argIn[i] != 0 {
		return in.argIn[i]
	}
	return in.args[i].class() &^ in.clobber
}

// misplaced reports whether the registers of in contradict each other.
func (in *inst) misplaced() bool {
	not := func(m, class regSet) bool { return m.count() > 1 || m&^class != 0 }
	if in.argIn != nil && len(in.argIn) != len(in.args) {
		return true
	}
	for i, m := range in.argIn {
		if not(m, in.args[i].class()) {
			return true
		}
		for j, v := range in.args[:i] {
			if in.argIn[j]&m != 0 && v != in.args[i] {
				return true
			}
		}
	}
	for _, m := range in.temps {
		if m != intRegs && m != vecRegs {
			return true
		}
	}
	if in.dst == nil {
		return in.dstIn != 0 || in.early || in.tied || in.commute
	}
	return not(in.dstIn, in.dst.class()) ||
		in.early && in.dstIn != 0 ||
		in.tied && (len(in.args) == 0 || in.args[0].class() != in.dst.class() || in.early || in.call || in.dstIn != 0 ||
			in.argIn != nil && in.argIn[0] != 0) ||
		in.commute && (!in.tied || len(in.args) < 2 || in.argIn != nil || in.args[1].class() != in.dst.class())
}

// phi is a phi of a block: args has a value for each predecessor. One may be of
// another kind of the same class: dst then has what the whole register has after
// the instruction that made the argument, or that loaded it.
type phi struct {
	dst  *value
	args []*value
}

// block is a node of the control flow graph.
type block struct {
	id           int // its place in function.blocks
	phis         []*phi
	insts        []*inst
	preds, succs []*block
	// term ends the block. It is nil if the block has one successor, and goes on
	// to it.
	term *inst

	idom *block // its immediate dominator
	loop *loop  // the innermost loop that it is in
}

// loop is a natural loop, or the whole function, which is outside of all loops.
type loop struct {
	header *block // for the function its entry
	outer  *loop  // nil for the function
	depth  int    // how many loops are around this one
	size   int    // how many blocks it has, with those of the loops inside
	next   int    // the number for its next block, while they are numbered
	// missing has for each class how many more registers than there are it takes
	// to hold all the values that are live at once.
	missing [2]int
}

// has reports whether b is in l or in a loop inside of it.
func (l *loop) has(b *block) bool {
	for x := b.loop; x != nil; x = x.outer {
		if x == l {
			return true
		}
	}
	return false
}

// function is a function in the machine form. Every block can be reached, a
// block with several predecessors has none with several successors (so there is
// a place for the moves between the two), and only such a block has phis. Each
// phi is used: the arguments of another one would be kept for nothing.
type function struct {
	blocks []*block // the first one is the entry, which has no predecessor
	values []*value
	// entry has what registers hold when the function starts. Each of these values
	// can also be made again.
	entry []place

	args    int      // the size of its arguments and result
	outArgs int      // the largest one of those of the calls
	helpers []string // those that it calls
	calls   []call   // those of functions of the module
}

// call is an instruction that calls a function of the module.
type call struct {
	to Callee
	in *inst
}

func (f *function) newValue(kind ssa.Type) *value {
	v := &value{id: int32(len(f.values)), kind: kind}
	f.values = append(f.values, v)
	return v
}

// verify numbers the blocks of f, and returns what is wrong with its form. It is
// for mistakes of what makes the functions, which leaves no block, instruction or
// phi nil.
func (f *function) verify() error {
	wrong := func(b *block, format string, args ...any) error {
		return fmt.Errorf("vecasm: block %d: %s", b.id, fmt.Sprintf(format, args...))
	}
	for i, v := range f.values {
		switch {
		case v == nil || int(v.id) != i:
			return fmt.Errorf("vecasm: %v is in the place of value %d", v, i)
		case v.kind != ssa.TypeI32 && v.kind != ssa.TypeI64 && v.kind != ssa.TypeF32 && v.kind != ssa.TypeF64 && v.kind != ssa.TypeV128:
			return fmt.Errorf("vecasm: no register holds %v", v)
		case v.def != nil && v.phi != nil, v.remake != nil && (v.def != nil || v.phi != nil):
			return fmt.Errorf("vecasm: %v has several definitions", v)
		}
	}
	known := func(v *value) bool {
		return v != nil && v.id >= 0 && int(v.id) < len(f.values) && f.values[v.id] == v
	}
	use := func(b *block, v *value) error {
		if !known(v) || v.def == nil && v.phi == nil && v.remake == nil {
			return wrong(b, "%v is used and has no definition", v)
		}
		return nil
	}
	defined := make([]bool, len(f.values))
	// first reports whether v has had no definition so far.
	first := func(v *value) bool {
		if !known(v) || defined[v.id] {
			return false
		}
		defined[v.id] = true
		return true
	}
	if len(f.blocks) == 0 {
		return errors.New("vecasm: a function without a block")
	}
	// Each edge is in the lists of both of its blocks.
	edges := map[[2]*block]int{}
	for i, b := range f.blocks {
		b.id = i
		for _, s := range b.succs {
			edges[[2]*block{b, s}]++
		}
		for _, p := range b.preds {
			edges[[2]*block{p, b}]--
		}
	}
	for _, n := range edges {
		if n != 0 {
			return errors.New("vecasm: the successors of the blocks do not agree with the predecessors")
		}
	}
	if len(f.blocks[0].preds) > 0 {
		return wrong(f.blocks[0], "the entry has predecessors")
	}
	var taken regSet
	for _, pl := range f.entry {
		if !known(pl.v) || pl.v.remake == nil || !pl.v.class().has(pl.r) || taken.has(pl.r) {
			return wrong(f.blocks[0], "%v cannot be in register %d at the start", pl.v, pl.r)
		}
		taken |= 1 << pl.r
	}
	for _, b := range f.blocks {
		for _, p := range b.preds {
			if len(b.preds) > 1 && len(p.succs) > 1 {
				return wrong(b, "one of several predecessors has several successors")
			}
		}
		if len(b.phis) > 0 && len(b.preds) < 2 {
			return wrong(b, "phis with %d predecessors", len(b.preds))
		}
		for _, p := range b.phis {
			if !first(p.dst) || p.dst.phi != p {
				return wrong(b, "%v has another definition than the phi", p.dst)
			}
			if len(p.args) != len(b.preds) {
				return wrong(b, "the phi %v has %d arguments for %d predecessors", p.dst, len(p.args), len(b.preds))
			}
			for _, v := range p.args {
				if err := use(b, v); err != nil {
					return err
				}
				if v.class() != p.dst.class() {
					return wrong(b, "the phi %v has the argument %v", p.dst, v)
				}
			}
		}
		insts := b.insts
		if b.term != nil {
			insts = append(slices.Clip(insts), b.term)
		}
		for _, in := range insts {
			for _, v := range in.args {
				if err := use(b, v); err != nil {
					return err
				}
			}
			if in.dst != nil && (!first(in.dst) || in.dst.def != in) {
				return wrong(b, "%v has another definition than the instruction", in.dst)
			}
			if in.misplaced() {
				return wrong(b, "the registers for %v, made of %v, contradict each other", in.dst, in.args)
			}
		}
		if (b.term == nil) != (len(b.succs) == 1) {
			return wrong(b, "%d successors, and an instruction that ends it: %v", len(b.succs), b.term != nil)
		}
		if b.term != nil && b.term.dst != nil {
			return wrong(b, "its last instruction defines %v", b.term.dst)
		}
	}
	return nil
}

// analyze finds dominators and loops, and puts the blocks in the order in which
// they are allocated and written: each after its predecessors, but for the jumps
// back of the loops, and the blocks of a loop together.
func (f *function) analyze() error {
	for _, b := range f.blocks {
		b.idom, b.loop = nil, nil
	}
	post := f.postorder()
	if len(post) != len(f.blocks) {
		return errors.New("vecasm: a block that cannot be reached")
	}
	// From here on id is the place in the reverse postorder.
	slices.Reverse(post)
	for i, b := range post {
		b.id = i
	}
	f.blocks = post
	f.dominators()
	f.loops()

	// The header of a loop comes before its other blocks. There, the loop gets as
	// many numbers as it has blocks.
	blocks := make([]*block, len(post))
	for _, b := range post {
		l := b.loop
		if l.header == b && l.outer != nil {
			l.depth = l.outer.depth + 1
			l.next = l.outer.next
			l.outer.next += l.size
		}
		b.id = l.next
		l.next++
		blocks[b.id] = b
	}
	f.blocks = blocks
	return nil
}

// postorder returns the numbered blocks that can be reached, each after those
// that it leads to.
func (f *function) postorder() []*block {
	type visit struct {
		b    *block
		next int // how many successors are visited
	}
	seen := make([]bool, len(f.blocks))
	seen[0] = true
	stack := []visit{{b: f.blocks[0]}}
	post := make([]*block, 0, len(f.blocks))
	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.next == len(top.b.succs) {
			post = append(post, top.b)
			stack = stack[:len(stack)-1]
			continue
		}
		top.next++
		// The last one first, so that the first one comes first in the reverse.
		if s := top.b.succs[len(top.b.succs)-top.next]; !seen[s.id] {
			seen[s.id] = true
			stack = append(stack, visit{b: s})
		}
	}
	return post
}

// dominators finds the immediate dominators of the blocks, which are in reverse
// postorder (Cooper, Harvey and Kennedy).
func (f *function) dominators() {
	entry := f.blocks[0]
	entry.idom = entry
	up := ancestry{below: make([]int, len(f.blocks))}
	var done []*block
	for changed := true; changed; {
		changed = false
		for _, b := range f.blocks[1:] {
			done = done[:0]
			for _, p := range b.preds {
				if p.idom != nil {
					done = append(done, p)
				}
			}
			if dom := up.common(done); b.idom != dom {
				b.idom, changed = dom, true
			}
		}
	}
	entry.idom = nil
}

// ancestry finds blocks that dominate others.
type ancestry struct {
	below []int // by block: the last list of which the result dominates the block
	lists int
}

// common returns the nearest block that dominates all of list. It comes by no
// block twice, so a list of many blocks below each other is no problem. A block
// has a larger number than those that dominate it.
func (a *ancestry) common(list []*block) *block {
	a.lists++
	dom := list[0]
	for _, b := range list {
		for b != dom && a.below[b.id] != a.lists {
			if b.id > dom.id {
				a.below[b.id] = a.lists
				b = b.idom
			} else {
				a.below[dom.id] = a.lists
				dom = dom.idom
			}
		}
	}
	return dom
}

// loops finds the natural loops of the blocks, which are in reverse postorder.
func (f *function) loops() {
	// outermost returns the outermost loop that has b, of those found so far.
	outermost := func(b *block) *loop {
		l := b.loop
		for l != nil && l.outer != nil {
			l = l.outer
		}
		return l
	}
	// put puts the blocks into l that lead to the blocks of work.
	put := func(l *loop, work []*block) {
		for len(work) > 0 {
			b := work[len(work)-1]
			work = work[:len(work)-1]
			switch in := outermost(b); in {
			case l:
			case nil:
				b.loop = l
				l.size++
				work = append(work, b.preds...)
			default:
				in.outer = l
				l.size += in.size
				work = append(work, in.header.preds...)
			}
		}
	}
	// The loops inside of a loop have later headers, and so are found before it.
	for _, h := range slices.Backward(f.blocks) {
		var l *loop
		for _, p := range h.preds {
			// The header of a loop dominates all blocks of it.
			b := p
			for b.id > h.id && (l == nil || outermost(b) != l) {
				b = b.idom
			}
			if b.id < h.id {
				continue
			}
			if l == nil {
				l = &loop{header: h, size: 1}
				h.loop = l
			}
			put(l, []*block{p})
		}
	}
	put(&loop{header: f.blocks[0]}, slices.Clone(f.blocks))
}
