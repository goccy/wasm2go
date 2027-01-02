package vecasm

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/ssa"
)

// testTarget has n integer registers and m vector registers.
func testTarget(n, m int) *target {
	return &target{regs: (1<<n - 1) | (1<<m-1)<<vec0, via: 62, parked: 63}
}

// graph makes blocks with the given successors and the last instructions that
// these need.
func graph(succs ...[]int) *function {
	f := &function{}
	for i := range succs {
		f.blocks = append(f.blocks, &block{id: i})
	}
	for i, list := range succs {
		b := f.blocks[i]
		for _, s := range list {
			b.succs = append(b.succs, f.blocks[s])
			f.blocks[s].preds = append(f.blocks[s].preds, b)
		}
		if len(list) != 1 {
			b.term = &inst{}
		}
	}
	return f
}

// define puts an instruction that makes a value at the end of b.
func (f *function) define(b *block, kind ssa.Type, in *inst) *value {
	in.dst = f.newValue(kind)
	in.dst.def = in
	b.insts = append(b.insts, in)
	return in.dst
}

// join puts a phi at the start of b.
func (f *function) join(b *block, kind ssa.Type, args ...*value) *value {
	p := &phi{dst: f.newValue(kind), args: args}
	p.dst.phi = p
	b.phis = append(b.phis, p)
	return p.dst
}

// remade stands for what makes a constant, which the tests do not write.
func remade(*writer, reg, reg) {}

var kinds = []ssa.Type{ssa.TypeI32, ssa.TypeI64, ssa.TypeF32, ssa.TypeF64, ssa.TypeV128}

// randomFunction returns a function whose instructions ask for everything that
// an instruction can ask for, as far as the registers of t suffice.
func randomFunction(r *rand.Rand, t *target) *function {
	// Any graph, of which the part that can be reached is taken. Nothing leads to
	// the entry, and a block stands on each edge from a block with several
	// successors to one with several predecessors.
	n := 1 + r.IntN(12)
	succs := make([][]int, n)
	for i := range succs {
		for range []int{0, 1, 1, 1, 2, 2, 2, 3}[r.IntN(8)] {
			if s := r.IntN(n); s != 0 && !slices.Contains(succs[i], s) {
				succs[i] = append(succs[i], s)
			}
		}
	}
	reached := graph(succs...).postorder()
	slices.Reverse(reached)
	number := map[int]int{}
	for i, b := range reached {
		number[b.id] = i
	}
	kept := make([][]int, len(reached))
	for i, b := range reached {
		for _, s := range succs[b.id] {
			kept[i] = append(kept[i], number[s])
		}
	}
	succs = kept
	for i, b := range graph(succs...).blocks {
		for j, s := range b.succs {
			if len(b.succs) > 1 && len(s.preds) > 1 {
				succs = append(succs, []int{s.id})
				succs[i][j] = len(succs) - 1
			}
		}
	}
	f := graph(succs...)
	if err := f.analyze(); err != nil {
		panic(err)
	}

	var constants []*value
	var taken regSet // by what is in a register at the start
	for range r.IntN(4) {
		v := f.newValue(kinds[r.IntN(len(kinds))])
		v.remake = remade
		if len(constants) > 0 && r.IntN(2) == 0 {
			v.origin = constants[r.IntN(len(constants))]
		}
		constants = append(constants, v)
		if free := v.class() & t.regs &^ taken; r.IntN(2) == 0 {
			r := free.first()
			f.entry = append(f.entry, place{r, v})
			taken |= 1 << r
		}
	}
	defined := map[*block][]*value{} // by block: also those of its dominators
	some := func(b *block, class regSet) *value {
		var list []*value
		for _, v := range defined[b] {
			if v.class() == class {
				list = append(list, v)
			}
		}
		if len(list) == 0 {
			return nil
		}
		// Rather a recent one, as in a real function.
		return list[max(r.IntN(len(list)), r.IntN(len(list)))]
	}
	for _, b := range f.blocks {
		if b.idom == nil {
			defined[b] = slices.Clone(constants)
		} else {
			defined[b] = slices.Clone(defined[b.idom])
		}
		if len(b.preds) > 1 {
			for range r.IntN(8) {
				defined[b] = append(defined[b], f.join(b, kinds[r.IntN(len(kinds))]))
			}
		}
		for range r.IntN(10) {
			in, kind := randomInstruction(r, t, func(class regSet) *value { return some(b, class) })
			if in.dst = nil; kind != ssa.TypeInvalid {
				defined[b] = append(defined[b], f.define(b, kind, in))
			} else {
				b.insts = append(b.insts, in)
			}
		}
		for kind := ssa.TypeI32; b.term != nil && kind != ssa.TypeInvalid; {
			b.term, kind = randomInstruction(r, t, func(class regSet) *value { return some(b, class) })
		}
	}
	for _, b := range f.blocks {
		for _, p := range b.phis {
			for _, from := range b.preds {
				v := some(from, p.dst.class())
				if v == nil { // there is none, so one is made
					v = f.define(from, p.dst.kind, &inst{})
				}
				p.args = append(p.args, v)
			}
		}
	}
	// The numbers of the values say nothing about where they are defined.
	r.Shuffle(len(f.values), func(i, j int) { f.values[i], f.values[j] = f.values[j], f.values[i] })
	for i, v := range f.values {
		v.id = int32(i)
	}
	return f
}

// randomInstruction returns an instruction without its result, and the kind of
// the result. some returns a value of a class, if there is one.
func randomInstruction(r *rand.Rand, t *target, some func(class regSet) *value) (*inst, ssa.Type) {
	in := &inst{call: r.IntN(12) == 0}
	classes := [2]regSet{intRegs, vecRegs}
	var left [2]int // by class: how many registers are not spoken for
	for c, class := range classes {
		left[c] = (t.regs & class).count()
	}
	one := func(of regSet) regSet { // a register
		for of &= t.regs; r.IntN(of.count()) > 0; {
			of &= of - 1
		}
		return of & -of
	}

	// The result first, so that there is a register for it.
	kind := ssa.TypeInvalid
	var class regSet
	if r.IntN(4) > 0 {
		kind = kinds[r.IntN(len(kinds))]
		class = (&value{kind: kind}).class()
		left[slices.Index(classes[:], class)]--
		switch r.IntN(4) {
		case 0:
			in.dstIn = one(class)
		case 1:
			in.early = true
		}
	}
	var fixed regSet
	shared := false
	for range r.IntN(5) {
		c := r.IntN(2)
		v := some(classes[c])
		first := len(in.args) == 0 && classes[c] == class && in.dstIn == 0 && !in.early && !in.call && r.IntN(2) == 0
		if v == nil || left[c] == 0 && !first {
			continue
		}
		in.tied = in.tied || first // in the register of the result
		if !first {
			left[c]--
		}
		m := regSet(0)
		if i := slices.Index(in.args, v); i >= 0 {
			m = in.argIn[i]
		}
		in.args = append(in.args, v)
		if of := classes[c] & t.regs &^ fixed; m != 0 && r.IntN(2) == 0 {
			left[c]++ // in the same register again
		} else if m = 0; !first && of != 0 && r.IntN(4) == 0 {
			m = one(of)
			fixed |= m
		} else if classes[c] == class && !shared && !in.tied && !in.early && in.dstIn == 0 {
			shared = true // the result can be in the register of this argument
			left[c]++
		}
		in.argIn = append(in.argIn, m)
	}
	if fixed == 0 {
		in.argIn = nil
		in.commute = in.tied && len(in.args) > 1 && in.args[1].class() == class
	}
	for range r.IntN(4) {
		c := r.IntN(2)
		switch {
		case r.IntN(2) == 0:
			m := one(classes[c])
			if m&(in.clobber|fixed|in.dstIn) == 0 {
				if left[c] == 0 {
					continue
				}
				left[c]--
			}
			in.clobber |= m
		case left[c] > 0:
			left[c]--
			in.temps = append(in.temps, classes[c])
		}
	}
	return in, kind
}

// machine runs the steps of an allocation.
type machine struct {
	f     *function
	t     *target
	got   *allocation
	next  uint64
	value []uint64 // by value: what it is
	regs  [numRegs]uint64
	stack map[int]uint64 // by offset, 4 bytes each
}

// fresh returns something that was nowhere before.
func (m *machine) fresh() uint64 {
	m.next++
	return m.next
}

func (m *machine) store(v *value, s uint64) error {
	off, size := m.got.slots[v.id], kindBytes(v.kind)
	if align := max(size, 8); off%align != 0 || off+align > m.got.size {
		return fmt.Errorf("%v has %d bytes at %d of %d", v, size, off, m.got.size)
	}
	for i := 0; i < size; i += 4 {
		m.stack[off+i] = s + uint64(i)<<32
	}
	return nil
}

func (m *machine) load(v *value) (uint64, error) {
	off := m.got.slots[v.id]
	for i := 4; i < kindBytes(v.kind); i += 4 {
		if m.stack[off+i] != m.stack[off]+uint64(i)<<32 {
			return 0, fmt.Errorf("the slot of %v has parts of two values", v)
		}
	}
	return m.stack[off], nil
}

// kindBytes returns how many bytes of its slot a value of the kind has.
func kindBytes(kind ssa.Type) int {
	switch kind {
	case ssa.TypeI32, ssa.TypeF32:
		return 4
	case ssa.TypeV128:
		return 16
	}
	return 8
}

func (m *machine) inst(s step) error {
	in := s.in
	if len(s.args) != len(in.args)+len(in.temps) {
		return fmt.Errorf("%d registers for %d arguments and %d temporaries", len(s.args), len(in.args), len(in.temps))
	}
	args := s.args[:len(in.args)]
	holds := func(i, j int) bool { return m.regs[args[i]] == m.value[in.args[j].id] }
	swapped := in.commute && holds(0, 1) && holds(1, 0)
	for i := range args {
		j := i
		if swapped && i < 2 {
			j = 1 - i
		}
		if !holds(i, j) {
			return fmt.Errorf("argument %d is not in register %d", j, args[i])
		}
		if !(in.in(i) & m.t.regs).has(args[i]) {
			return fmt.Errorf("argument %d is in register %d", i, args[i])
		}
	}
	for i, t := range s.args[len(in.args):] {
		if !(in.temps[i] & m.t.regs &^ in.clobber).has(t) || slices.Index(s.args, t) != len(in.args)+i {
			return fmt.Errorf("a temporary is in register %d, the arguments in %d", t, s.args)
		}
		m.regs[t] = m.fresh()
	}
	for r := range reg(numRegs) {
		if in.call || in.clobber.has(r) {
			m.regs[r] = m.fresh()
		}
	}
	if in.dst == nil {
		return nil
	}
	allowed := in.dst.class()
	if in.dstIn != 0 {
		allowed = in.dstIn
	}
	switch {
	case !(allowed & m.t.regs).has(s.d):
		return fmt.Errorf("the result is in register %d", s.d)
	case in.tied && s.d != args[0]:
		return fmt.Errorf("the result is in register %d, the first argument in %d", s.d, args[0])
	case in.early && slices.Contains(args, s.d):
		return fmt.Errorf("the result is in register %d of an argument", s.d)
	case slices.Contains(s.args[len(in.args):], s.d):
		return fmt.Errorf("the result is in register %d of a temporary", s.d)
	case in.dstIn == 0 && in.clobber.has(s.d):
		return fmt.Errorf("the result is in register %d, which is clobbered", s.d)
	}
	m.value[in.dst.id] = m.fresh()
	m.regs[s.d] = m.value[in.dst.id]
	return nil
}

func (m *machine) step(s step) (err error) {
	moves := m.t.regs | 1<<m.t.via | 1<<m.t.parked
	for _, r := range []reg{s.d, s.s} {
		if s.op != stepInst && r != noReg && !moves.has(r) {
			return fmt.Errorf("register %d is not to be used", r)
		}
	}
	switch s.op {
	case stepInst:
		return m.inst(s)
	case stepMove:
		m.regs[s.d] = m.regs[s.s]
	case stepLoad:
		if s.v.remake != nil {
			return fmt.Errorf("%v has no slot", s.v)
		}
		m.regs[s.d], err = m.load(s.v)
	case stepStore, stepCopy:
		return m.store(s.v, m.regs[s.s])
	case stepRemake:
		if !s.v.class().has(s.d) && s.d != m.t.via {
			return fmt.Errorf("%v is made in register %d", s.v, s.d)
		}
		if o := s.v.origin; s.s != noReg && (!o.class().has(s.s) || m.regs[s.s] != m.value[o.id]) {
			return fmt.Errorf("%v is made from register %d, which does not have %v", s.v, s.s, o)
		}
		m.regs[s.d] = m.value[s.v.id]
	}
	return err
}

// walk runs up to n blocks on a random way through the function.
func (m *machine) walk(r *rand.Rand, n int) error {
	m.stack = map[int]uint64{}
	for i := range m.regs {
		m.regs[i] = m.fresh()
	}
	for i, v := range m.f.values {
		if m.value[i] = 0; v.remake != nil {
			m.value[i] = m.fresh()
		}
	}
	for _, pl := range m.got.entry {
		if !slices.Contains(m.f.entry, pl) {
			return fmt.Errorf("%v is not in register %d at the start", pl.v, pl.r)
		}
		m.regs[pl.r] = m.value[pl.v.id]
	}
	for b := m.f.blocks[0]; n > 0; n-- {
		for i, s := range m.got.steps[b.id] {
			if err := m.step(s); err != nil {
				return fmt.Errorf("block %d, step %d: %w", b.id, i, err)
			}
		}
		if len(b.succs) == 0 {
			break
		}
		next := b.succs[r.IntN(len(b.succs))]
		k := slices.Index(next.preds, b)
		values := make([]uint64, len(next.phis))
		for i, p := range next.phis {
			values[i] = m.value[p.args[k].id]
		}
		for i, p := range next.phis {
			m.value[p.dst.id] = values[i]
		}
		b = next
	}
	return nil
}

// describe returns the function and its allocation as text.
func describe(f *function, got *allocation) string {
	var out strings.Builder
	for _, b := range f.blocks {
		fmt.Fprintf(&out, "block %d, from", b.id)
		for _, p := range b.preds {
			fmt.Fprintf(&out, " %d", p.id)
		}
		out.WriteString(", to")
		for _, s := range b.succs {
			fmt.Fprintf(&out, " %d", s.id)
		}
		out.WriteString("\n")
		for _, p := range b.phis {
			fmt.Fprintf(&out, "\t%v = phi %v\n", p.dst, p.args)
		}
		for i, s := range got.steps[b.id] {
			fmt.Fprintf(&out, "%d\t", i)
			switch s.op {
			case stepInst:
				in := s.in
				fmt.Fprintf(&out, "%v@%d = %v@%d", in.dst, s.d, in.args, s.args)
				fmt.Fprintf(&out, " tied=%v commute=%v early=%v call=%v dstIn=%x argIn=%x clobber=%x temps=%x\n",
					in.tied, in.commute, in.early, in.call, in.dstIn, in.argIn, in.clobber, in.temps)
			default:
				name := map[stepOp]string{stepMove: "move", stepLoad: "load", stepStore: "store", stepRemake: "remake", stepCopy: "copy"}[s.op]
				fmt.Fprintf(&out, "%s %v: %d to %d, slot %d\n", name, s.v, s.s, s.d, got.slots[s.v.id])
			}
		}
	}
	return out.String()
}

// count returns how many steps of a block have the operation op.
func (got *allocation) count(b *block, op stepOp) (n int) {
	for _, s := range got.steps[b.id] {
		if s.op == op {
			n++
		}
	}
	return n
}

// TestAllocateLoop shows what the allocation does for a loop: a constant and a
// value that comes from a slot are in registers before it, and a value that is
// only needed after the loop gives up its register.
func TestAllocateLoop(t *testing.T) {
	t.Parallel()
	target := testTarget(3, 2)
	f := graph([]int{1}, []int{2, 3}, []int{1}, nil)
	before, header, body, after := f.blocks[0], f.blocks[1], f.blocks[2], f.blocks[3]
	constant := f.newValue(ssa.TypeI32)
	constant.remake = remade
	later := f.define(before, ssa.TypeI32, &inst{})
	kept := f.define(before, ssa.TypeI32, &inst{})
	first := f.define(before, ssa.TypeI32, &inst{call: true})
	sum := f.join(header, ssa.TypeI32, first)
	next := f.define(body, ssa.TypeI32, &inst{args: []*value{sum, constant}, tied: true})
	next = f.define(body, ssa.TypeI32, &inst{args: []*value{next, kept}, tied: true})
	sum.phi.args = append(sum.phi.args, next)
	header.term.args = []*value{sum}
	after.term.args = []*value{later, sum}

	got, err := allocate(f, target)
	if err != nil {
		t.Fatal(err)
	}
	text := describe(f, got)
	if n := got.count(before, stepRemake); n != 1 {
		t.Errorf("the constant is made %d times before the loop:\n%s", n, text)
	}
	if n := got.count(before, stepLoad); n != 1 {
		t.Errorf("%d values are loaded before the loop, not only the one it uses:\n%s", n, text)
	}
	if n := len(got.steps[header.id]) + len(got.steps[body.id]); n != 3 {
		t.Errorf("the loop has %d steps, not only its 3 instructions:\n%s", n, text)
	}
	if n := got.count(after, stepLoad); n != 1 {
		t.Errorf("%d values are loaded after the loop:\n%s", n, text)
	}
}

// TestAllocateMoves counts the moves between registers of which there are enough.
func TestAllocateMoves(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		make func() *function
		want []int // by block
	}{
		// A loop counts in a register, while others are free that it would take if it
		// did not know where the phi is.
		"counter": {func() *function {
			f := graph([]int{1}, []int{2, 3}, []int{1}, nil)
			before, header, body := f.blocks[0], f.blocks[1], f.blocks[2]
			x := f.define(before, ssa.TypeI32, &inst{})
			sum := f.join(header, ssa.TypeI32, f.define(before, ssa.TypeI32, &inst{}))
			before.insts = append(before.insts, &inst{args: []*value{x}})
			header.term.args = []*value{sum}
			sum.phi.args = append(sum.phi.args, f.define(body, ssa.TypeI32, &inst{args: []*value{sum}}))
			return f
		}, []int{0, 0, 0, 0}},
		// Two branches each make the argument of a phi, the second one while others
		// are free that it would take if it did not know where the first one has its.
		"branches": {func() *function {
			f := graph([]int{1, 2}, []int{3}, []int{3}, nil)
			left, right, after := f.blocks[1], f.blocks[2], f.blocks[3]
			x := f.define(f.blocks[0], ssa.TypeI32, &inst{})
			v := f.define(left, ssa.TypeI32, &inst{})
			left.insts = append(left.insts, &inst{args: []*value{x}})
			right.insts = append(right.insts, &inst{args: []*value{x}})
			after.term.args = []*value{f.join(after, ssa.TypeI32, v, f.define(right, ssa.TypeI32, &inst{}))}
			return f
		}, []int{0, 0, 0, 0}},
		// Of two phis, one cannot be in the register of the value that both begin
		// with. What the loop makes for them goes where they are.
		"two phis": {func() *function {
			f := graph([]int{1}, []int{2, 3}, []int{1}, nil)
			header, body := f.blocks[1], f.blocks[2]
			x := f.define(f.blocks[0], ssa.TypeI32, &inst{})
			p, q := f.join(header, ssa.TypeI32, x), f.join(header, ssa.TypeI32, x)
			header.term.args = []*value{x}
			both := f.define(body, ssa.TypeI32, &inst{args: []*value{p, q}})
			q.phi.args = append(q.phi.args, f.define(body, ssa.TypeI32, &inst{args: []*value{both}}))
			p.phi.args = append(p.phi.args, f.define(body, ssa.TypeI32, &inst{}))
			return f
		}, []int{2, 0, 0, 0}},
		// The first branch ends with a value in two registers, of which the second one
		// only has one.
		"value in two registers": {func() *function {
			f := graph([]int{1, 2}, []int{3}, []int{3}, nil)
			x := f.define(f.blocks[0], ssa.TypeI32, &inst{})
			f.blocks[1].insts = []*inst{{args: []*value{x}, argIn: []regSet{2}}}
			f.blocks[3].term.args = []*value{x}
			return f
		}, []int{0, 1, 0, 0}},
		// Nothing is in a register at the end of a turn. What the loop uses is then
		// loaded at once to where it is when the loop begins.
		"end of a turn": {func() *function {
			f := graph([]int{1}, []int{2, 3}, []int{1}, nil)
			x, y := f.define(f.blocks[0], ssa.TypeI32, &inst{}), f.define(f.blocks[0], ssa.TypeI32, &inst{})
			f.blocks[1].insts = []*inst{{args: []*value{y}}}
			f.blocks[1].term.args = []*value{x}
			f.blocks[2].insts = []*inst{{call: true}}
			return f
		}, []int{0, 0, 0, 0}},
		// Two phis change places. One of them is in a second register, too, so that
		// its first one can be overwritten at once.
		"cycle with a value in two registers": {func() *function {
			f := graph([]int{1}, []int{2, 3}, []int{1}, nil)
			x, y := f.define(f.blocks[0], ssa.TypeI32, &inst{}), f.define(f.blocks[0], ssa.TypeI32, &inst{})
			p, q := f.join(f.blocks[1], ssa.TypeI32, x), f.join(f.blocks[1], ssa.TypeI32, y)
			p.phi.args, q.phi.args = append(p.phi.args, q), append(q.phi.args, p)
			f.blocks[2].insts = []*inst{{args: []*value{p}, argIn: []regSet{8}}}
			f.blocks[3].term.args = []*value{p, q}
			return f
		}, []int{0, 0, 3, 0}},
		// What is in a register that the instruction changes does not go to the one
		// that its result has to be in.
		"result in a certain register": {func() *function {
			f := graph(nil)
			b := f.blocks[0]
			x := f.define(b, ssa.TypeI32, &inst{dstIn: 2})
			b.term.args = []*value{x, f.define(b, ssa.TypeI32, &inst{dstIn: 1, clobber: 2})}
			return f
		}, []int{1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := c.make()
			got, err := allocate(f, testTarget(4, 4))
			if err != nil {
				t.Fatal(err)
			}
			for i, b := range f.blocks {
				if n := got.count(b, stepMove); n != c.want[i] {
					t.Errorf("%d moves in block %d, not %d:\n%s", n, i, c.want[i], describe(f, got))
				}
			}
		})
	}
}

// TestAllocateLoopMissingRegisters has a loop that needs one register more than
// there are. Of two values that are only used after it, one gives up its
// register, and nothing is loaded or stored in the loop.
func TestAllocateLoopMissingRegisters(t *testing.T) {
	t.Parallel()
	f := graph([]int{1}, []int{2, 3}, []int{1}, nil)
	before, header, body, after := f.blocks[0], f.blocks[1], f.blocks[2], f.blocks[3]
	near, farther := f.define(before, ssa.TypeI32, &inst{}), f.define(before, ssa.TypeI32, &inst{})
	sum := f.join(header, ssa.TypeI32, f.define(before, ssa.TypeI32, &inst{}))
	header.term.args = []*value{sum}
	part := f.define(body, ssa.TypeI32, &inst{args: []*value{sum}})
	sum.phi.args = append(sum.phi.args, f.define(body, ssa.TypeI32, &inst{args: []*value{part, sum}}))
	after.insts = []*inst{{args: []*value{near, sum}}, {args: []*value{farther}}}
	got, err := allocate(f, testTarget(3, 3))
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []*block{header, body} {
		if loads, stores := got.count(b, stepLoad), got.count(b, stepStore); loads != 0 || stores != 0 {
			t.Errorf("%d loads and %d stores in a block of the loop:\n%s", loads, stores, describe(f, got))
		}
	}
	if loaded := got.loaded(after); !slices.Equal(loaded, []*value{farther}) {
		t.Errorf("%v are loaded after the loop:\n%s", loaded, describe(f, got))
	}
}

// loaded returns what is loaded at the blocks.
func (got *allocation) loaded(blocks ...*block) (list []*value) {
	for _, b := range blocks {
		for _, s := range got.steps[b.id] {
			if s.op == stepLoad {
				list = append(list, s.v)
			}
		}
	}
	return list
}

// TestAllocateNearestUse has two values, of which one gives up its register at
// the end of a block. That is the one that is used later, whichever successor
// the other one is used in first.
func TestAllocateNearestUse(t *testing.T) {
	t.Parallel()
	for i := range 2 {
		f := graph([]int{1, 2}, nil, nil)
		before := f.blocks[0]
		near, far := f.define(before, ssa.TypeI32, &inst{}), f.define(before, ssa.TypeI32, &inst{})
		before.term.args = []*value{f.define(before, ssa.TypeI32, &inst{})}
		f.blocks[1+i].insts = []*inst{{args: []*value{near}}, {}, {args: []*value{far}}}
		f.blocks[2-i].insts = []*inst{{}, {}, {args: []*value{far}}, {}, {args: []*value{near}}}
		got, err := allocate(f, testTarget(2, 2))
		if err != nil {
			t.Fatal(err)
		}
		if loaded := got.loaded(f.blocks...); !slices.Equal(loaded, []*value{far, far}) {
			t.Errorf("first used in successor %d: %v are loaded, not %v in each:\n%s", i, loaded, far, describe(f, got))
		}
	}
}

// TestAllocateSlots looks at the size of the area for the slots.
func TestAllocateSlots(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		kinds []ssa.Type
		apart bool // each value is used before the next one is there
		want  int
	}{
		"together":            {[]ssa.Type{ssa.TypeI32, ssa.TypeF64}, false, 16},
		"one after the other": {[]ssa.Type{ssa.TypeI32, ssa.TypeF64, ssa.TypeI64}, true, 8},
		"vectors":             {[]ssa.Type{ssa.TypeV128, ssa.TypeV128}, true, 16},
		"another size":        {[]ssa.Type{ssa.TypeI32, ssa.TypeV128}, true, 24},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := graph(nil)
			b := f.blocks[0]
			// The order of the ids is not that of the code.
			values := make([]*value, len(c.kinds))
			for i, kind := range slices.Backward(c.kinds) {
				values[i] = f.newValue(kind)
			}
			var uses []*inst
			for _, v := range values {
				v.def = &inst{dst: v}
				b.insts = append(b.insts, v.def)
				uses = append(uses, &inst{args: []*value{v}})
				if c.apart {
					b.insts = append(b.insts, &inst{call: true}, uses[len(uses)-1])
				}
			}
			if !c.apart {
				b.insts = append(append(b.insts, &inst{call: true}), uses...)
			}
			got, err := allocate(f, testTarget(2, 2))
			if err != nil {
				t.Fatal(err)
			}
			if got.size != c.want {
				t.Errorf("the slots take %d bytes, not %d:\n%s", got.size, c.want, describe(f, got))
			}
			for _, v := range values {
				if v.kind == ssa.TypeV128 && got.slots[v.id]%16 != 0 {
					t.Errorf("a vector is at %d:\n%s", got.slots[v.id], describe(f, got))
				}
			}
		})
	}
}

// TestAllocateSlotsOfPhis counts the loads and copies with which the two ways
// through a loop bring its variables x and y to their slots. The only register has
// a value that every block uses.
func TestAllocateSlotsOfPhis(t *testing.T) {
	t.Parallel()
	const x, y, other, fresh = 0, 1, 2, 3
	for name, c := range map[string]struct {
		next  [2]int // what x and y get in the second way; they stay what they are in the first
		want  int
		slots int
	}{
		"as they are":   {[2]int{x, y}, 0, 3},
		"another value": {[2]int{x, other}, 2, 3},
		// The second way defines it while it still needs x: it is in the slot of
		// y, and x gets a copy. The value in the register has to make room, and
		// is loaded again, as x is for its use.
		"one value for both": {[2]int{fresh, fresh}, 4, 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := graph([]int{1}, []int{2, 3}, []int{4}, []int{4}, []int{5, 6}, []int{1}, nil)
			blocks := slices.Clone(f.blocks)
			before, header, both, after := blocks[0], blocks[1], blocks[4], blocks[6]
			values := make([]*value, 3)
			for i := range values {
				values[i] = f.define(before, ssa.TypeI64, &inst{})
			}
			held := f.define(before, ssa.TypeI64, &inst{})
			for i := range c.next {
				values[i] = f.join(header, ssa.TypeI64, values[i])
			}
			last := slices.Clone(values)
			if slices.Contains(c.next[:], fresh) {
				values = append(values, f.define(blocks[3], ssa.TypeI64, &inst{}))
				blocks[3].insts = append(blocks[3].insts, &inst{args: []*value{values[x]}})
			}
			for i, next := range c.next {
				last[i] = f.join(both, ssa.TypeI64, values[i], values[next])
				values[i].phi.args = append(values[i].phi.args, last[i])
			}
			for _, b := range blocks[1:] {
				b.insts = append(b.insts, &inst{args: []*value{held}})
			}
			for _, v := range last {
				after.insts = append(after.insts, &inst{args: []*value{v}})
			}
			got, err := allocate(f, testTarget(1, 1))
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, b := range blocks[:6] {
				n += got.count(b, stepLoad) + got.count(b, stepCopy)
			}
			if n != c.want {
				t.Errorf("%d loads and copies, not %d:\n%s", n, c.want, describe(f, got))
			}
			if want := 8 * c.slots; got.size != want {
				t.Errorf("the slots take %d bytes, not %d:\n%s", got.size, want, describe(f, got))
			}
		})
	}
}

// TestAllocateStoresOutsideOfLoops expects the one store of a value before the
// loop that the value comes from, or after the loop that defines it.
func TestAllocateStoresOutsideOfLoops(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ def, call, use, store int }{
		"defined before": {def: 0, call: 2, use: 1, store: 0},
		"defined inside": {def: 1, call: 3, use: 4, store: 3},
		// No earlier than in the block that needs it, which may be skipped.
		"loaded in the next block":     {def: 3, call: 4, use: 4, store: 4},
		"loaded in a block after that": {def: 1, call: 4, use: 4, store: 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := graph([]int{1}, []int{2, 3}, []int{1}, []int{4}, nil)
			blocks := slices.Clone(f.blocks)
			v := f.define(blocks[c.def], ssa.TypeV128, &inst{})
			blocks[c.call].insts = append(blocks[c.call].insts, &inst{call: true})
			blocks[c.use].insts = append(blocks[c.use].insts, &inst{args: []*value{v}})
			got, err := allocate(f, testTarget(3, 3))
			if err != nil {
				t.Fatal(err)
			}
			for i, b := range blocks {
				want := 0
				if i == c.store {
					want = 1
				}
				if n := got.count(b, stepStore); n != want {
					t.Errorf("%d stores in block %d:\n%s", n, i, describe(f, got))
				}
			}
		})
	}
}

// TestAllocateLoads counts what is loaded where not every value can stay in its
// register.
func TestAllocateLoads(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		make func() *function
		want []int // by block
	}{
		// Of two values, the one that is used last gives up its register.
		"one register too few": {func() *function {
			f := graph(nil)
			b := f.blocks[0]
			x, y, z := f.define(b, ssa.TypeI32, &inst{}), f.define(b, ssa.TypeI32, &inst{}), f.define(b, ssa.TypeI32, &inst{})
			b.insts = append(b.insts, &inst{args: []*value{y, z}})
			b.term.args = []*value{x}
			return f
		}, []int{1}},
		// An instruction that changes its argument, which is used again at once, does
		// so in the register of the value that is used last.
		"argument that lives on": {func() *function {
			f := graph(nil)
			b := f.blocks[0]
			x, y := f.define(b, ssa.TypeI32, &inst{}), f.define(b, ssa.TypeI32, &inst{})
			b.insts = append(b.insts, &inst{args: []*value{x, f.define(b, ssa.TypeI32, &inst{args: []*value{x}, tied: true})}})
			b.term.args = []*value{y}
			return f
		}, []int{1}},
		// So does a phi, which takes the register of a value that is used after it.
		"phi": {func() *function {
			f := graph([]int{1, 2}, []int{3}, []int{3}, nil)
			b := f.blocks[0]
			x, y := f.define(b, ssa.TypeI32, &inst{}), f.define(b, ssa.TypeI32, &inst{})
			p := f.join(f.blocks[3], ssa.TypeI32, x, x)
			f.blocks[3].insts = []*inst{{args: []*value{x, p}}, {args: []*value{x, p}}}
			f.blocks[3].term.args = []*value{y}
			return f
		}, []int{0, 0, 0, 1}},
		// What is in a register that an instruction changes goes to the other one.
		"clobbered register": {func() *function {
			f := graph(nil)
			b := f.blocks[0]
			b.term.args = []*value{f.define(b, ssa.TypeI32, &inst{dstIn: 1})}
			b.insts = append(b.insts, &inst{clobber: 1})
			return f
		}, []int{0}},
		// Two phis that change places do so in their registers.
		"phis that change places": {func() *function {
			f := graph([]int{1}, []int{2, 3}, []int{1}, nil)
			x, y := f.define(f.blocks[0], ssa.TypeI32, &inst{}), f.define(f.blocks[0], ssa.TypeI32, &inst{})
			p, q := f.join(f.blocks[1], ssa.TypeI32, x), f.join(f.blocks[1], ssa.TypeI32, y)
			p.phi.args, q.phi.args = append(p.phi.args, q), append(q.phi.args, p)
			f.blocks[3].term.args = []*value{p, q}
			return f
		}, []int{0, 0, 0, 0}},
		// A phi that the loop neither uses nor changes stays in its slot.
		"phi that does not change": {func() *function {
			f := graph([]int{1}, []int{2, 3}, []int{1}, nil)
			x, y := f.define(f.blocks[0], ssa.TypeI32, &inst{}), f.define(f.blocks[0], ssa.TypeI32, &inst{})
			p := f.join(f.blocks[1], ssa.TypeI32, x)
			p.phi.args = append(p.phi.args, p)
			f.blocks[1].term.args = []*value{x, y}
			f.blocks[3].term.args = []*value{p}
			return f
		}, []int{0, 0, 0, 1}},
		// Three values are live in the loop. As one has no register already when it
		// begins, the two others keep theirs.
		"register missing in the loop": {func() *function {
			f := graph([]int{1}, []int{2, 3}, []int{1}, nil)
			x, y, z := f.define(f.blocks[0], ssa.TypeI32, &inst{}), f.define(f.blocks[0], ssa.TypeI32, &inst{}), f.define(f.blocks[0], ssa.TypeI32, &inst{})
			f.blocks[2].insts = []*inst{{args: []*value{z}}}
			f.blocks[3].insts = []*inst{{args: []*value{y}}}
			f.blocks[3].term.args = []*value{x}
			return f
		}, []int{0, 0, 0, 1}},
		// Here the loop uses all three. Two of them are in registers when it begins.
		"registers that the loop uses": {func() *function {
			f := graph([]int{1}, []int{2, 3}, []int{1}, nil)
			x, y, z := f.define(f.blocks[0], ssa.TypeI32, &inst{}), f.define(f.blocks[0], ssa.TypeI32, &inst{}), f.define(f.blocks[0], ssa.TypeI32, &inst{})
			f.blocks[1].term.args = []*value{x, y}
			f.blocks[2].insts = []*inst{{args: []*value{z}}}
			return f
		}, []int{1, 0, 2, 0}},
		// A call in the loop leaves nothing of what is loaded before the loop.
		"loop with a call": {func() *function {
			f := graph([]int{1}, []int{2, 3}, []int{1}, nil)
			x := f.define(f.blocks[0], ssa.TypeI32, &inst{})
			f.blocks[0].insts = append(f.blocks[0].insts, &inst{call: true})
			f.blocks[2].insts = []*inst{{call: true}, {args: []*value{x}}}
			return f
		}, []int{0, 0, 1, 0}},
		// Nor is there a use in loading what is used after the loop in every turn.
		"call in a loop that does not use the value": {func() *function {
			f := graph([]int{1}, []int{2, 3}, []int{1}, nil)
			f.blocks[3].term.args = []*value{f.define(f.blocks[0], ssa.TypeI32, &inst{})}
			f.blocks[2].insts = []*inst{{call: true}}
			return f
		}, []int{0, 0, 0, 1}},
		// The same if the instructions of the loop need all registers, here in a loop
		// inside of another one.
		"temporaries in a loop that does not use the value": {func() *function {
			f := graph([]int{1}, []int{2}, []int{3, 4}, []int{2}, []int{5, 6}, []int{1}, nil)
			f.blocks[6].term.args = []*value{f.define(f.blocks[0], ssa.TypeI32, &inst{})}
			f.blocks[3].insts = []*inst{{temps: []regSet{intRegs, intRegs}}}
			return f
		}, []int{0, 0, 0, 0, 0, 0, 1}},
		"clobbered registers in a loop that does not use the value": {func() *function {
			f := graph([]int{1}, []int{2, 3}, []int{1}, nil)
			f.blocks[3].term.args = []*value{f.define(f.blocks[0], ssa.TypeI32, &inst{})}
			f.blocks[2].insts = []*inst{{clobber: 3}}
			return f
		}, []int{0, 0, 0, 1}},
		// It stays in its register if there is another one for what the loop needs,
		// and the other registers that change are none of those to allocate.
		"enough registers in a loop that does not use the value": {func() *function {
			f := graph([]int{1}, []int{2, 3}, []int{1}, nil)
			f.blocks[3].term.args = []*value{f.define(f.blocks[0], ssa.TypeI32, &inst{})}
			f.blocks[2].insts = []*inst{{temps: []regSet{intRegs}}, {clobber: 1<<2 | 1<<3}}
			return f
		}, []int{0, 0, 0, 0}},
		// An instruction changes its argument, which is used last. It does so in
		// place, as a copy would cost another value its register.
		"argument that is used last": {func() *function {
			f := graph([]int{1}, []int{2, 3}, []int{1}, nil)
			x, y := f.define(f.blocks[0], ssa.TypeI32, &inst{}), f.define(f.blocks[0], ssa.TypeI32, &inst{})
			z := f.define(f.blocks[2], ssa.TypeI32, &inst{args: []*value{x}, tied: true})
			f.blocks[2].insts = append(f.blocks[2].insts, &inst{args: []*value{y, z}})
			return f
		}, []int{0, 0, 1, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := c.make()
			got, err := allocate(f, testTarget(2, 2))
			if err != nil {
				t.Fatal(err)
			}
			for i, b := range f.blocks {
				if n := got.count(b, stepLoad); n != c.want[i] {
					t.Errorf("%d loads in block %d, not %d:\n%s", n, i, c.want[i], describe(f, got))
				}
			}
		})
	}
}

// TestAllocateCommute has an instruction that changes its first argument, which
// is used again, but may as well change the second one, which is not.
func TestAllocateCommute(t *testing.T) {
	t.Parallel()
	f := graph(nil)
	b := f.blocks[0]
	x, y := f.define(b, ssa.TypeI64, &inst{}), f.define(b, ssa.TypeI64, &inst{})
	sum := f.define(b, ssa.TypeI64, &inst{args: []*value{x, y}, tied: true, commute: true})
	b.term.args = []*value{x, sum}
	got, err := allocate(f, testTarget(3, 3))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(got.steps[b.id]); n != 4 {
		t.Errorf("%d steps for 4 instructions:\n%s", n, describe(f, got))
	}

	// Both are used again, and there is no register for a copy. The one that is
	// used last is changed, whether it is the first or the second one.
	for i := range 2 {
		f := graph(nil)
		b := f.blocks[0]
		args := []*value{f.define(b, ssa.TypeI64, &inst{}), f.define(b, ssa.TypeI64, &inst{})}
		sum := f.define(b, ssa.TypeI64, &inst{args: args, tied: true, commute: true})
		b.insts = append(b.insts, &inst{args: []*value{sum}}, &inst{args: []*value{args[1-i]}})
		b.term.args = []*value{args[i]}
		got, err := allocate(f, testTarget(2, 2))
		if err != nil {
			t.Fatal(err)
		}
		if loaded := got.loaded(b); !slices.Equal(loaded, []*value{args[i]}) {
			t.Errorf("%v are loaded, not %v:\n%s", loaded, args[i], describe(f, got))
		}
	}
}

// TestAllocateSecondRegister has a value in two registers, which loses one of
// them twice: when that is asked for, and when the others have values that are
// used. It is not moved for that, and nothing is loaded.
func TestAllocateSecondRegister(t *testing.T) {
	t.Parallel()
	f := graph(nil)
	b := f.blocks[0]
	x := f.define(b, ssa.TypeI32, &inst{})
	b.insts = append(b.insts, &inst{args: []*value{x}, argIn: []regSet{2}})
	y := f.define(b, ssa.TypeI32, &inst{dstIn: 2})
	b.insts = append(b.insts, &inst{args: []*value{x}, argIn: []regSet{4}})
	z, w := f.define(b, ssa.TypeI32, &inst{}), f.define(b, ssa.TypeI32, &inst{})
	b.insts = append(b.insts, &inst{args: []*value{w}}, &inst{args: []*value{x}})
	b.term.args = []*value{y, z}
	got, err := allocate(f, testTarget(4, 4))
	if err != nil {
		t.Fatal(err)
	}
	if moves, loads := got.count(b, stepMove), got.count(b, stepLoad); moves != 2 || loads != 0 {
		t.Errorf("%d moves, not 2, and %d loads:\n%s", moves, loads, describe(f, got))
	}
}

// TestAnalyze finds the dominators and the loops of a loop in a loop, whose
// blocks are given in another order.
func TestAnalyze(t *testing.T) {
	t.Parallel()
	// The entry 0, the outer loop 4 with the end of a turn 1, in it the loop 3
	// with the body 2, and the end 5.
	f := graph([]int{4}, []int{4}, []int{3}, []int{2, 1}, []int{3, 5}, nil)
	blocks := slices.Clone(f.blocks)
	if err := f.analyze(); err != nil {
		t.Fatal(err)
	}
	var order []int
	for _, b := range f.blocks {
		order = append(order, slices.Index(blocks, b))
	}
	if want := []int{0, 4, 3, 2, 1, 5}; !slices.Equal(order, want) {
		t.Errorf("the order is %v, not %v", order, want)
	}
	for i, want := range []struct{ idom, depth, header int }{{-1, 0, 0}, {3, 1, 4}, {3, 2, 3}, {4, 2, 3}, {0, 1, 4}, {4, 0, 0}} {
		b := blocks[i]
		idom, header := slices.Index(blocks, b.idom), slices.Index(blocks, b.loop.header)
		if idom != want.idom || b.loop.depth != want.depth || header != want.header {
			t.Errorf("block %d: dominator %d, depth %d, header %d; want %v", i, idom, b.loop.depth, header, want)
		}
	}
}

// TestAnalyzeRandomGraphs compares the dominators and the loops with what their
// definitions say: a block dominates another if that cannot be reached without
// it, and the loop of a header has all blocks that lead to a jump back to it.
func TestAnalyzeRandomGraphs(t *testing.T) {
	t.Parallel()
	// reach returns the blocks that can be reached from b without coming by not.
	reach := func(b, not *block, next func(*block) []*block) map[*block]bool {
		seen := map[*block]bool{}
		for work := []*block{b}; len(work) > 0; {
			b := work[len(work)-1]
			if work = work[:len(work)-1]; b != not && !seen[b] {
				seen[b] = true
				work = append(work, next(b)...)
			}
		}
		return seen
	}
	forward := func(b *block) []*block { return b.succs }
	back := func(b *block) []*block { return b.preds }
	r := rand.New(rand.NewPCG(3, 4))
	for range 3000 {
		f := randomFunction(r, testTarget(6, 6))
		if err := f.analyze(); err != nil {
			t.Fatal(err)
		}
		dominates := map[[2]*block]bool{}
		for _, a := range f.blocks {
			without := reach(f.blocks[0], a, forward)
			for _, b := range f.blocks {
				dominates[[2]*block{a, b}] = !without[b]
			}
		}
		for i, b := range f.blocks {
			if b.id != i {
				t.Fatalf("block %d is in the place %d", b.id, i)
			}
			for _, a := range f.blocks {
				above := false
				for x := b; x != nil; x = x.idom {
					above = above || x == a
				}
				if above != dominates[[2]*block{a, b}] {
					t.Fatalf("block %d is above block %d in the tree: %t", a.id, b.id, above)
				}
			}
		}
		for _, h := range f.blocks[1:] {
			in := map[*block]bool{}
			for _, p := range h.preds {
				if dominates[[2]*block{h, p}] {
					in[h] = true
					for b := range reach(p, h, back) {
						in[b] = true
					}
				}
			}
			if own := h.loop.header == h; own != in[h] {
				t.Fatalf("block %d begins a loop: %t", h.id, own)
			} else if !own {
				continue
			}
			for _, b := range f.blocks {
				if h.loop.has(b) != in[b] || in[b] != (b.id >= h.id && b.id < h.id+len(in)) {
					t.Fatalf("block %d is in the loop of block %d, which has %d blocks: %t", b.id, h.id, len(in), h.loop.has(b))
				}
			}
			if around := h.loop.outer; h.loop.depth != around.depth+1 || h.loop.size != len(in) {
				t.Fatalf("the loop of block %d has depth %d and %d blocks", h.id, h.loop.depth, h.loop.size)
			}
		}
	}
}

// TestAllocateRefuses gives functions that are not in the machine form.
func TestAllocateRefuses(t *testing.T) {
	t.Parallel()
	i32, v128 := ssa.TypeI32, ssa.TypeV128
	for name, c := range map[string]struct {
		make func() *function
		want string
	}{
		"block that nothing leads to": {
			func() *function { return graph(nil, nil) }, "cannot be reached",
		},
		"predecessor of the entry": {
			func() *function { return graph([]int{0}) }, "the entry has predecessors",
		},
		"result in a register at the start": {
			func() *function {
				f := graph(nil)
				f.entry = []place{{0, f.define(f.blocks[0], i32, &inst{})}}
				return f
			}, "cannot be in register 0 at the start",
		},
		"vector in an integer register at the start": {
			func() *function {
				f := graph(nil)
				v := f.newValue(v128)
				v.remake = remade
				f.entry = []place{{0, v}}
				return f
			}, "cannot be in register 0 at the start",
		},
		"two values in one register at the start": {
			func() *function {
				f := graph(nil)
				for range 2 {
					v := f.newValue(i32)
					v.remake = remade
					f.entry = append(f.entry, place{1, v})
				}
				return f
			}, "cannot be in register 1 at the start",
		},
		"edge without a place for moves": {
			func() *function { return graph([]int{1, 2}, []int{2}, nil) }, "has several successors",
		},
		"phi after one block": {
			func() *function {
				f := graph([]int{1}, nil)
				f.join(f.blocks[1], i32, f.define(f.blocks[0], i32, &inst{}))
				return f
			}, "phis with 1 predecessors",
		},
		"phi without an argument": {
			func() *function {
				f := graph([]int{1, 2}, []int{3}, []int{3}, nil)
				f.join(f.blocks[3], i32, f.define(f.blocks[0], i32, &inst{}))
				return f
			}, "1 arguments for 2 predecessors",
		},
		"phi of an undefined value": {
			func() *function {
				f := graph([]int{1, 2}, []int{3}, []int{3}, nil)
				f.join(f.blocks[3], i32, f.newValue(i32), f.newValue(i32))
				return f
			}, "has no definition",
		},
		"phi of another class": {
			func() *function {
				f := graph([]int{1, 2}, []int{3}, []int{3}, nil)
				v := f.define(f.blocks[0], v128, &inst{})
				f.join(f.blocks[3], i32, v, v)
				return f
			}, "has the argument v0:v128",
		},
		"undefined argument": {
			func() *function {
				f := graph(nil)
				f.blocks[0].term.args = []*value{nil}
				return f
			}, "- is used and has no definition",
		},
		"definition after the use": {
			func() *function {
				f := graph([]int{1, 2}, nil, nil)
				f.blocks[2].term.args = []*value{f.define(f.blocks[1], i32, &inst{})}
				return f
			}, "may have no value yet",
		},
		"value of two instructions": {
			func() *function {
				f := graph(nil)
				v := f.define(f.blocks[0], i32, &inst{})
				f.blocks[0].insts = append(f.blocks[0].insts, &inst{dst: v})
				return f
			}, "has another definition",
		},
		"instruction in two blocks": {
			func() *function {
				f := graph([]int{1, 2}, []int{3}, []int{3}, nil)
				f.blocks[3].term.args = []*value{f.define(f.blocks[1], i32, &inst{})}
				f.blocks[2].insts = f.blocks[1].insts
				return f
			}, "has another definition than the instruction",
		},
		"phi in two places": {
			func() *function {
				f := graph([]int{1, 2}, []int{3}, []int{3}, nil)
				v := f.define(f.blocks[0], i32, &inst{})
				f.join(f.blocks[3], i32, v, v)
				f.blocks[3].phis = append(f.blocks[3].phis, f.blocks[3].phis[0])
				return f
			}, "has another definition than the phi",
		},
		"successor that does not know of it": {
			func() *function {
				f := graph([]int{1}, nil)
				f.blocks[1].preds = nil
				return f
			}, "do not agree",
		},
		"predecessor that does not lead to it": {
			func() *function {
				f := graph([]int{1}, nil, []int{0})
				f.blocks[0].preds = nil
				f.blocks[1].preds = append(f.blocks[1].preds, f.blocks[2])
				f.blocks[2].succs = nil
				return f
			}, "do not agree",
		},
		"successor that the function does not have": {
			func() *function {
				f := graph([]int{1}, nil)
				f.blocks = f.blocks[:1]
				return f
			}, "do not agree",
		},
		"block that does not end": {
			func() *function {
				f := graph(nil)
				f.blocks[0].term = nil
				return f
			}, "0 successors, and an instruction that ends it: false",
		},
		"result of the last instruction": {
			func() *function {
				f := graph(nil)
				v := f.newValue(i32)
				v.def = f.blocks[0].term
				v.def.dst = v
				return f
			}, "its last instruction defines",
		},
		"too many arguments": {
			func() *function {
				f := graph(nil)
				for range 4 {
					f.blocks[0].term.args = append(f.blocks[0].term.args, f.define(f.blocks[0], i32, &inst{}))
				}
				return f
			}, "no register is left",
		},
		"no block": {
			func() *function { return &function{} }, "without a block",
		},
		"phi without a result": {
			func() *function {
				f := graph([]int{1, 2}, []int{3}, []int{3}, nil)
				f.blocks[3].phis = []*phi{{}}
				return f
			}, "- has another definition than the phi",
		},
		"result that the function does not have": {
			func() *function {
				f := graph(nil)
				f.define(f.blocks[0], i32, &inst{})
				f.values = nil
				return f
			}, "has another definition than the instruction",
		},
		"value with the number of another": {
			func() *function {
				f := graph(nil)
				f.newValue(i32).id = 7
				return f
			}, "v7:i32 is in the place of value 0",
		},
		"argument without a number": {
			func() *function {
				f := graph(nil)
				f.blocks[0].term.args = []*value{{id: -1, kind: i32, remake: remade}}
				return f
			}, "v-1:i32 is used and has no definition",
		},
		"argument of another function": {
			func() *function {
				f := graph(nil)
				f.newValue(i32).remake = remade
				f.blocks[0].term.args = []*value{{kind: i32, remake: remade}}
				return f
			}, "v0:i32 is used and has no definition",
		},
		"value for which there is no register": {
			func() *function {
				f := graph(nil)
				f.newValue(ssa.TypeTuple)
				return f
			}, "no register holds",
		},
		"constant that an instruction defines": {
			func() *function {
				f := graph(nil)
				f.define(f.blocks[0], i32, &inst{}).remake = remade
				return f
			}, "has several definitions",
		},
		"constant that is a phi": {
			func() *function {
				f := graph(nil)
				f.join(f.blocks[0], i32).remake = remade
				return f
			}, "has several definitions",
		},
		"phi that an instruction defines": {
			func() *function {
				f := graph([]int{1, 2}, []int{3}, []int{3}, nil)
				v := f.define(f.blocks[0], i32, &inst{})
				v.phi = f.join(f.blocks[3], i32, v, v).phi
				return f
			}, "has several definitions",
		},
		"phi whose result is none": {
			func() *function {
				f := graph([]int{1, 2}, []int{3}, []int{3}, nil)
				v := f.define(f.blocks[0], i32, &inst{})
				f.join(f.blocks[3], i32, v, v).phi = nil
				return f
			}, "has another definition than the phi",
		},
		"result that does not know of its instruction": {
			func() *function {
				f := graph(nil)
				f.define(f.blocks[0], i32, &inst{}).def = nil
				return f
			}, "has another definition than the instruction",
		},
		"register that is not to be used": {
			func() *function {
				f := graph(nil)
				f.blocks[0].term.args = []*value{f.define(f.blocks[0], i32, &inst{dstIn: 1 << 20})}
				return f
			}, "no register is left",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := allocate(c.make(), testTarget(3, 3)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("the error is %v, and not one with %q", err, c.want)
			}
		})
	}
}

// TestMisplaced has instructions, with two integers as arguments if nothing else
// is said, whose registers contradict each other.
func TestMisplaced(t *testing.T) {
	t.Parallel()
	f := graph(nil)
	x, y := f.define(f.blocks[0], ssa.TypeI32, &inst{}), f.define(f.blocks[0], ssa.TypeI64, &inst{})
	z := f.define(f.blocks[0], ssa.TypeV128, &inst{})
	const v0 = 1 << vec0
	for name, c := range map[string]struct {
		result ssa.Type
		in     inst
	}{
		"argument in one of two registers":     {ssa.TypeI32, inst{argIn: []regSet{3, 0}}},
		"argument in one of another class":     {ssa.TypeI32, inst{argIn: []regSet{0, v0}}},
		"registers of another number":          {ssa.TypeI32, inst{argIn: []regSet{1}}},
		"two arguments in one register":        {ssa.TypeI32, inst{argIn: []regSet{1, 1}}},
		"temporary in a certain register":      {ssa.TypeI32, inst{temps: []regSet{1}}},
		"result in one of two registers":       {ssa.TypeI32, inst{dstIn: 3}},
		"result in one of another class":       {ssa.TypeI32, inst{dstIn: v0}},
		"early result in a certain register":   {ssa.TypeI32, inst{early: true, dstIn: 1}},
		"tied result of another class":         {ssa.TypeV128, inst{tied: true}},
		"tied early result":                    {ssa.TypeI32, inst{tied: true, early: true}},
		"tied result of a call":                {ssa.TypeI32, inst{tied: true, call: true}},
		"tied result in a certain register":    {ssa.TypeI32, inst{tied: true, dstIn: 1}},
		"tied to an argument in a certain one": {ssa.TypeI32, inst{tied: true, argIn: []regSet{1, 0}}},
		"arguments change places, not tied":    {ssa.TypeI32, inst{commute: true}},
		"arguments in certain ones change":     {ssa.TypeI32, inst{tied: true, commute: true, argIn: []regSet{0, 1}}},
		"no result in a certain register":      {ssa.TypeInvalid, inst{dstIn: 1}},
		"no result, which is early":            {ssa.TypeInvalid, inst{early: true}},
		"no result, which is tied":             {ssa.TypeInvalid, inst{tied: true}},
		"no result, and arguments that change": {ssa.TypeInvalid, inst{commute: true}},
		"tied result without an argument":      {ssa.TypeI32, inst{tied: true, args: []*value{}}},
		"argument changes places with none":    {ssa.TypeI32, inst{tied: true, commute: true, args: []*value{x}}},
		"arguments of two classes change":      {ssa.TypeI32, inst{tied: true, commute: true, args: []*value{x, z}}},
	} {
		in := c.in
		if in.args == nil {
			in.args = []*value{x, y}
		}
		if c.result != ssa.TypeInvalid {
			in.dst = &value{kind: c.result}
		}
		if !in.misplaced() {
			t.Errorf("%s is not refused", name)
		}
	}
	in := f.define(f.blocks[0], ssa.TypeI32, &inst{args: []*value{x, y}, temps: []regSet{3}}).def
	if err := f.analyze(); err != nil {
		t.Fatal(err)
	}
	if err := f.verify(); err == nil || !strings.Contains(err.Error(), "contradict each other") {
		t.Errorf("the error is %v", err)
	}
	in.temps = nil
	if err := f.verify(); err != nil {
		t.Error(err)
	}
}

// TestAllocateRandomFunctions allocates the registers of random functions, and
// runs the result with an instruction reading what its arguments are, whatever
// way the control flow takes.
func TestAllocateRandomFunctions(t *testing.T) {
	t.Parallel()
	n := uint64(20000)
	if testing.Short() {
		n = 2000
	}
	stored, parked := 0, 0
	for seed := range n {
		r := rand.New(rand.NewPCG(seed, 1))
		target := testTarget(3+r.IntN(5), 3+r.IntN(5))
		f := randomFunction(r, target)
		got, err := allocate(f, target)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		for _, b := range f.blocks {
			insts := b.insts // those that are still to come
			if b.term != nil {
				insts = append(slices.Clip(insts), b.term)
			}
			for _, s := range got.steps[b.id] {
				if s.op == stepInst {
					if len(insts) == 0 || insts[0] != s.in {
						t.Fatalf("seed %d: an instruction of block %d is not in its place\n%s", seed, b.id, describe(f, got))
					}
					insts = insts[1:]
				}
				if s.op == stepStore || s.op == stepCopy {
					stored++
				}
				if s.d == target.parked {
					parked++
				}
			}
			if len(insts) > 0 {
				t.Fatalf("seed %d: %d instructions of block %d are missing\n%s", seed, len(insts), b.id, describe(f, got))
			}
		}
		m := &machine{f: f, t: target, got: got, value: make([]uint64, len(f.values))}
		for range 4 {
			if err := m.walk(r, 50); err != nil {
				t.Fatalf("seed %d: %v\n%s", seed, err, describe(f, got))
			}
		}
	}
	if stored == 0 || parked == 0 {
		t.Errorf("%d stores and %d cycles of moves: the functions are too simple", stored, parked)
	}
}
