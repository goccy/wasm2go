package vecasm

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
)

// The allocation goes through the blocks in order and through the instructions
// of each block, and keeps what every register holds. An instruction gets its
// arguments into registers; when a register is missing, the value that is used
// last of all gives up its own. A value that is needed again after that comes
// from its stack slot, into which it is stored once, as a value never changes.
// Where the ways of the control flow join, moves at the end of each predecessor
// make what the registers hold agree with what the block begins with.
//
// Which value gets which register is no matter of right or wrong: a choice that
// could be better costs a move or a load. The rules for it are those that made a
// difference for the functions of real modules.

// target is what the allocation has to know of the architecture.
type target struct {
	regs regSet // the registers to allocate, some of each class
	// Two vector registers that are not in regs, for the moves between two blocks:
	// one for what goes to a slot without being in a register, and one to break a
	// cycle of moves. They take integers, too.
	via, parked reg
}

// far is the distance of a use past a call, which clobbers all registers, or
// outside the loop: a register is better used for something else until then.
const far = 1 << 12

// unused is the distance of a value without a use.
const unused = math.MaxInt64

type stepOp uint8

const (
	stepInst   stepOp = iota
	stepMove          // v: register s, all of it, to register d
	stepLoad          // v: its slot to register d
	stepStore         // v: register s to its slot
	stepRemake        // v: made again in register d, from its origin in register s if that is one
	stepCopy          // register s to the slot of the phi v, which this defines
)

// step is an instruction after the allocation.
type step struct {
	op   stepOp
	in   *inst
	v    *value
	d, s reg
	args []reg
}

// allocation is the result of allocate.
type allocation struct {
	entry []place  // those of function.entry whose values are used
	steps [][]step // by block, with its last instruction
	slots []int    // by value: the offset in the area of the slots
	size  int      // of that area, whose start has to be aligned to 16 bytes
}

// place is a register and the value it holds.
type place struct {
	r reg
	v *value
}

// liveAt is a live value and the distance to its next use.
type liveAt struct {
	v    *value
	dist int64
}

// use is an element of a list of uses.
type use struct {
	pos  int64
	next *use
}

// point is the place before a step of a block, and r the register that holds a
// value there.
type point struct {
	b  *block
	at int
	r  reg
}

type allocator struct {
	f     *function
	t     *target
	steps [][]step // by block

	// What liveness finds.
	liveIn  [][]liveAt // by block, without its phis
	liveOut [][]liveAt // by block, nearest use first
	length  []int64    // by block: the distance from its start to its end

	// The state within a block. The registers hold only what is used later.
	cur  *block
	held [numRegs]*value
	used regSet   // the registers that hold something
	in   []regSet // by value: the registers that hold it
	pins regSet   // the registers that the instruction needs
	uses []*use   // by value: its uses from here on
	free *use     // for reuse

	// What is known of the blocks that are done, which are those before cur.
	start, end [][]place // by block: what the registers hold
	want       []reg     // by value: the register in which it is wanted

	defs  []point    // by value: where it is defined; a phi may be in its slot only
	loads [][]*block // by value: where it is loaded from its slot

	err error
}

// allocate gives registers of t and slots to the values of f.
func allocate(f *function, t *target) (*allocation, error) {
	if err := f.verify(); err != nil {
		return nil, err
	}
	if err := f.analyze(); err != nil {
		return nil, err
	}
	n, values := len(f.blocks), len(f.values)
	a := &allocator{
		f: f, t: t, steps: make([][]step, n),
		in: make([]regSet, values), uses: make([]*use, values),
		start: make([][]place, n), end: make([][]place, n),
		want: slices.Repeat([]reg{noReg}, values),
		defs: make([]point, values), loads: make([][]*block, values),
	}
	a.liveness()
	for _, b := range f.blocks {
		if a.err != nil {
			return nil, a.err
		}
		a.block(b)
	}
	if a.err != nil {
		return nil, a.err
	}
	for _, b := range f.blocks {
		if len(b.preds) > 1 {
			for i, p := range b.preds {
				a.edge(p, b, i)
			}
		}
	}
	a.placeStores()
	slots, size := a.placeSlots()
	return &allocation{entry: a.start[0], steps: a.steps, slots: slots, size: size}, nil
}

// liveness computes what is live at the end of each block, and how far its next
// use is. In a loop that distance can be another one than the real one, as a
// block is done again only when more is found to be live after it. It is for
// choosing registers.
func (a *allocator) liveness() {
	f := a.f
	n := len(f.blocks)
	a.liveOut = make([][]liveAt, n)
	a.length = make([]int64, n)
	for _, b := range f.blocks {
		a.length[b.id] = 1 // the first instruction is at 1, as 0 stands for no use
		for _, in := range b.insts {
			a.length[b.id] += in.length()
		}
		if b.term != nil {
			a.length[b.id] += b.term.length()
		}
	}
	a.liveIn = make([][]liveAt, n)
	phiDist := make([]int64, len(f.values)) // of the phis, in their blocks
	dist := make([]int64, len(f.values))    // of the live values; 0 for the others
	var live []*value
	set := func(v *value, d int64) {
		if dist[v.id] == 0 {
			live = append(live, v)
			dist[v.id] = d
		} else {
			dist[v.id] = min(dist[v.id], d)
		}
	}
	// By block and class: the most registers needed at once, for what is live and
	// for what an instruction changes.
	pressure := make([][2]int, n)
	// The blocks before which something changed since they were last done, and the
	// memory of a list that is not needed any more.
	todo := slices.Repeat([]bool{true}, n)
	var spare []liveAt
	for again := true; again; {
		again = false
		for i := n - 1; i >= 0; i-- {
			if !todo[i] {
				continue
			}
			todo[i] = false
			b := f.blocks[i]
			live = live[:0]
			for _, s := range b.succs {
				way := int64(1)
				if !b.loop.has(s) {
					way = far
				}
				for _, l := range a.liveIn[s.id] {
					set(l.v, l.dist+way)
				}
				if len(s.phis) > 0 {
					k := slices.Index(s.preds, b)
					for _, p := range s.phis {
						set(p.args[k], phiDist[p.dst.id]+way)
					}
				}
			}
			out := a.liveOut[i][:0]
			var count [2]int
			for _, v := range live {
				out = append(out, liveAt{v, dist[v.id]})
				count[classIndex(v)]++
			}
			a.liveOut[i] = out
			// Back through the block.
			most := count
			at := a.length[i]
			for _, v := range live {
				dist[v.id] += at
			}
			back := func(in *inst) {
				at -= in.length()
				if in.dst != nil && dist[in.dst.id] != 0 {
					dist[in.dst.id] = 0
					count[classIndex(in.dst)]--
				}
				for _, v := range in.args {
					if dist[v.id] == 0 {
						live = append(live, v)
						count[classIndex(v)]++
					}
					dist[v.id] = at
				}
				changed := in.clobber
				if in.call {
					changed = a.t.regs
				}
				for c, class := range classes {
					need := count[c] + (changed & a.t.regs & class).count()
					for _, m := range in.temps {
						if m == class {
							need++
						}
					}
					most[c] = max(most[c], need)
				}
			}
			if b.term != nil {
				back(b.term)
			}
			for _, in := range slices.Backward(b.insts) {
				back(in)
			}
			pressure[i] = most
			for _, p := range b.phis {
				phiDist[p.dst.id] = dist[p.dst.id]
				dist[p.dst.id] = 0
			}
			in := slices.Grow(spare[:0], len(live))
			for _, v := range live {
				if dist[v.id] != 0 {
					in = append(in, liveAt{v, dist[v.id]})
					dist[v.id] = 0
				}
			}
			a.liveIn[i], spare = in, a.liveIn[i]
			// What is found to be live stays so, and only more is found.
			if len(in) > len(spare) {
				for _, p := range b.preds {
					todo[p.id] = true
					again = again || p.id >= i
				}
			}
		}
	}
	for _, l := range a.liveIn[0] {
		if l.v.remake == nil {
			a.err = fmt.Errorf("vecasm: %v is used where it may have no value yet", l.v)
		}
	}
	for _, out := range a.liveOut {
		slices.SortFunc(out, func(x, y liveAt) int {
			return cmp.Or(cmp.Compare(x.dist, y.dist), cmp.Compare(x.v.id, y.v.id))
		})
	}
	for c, class := range classes {
		have := (a.t.regs & class).count()
		for _, b := range f.blocks {
			for l := b.loop; l != nil; l = l.outer {
				l.missing[c] = max(l.missing[c], pressure[b.id][c]-have)
			}
		}
	}
}

var classes = [2]regSet{intRegs, vecRegs}

func classIndex(v *value) int {
	if v.class() == intRegs {
		return 0
	}
	return 1
}

// length is the distance from before in to after it.
func (in *inst) length() int64 {
	if in.call {
		return far
	}
	return 1
}

// addUse puts a use of v at pos before its others.
func (a *allocator) addUse(v *value, pos int64) {
	u := a.free
	if u == nil {
		u = new(use)
	} else {
		a.free = u.next
	}
	u.pos, u.next = pos, a.uses[v.id]
	a.uses[v.id] = u
}

func (a *allocator) popUse(v *value) {
	u := a.uses[v.id]
	a.uses[v.id] = u.next
	u.next = a.free
	a.free = u
}

// distance is how far the next use of v is.
func (a *allocator) distance(v *value) int64 {
	if u := a.uses[v.id]; u != nil {
		return u.pos
	}
	return unused
}

// until is how far the use is for which r has to keep what it holds. Nothing is
// lost without it if r is free, or if another register holds the same.
func (a *allocator) until(r reg) int64 {
	if v := a.held[r]; v != nil && a.in[v.id] == 1<<r {
		return a.distance(v)
	}
	return unused
}

// hold records that r, which is free, holds v.
func (a *allocator) hold(r reg, v *value) {
	a.held[r] = v
	a.in[v.id] |= 1 << r
	a.used |= 1 << r
}

// drop records that r is free.
func (a *allocator) drop(r reg) {
	if v := a.held[r]; v != nil {
		a.in[v.id] &^= 1 << r
		a.held[r] = nil
		a.used &^= 1 << r
	}
}

func (a *allocator) emit(s step) { a.steps[a.cur.id] = append(a.steps[a.cur.id], s) }

// block allocates the registers of b.
func (a *allocator) block(b *block) {
	a.cur = b
	// The uses, from the last one to the first one.
	pos := a.length[b.id]
	for _, l := range a.liveOut[b.id] {
		a.addUse(l.v, l.dist+pos)
	}
	back := func(in *inst) {
		pos -= in.length()
		for _, v := range in.args {
			a.addUse(v, pos)
		}
	}
	if b.term != nil {
		back(b.term)
	}
	for _, in := range slices.Backward(b.insts) {
		back(in)
	}

	a.enter(b)
	a.start[b.id] = a.snapshot()
	insts := b.insts
	if b.term != nil {
		insts = append(slices.Clip(insts), b.term)
	}
	for _, in := range insts {
		for i, m := range in.argIn {
			if m.count() == 1 {
				a.wish(in.args[i], m.first())
			}
		}
	}
	for _, in := range insts {
		if a.inst(in); a.err != nil {
			return
		}
	}
	if b.term == nil {
		a.leave(b)
		a.wishPhis(b)
	}
	a.end[b.id] = a.snapshot()

	for used := a.used; used != 0; used &= used - 1 {
		a.drop(used.first())
	}
	for _, l := range a.liveOut[b.id] {
		a.popUse(l.v)
	}
}

// snapshot returns what the registers hold.
func (a *allocator) snapshot() (s []place) {
	for used := a.used; used != 0; used &= used - 1 {
		s = append(s, place{used.first(), a.held[used.first()]})
	}
	return s
}

// enter decides what the registers hold at the start of b: what they hold at the
// start of the function or the end of a predecessor, and the phis.
func (a *allocator) enter(b *block) {
	if len(b.preds) == 0 {
		for _, pl := range a.f.entry {
			if a.uses[pl.v.id] != nil {
				a.hold(pl.r, pl.v)
			}
		}
		return
	}
	// At least one of the predecessors is done.
	k := slices.IndexFunc(b.preds, func(p *block) bool { return p.id < b.id })
	from := b.preds[k]
	end := a.end[from.id]
	for _, pl := range end {
		if a.uses[pl.v.id] != nil && a.in[pl.v.id] == 0 {
			a.hold(pl.r, pl.v)
		}
	}
	if b.loop.header == b {
		// The registers that the loop is missing are those of values that it
		// does not use, or not before a call, the farthest ones first.
		missing := b.loop.missing
		for _, x := range a.liveOut[from.id] {
			if a.uses[x.v.id] != nil && a.in[x.v.id] == 0 {
				missing[classIndex(x.v)]--
			}
		}
		for _, x := range slices.Backward(a.liveOut[from.id]) {
			c := classIndex(x.v)
			if missing[c] > 0 && a.in[x.v.id] != 0 && a.distance(x.v) >= far {
				a.drop(a.in[x.v.id].first())
				missing[c]--
			}
		}
	}
	var mine regSet
	for _, p := range b.phis {
		if a.uses[p.dst.id] == nil {
			continue
		}
		// It is in its slot if all registers have something that is used earlier.
		a.defs[p.dst.id] = point{b: b, r: noReg}
		m := p.dst.class() & a.t.regs &^ mine
		if m == 0 {
			continue
		}
		r := a.choose(p.dst, m)
		if a.until(r) <= a.distance(p.dst) {
			continue
		}
		a.defs[p.dst.id].r = r
		a.drop(r)
		a.hold(r, p.dst)
		mine |= 1 << r
		for i, v := range p.args {
			if b.preds[i].id >= b.id {
				a.want[v.id] = r // whatever was wished before
			}
		}
	}
}

// wish records that v is wanted in r, and if it is a phi, its arguments as well.
func (a *allocator) wish(v *value, r reg) {
	if a.want[v.id] != noReg {
		return
	}
	a.want[v.id] = r
	if v.phi != nil {
		for _, x := range v.phi.args {
			a.wish(x, r)
		}
	}
}

// wishPhis records that the phis after b are wanted in the registers that have
// what b brings them.
func (a *allocator) wishPhis(b *block) {
	s := b.succs[0]
	k := slices.Index(s.preds, b)
	for _, p := range s.phis {
		if in := a.in[p.args[k].id]; in != 0 {
			a.wish(p.dst, in.first())
		}
	}
}

// leave loads what the loop after b uses, so that it is not loaded each time
// around, if there is a register for it that is free or has something that is
// used later.
func (a *allocator) leave(b *block) {
	h := b.succs[0]
	if h.loop.header != h || h.id <= b.id {
		return
	}
	a.pins = 0
	for _, l := range a.liveOut[b.id] {
		if l.dist >= far {
			break
		}
		if a.in[l.v.id] != 0 {
			continue
		}
		if a.until(a.choose(l.v, l.v.class())) > a.distance(l.v) {
			a.reg(l.v, l.v.class())
		}
	}
}

// reg returns a register of mask that holds v, into which it loads it if none
// does.
func (a *allocator) reg(v *value, mask regSet) reg {
	if have := a.in[v.id] & mask; have != 0 {
		return have.first()
	}
	r := a.pick(v, mask)
	switch have := a.in[v.id]; {
	case have != 0:
		a.emit(step{op: stepMove, v: v, d: r, s: have.first()})
	case v.remake != nil:
		s := step{op: stepRemake, v: v, d: r, s: noReg}
		if v.origin != nil && a.in[v.origin.id] != 0 {
			s.s = a.in[v.origin.id].first()
		}
		a.emit(s)
	default:
		a.loads[v.id] = append(a.loads[v.id], a.cur)
		a.emit(step{op: stepLoad, v: v, d: r, s: noReg})
	}
	a.hold(r, v)
	return r
}

// pick returns a register of mask that the instruction does not need, and frees
// it. It is for v, or for a temporary if v is nil.
func (a *allocator) pick(v *value, mask regSet) reg {
	r := a.choose(v, mask&^a.pins)
	a.evict(r)
	return r
}

// choose returns the register of mask that is the best one for v: the one in which
// it is wanted if that is free, or else the one that is needed last.
func (a *allocator) choose(v *value, mask regSet) reg {
	mask &= a.t.regs
	if mask == 0 {
		a.err = errors.New("vecasm: no register is left for an instruction")
		return a.t.regs.first()
	}
	if v != nil {
		if w := a.want[v.id]; w != noReg && (mask &^ a.used).has(w) {
			return w
		}
	}
	best, last := noReg, int64(-1)
	for s := mask; s != 0; s &= s - 1 {
		if d := a.until(s.first()); d > last {
			best, last = s.first(), d
		}
	}
	return best
}

// evict frees r. What it holds moves to another register if one is free that the
// instruction does not need.
func (a *allocator) evict(r reg) {
	v := a.held[r]
	if v == nil {
		return
	}
	if a.in[v.id] == 1<<r {
		if free := v.class() & a.t.regs &^ a.used &^ a.pins; free != 0 {
			to := free.first()
			a.emit(step{op: stepMove, v: v, d: to, s: r})
			a.hold(to, v)
		}
	}
	a.drop(r)
}

// inst gives in its registers.
func (a *allocator) inst(in *inst) {
	s := step{op: stepInst, in: in, d: noReg, s: noReg, args: make([]reg, len(in.args), len(in.args)+len(in.temps))}
	a.pins = 0
	if in.call {
		// All registers are lost, so nothing has to move out of the way.
		for used := a.used; used != 0; used &= used - 1 {
			if r := used.first(); !slices.Contains(in.args, a.held[r]) {
				a.drop(r)
			}
		}
	}
	// Those that have to be in one register come first.
	for _, fixed := range []bool{true, false} {
		for i, v := range in.args {
			if m := in.in(i); m.count() == 1 == fixed {
				s.args[i] = a.reg(v, m)
				a.pins |= 1 << s.args[i]
			}
		}
		// From here on nothing moves to a register that the instruction changes.
		a.pins |= in.clobber
	}
	// What the result cannot have: the registers that the instruction needs while
	// or after it writes it.
	taken := in.clobber
	if in.early {
		taken |= a.pins
	}
	a.pins |= in.dstIn
	for _, m := range in.temps {
		r := a.pick(nil, m)
		s.args = append(s.args, r)
		a.pins |= 1 << r
		taken |= 1 << r
	}
	if a.err != nil {
		return
	}
	for _, v := range in.args {
		a.popUse(v)
	}
	if in.tied {
		if in.commute && a.until(s.args[1]) > a.until(s.args[0]) {
			s.args[0], s.args[1] = s.args[1], s.args[0]
		}
		if m := in.in(0) & a.t.regs &^ a.pins; m != 0 {
			// If the value lives on, the instruction works on a copy. Without a
			// register for one, or if all others are needed earlier, the value comes
			// back from its slot.
			if r := a.choose(in.dst, m); a.until(r) > a.until(s.args[0]) {
				a.drop(r)
				a.emit(step{op: stepMove, v: a.held[s.args[0]], d: r, s: s.args[0]})
				s.args[0] = r
				a.pins |= 1 << r
			}
		}
	}
	for _, v := range in.args {
		if a.uses[v.id] == nil {
			for have := a.in[v.id]; have != 0; have &= have - 1 {
				a.drop(have.first())
			}
		}
	}
	if in.call {
		for used := a.used; used != 0; used &= used - 1 {
			a.drop(used.first())
		}
	}
	for c := in.clobber & a.used; c != 0; c &= c - 1 {
		a.evict(c.first())
	}
	if in.dst != nil {
		switch {
		case in.tied:
			s.d = s.args[0]
		case in.dstIn != 0:
			s.d = a.choose(in.dst, in.dstIn)
		default:
			s.d = a.choose(in.dst, in.dst.class()&^taken)
		}
		a.evict(s.d)
		if a.uses[in.dst.id] != nil {
			a.hold(s.d, in.dst)
		}
	}
	a.emit(s)
	if in.dst != nil {
		a.defs[in.dst.id] = point{b: a.cur, at: len(a.steps[a.cur.id]), r: s.d}
	}
}

// edge writes the moves at the end of p that make the registers hold what b, of
// which p is predecessor k, begins with.
func (a *allocator) edge(p, b *block, k int) {
	a.cur = p
	var held [numRegs]*value
	for _, pl := range a.end[p.id] {
		held[pl.r] = pl.v
	}
	find := func(v *value) reg { return reg(slices.Index(held[:], v)) }
	// want is a place that has to get src: the register r, or the slot of the phi
	// to if r is noReg.
	type want struct {
		r       reg
		to, src *value
	}
	var todo []want
	for _, pl := range a.start[b.id] {
		src := pl.v
		if src.phi != nil && slices.Contains(b.phis, src.phi) {
			src = src.phi.args[k]
		}
		todo = append(todo, want{r: pl.r, to: pl.v, src: src})
	}
	for _, ph := range b.phis {
		if a.defs[ph.dst.id].r == noReg && ph.args[k] != ph.dst {
			todo = append(todo, want{r: noReg, to: ph.dst, src: ph.args[k]})
		}
	}
	// readers counts for each value how many places still have to get it.
	readers := map[*value]int{}
	for _, w := range todo {
		readers[w.src]++
	}
	load := func(v *value, d reg) {
		if v.remake != nil {
			s := step{op: stepRemake, v: v, d: d, s: noReg}
			if v.origin != nil {
				if r := find(v.origin); r != noReg && v.origin.class().has(r) {
					s.s = r
				}
			}
			a.emit(s)
		} else {
			a.loads[v.id] = append(a.loads[v.id], p)
			a.emit(step{op: stepLoad, v: v, d: d, s: noReg})
		}
	}
	// blocked reports whether what is where w goes still has to be read, and is
	// nowhere else.
	blocked := func(w want) bool {
		if w.r == noReg {
			return readers[w.to] > 0 && find(w.to) == noReg
		}
		old := held[w.r]
		if old == nil || readers[old] == 0 {
			return false
		}
		held[w.r] = nil
		defer func() { held[w.r] = old }()
		return find(old) == noReg
	}
	for len(todo) > 0 {
		rest := todo[:0]
		for _, w := range todo {
			if w.r != noReg && held[w.r] == w.src {
				readers[w.src]--
				continue
			}
			if blocked(w) {
				rest = append(rest, w)
				continue
			}
			readers[w.src]--
			s := find(w.src)
			switch {
			case w.r != noReg && s != noReg:
				a.emit(step{op: stepMove, v: w.src, d: w.r, s: s})
				held[w.r] = w.src
			case w.r != noReg:
				load(w.src, w.r)
				held[w.r] = w.src
			default:
				if s == noReg {
					s = a.t.via
					load(w.src, s)
				}
				a.emit(step{op: stepCopy, v: w.to, d: noReg, s: s})
			}
		}
		if len(rest) == len(todo) {
			// Only cycles are left. What is where the first one goes is parked,
			// after which that cycle and all that comes from it can go on. No
			// place belongs to two cycles, as each gets one value, so nothing
			// needs what was parked before.
			if w := rest[0]; w.r == noReg {
				load(w.to, a.t.parked)
				held[a.t.parked] = w.to
			} else {
				a.emit(step{op: stepMove, v: held[w.r], d: a.t.parked, s: w.r})
				held[a.t.parked], held[w.r] = held[w.r], nil
			}
		}
		todo = rest
	}
}

// placeStores stores each value that is loaded from its slot: after its
// definition, or later at the start of a block that every load comes after, and
// that is in no more loops.
func (a *allocator) placeStores() {
	stores := make([][]liveStore, len(a.f.blocks))
	up := ancestry{below: make([]int, len(a.f.blocks))}
	for _, v := range a.f.values {
		loads, def := a.loads[v.id], a.defs[v.id]
		if len(loads) == 0 || def.r == noReg {
			continue
		}
		best, depth := def, def.b.loop.depth
		for b := up.common(loads); b != def.b; b = b.idom {
			if b.loop.depth > depth {
				continue
			}
			for _, pl := range a.start[b.id] {
				if pl.v == v {
					best, depth = point{b: b, r: pl.r}, b.loop.depth-1
				}
			}
		}
		stores[best.b.id] = append(stores[best.b.id], liveStore{best.at, step{op: stepStore, v: v, d: noReg, s: best.r}})
	}
	for i, list := range stores {
		if len(list) == 0 {
			continue
		}
		slices.SortStableFunc(list, func(x, y liveStore) int { return x.at - y.at })
		out := make([]step, 0, len(a.steps[i])+len(list))
		from := 0
		for _, s := range list {
			out = append(append(out, a.steps[i][from:s.at]...), s.step)
			from = s.at
		}
		a.steps[i] = append(out, a.steps[i][from:]...)
	}
}

// liveStore is a store that goes before the step at of a block.
type liveStore struct {
	at   int
	step step
}

// span is a part of the code: the steps with these numbers, which count through the
// blocks in order. The end of a block has a number, too.
type span struct{ from, to int }

// slotSpans returns for each value the parts of the code in which its slot has to
// keep it, in order. It is nil for a value that has no slot.
func (a *allocator) slotSpans() [][]span {
	hasSlot := make([]bool, len(a.f.values))
	for _, steps := range a.steps {
		for _, s := range steps {
			if s.op == stepLoad || s.op == stepStore || s.op == stepCopy {
				hasSlot[s.v.id] = true
			}
		}
	}
	spans := make([][]span, len(a.f.values))
	first := 0
	for i, steps := range a.steps {
		end := first + len(steps)
		// cover adds what is between two numbers of the block.
		cover := func(v *value, from, to int) {
			if !hasSlot[v.id] {
				return
			}
			s := spans[v.id]
			if n := len(s); n > 0 && (s[n-1].to >= first || s[n-1].to+1 == from) {
				s[n-1].to = max(s[n-1].to, to)
				return
			}
			spans[v.id] = append(s, span{from, to})
		}
		for j, s := range steps {
			switch s.op {
			case stepLoad: // if it is not live before, it is a phi of the block
				cover(s.v, first, first+j)
			case stepStore, stepCopy:
				cover(s.v, first+j, first+j)
			}
		}
		for _, s := range a.f.blocks[i].succs {
			for _, l := range a.liveIn[s.id] {
				cover(l.v, first, end)
			}
			for _, p := range s.phis {
				if a.defs[p.dst.id].r == noReg {
					cover(p.dst, first, end)
				}
			}
		}
		first = end + 1
	}
	return spans
}

// joined returns the parts of the code that are in x or y, in order, and whether
// none is in both. It may change x and y if so.
func joined(x, y []span) ([]span, bool) {
	if len(x) < len(y) {
		x, y = y, x
	}
	// after returns the index of the first span of x that does not end before s.
	after := func(s span) int {
		i, _ := slices.BinarySearchFunc(x, s.from, func(t span, from int) int { return cmp.Compare(t.to, from) })
		return i
	}
	for _, s := range y {
		if i := after(s); i < len(x) && x[i].from <= s.to {
			return nil, false
		}
	}
	for _, s := range y {
		i := after(s)
		next := i
		if i > 0 && x[i-1].to+1 == s.from {
			i--
			s.from = x[i].from
		}
		if next < len(x) && s.to+1 == x[next].from {
			s.to = x[next].to
			next++
		}
		x = slices.Replace(x, i, next, s)
	}
	return x, true
}

// joinSlots puts each phi and its arguments into one slot as far as they are not
// needed at the same time: what stays as it is from one iteration of a loop to the
// next is then not copied. It returns for each value the one that stands for all
// those in its slot, whose spans are then those of all. They are of one kind, as a
// slot has only the bytes of the kind that was stored.
func (a *allocator) joinSlots(spans [][]span) []*value {
	with := make([]*value, len(spans))
	for _, v := range a.f.values {
		with[v.id] = v
	}
	root := func(v *value) *value {
		for with[v.id] != v {
			with[v.id] = with[with[v.id].id]
			v = with[v.id]
		}
		return v
	}
	tried := make([]*phi, len(spans)) // by value that stands for others: the last phi that has met it
	for _, b := range a.f.blocks {
		for _, p := range b.phis {
			if a.defs[p.dst.id].r != noReg {
				continue // no edge writes its slot
			}
			for _, v := range p.args {
				x, y := root(p.dst), root(v)
				if x == y || x.kind != y.kind || spans[y.id] == nil || tried[y.id] == p {
					continue
				}
				tried[y.id] = p // what is not apart from a slot never will be
				if all, ok := joined(spans[x.id], spans[y.id]); ok {
					with[y.id], spans[x.id], spans[y.id] = x, all, nil
				}
			}
		}
	}
	for _, v := range a.f.values {
		with[v.id] = root(v)
	}
	return with
}

// placeSlots returns the place on the stack of every value that is in a slot, and
// the size of all. Values share one that joinSlots puts together, or when the
// ranges of the code that hold all of where they live are apart.
func (a *allocator) placeSlots() (slots []int, size int) {
	all := a.slotSpans()
	with := a.joinSlots(all)
	slots = make([]int, len(a.f.values))
	type ranged struct {
		v        *value
		from, to int
	}
	var spans []ranged
	for _, v := range a.f.values {
		if s := all[v.id]; len(s) > 0 {
			spans = append(spans, ranged{v, s[0].from, s[len(s)-1].to})
		}
	}
	slices.SortStableFunc(spans, func(x, y ranged) int { return x.from - y.from })
	// The vectors come first, as they are aligned to 16 bytes.
	for _, kind := range []struct {
		vector bool
		size   int
	}{{true, 16}, {false, 8}} {
		type slot struct{ off, until int }
		var list []slot
		for _, s := range spans {
			if s.v.kind == ssa.TypeV128 != kind.vector {
				continue
			}
			i := slices.IndexFunc(list, func(sl slot) bool { return sl.until < s.from })
			if i < 0 {
				i = len(list)
				list = append(list, slot{off: size})
				size += kind.size
			}
			list[i].until = s.to
			slots[s.v.id] = list[i].off
		}
	}
	for i, v := range with {
		slots[i] = slots[v.id]
	}
	// A phi that gets a value from the slot they share has it.
	for i, steps := range a.steps {
		out := steps[:0]
		for _, s := range steps {
			if n := len(out); s.op == stepCopy && s.s == a.t.via && out[n-1].op == stepLoad && with[out[n-1].v.id] == with[s.v.id] {
				out = out[:n-1]
			} else {
				out = append(out, s)
			}
		}
		a.steps[i] = out
	}
	return slots, size
}
