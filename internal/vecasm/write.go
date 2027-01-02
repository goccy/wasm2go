package vecasm

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/goccy/wasm2go/internal/ssa"
)

// architecture is what is different for each processor.
type architecture struct {
	target
	scratch reg // an integer register that is not in regs, for one instruction
	// instance is the register for the first argument of a function, the instance,
	// and arguments has those for the others. The code that Go's assembler puts at the
	// start of a function changes none of them, unless it calls the runtime to get a
	// larger stack (morestack_noctxt): then the one for the instance is 0 afterwards,
	// and the others have anything.
	instance     reg
	arguments    regSet
	stackPointer string // as an operand
	outArgs      int    // where the arguments of a call begin, from the stack pointer
	lowering     func(*selector) lowering
	instructions func(*writer) instructions
}

// architectures has those that there is an assembly for, by their names in Go.
var architectures = map[string]*architecture{"amd64": &amd64, "arm64": &arm64}

// Architectures returns the names of the architectures that Compile knows.
func Architectures() []string { return slices.Sorted(maps.Keys(architectures)) }

// Func is a function with its instructions.
type Func struct {
	arch *architecture
	f    *function
}

// Compile selects the instructions of f for the architecture goarch. An error says
// what there is no assembly for.
func Compile(f *ssa.Func, env *Env, goarch string) (*Func, error) {
	arch := architectures[goarch]
	out, err := selectFunc(f, env, arch)
	if err != nil {
		return nil, err
	}
	return &Func{arch: arch, f: out}, nil
}

// Helpers returns the names of the helpers that f calls.
func (f *Func) Helpers() []string { return f.f.helpers }

// Calls returns the functions of the module that f calls.
func (f *Func) Calls() (callees []Callee) {
	for _, c := range f.f.calls {
		callees = append(callees, c.to)
	}
	return callees
}

// ArgBytes returns the size of the arguments and the result.
func (f *Func) ArgBytes() int { return f.f.args }

// registers returns the register for each of the arguments with these types that
// follow the instance, or for each result. It is noReg if there is none left.
func (arch *architecture) registers(types []ssa.Type) []reg {
	out, free := make([]reg, len(types)), arch.arguments
	for i, t := range types {
		out[i] = noReg
		if fit := free & classOf(t); fit != 0 {
			out[i] = fit.first()
			free &^= 1 << out[i]
		}
	}
	return out
}

// Text allocates the registers of f, and returns it in Go's assembly as the function
// of the given name, and whether it uses fields of the instance. Their offsets come
// from "go_asm.h", in which the compiler defines those of the type Module of the
// package. symbol returns the operand for a callee, and whether it is one written with
// registers, always the same for one, and data returns the operand for bytes that are
// in the memory of the program. Text can be called once.
//
// The arguments and the results are on the stack, where Go's ABI0 has them. With
// registers, as many of the arguments as possible are in registers, too, and so is
// the first result. Go's assembler may call the runtime at the start of a function,
// which loses the registers, and then the function starts again. The register for
// the instance is 0 then, and f takes its arguments from the stack. To call f by
// ABI0, one has to make it 0 (see FromStack). Of the functions that Calls returns
// for one, those of Text have to be written with registers.
//
// An inner function is one that Go has no declaration of, and so no map of its
// arguments for the garbage collector. To the runtime, it has no arguments.
func (f *Func) Text(name string, registers, inner bool, symbol func(Callee) (operand string, registers bool, err error), data func([]byte) string) (text string, fields bool, err error) {
	if !registers {
		f.f.entry = nil
		for _, b := range f.f.blocks {
			if len(b.succs) == 0 {
				b.term.args, b.term.argIn = nil, nil
			}
		}
	}
	for _, c := range f.f.calls {
		_, registers, err := symbol(c.to)
		if err != nil {
			return "", false, err
		}
		if !registers {
			c.in.args, c.in.argIn, c.in.dstIn = nil, nil, 0
		}
	}
	a, err := allocate(f.f, &f.arch.target)
	if err != nil {
		return "", false, err
	}
	w := &writer{arch: f.arch, f: f.f, a: a, symbol: symbol, data: data, goals: make([]*block, len(f.f.blocks)), named: make([]bool, len(f.f.blocks))}
	w.instructions = f.arch.instructions(w)
	size := f.f.outArgs
	if a.size > 0 {
		w.slots = (f.arch.outArgs + size + 15) &^ 15
		size = w.slots - f.arch.outArgs + a.size
	}

	var written []*block
	for _, b := range f.f.blocks {
		if w.goal(b) == b {
			written = append(written, b)
		}
	}
	bodies := make([]string, len(written))
	for i, b := range written {
		w.next = nil
		if i+1 < len(written) {
			w.next = written[i+1]
		}
		for _, s := range a.steps[b.id] {
			w.step(s)
		}
		if b.term == nil {
			w.jump(b.succs[0])
		}
		bodies[i] = w.String()
		w.Reset()
	}
	for _, trap := range w.traps {
		w.text(trap.Name + ":\n")
		w.callTrap(trap)
	}
	if len(a.entry) > 0 {
		w.text("arguments:\n")
		for _, pl := range a.entry {
			pl.v.remake(w, pl.r, noReg)
		}
		w.op("JMP", "start")
	}
	rest := w.String()
	w.Reset()
	if len(a.entry) > 0 {
		w.ifZero(f.arch.instance, "arguments")
		w.text("start:\n")
	}
	if first := w.goal(f.f.blocks[0]); first != written[0] {
		w.op("JMP", w.label(first))
	}
	if w.err != nil {
		return "", false, w.err
	}

	var out strings.Builder
	args := f.f.args
	if inner {
		args = 0
	}
	fmt.Fprintf(&out, "TEXT ·%s(SB), $%d-%d\n", name, size, args)
	if size > 0 {
		out.WriteString("\tNO_LOCAL_POINTERS\n")
	}
	out.WriteString(w.String())
	for i, b := range written {
		if w.named[b.id] {
			out.WriteString(w.label(b) + ":\n")
		}
		out.WriteString(bodies[i])
	}
	out.WriteString(rest)
	return out.String(), w.fields, nil
}

// FromStack returns the instruction after which a jump to f, written with
// registers, makes it take its arguments from the stack alone.
func (f *Func) FromStack() string {
	w := &writer{arch: f.arch}
	w.instructions = f.arch.instructions(w)
	w.constant(constant{kind: ssa.TypeI64}, f.arch.instance)
	return w.String()
}

// instructions writes what each architecture has its own instructions for.
type instructions interface {
	name(r reg) string // as an operand
	// load and store move a value between a register and memory, and move between
	// registers, of which one may be a vector register for an integer.
	load(kind ssa.Type, d reg, from string)
	store(kind ssa.Type, to string, s reg)
	move(kind ssa.Type, d, s reg)
	// reach returns the operand with which load and store get to what is in memory
	// there. It may use the scratch register.
	reach(kind ssa.Type, there string) string
	constant(c constant, d reg)
	// add writes what adds off to n, for an address.
	add(d, n reg, off uint64)
	// from goes to the label if x, an i32 without a sign, is n or more.
	from(n int, x reg, label string)
	// list does what table does, by way of a list with an entry for each of to. It
	// may use temp.
	list(x, temp reg, to []*block, def *block)
	// ifZero goes to the label if r is 0.
	ifZero(r reg, label string)
}

// writer writes the instructions of a function.
type writer struct {
	strings.Builder
	instructions
	arch   *architecture
	f      *function
	a      *allocation
	symbol func(Callee) (string, bool, error)
	data   func([]byte) string
	err    error

	slots  int      // where the slots begin, from the stack pointer
	goals  []*block // by block: what goal returns
	named  []bool   // by block: whether something jumps to it
	locals int      // how many labels local returned
	next   *block   // the one that is written after the block at hand
	traps  []Callee // the helpers to whose calls something jumps
	fields bool     // whether field was called
}

func (w *writer) text(s string) { w.WriteString(s) }

// op writes an instruction with its operands.
func (w *writer) op(name string, operands ...string) {
	w.text("\t" + name)
	for i, o := range operands {
		if i > 0 {
			w.text(",")
		}
		w.text(" " + o)
	}
	w.text("\n")
}

// atStack is the operand for what is off bytes from the stack pointer.
func (w *writer) atStack(off int) string { return fmt.Sprintf("%d(%s)", off, w.arch.stackPointer) }

// outArg is the operand for what is at off in the arguments of a call.
func (w *writer) outArg(off int) string { return w.atStack(w.arch.outArgs + off) }

func (w *writer) step(s step) {
	slot := func() string { return w.atStack(w.slots + w.a.slots[s.v.id]) }
	switch s.op {
	case stepInst:
		s.in.write(w, s.d, s.args)
	case stepMove:
		w.move(s.v.kind, s.d, s.s)
	case stepLoad:
		w.load(s.v.kind, s.d, slot())
	case stepStore, stepCopy:
		w.store(s.v.kind, slot(), s.s)
	case stepRemake:
		s.v.remake(w, s.d, s.s)
	}
}

// goal returns the block where a jump to b ends up: one without instructions
// only leads to the next. Of an endless loop of such blocks one is taken.
func (w *writer) goal(b *block) *block {
	if w.goals[b.id] == nil {
		w.goals[b.id] = b
		if b.term == nil && len(w.a.steps[b.id]) == 0 {
			w.goals[b.id] = w.goal(b.succs[0])
		}
	}
	return w.goals[b.id]
}

// label returns the label of b, to which something jumps.
func (w *writer) label(b *block) string {
	w.named[b.id] = true
	return fmt.Sprintf("L%d", b.id)
}

// local returns a label for a jump within an instruction of the form.
func (w *writer) local() string {
	w.locals++
	return fmt.Sprintf("N%d", w.locals)
}

// jump goes to b at the end of a block.
func (w *writer) jump(b *block) {
	if b = w.goal(b); b != w.next {
		w.op("JMP", w.label(b))
	}
}

// table goes to the block of to that x, an i32, counts, or to def if there is none.
// It may use temp.
func (w *writer) table(x, temp reg, to []*block, def *block) {
	// Each of these is for the numbers from that one on, up to the next one.
	type span struct {
		from int
		to   *block
	}
	var spans []span
	cases := 0
	for i, b := range append(to[:len(to):len(to)], def) {
		if b = w.goal(b); len(spans) == 0 || spans[len(spans)-1].to != b {
			spans = append(spans, span{i, b})
			if b != w.goal(def) {
				cases++
			}
		}
	}
	// The Go compiler, too, makes a list only for so many cases, and not one with
	// more entries than that for each. See tryJumpTable of
	// cmd/compile/internal/walk.
	const minCases, minDensity = 8, 4
	if cases >= minCases && len(to) <= minDensity*cases {
		w.list(x, temp, to, def)
		return
	}
	// find looks for the span of x by halves, and returns the block for the one that
	// is left.
	var find func(spans []span) *block
	find = func(spans []span) *block {
		for len(spans) > 1 {
			half := len(spans) / 2
			if half == len(spans)-1 {
				w.from(spans[half].from, x, w.label(spans[half].to))
				spans = spans[:half]
				continue
			}
			upper := w.local()
			w.from(spans[half].from, x, upper)
			w.op("JMP", w.label(find(spans[:half])))
			w.text(upper + ":\n")
			spans = spans[half:]
		}
		return spans[0].to
	}
	w.jump(find(spans))
}

// trap returns the label of a call of the helper, which does not return.
func (w *writer) trap(helper Callee) string {
	if !slices.Contains(w.traps, helper) {
		w.traps = append(w.traps, helper)
	}
	return helper.Name
}

// callTrap calls a helper that does not return. An instruction has to follow the
// call, as its return address would belong to the next function otherwise.
func (w *writer) callTrap(helper Callee) {
	w.call(helper)
	w.op("UNDEF")
}

// call calls c, and reports whether that leaves its first result in a register.
func (w *writer) call(c Callee) (registers bool) {
	symbol, registers, err := w.symbol(c)
	if err != nil && w.err == nil {
		w.err = err
	}
	w.op("CALL", symbol+"(SB)")
	return registers
}

// field returns the operand for a field of the instance, whose address m has.
func (w *writer) field(name string, m reg) string {
	w.fields = true
	return fmt.Sprintf("Module_%s(%s)", name, w.name(m))
}
