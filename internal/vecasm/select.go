package vecasm

import (
	"fmt"
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
)

// Env is what a function needs to know of its module.
type Env struct {
	// Name returns how the output spells a field of the instance or a helper.
	Name func(string) string
	// Global returns the field of the instance that holds the global, and whether
	// that is a pointer to it.
	Global func(index uint32) (field string, pointer bool)
	// Func returns the name of a function of the module in the output, and its
	// signature.
	Func func(index uint32) (string, ssa.FuncSig)
	// Operation returns the name of a Go function that does v alone and is where
	// the helpers are, and its signature.
	Operation func(v *ssa.Value) (string, ssa.FuncSig)
}

// Callee is what an assembly body calls, by its name in the output: a helper, or
// a function of the module.
type Callee struct {
	Name   string
	Helper bool
	Index  uint32 // of the function of the module
}

// Unsupported is the error for a function that has something for which there is
// no assembly here yet.
type Unsupported string

func (e Unsupported) Error() string { return "vecasm: no assembly for " + string(e) }

// HasVectors reports whether f computes with vectors. One that only moves them,
// as a copy of a structure does, is like a function on integers.
func HasVectors(f *ssa.Func) bool {
	return slices.ContainsFunc(f.Blocks, func(b *ssa.Block) bool {
		return slices.ContainsFunc(b.Values, func(v *ssa.Value) bool { return v.Op == ssa.OpSimdCall })
	})
}

// constant is a value that the program has in its text. lo has all of it but the
// upper half of a vector.
type constant struct {
	kind   ssa.Type
	lo, hi uint64
}

// lowering selects the instructions that each architecture has its own for.
type lowering interface {
	// compute selects the instructions of an operation that neither calls nor uses
	// a global.
	compute(v *ssa.Value)
	// choose selects the instruction that makes v what then is if cond is not zero,
	// and what els is otherwise.
	choose(v, cond, then, els *ssa.Value)
	// branch returns what jumps to a label if cond is not zero, or with not if it
	// is, and the arguments for it.
	branch(cond *ssa.Value) ([]*value, func(w *writer, a []reg, not bool, label string))
	// These select an operation on lanes: a vector whose lanes all are the
	// argument, the lane i, a vector with another lane i, and a shift.
	splat(v *ssa.Value, l lane)
	extract(v *ssa.Value, l lane, i uint32)
	replace(v *ssa.Value, l lane, i uint32)
	shiftLanes(v *ssa.Value, l lane, kind shiftKind)
}

// selector turns the SSA form of a function into instructions. It goes through a
// block from its end to its start: when it comes to an operation, it knows
// whether anything needs its value, as an instruction may do the work of the
// operations that its arguments come from, too.
type selector struct {
	lowering
	arch *architecture
	env  *Env
	out  *function
	err  error

	values []*value // by ValueID
	uses   []int    // by ValueID
	// needed has by ValueID how many of the lowest bytes of the value the
	// instructions read that have it as an argument, or whole for all of a value of
	// any size. It is 0 for what nothing needs, which a load never is.
	needed []int
	consts map[constant]*value

	params  []*value
	results []ssa.Type
	frame   frame // of the function
	// The instance, the start of its linear memory, and places in the memory, by
	// how far they are from its start. A call may move the memory. As it clobbers
	// every register, too, all of them are made again after each.
	instance, memory *value
	places           map[uint64]*value

	// blocks has for each block the one of out that its operations are in, which
	// is one for all that only follow each other. after has the next of these, for
	// one that ends in a select what comes after its two empty ways, which are in
	// neither.
	blocks map[*ssa.Block]*block
	after  map[*ssa.Block]*ssa.Block

	block *block
	insts []*inst // of the block, last first
	// made has the instructions that several of these share, and shared those that
	// still can be used.
	made   []*shared
	shared map[part]*shared

	// products has the sum that a dot product is a term of. summed has the
	// additions that were looked at as a part of one, which is not done again for
	// each of them.
	products map[*ssa.Value]*products
	summed   map[*ssa.Value]bool
}

// fail records that there is no assembly for something.
func (s *selector) fail(format string, args ...any) {
	if s.err == nil {
		s.err = Unsupported(fmt.Sprintf(format, args...))
	}
}

// resolve looks through what makes no instruction. The register with an i32 has
// zeros in its upper half.
func resolve(v *ssa.Value) *ssa.Value {
	for v.Op == ssa.OpCopy || v.Op == ssa.OpExtend32To64U || v.Op == ssa.OpHelperCall && v.Aux == "i64_extend_i32_u" ||
		v.Op == ssa.OpPhi && len(v.Args) == 1 {
		v = v.Args[0]
	}
	return v
}

// constantOf returns the constant that v is, if it is one.
func constantOf(v *ssa.Value) (c constant, ok bool) {
	v = resolve(v)
	c = constant{kind: kindOf(v.Type), lo: uint64(v.AuxInt)}
	switch v.Op {
	case ssa.OpConst32, ssa.OpHiddenConst32, ssa.OpConstF32:
		c.lo = uint64(uint32(c.lo))
	case ssa.OpConst64, ssa.OpHiddenConst64, ssa.OpConstF64:
	case ssa.OpSimdConst:
		both, _ := v.Aux.([2]uint64)
		c.lo, c.hi = both[0], both[1]
	default:
		return constant{}, false
	}
	return c, true
}

// kindOf is the kind of the value for one of type t.
func kindOf(t ssa.Type) ssa.Type {
	if t == ssa.TypeBool {
		return ssa.TypeI32
	}
	return t
}

const whole = 16

// use returns the value for v, which an instruction gets as an argument.
func (s *selector) use(v *ssa.Value) *value { return s.useLow(v, whole) }

// useLow does the same for an instruction that reads the lowest n bytes alone.
func (s *selector) useLow(v *ssa.Value, n int) *value {
	v = resolve(v)
	if c, ok := constantOf(v); ok {
		return s.constant(c)
	}
	if v.Op == ssa.OpParam {
		return s.params[v.AuxInt]
	}
	s.needed[v.ID] = max(s.needed[v.ID], n)
	return s.result(v)
}

// result returns the value that v, which is no constant, makes.
func (s *selector) result(v *ssa.Value) *value {
	if s.values[v.ID] == nil {
		s.values[v.ID] = s.out.newValue(kindOf(v.Type))
	}
	return s.values[v.ID]
}

func (s *selector) constant(c constant) *value {
	v := s.consts[c]
	if v == nil {
		v = s.out.newValue(c.kind)
		v.remake = func(w *writer, d, _ reg) { w.constant(c, d) }
		s.consts[c] = v
	}
	return v
}

// only reports whether v is made in the block at hand and used nowhere but by
// the operation at hand, whose instruction can then do the work of v, too.
func (s *selector) only(v *ssa.Value) bool {
	return s.uses[v.ID] == 1 && s.blocks[v.Block] == s.block
}

// add puts an instruction before those that are there.
func (s *selector) add(in *inst) {
	if in.call {
		clear(s.shared)
	}
	if in.dst != nil {
		in.dst.def = in
	}
	s.insts = append(s.insts, in)
}

// part is a step of the work of an instruction of the program: the address of what
// is off bytes from the address x, what the instruction op makes of x and y, or the
// bytes of x in another order.
type part struct {
	x, y  *value
	off   uint64
	op    x64Op
	bytes [2]uint64
}

// shared is an instruction that does a part of the work of several others of a
// block.
type shared struct {
	*inst
	first int // the place among the instructions of the block of the first of them
}

// share returns the result of the instruction for p, for the one that is selected
// next. If there is none yet that it could have from others, add returns it. What
// p has is asked for each time, as that may be shared itself.
func (s *selector) share(p part, add func() *inst) *value {
	in := s.shared[p]
	if in == nil {
		in = &shared{inst: add()}
		in.dst.def = in.inst
		s.shared[p] = in
		s.made = append(s.made, in)
	}
	in.first = len(s.insts)
	return in.dst
}

// ordered returns the instructions of the block from the first to the last one,
// with each shared one before those that it is for.
func (s *selector) ordered() []*inst {
	slices.SortStableFunc(s.made, func(x, y *shared) int { return y.first - x.first })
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

// helper notes that the function calls the helper of that name.
func (s *selector) helper(name string) Callee {
	if !slices.Contains(s.out.helpers, name) {
		s.out.helpers = append(s.out.helpers, name)
	}
	return Callee{Name: s.env.Name(name), Helper: true}
}

// global returns what writes the operand for a global, with the address of the
// instance: a field of it, or what that points to.
func (s *selector) global(index uint32, t ssa.Type) func(w *writer, m reg) string {
	name, pointer := s.env.Global(index)
	return func(w *writer, m reg) string {
		field := w.field(s.env.Name(name), m)
		if !pointer {
			return w.reach(t, field)
		}
		w.load(ssa.TypeI64, w.arch.scratch, field)
		return fmt.Sprintf("(%s)", w.name(w.arch.scratch))
	}
}

// pending is the operand for the field that tells whether the function returned
// with an exception.
func (s *selector) pending(w *writer, m reg) string { return w.field(s.env.Name("excPending"), m) }

// operation selects the instructions of v, whose value something needs, or which
// does something else, too.
func (s *selector) operation(v *ssa.Value) {
	get := func(operand func(*writer, reg) string) {
		s.add(&inst{dst: s.result(v), args: []*value{s.instance}, write: func(w *writer, d reg, a []reg) {
			w.load(kindOf(v.Type), d, operand(w, a[0]))
		}})
	}
	set := func(operand func(*writer, reg) string, x *value) {
		s.add(&inst{args: []*value{s.instance, x}, write: func(w *writer, _ reg, a []reg) {
			w.store(x.kind, operand(w, a[0]), a[1])
		}})
	}
	switch v.Op {
	case ssa.OpGlobalGet:
		get(s.global(uint32(v.AuxInt), v.Type))
	case ssa.OpGlobalSet:
		set(s.global(uint32(v.AuxInt), v.Args[0].Type), s.use(v.Args[0]))
	case ssa.OpExcPending:
		get(s.pending)
	case ssa.OpExcRearm:
		set(s.pending, s.constant(constant{kind: ssa.TypeI32, lo: 1}))
	case ssa.OpExcClear:
		set(s.pending, s.constant(constant{kind: ssa.TypeI32}))
	case ssa.OpCallDirect:
		index := uint32(v.AuxInt)
		name, sig := s.env.Func(index)
		s.call(Callee{Name: name, Index: index}, sig, v)
	case ssa.OpMemoryCopy, ssa.OpMemoryFill:
		name, sig := map[ssa.Op]string{ssa.OpMemoryCopy: "memoryCopy", ssa.OpMemoryFill: "memoryFill"}[v.Op], ssa.FuncSig{}
		for _, x := range v.Args {
			sig.Params = append(sig.Params, x.Type)
		}
		if sig.Params[0] == ssa.TypeI64 {
			name += "64"
		}
		s.call(s.helper(name), sig, v)
	case ssa.OpSelect: // comes with the call
	case ssa.OpInMemory:
		args, jump := s.branch(v.Args[0])
		trap := s.helper("wasm_trap_memory_oob")
		s.add(&inst{args: args, write: func(w *writer, _ reg, a []reg) { jump(w, a, true, w.trap(trap)) }})
	default:
		s.compute(v)
	}
}

// callGo selects the call of the Go function that does v, for which there are no
// instructions here.
func (s *selector) callGo(v *ssa.Value) {
	name, sig := s.env.Operation(v)
	s.call(Callee{Name: name, Helper: true}, sig, v)
}

// call selects the call v of a function that gets the instance, too. See Text for
// where the arguments and results of one of the module are.
func (s *selector) call(c Callee, sig ssa.FuncSig, v *ssa.Value) {
	if !fits(sig) {
		s.fail("a call with references or too many arguments")
		return
	}
	at := frameOf(sig)
	s.out.outArgs = max(s.out.outArgs, (at.size+7)&^7)
	load := func(w *writer, d reg, i int64) {
		w.load(sig.Results[i], d, w.reach(sig.Results[i], w.outArg(at.results[i])))
	}
	in := &inst{call: true}
	result := func(v *ssa.Value, i int64) {
		if i == 0 && in.dst == nil {
			in.dst = s.result(v)
			return
		}
		s.add(&inst{dst: s.result(v), write: func(w *writer, d reg, _ []reg) { load(w, d, i) }})
	}
	switch {
	case len(sig.Results) > 1:
		for _, r := range v.Block.Values {
			if r.Op == ssa.OpSelect && r.Args[0] == v && s.needed[r.ID] != 0 {
				result(r, r.AuxInt)
			}
		}
	case s.needed[v.ID] != 0:
		result(v, 0)
	}
	in.write = func(w *writer, d reg, _ []reg) {
		if registers := w.call(c); !registers && in.dst != nil {
			load(w, d, 0)
		}
	}
	s.add(in)
	if !c.Helper {
		s.out.calls = append(s.out.calls, call{c, in})
		if in.dst != nil {
			in.dstIn = 1 << s.arch.registers(sig.Results)[0]
		}
	}
	// give gives x, of type t, to the callee, in r, too, unless that is noReg.
	give := func(x *value, t ssa.Type, r reg, offset int) {
		if r != noReg {
			in.args, in.argIn = append(in.args, x), append(in.argIn, 1<<r)
		}
		s.add(&inst{args: []*value{x}, write: func(w *writer, _ reg, a []reg) { w.store(t, w.reach(t, w.outArg(offset)), a[0]) }})
	}
	instance, registers := noReg, slices.Repeat([]reg{noReg}, len(sig.Params))
	if !c.Helper {
		instance, registers = s.arch.instance, s.arch.registers(sig.Params)
	}
	for i, t := range sig.Params {
		give(s.use(v.Args[i]), t, registers[i], at.params[i])
	}
	give(s.instance, ssa.TypeI64, instance, 0)
}

// frame is where the arguments of a function and its results are, from the first
// argument on, which is the instance.
type frame struct {
	params, results []int
	size            int // of all
}

func frameOf(sig ssa.FuncSig) (f frame) {
	f.size = 8
	place := func(t ssa.Type) int {
		n := 8
		switch kindOf(t) {
		case ssa.TypeI32, ssa.TypeF32:
			n = 4
		}
		at := (f.size + n - 1) &^ (n - 1)
		if f.size = at + n; t == ssa.TypeV128 {
			f.size += n
		}
		return at
	}
	for _, t := range sig.Params {
		f.params = append(f.params, place(t))
	}
	f.size = (f.size + 7) &^ 7
	for _, t := range sig.Results {
		f.results = append(f.results, place(t))
	}
	return f
}

// MaxArgs is a size of arguments and results with which assembly can call a
// function that has its Go body. The compiler's wrapper for such a call has them
// in its frame and does not test the stack, and the linker allows 792 bytes to all
// functions that do not and call each other.
const MaxArgs = 700

// ArgBytes returns the size of the arguments and results of a function.
func ArgBytes(sig ssa.FuncSig) int { return frameOf(sig).size }

// fits reports whether this can be the signature of a function with assembly of
// its own, or of one that it calls: with no references, for which the collector
// would have to know where they are, and not too many parameters.
func fits(sig ssa.FuncSig) bool {
	return !slices.Contains(slices.Concat(sig.Params, sig.Results), ssa.TypeRef) && ArgBytes(sig) <= MaxArgs
}

// selectFunc selects the instructions of f.
func selectFunc(f *ssa.Func, env *Env, arch *architecture) (*function, error) {
	if !fits(f.Sig) {
		return nil, Unsupported("references or too many parameters")
	}
	at := frameOf(f.Sig)
	s := &selector{
		arch: arch, env: env, out: &function{args: at.size}, consts: map[constant]*value{}, results: f.Sig.Results, frame: at,
		values: make([]*value, len(f.Values)), uses: make([]int, len(f.Values)), needed: make([]int, len(f.Values)),
		places: map[uint64]*value{}, products: map[*ssa.Value]*products{}, summed: map[*ssa.Value]bool{},
	}
	s.lowering = arch.lowering(s)
	s.instance = s.out.newValue(ssa.TypeI64)
	s.instance.remake = func(w *writer, d, _ reg) { w.load(ssa.TypeI64, d, "m+0(FP)") }
	s.memory = s.out.newValue(ssa.TypeI64)
	s.memory.origin = s.instance
	s.memory.remake = func(w *writer, d, from reg) {
		if from == noReg {
			s.instance.remake(w, d, noReg)
			from = d
		}
		w.load(ssa.TypeI64, d, w.field(env.Name("M"), from))
	}
	s.out.entry = []place{{arch.instance, s.instance}}
	registers := arch.registers(f.Sig.Params)
	for i, t := range f.Sig.Params {
		v := s.out.newValue(t)
		v.remake = func(w *writer, d, _ reg) { w.load(t, d, w.reach(t, fmt.Sprintf("l%d+%d(FP)", i, at.params[i]))) }
		s.params = append(s.params, v)
		if registers[i] != noReg {
			s.out.entry = append(s.out.entry, place{registers[i], v})
		}
	}
	heads := s.layout(f)
	if s.count(f); s.err != nil {
		return nil, s.err
	}
	s.graph(f, heads)
	for _, b := range heads {
		if s.selectBlock(b); s.err != nil {
			return nil, s.err
		}
	}
	return s.out, nil
}

// layout finds the blocks that only follow each other, and returns the first ones
// of these.
func (s *selector) layout(f *ssa.Func) (heads []*ssa.Block) {
	s.blocks, s.after = map[*ssa.Block]*block{}, map[*ssa.Block]*ssa.Block{}
	inner := map[*ssa.Block]bool{} // those that are no head
	for _, b := range f.Blocks {
		if post := afterSelect(b); post != nil {
			s.after[b] = post
			for _, e := range b.Succs {
				inner[e.Block] = true
			}
			inner[post] = true
		} else if b.Kind == ssa.BlockPlain && len(b.Succs[0].Block.Preds) == 1 {
			s.after[b] = b.Succs[0].Block
			inner[s.after[b]] = true
		}
	}
	for _, b := range f.Blocks {
		if inner[b] {
			continue
		}
		heads = append(heads, b)
		for out := new(block); b != nil; b = s.after[b] {
			s.blocks[b] = out
		}
	}
	return heads
}

// afterSelect returns the block after the select at the end of b. It returns nil
// if b does not end in one, or in one of vectors, which no instruction chooses by
// a condition.
func afterSelect(b *ssa.Block) *ssa.Block {
	if b.Kind != ssa.BlockIf || !b.Select {
		return nil
	}
	post := b.Succs[0].Block.Succs[0].Block
	if slices.ContainsFunc(post.Values, func(v *ssa.Value) bool { return v.Op == ssa.OpPhi && v.Type == ssa.TypeV128 }) {
		return nil
	}
	return post
}

// count counts the uses of each value, and finds those that another block needs
// than the one that makes them.
func (s *selector) count(f *ssa.Func) {
	use := func(v *ssa.Value, b *ssa.Block) {
		v = resolve(v)
		s.uses[v.ID]++
		if b == nil || s.blocks[v.Block] != s.blocks[b] {
			s.needed[v.ID] = whole
		}
	}
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if v.Type == ssa.TypeRef {
				s.fail("%v", v.Type)
			}
			if v != resolve(v) {
				continue // whatever uses it uses what it stands for
			}
			for _, x := range v.Args {
				if v.Op == ssa.OpPhi {
					use(x, nil)
				} else {
					use(x, b)
				}
			}
		}
		if b.Control != nil {
			use(b.Control, b)
		}
		for _, v := range s.returned(b) {
			use(v, b)
		}
	}
	// A load can trap, and may be what tests the address of another access. So it
	// takes place even if no instruction reads what it loads.
	for _, v := range f.Values {
		if v != nil && loads[v.Op].size != 0 {
			s.needed[v.ID] = whole
		}
	}
}

// returned returns the results of the function that b returns, if it does.
func (s *selector) returned(b *ssa.Block) []*ssa.Value {
	if b.Kind != ssa.BlockRet {
		return nil
	}
	return b.Values[len(b.Values)-len(s.results):]
}

// graph makes the phis of the blocks that begin with heads and the edges between
// them, with a block on each edge from one of several successors to one of several
// predecessors.
func (s *selector) graph(f *ssa.Func, heads []*ssa.Block) {
	for _, b := range heads {
		s.blocks[b].preds = make([]*block, len(b.Preds))
		s.out.blocks = append(s.out.blocks, s.blocks[b])
		for _, v := range b.Values {
			if v.Op != ssa.OpPhi || v != resolve(v) || s.uses[v.ID] == 0 {
				continue
			}
			p := &phi{dst: s.result(v)}
			p.dst.phi = p
			for _, x := range v.Args {
				p.args = append(p.args, s.use(x))
			}
			s.blocks[b].phis = append(s.blocks[b].phis, p)
		}
	}
	// The first block is the entry. The allocation puts the others in order.
	i := slices.Index(heads, f.Entry)
	s.out.blocks[0], s.out.blocks[i] = s.out.blocks[i], s.out.blocks[0]
	for _, b := range heads {
		from := s.blocks[b]
		for s.after[b] != nil {
			b = s.after[b]
		}
		for _, e := range b.Succs {
			to, before := s.blocks[e.Block], from
			if len(b.Succs) > 1 && len(to.preds) > 1 {
				before = &block{preds: []*block{from}, succs: []*block{to}}
				s.out.blocks = append(s.out.blocks, before)
				from.succs = append(from.succs, before)
			} else {
				from.succs = append(from.succs, to)
			}
			to.preds[e.Index] = before
		}
	}
}

// selectBlock selects the instructions of b and of those that only follow it.
func (s *selector) selectBlock(b *ssa.Block) {
	out := s.blocks[b]
	s.block, s.insts, s.shared, s.made = out, nil, map[part]*shared{}, nil
	all := []*ssa.Block{b}
	for s.after[b] != nil {
		b = s.after[b]
		all = append(all, b)
	}
	s.leave(b, out)
	for _, b := range slices.Backward(all) {
		if post := s.after[b]; post != nil && b.Kind == ssa.BlockIf {
			then, els := b.Succs[0].Block.Succs[0].Index, b.Succs[1].Block.Succs[0].Index
			for _, v := range post.Values {
				if v.Op == ssa.OpPhi && s.needed[v.ID] != 0 {
					s.choose(v, b.Control, v.Args[then], v.Args[els])
				}
			}
		}
		for _, v := range slices.Backward(b.Values) {
			if _, ok := constantOf(v); ok || v.Op == ssa.OpPhi || v.Op == ssa.OpParam || v != resolve(v) ||
				s.needed[v.ID] == 0 && !v.HasSideEffect() {
				continue
			}
			s.operation(v)
		}
	}
	out.insts = s.ordered()
}

// leave selects the instructions that end b.
func (s *selector) leave(b *ssa.Block, out *block) {
	switch b.Kind {
	case ssa.BlockPlain:
	case ssa.BlockRet:
		out.term = &inst{write: func(w *writer, _ reg, _ []reg) { w.op("RET") }}
		for i, v := range s.returned(b) {
			t := s.results[i]
			if i == 0 {
				out.term.args, out.term.argIn = []*value{s.use(v)}, []regSet{1 << s.arch.registers(s.results)[0]}
			}
			s.add(&inst{args: []*value{s.use(v)}, write: func(w *writer, _ reg, a []reg) {
				w.store(t, w.reach(t, fmt.Sprintf("r%d+%d(FP)", i, s.frame.results[i])), a[0])
			}})
		}
	case ssa.BlockUnreachable:
		trap := s.helper("wasm_trap_unreachable")
		out.term = &inst{write: func(w *writer, _ reg, _ []reg) { w.callTrap(trap) }}
	case ssa.BlockIf:
		args, jump := s.branch(b.Control)
		out.term = &inst{args: args, write: func(w *writer, _ reg, a []reg) {
			then, els := w.goal(out.succs[0]), w.goal(out.succs[1])
			if then == w.next {
				jump(w, a, true, w.label(els))
				return
			}
			jump(w, a, false, w.label(then))
			w.jump(els)
		}}
	case ssa.BlockBrTable:
		if len(out.succs) == 1 {
			break // every case leads to the same block
		}
		def := out.succs[b.TableDefault]
		var to []*block
		for i, cases := range b.TableCases {
			for _, c := range cases {
				for int(c) >= len(to) {
					to = append(to, def)
				}
				to[c] = out.succs[i]
			}
		}
		out.term = &inst{args: []*value{s.use(b.Control)}, temps: []regSet{intRegs}, write: func(w *writer, _ reg, a []reg) { w.table(a[0], a[1], to, def) }}
	default:
		s.fail("the block kind %v", b.Kind)
	}
}
