package vecasm

import (
	"fmt"
	"slices"
	"strings"

	"github.com/goccy/wasm2go/internal/ssa"
)

// Func is a function with its instructions and their registers.
type Func struct {
	f *function
	a *allocation
}

// Compile selects the instructions of f and allocates their registers. An error
// says what there is no assembly for.
func Compile(f *ssa.Func, env *Env) (*Func, error) {
	out, err := selectFunc(f, env)
	if err != nil {
		return nil, err
	}
	a, err := allocate(out, &arm64)
	if err != nil {
		return nil, err
	}
	return &Func{f: out, a: a}, nil
}

// Helpers returns the names of the helpers that f calls.
func (f *Func) Helpers() []string { return f.f.helpers }

// FieldConst is the name of the Go constant for the offset of a field of the
// instance, which the package of an assembly body has to declare.
func FieldConst(field string) string { return "wasm2goAt" + field }

// Text returns f in Go's assembly as the function of the given name, and the
// fields of the instance that it uses. symbol returns the operand for a callee,
// and data the one for bytes that are in the memory of the program.
func (f *Func) Text(name string, symbol func(Callee) (string, error), data func([]byte) string) (text string, fields []string, err error) {
	w := &writer{f: f.f, a: f.a, symbol: symbol, data: data, goals: make([]*block, len(f.f.blocks)), named: make([]bool, len(f.f.blocks))}
	size := f.f.outArgs
	if f.a.size > 0 {
		w.slots = (outArgs + size + 15) &^ 15
		size = w.slots - outArgs + f.a.size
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
		for _, s := range f.a.steps[b.id] {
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
	traps := w.String()
	if w.err != nil {
		return "", nil, w.err
	}

	var out strings.Builder
	fmt.Fprintf(&out, "TEXT ·%s(SB), $%d-%d\n", name, size, f.f.args)
	if size > 0 {
		out.WriteString("\tNO_LOCAL_POINTERS\n")
	}
	if entry := w.goal(f.f.blocks[0]); entry != written[0] {
		out.WriteString("\tJMP " + w.label(entry) + "\n")
	}
	for i, b := range written {
		if w.named[b.id] {
			out.WriteString(w.label(b) + ":\n")
		}
		out.WriteString(bodies[i])
	}
	out.WriteString(traps)
	return out.String(), w.fields, nil
}

// writer writes the instructions of a function.
type writer struct {
	strings.Builder
	f      *function
	a      *allocation
	symbol func(Callee) (string, error)
	data   func([]byte) string
	err    error

	slots  int      // where the slots begin, from the stack pointer
	goals  []*block // by block: what goal returns
	named  []bool   // by block: whether something jumps to it
	next   *block   // the one that is written after the block at hand
	traps  []Callee // the helpers to whose calls something jumps
	fields []string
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

func (w *writer) step(s step) {
	slot := func() string { return fmt.Sprintf("%d(%s)", w.slots+w.a.slots[s.v.id], stackPointer) }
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

// jump goes to b at the end of a block.
func (w *writer) jump(b *block) {
	if b = w.goal(b); b != w.next {
		w.op("JMP", w.label(b))
	}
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

func (w *writer) call(c Callee) {
	symbol, err := w.symbol(c)
	if err != nil && w.err == nil {
		w.err = err
	}
	w.op("CALL", symbol+"(SB)")
}

// field returns the operand for a field of the instance, whose address m has.
func (w *writer) field(name string, m reg) string {
	if !slices.Contains(w.fields, name) {
		w.fields = append(w.fields, name)
	}
	return fmt.Sprintf("const_%s(%s)", FieldConst(name), m)
}
