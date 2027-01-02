package gcasm

import (
	"errors"
	"strings"
)

// errUnsupportedDuff signals that a captured body uses the DUFFZERO or
// DUFFCOPY pseudo-op. The gc backend picks these for medium-size stack
// zero/copy by frame size (which functions get one is toolchain- and
// arch-dependent). They cannot be re-emitted in hand-written asm: the
// assembler only populates the runtime.duffzero/duffcopy target symbol
// for compiler-generated progs, so a textual DUFFZERO/DUFFCOPY in a .s
// nil-dereferences cmd/internal/obj/x86 (reproduced on go1.25 and
// go1.26 alike). Build routes such functions to their pure fallback,
// which is transparent to callers — the ABI0 forward / //go:linkname
// used at call sites is identical for transformed and fallback fns.
var errUnsupportedDuff = errors.New("gcasm: DUFFZERO/DUFFCOPY pseudo-op unsupported in hand-written asm")

// errUnsupportedJumpTable signals that a captured body has a jump table that
// the leaf assembly cannot reproduce: its consumed flag state cannot be
// replayed (the flag-setter is a memory compare, or there is no clean
// preceding setter), or the table's address is not loaded right before the
// dispatch. Like the duff case, Build routes such a function to its pure
// fallback (a Go switch handles the jump table fine) rather than aborting the
// whole bundle.
var errUnsupportedJumpTable = errors.New("gcasm: jump table not reproducible in hand-written asm")

// errFusedCapacity signals that a fused region needs more registers than its
// splice has on this architecture. Like the duff case, Build routes the function
// to its pure fallback: the call of the region cannot be kept, as its two-result
// signature has no marshalling.
var errFusedCapacity = errors.New("fused splice capacity")

// hasDuffPseudo reports whether any instruction is a DUFFZERO/DUFFCOPY.
func hasDuffPseudo(insns []Insn) bool {
	for _, in := range insns {
		if strings.HasPrefix(in.Text, "DUFFZERO") || strings.HasPrefix(in.Text, "DUFFCOPY") {
			return true
		}
	}
	return false
}
