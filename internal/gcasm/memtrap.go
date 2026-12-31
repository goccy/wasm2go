package gcasm

import (
	"fmt"
	"regexp"
	"strings"
)

// The memory traps of a captured body
//
// The generated code ends each failing memory64 bounds check, and each
// failing alignment test of an atomic access, where it fails, with a panic
// of the trap's value, a memoryOutOfBounds or an unalignedAtomic (see
// trapStmt in internal/codegen), and gc compiles each into a block of its
// own that loads the arguments of runtime.gopanic, the interface's type
// and data words, and calls it:
//
//	<padding (NOP), where gc aligns the call, around the loads>
//	LEAQ type:<pkg>.memoryOutOfBounds(SB), AX   (arm64: MOVD $type:..., R0)
//	LEAQ runtime.zerobase(SB), BX               (arm64: MOVD $runtime.zerobase(SB), R1)
//	CALL runtime.gopanic(SB)
//	<a no-op, where something follows the call>
//
// The panic takes no value of the function and never returns, so every
// such block of a function with one type is the same code, and what follows
// the call runs only if a branch from elsewhere lands on it. The transforms
// replace the blocks by one stub for each type at the function's end, which
// calls a function of the package (it panics with the same value, through
// the helper of the trap): a branch to such a block goes to the stub
// instead, and the block itself is left out, or is a jump to the stub
// where the instruction before it can fall into it. The no-op after a call
// goes with it unless a branch names it.
//
// The stubs are the last code of the function. A conditional branch reaches
// 1 MiB on arm64: in a function longer than that the assembler turns a
// branch to a stub into a short branch around a jump.

// memTrapStubs are the stubs: the type of the value, the stub's label and
// the function it calls. A label is scoped to its function, and the other
// labels of a transformed function are all longer than one letter: the
// names of the targets of the listing's branches, lower case
// (branchLabelName; the listing's own labels do not survive), and the
// labels of the splices' code (jtN_M, gcasmfx..., gcasmdiv...,
// gcasmsimdoob). These name no register on amd64 or arm64, and a label is
// no symbol, so no symbol clashes with them either.
var memTrapStubs = []struct {
	typ, label string
	trap       gcasmTrap
}{
	{"memoryOutOfBounds", "T", trapMemoryOOB},
	{"unalignedAtomic", "U", trapUnaligned},
}

// writeMemTrapStubs writes the stubs whose labels are used. The functions they
// call panic, so control never returns; the RET only satisfies the assembler.
func writeMemTrapStubs(b *strings.Builder, used map[string]bool, macros asmMacros) {
	for _, s := range memTrapStubs {
		if used[s.label] {
			fmt.Fprintf(b, "%s:\n\tCALL %s(SB)\n\tRET\n", s.label, s.trap.callName(macros))
		}
	}
}

// memTrapArch is how one architecture's listing spells the blocks: the
// no-op gc puts after a call that ends a block, and where an inlined call
// starts; the load of a type descriptor into the register of gopanic's
// first argument word, with the name of the type (of a named type itself:
// the descriptor of a pointer to one or of an array of one is spelled with
// a '*' or brackets before the package path, which holds none); and the
// load of runtime.zerobase, the address gc gives every value of no size,
// into the register of its second.
type memTrapArch struct {
	nop      string
	typeLoad *regexp.Regexp
	zeroLoad string
}

// The no-op of each architecture's listing.
const (
	nopAMD64 = "XCHGL\tAX, AX"
	nopARM64 = "HINT\t$0"
)

var (
	memTrapAMD64 = memTrapArch{
		nop:      nopAMD64,
		typeLoad: regexp.MustCompile(`^LEAQ\ttype:[^\s(*[\]]*\.(\w+)\(SB\), AX$`),
		zeroLoad: "LEAQ\truntime.zerobase(SB), BX",
	}
	memTrapARM64 = memTrapArch{
		nop:      nopARM64,
		typeLoad: regexp.MustCompile(`^MOVD\t\$type:[^\s(*[\]]*\.(\w+)\(SB\), R0$`),
		zeroLoad: "MOVD\t$runtime.zerobase(SB), R1",
	}
)

// stubLabel returns the label of the stub for the type whose descriptor txt
// loads, or "" where txt is something else.
func (arch memTrapArch) stubLabel(txt string) string {
	if m := arch.typeLoad.FindStringSubmatch(txt); m != nil {
		for _, s := range memTrapStubs {
			if s.typ == m[1] {
				return s.label
			}
		}
	}
	return ""
}

// memTrapCall is the call that ends a trap block.
const memTrapCall = "CALL\truntime.gopanic(SB)"

// memTraps are the trap blocks of a body.
type memTraps struct {
	// last maps the index of a block's first instruction to the index of
	// its last.
	last map[int]int
	// labels maps the offsets of a block's instructions up to its call,
	// the offsets a branch to the block names, to the label of its stub.
	labels map[int]string
}

// isInlineMark reports whether insns[idx] is the no-op, nop, that gc
// puts where an inlined call starts, so that a traceback can tell the
// inlined frame. Assembly carries no inlining tree, so there it only
// costs an instruction on the path, and the transforms leave it out. The
// same no-op right after a CALL is another thing, the instruction a
// return address needs to lie inside its function, and stays.
func isInlineMark(insns []Insn, idx int, nop string) bool {
	if insns[idx].Text != nop {
		return false
	}
	for j := idx - 1; j >= 0; j-- {
		if isListingData(insns[j].Text) || insns[j].Text == "NOP" {
			continue
		}
		return !strings.HasPrefix(insns[j].Text, "CALL")
	}
	return true
}

// isListingData reports whether txt is a PCDATA or FUNCDATA line, which
// carries no instruction.
func isListingData(txt string) bool {
	return strings.HasPrefix(txt, "PCDATA") || strings.HasPrefix(txt, "FUNCDATA")
}

// findMemTraps finds the trap blocks of insns, a listing of arch. target
// returns the offset a branch instruction names, and tables holds the
// offsets the function's jump tables name.
func findMemTraps(insns []Insn, arch memTrapArch, target func(txt string) (int, bool), tables map[int]bool) *memTraps {
	out := &memTraps{last: map[int]int{}, labels: map[int]string{}}
	refs := map[int]int{}
	for off := range tables {
		refs[off]++
	}
	for _, in := range insns {
		if t, ok := target(in.Text); ok {
			refs[t]++
		}
	}
	for i, in := range insns {
		if in.Text != memTrapCall {
			continue
		}
		// The block starts at the loads of the call's arguments, with the
		// padding before and between them. A call of gopanic without both
		// is some other panic, which the transform does not take; so is
		// one that a branch reaches past its first load, where the
		// argument may come from elsewhere.
		first, load := i, -1
		label, zero := "", false
	scan:
		for j := i - 1; j >= 0; j-- {
			txt := insns[j].Text
			switch {
			case isListingData(txt):
				continue
			case txt == "NOP":
			case label == "" && arch.stubLabel(txt) != "":
				label, load = arch.stubLabel(txt), j
			case !zero && txt == arch.zeroLoad:
				zero, load = true, j
			default:
				break scan
			}
			first = j
		}
		if label == "" || !zero {
			continue
		}
		entered := false
		for j := load + 1; j <= i; j++ {
			if insns[j].Off != insns[load].Off && refs[insns[j].Off] > 0 {
				entered = true
			}
		}
		if entered {
			continue
		}
		// The no-op after the call goes with it, unless a branch names
		// it. Padding that a branch names (it has an offset of its own
		// then, before the instruction after it) ends the block.
		last := i
		for k := i + 1; k < len(insns); k++ {
			txt := insns[k].Text
			if isListingData(txt) {
				continue
			}
			if txt == arch.nop && refs[insns[k].Off] == 0 {
				last = k
			}
			if txt != "NOP" || refs[insns[k].Off] > 0 {
				break
			}
		}
		for j := first; j <= i; j++ {
			out.labels[insns[j].Off] = label
		}
		out.last[first] = last
	}
	return out
}
