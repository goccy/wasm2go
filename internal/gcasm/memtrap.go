package gcasm

import (
	"regexp"
	"strings"
)

// The out-of-bounds traps of a captured body
//
// The generated code ends each failing memory64 bounds check where it
// fails, with a call of the trap helper and an empty loop (see trapStmt in
// internal/codegen), and gc compiles each into a block of its own:
//
//	<padding (NOP), where gc aligns the call>
//	CALL <pkg>.wasm_trap_memory_oob(SB)
//	<a no-op>
//	JMP <the empty loop: that no-op, or the loop of another such block>
//
// The trap takes no value of the function and never returns, so every such
// block of a function is the same code, and what follows the call runs
// only if a branch from elsewhere lands on it. The transforms replace the
// blocks by one stub at the function's end, which calls the package's
// gcasmTrapMemoryOOB (it calls the same helper): a branch to such a block
// goes to the stub instead, and the block itself is left out, or is a jump
// to the stub where the instruction before it can fall into it. The no-op
// and the jump after a call go with it unless a branch from outside the
// block names them.
//
// The stub is the last code of the function. A conditional branch reaches
// 1 MiB on arm64: in a function longer than that the assembler turns a
// branch to the stub into a short branch around a jump.

// memTrapLabel labels the stub.
const memTrapLabel = "gcasmmemoob"

// The no-op gc puts after a call that ends a block, and where an inlined
// call starts, as each architecture's listing spells it.
const (
	nopAMD64 = "XCHGL\tAX, AX"
	nopARM64 = "HINT\t$0"
)

// memTrapCallRe matches the call of the out-of-bounds trap helper, which
// is wasm_trap_memory_oob in a single package and base's
// Wasm_trap_memory_oob in the multi-package layout.
var memTrapCallRe = regexp.MustCompile(`^CALL\t[^\s(]*\.[wW]asm_trap_memory_oob\(SB\)$`)

// memTraps are the out-of-bounds trap blocks of a body.
type memTraps struct {
	// last maps the index of a block's first instruction to the index of
	// its last.
	last map[int]int
	// starts holds the offsets a branch to a block names: those of its
	// padding and of its call.
	starts map[int]bool
	// loops holds the offsets of the no-ops that go with their blocks, which
	// nothing but the blocks' own jumps names: they need no label.
	loops map[int]bool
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

// findMemTraps finds the out-of-bounds trap blocks of insns, whose no-op is
// nop. target returns the offset a branch instruction names, and tables
// holds the offsets the function's jump tables name.
func findMemTraps(insns []Insn, nop string, target func(txt string) (int, bool), tables map[int]bool) *memTraps {
	out := &memTraps{last: map[int]int{}, starts: map[int]bool{}, loops: map[int]bool{}}
	refs := map[int]int{}
	for off := range tables {
		refs[off]++
	}
	for _, in := range insns {
		if t, ok := target(in.Text); ok {
			refs[t]++
		}
	}
	// next is the index of the instruction after i, past listing data and
	// padding, or -1. Padding that a branch names (it has an offset of its
	// own then, before the instruction after it) is an instruction here,
	// which ends the block.
	next := func(i int) int {
		for j := i + 1; j < len(insns); j++ {
			if isListingData(insns[j].Text) {
				continue
			}
			if insns[j].Text != "NOP" {
				return j
			}
			if refs[insns[j].Off] > 0 {
				for k := j + 1; k < len(insns); k++ {
					if isListingData(insns[k].Text) || insns[k].Text == "NOP" {
						continue
					}
					if insns[k].Off != insns[j].Off {
						return j
					}
					break
				}
			}
		}
		return -1
	}
	for i, in := range insns {
		if !memTrapCallRe.MatchString(in.Text) {
			continue
		}
		// What follows the call and dies with it: the no-op and an
		// unconditional jump, each unless a branch other than that jump
		// names it.
		last := i
		loop, jmp := -1, -1
		k := next(i)
		if k >= 0 && insns[k].Text == nop {
			loop, k = k, next(k)
		}
		jmpTarget := -1
		if k >= 0 && strings.HasPrefix(insns[k].Text, "JMP\t") {
			if t, ok := target(insns[k].Text); ok {
				jmp, jmpTarget = k, t
			}
		}
		// named reports whether a branch from outside the block names
		// the instruction at idx.
		named := func(idx int) bool {
			n := refs[insns[idx].Off]
			if jmp >= 0 && jmpTarget == insns[idx].Off {
				n--
			}
			return n > 0
		}
		switch {
		case loop >= 0 && named(loop):
			// The no-op is reached from elsewhere: it and what follows
			// stay.
		case jmp >= 0 && !named(jmp):
			last = jmp
			if loop >= 0 {
				out.loops[insns[loop].Off] = true
			}
		case loop >= 0 && jmp < 0:
			last = loop
		}
		// The block starts at the padding before the call.
		first := i
		for j := i - 1; j >= 0 && (isListingData(insns[j].Text) || insns[j].Text == "NOP"); j-- {
			if insns[j].Text == "NOP" {
				first = j
			}
		}
		for j := first; j <= i; j++ {
			out.starts[insns[j].Off] = true
		}
		out.last[first] = last
	}
	return out
}
