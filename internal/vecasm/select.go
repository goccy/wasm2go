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
}

// Callee is what an assembly body calls, by its name in the output: a helper, or
// a function of the module.
type Callee struct {
	Name   string
	Helper bool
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

// selector turns the SSA form of a function into instructions. It goes through a
// block from its end to its start: when it comes to an operation, it knows
// whether anything needs its value, as an instruction may do the work of the
// operations that its arguments come from, too.
type selector struct {
	env *Env
	out *function
	err error

	values []*value // by ValueID
	uses   []int    // by ValueID
	needed []bool   // by ValueID: whether an instruction has the value as an argument
	consts map[constant]*value

	params  []*value
	results []ssa.Type
	// The instance, and the start of its linear memory. A call may move the
	// memory. As it clobbers every register, too, the start is read again after
	// each.
	instance, memory *value

	block *ssa.Block
	insts []*inst // of the block, last first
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

// use returns the value for v, which an instruction gets as an argument.
func (s *selector) use(v *ssa.Value) *value {
	v = resolve(v)
	if c, ok := constantOf(v); ok {
		return s.constant(c)
	}
	if v.Op == ssa.OpParam {
		return s.params[v.AuxInt]
	}
	s.needed[v.ID] = true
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
		v.remake = func(w *writer, d reg) { w.constant(c, d) }
		s.consts[c] = v
	}
	return v
}

// only reports whether v is made in the block at hand and used nowhere but by
// the operation at hand, whose instruction can then do the work of v, too.
func (s *selector) only(v *ssa.Value) bool { return s.uses[v.ID] == 1 && v.Block == s.block }

// add puts an instruction before those that are there.
func (s *selector) add(in *inst) {
	if in.dst != nil {
		in.dst.def = in
	}
	s.insts = append(s.insts, in)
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
		w.load(ssa.TypeI64, scratch, field)
		return fmt.Sprintf("(%s)", scratch)
	}
}

// operation selects the instructions of v, whose value something needs, or which
// does something else, too.
func (s *selector) operation(v *ssa.Value) {
	switch v.Op {
	case ssa.OpGlobalGet:
		operand := s.global(uint32(v.AuxInt), v.Type)
		s.add(&inst{dst: s.result(v), args: []*value{s.instance}, write: func(w *writer, d reg, a []reg) {
			w.load(kindOf(v.Type), d, operand(w, a[0]))
		}})
	case ssa.OpGlobalSet:
		operand := s.global(uint32(v.AuxInt), v.Args[0].Type)
		s.add(&inst{args: []*value{s.instance, s.use(v.Args[0])}, write: func(w *writer, _ reg, a []reg) {
			w.store(kindOf(v.Args[0].Type), operand(w, a[0]), a[1])
		}})
	case ssa.OpCallDirect:
		if v.Aux != nil {
			s.fail("a call of an outlined function")
			return
		}
		name, sig := s.env.Func(uint32(v.AuxInt))
		s.call(Callee{Name: name}, sig, v)
	case ssa.OpMemoryCopy:
		s.call(s.helper("memoryCopy"), threeInts, v)
	case ssa.OpMemoryFill:
		s.call(s.helper("memoryFill"), threeInts, v)
	default:
		s.compute(v)
	}
}

var threeInts = ssa.FuncSig{Params: []ssa.Type{ssa.TypeI32, ssa.TypeI32, ssa.TypeI32}}

// call selects the call v of a function that gets the instance, too.
func (s *selector) call(c Callee, sig ssa.FuncSig, v *ssa.Value) {
	if len(sig.Results) > 1 || !fits(sig.Params) || !fits(sig.Results) {
		s.fail("a call with several results or references")
		return
	}
	at := frameOf(sig)
	s.out.outArgs = max(s.out.outArgs, (at.size+7)&^7)
	if s.needed[v.ID] {
		s.add(&inst{dst: s.result(v), write: func(w *writer, d reg, _ []reg) {
			w.load(sig.Results[0], d, w.reach(sig.Results[0], outArg(at.result)))
		}})
	}
	s.add(&inst{call: true, write: func(w *writer, _ reg, _ []reg) { w.call(c) }})
	for i, t := range sig.Params {
		s.add(&inst{args: []*value{s.use(v.Args[i])}, write: func(w *writer, _ reg, a []reg) {
			w.store(t, w.reach(t, outArg(at.params[i])), a[0])
		}})
	}
	s.add(&inst{args: []*value{s.instance}, write: func(w *writer, _ reg, a []reg) { w.store(ssa.TypeI64, outArg(0), a[0]) }})
}

// outArg is the operand for what is at off in the arguments of a call.
func outArg(off int) string { return fmt.Sprintf("%d(%s)", outArgs+off, stackPointer) }

// frame is where the arguments of a function and its result are, from the first
// argument on, which is the instance.
type frame struct {
	params []int
	result int
	size   int // of all
}

func frameOf(sig ssa.FuncSig) (f frame) {
	f.size = 8
	place := func(t ssa.Type) int {
		n := 8
		switch t {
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
	f.result = f.size
	for _, t := range sig.Results {
		place(t)
	}
	return f
}

// fits reports whether every type is one that a register can hold.
func fits(types []ssa.Type) bool {
	return !slices.ContainsFunc(types, func(t ssa.Type) bool { return t == ssa.TypeRef || t == ssa.TypeTuple })
}

// selectFunc selects the instructions of f.
func selectFunc(f *ssa.Func, env *Env) (*function, error) {
	if len(f.Sig.Results) > 1 || !fits(f.Sig.Params) || !fits(f.Sig.Results) || f.MutableLocals || len(f.TryRegions) > 0 {
		return nil, Unsupported("several results, references or exceptions")
	}
	at := frameOf(f.Sig)
	s := &selector{
		env: env, out: &function{args: at.size}, consts: map[constant]*value{}, results: f.Sig.Results,
		values: make([]*value, len(f.Values)), uses: make([]int, len(f.Values)), needed: make([]bool, len(f.Values)),
	}
	s.instance = s.out.newValue(ssa.TypeI64)
	s.instance.remake = func(w *writer, d reg) { w.load(ssa.TypeI64, d, "m+0(FP)") }
	s.memory = s.out.newValue(ssa.TypeI64)
	s.memory.remake = func(w *writer, d reg) {
		s.instance.remake(w, d)
		w.load(ssa.TypeI64, d, w.field(env.Name("M"), d))
	}
	for i, t := range f.Sig.Params {
		v := s.out.newValue(t)
		v.remake = func(w *writer, d reg) { w.load(t, d, w.reach(t, fmt.Sprintf("l%d+%d(FP)", i, at.params[i]))) }
		s.params = append(s.params, v)
	}
	s.count(f)
	blocks := s.graph(f)
	for _, b := range f.Blocks {
		if s.selectBlock(b, blocks[b], at.result); s.err != nil {
			return nil, s.err
		}
	}
	return s.out, nil
}

// count counts the uses of each value, and finds those that another block needs
// than the one that makes them.
func (s *selector) count(f *ssa.Func) {
	use := func(v *ssa.Value, b *ssa.Block) {
		v = resolve(v)
		s.uses[v.ID]++
		if v.Block != b {
			s.needed[v.ID] = true
		}
	}
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if !fits([]ssa.Type{v.Type}) {
				s.fail("%v", v.Type)
			}
			if v != resolve(v) && b.Kind != ssa.BlockRet {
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
	}
}

// graph makes the blocks, their phis and the edges between them, with a block on
// each edge from one of several successors to one of several predecessors.
func (s *selector) graph(f *ssa.Func) map[*ssa.Block]*block {
	blocks := make(map[*ssa.Block]*block, len(f.Blocks))
	for _, b := range f.Blocks {
		blocks[b] = &block{preds: make([]*block, len(b.Preds))}
		s.out.blocks = append(s.out.blocks, blocks[b])
	}
	// The first block is the entry. The allocation puts the others in order.
	i := slices.Index(f.Blocks, f.Entry)
	s.out.blocks[0], s.out.blocks[i] = s.out.blocks[i], s.out.blocks[0]
	for _, b := range f.Blocks {
		from := blocks[b]
		for _, e := range b.Succs {
			to, before := blocks[e.Block], from
			if len(b.Succs) > 1 && len(to.preds) > 1 {
				before = &block{preds: []*block{from}, succs: []*block{to}}
				s.out.blocks = append(s.out.blocks, before)
				from.succs = append(from.succs, before)
			} else {
				from.succs = append(from.succs, to)
			}
			to.preds[e.Index] = before
		}
		for _, v := range b.Values {
			if v.Op != ssa.OpPhi || v != resolve(v) || s.uses[v.ID] == 0 {
				continue
			}
			p := &phi{dst: s.result(v)}
			p.dst.phi = p
			for _, x := range v.Args {
				p.args = append(p.args, s.use(x))
			}
			from.phis = append(from.phis, p)
		}
	}
	return blocks
}

// selectBlock selects the instructions of b for out. result is where the result
// of the function goes.
func (s *selector) selectBlock(b *ssa.Block, out *block, result int) {
	s.block, s.insts = b, nil
	switch b.Kind {
	case ssa.BlockPlain:
	case ssa.BlockRet:
		out.term = &inst{write: func(w *writer, _ reg, _ []reg) { w.op("RET") }}
		if len(s.results) == 0 {
			break
		}
		if len(b.Values) == 0 {
			s.fail("a return without its result")
			break
		}
		s.add(&inst{args: []*value{s.use(b.Values[len(b.Values)-1])}, write: func(w *writer, _ reg, a []reg) {
			w.store(s.results[0], w.reach(s.results[0], fmt.Sprintf("r0+%d(FP)", result)), a[0])
		}})
	case ssa.BlockUnreachable:
		trap := s.helper("wasm_trap_unreachable")
		out.term = &inst{write: func(w *writer, _ reg, _ []reg) { w.callTrap(trap) }}
	case ssa.BlockIf:
		t := s.test(b.Control)
		out.term = &inst{args: t.args, write: func(w *writer, _ reg, a []reg) {
			then, els := w.goal(out.succs[0]), w.goal(out.succs[1])
			if then == w.next {
				t.jump(w, a, w.label(els), true)
				return
			}
			t.jump(w, a, w.label(then), false)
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
		out.term = &inst{args: []*value{s.use(b.Control)}, write: func(w *writer, _ reg, a []reg) { w.table(a[0], to, def) }}
	default:
		s.fail("the block kind %v", b.Kind)
	}
	for _, v := range slices.Backward(b.Values) {
		if _, ok := constantOf(v); ok || v.Op == ssa.OpPhi || v.Op == ssa.OpParam || v != resolve(v) ||
			!s.needed[v.ID] && !v.HasSideEffect() {
			continue
		}
		s.operation(v)
	}
	slices.Reverse(s.insts)
	out.insts = s.insts
}
