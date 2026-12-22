package gcasm

import (
	"regexp"
	"strings"
)

// The out-of-bounds traps of a captured body
//
// The generated code ends each failing memory64 bounds check where it
// fails, with a panic of the trap's value, a memoryOutOfBounds (see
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
// such block of a function is the same code, and what follows the call
// runs only if a branch from elsewhere lands on it. The transforms replace
// the blocks by one stub at the function's end, which calls the package's
// gcasmTrapMemoryOOB (it panics with the same value, through
// wasm_trap_memory_oob): a branch to such a block goes to the stub
// instead, and the block itself is left out, or is a jump to the stub
// where the instruction before it can fall into it. The no-op after a call
// goes with it unless a branch names it.
//
// The stub is the last code of the function. A conditional branch reaches
// 1 MiB on arm64: in a function longer than that the assembler turns a
// branch to the stub into a short branch around a jump.

// memTrapLabel labels the stub. A label is scoped to its function, and the
// other labels of a transformed function are all longer than one letter:
// the names of the targets of the listing's branches, lower case
// (branchLabelName; the listing's own labels do not survive), and the
// labels of the splices' code (jtN_M, gcasmfx..., gcasmdiv...,
// gcasmsimdoob). It names no register on amd64 or arm64, and a label is
// no symbol, so no symbol clashes with it either.
const memTrapLabel = "T"

// memTrapArch is how one architecture's listing spells the blocks of
// panic(memoryOutOfBounds{}): the no-op gc puts after a call that ends a
// block, and where an inlined call starts; the load of the type
// descriptor of memoryOutOfBounds into the register of gopanic's first
// argument word (that type itself: the descriptor of *memoryOutOfBounds or
// of an array of it is spelled with a '*' or brackets before the package
// path, which holds none); and the load of runtime.zerobase, the address gc gives
// every value of no size, into the register of its second.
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
		typeLoad: regexp.MustCompile(`^LEAQ\ttype:[^\s(*[\]]*\.memoryOutOfBounds\(SB\), AX$`),
		zeroLoad: "LEAQ\truntime.zerobase(SB), BX",
	}
	memTrapARM64 = memTrapArch{
		nop:      nopARM64,
		typeLoad: regexp.MustCompile(`^MOVD\t\$type:[^\s(*[\]]*\.memoryOutOfBounds\(SB\), R0$`),
		zeroLoad: "MOVD\t$runtime.zerobase(SB), R1",
	}
)

// memTrapCall is the call that ends a trap block.
const memTrapCall = "CALL\truntime.gopanic(SB)"

// memTraps are the out-of-bounds trap blocks of a body.
type memTraps struct {
	// last maps the index of a block's first instruction to the index of
	// its last.
	last map[int]int
	// starts holds the offsets of a block's instructions up to its call,
	// the offsets a branch to the block names.
	starts map[int]bool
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

// findMemTraps finds the out-of-bounds trap blocks of insns, a listing of
// arch. target returns the offset a branch instruction names, and tables
// holds the offsets the function's jump tables name.
func findMemTraps(insns []Insn, arch memTrapArch, target func(txt string) (int, bool), tables map[int]bool) *memTraps {
	out := &memTraps{last: map[int]int{}, starts: map[int]bool{}}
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
		typed, zero := false, false
	scan:
		for j := i - 1; j >= 0; j-- {
			txt := insns[j].Text
			switch {
			case isListingData(txt):
				continue
			case txt == "NOP":
			case !typed && arch.typeLoad.MatchString(txt):
				typed, load = true, j
			case !zero && txt == arch.zeroLoad:
				zero, load = true, j
			default:
				break scan
			}
			first = j
		}
		if !typed || !zero {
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
			out.starts[insns[j].Off] = true
		}
		out.last[first] = last
	}
	return out
}
