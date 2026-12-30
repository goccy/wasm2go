package gcasm

// Pair-form SIMD splicing, amd64 — the SSE twin of
// simdsplice_pair_a64.go. Same contract: the scalarized emitter's
// simd_p_<op> calls arrive with everything in registers (uint64 halves
// and int scalars in AX, BX, CX, DI, SI, R8...; float scalars in X0),
// results in (AX, BX) or a scalar register, and the tables carry the
// complete inline body. The splice fires before callee resolution,
// which knows no two-result callee; the body for a CPU without AVX keeps
// the calls instead (TransformOptions.SimdCall).

import (
	"fmt"
	"strings"
)

// x64SimdMemTrapLabel is the per-function out-of-bounds stub label.
const x64SimdMemTrapLabel = "gcasmsimdoob"

// x64MemPreamble emits the effective-address computation and bounds
// check, leaving the checked HOST address in R11. m/addr/offset arrive
// in AX/BX/CX (ABIInternal). Clobbers R10–R12 and the flags — all dead
// at a call site — and preserves DI/SI/R8 (value and lane arguments).
// The i32 operands of wasm32 are zero-extended (MOVL), so their sum
// cannot wrap. On memory64 the address may be so close to 2^64 that the
// end of the access wraps to a small number, so a carry traps too; the
// offset is at most mem64HardCap (see lower), so its sum with size does
// not carry.
func x64MemPreamble(b *strings.Builder, size int, offs *ModuleOffsets, addr64 bool) {
	if addr64 {
		fmt.Fprintf(b, "\tLEAQ %d(CX), R12\n", size)
		b.WriteString("\tADDQ BX, R12\n")
		fmt.Fprintf(b, "\tJCS %s\n", x64SimdMemTrapLabel)
	} else {
		b.WriteString("\tMOVL BX, R10\n")
		b.WriteString("\tMOVL CX, R11\n")
		b.WriteString("\tADDQ R11, R10\n")
		fmt.Fprintf(b, "\tLEAQ %d(R10), R12\n", size)
	}
	// if ea+size > m.memSize.Load() → trap. A plain aligned 64-bit
	// load is single-copy atomic on amd64; reading a pre-grow value
	// only fails MORE accesses.
	fmt.Fprintf(b, "\tMOVQ %d(AX), R11\n", offs.MemSize)
	b.WriteString("\tMOVQ (R11), R11\n")
	// amd64 Go asm compares first-minus-second: flags of
	// memSize-(ea+size); carry (unsigned borrow) ⇔ memSize < ea+size
	// ⇔ out of bounds.
	b.WriteString("\tCMPQ R11, R12\n")
	fmt.Fprintf(b, "\tJCS %s\n", x64SimdMemTrapLabel)
	fmt.Fprintf(b, "\tMOVQ %d(AX), R11\n", offs.M)
	if addr64 {
		b.WriteString("\tADDQ BX, R11\n")
		b.WriteString("\tADDQ CX, R11\n")
	} else {
		b.WriteString("\tADDQ R10, R11\n")
	}
}

// x64SplicePair emits the inline amd64 body for a pair-form SIMD call.
// Same contract as the arm64 twin: a table miss is a build error.
func x64SplicePair(b *strings.Builder, op string, addr64 bool, pool *ConstPool, offs *ModuleOffsets) (bool, bool, error) {
	// Bounds-coalescing split forms; see the arm64 twin. On a memory64
	// module the args ride at full width (MOVQ) with a signed 64-bit
	// start; wasm32 uses the zero-extended MOVL forms.
	switch op {
	case "v128_load_rng":
		if offs == nil {
			return false, false, fmt.Errorf("simd pair splice %s: no Module offsets", op)
		}
		// (m, addr, offset, rlo, span) in AX, BX, CX, DI, SI → trap
		// unless [addr+rlo, addr+rlo+span) fits; pair of addr+offset
		// in (AX, BX). rlo is signed; ADDQ's sign flag catches a
		// negative start (a wrapped group member), matching the helper.
		if addr64 {
			b.WriteString("\tMOVQ BX, R10\n")
			b.WriteString("\tMOVQ DI, R11\n")
			b.WriteString("\tADDQ R10, R11\n")
			fmt.Fprintf(b, "\tJS %s\n", x64SimdMemTrapLabel)
			b.WriteString("\tMOVQ SI, R12\n")
			b.WriteString("\tADDQ R11, R12\n")
			fmt.Fprintf(b, "\tMOVQ %d(AX), R11\n", offs.MemSize)
			b.WriteString("\tMOVQ (R11), R11\n")
			b.WriteString("\tCMPQ R11, R12\n")
			fmt.Fprintf(b, "\tJCS %s\n", x64SimdMemTrapLabel)
			b.WriteString("\tADDQ CX, R10\n")
			fmt.Fprintf(b, "\tMOVQ %d(AX), R11\n", offs.M)
			b.WriteString("\tADDQ R10, R11\n")
			b.WriteString("\tMOVQ (R11), AX\n")
			b.WriteString("\tMOVQ 8(R11), BX\n")
			return true, true, nil
		}
		b.WriteString("\tMOVL BX, R10\n")
		b.WriteString("\tMOVLQSX DI, R11\n")
		b.WriteString("\tADDQ R10, R11\n")
		fmt.Fprintf(b, "\tJS %s\n", x64SimdMemTrapLabel)
		b.WriteString("\tMOVL SI, R12\n")
		b.WriteString("\tADDQ R11, R12\n")
		fmt.Fprintf(b, "\tMOVQ %d(AX), R11\n", offs.MemSize)
		b.WriteString("\tMOVQ (R11), R11\n")
		b.WriteString("\tCMPQ R11, R12\n")
		fmt.Fprintf(b, "\tJCS %s\n", x64SimdMemTrapLabel)
		b.WriteString("\tMOVL CX, R11\n")
		b.WriteString("\tADDQ R11, R10\n")
		fmt.Fprintf(b, "\tMOVQ %d(AX), R11\n", offs.M)
		b.WriteString("\tADDQ R10, R11\n")
		b.WriteString("\tMOVQ (R11), AX\n")
		b.WriteString("\tMOVQ 8(R11), BX\n")
		return true, true, nil
	case "v128_load_nc":
		if offs == nil {
			return false, false, fmt.Errorf("simd pair splice %s: no Module offsets", op)
		}
		// (m, addr, offset) in AX, BX, CX → pair in (AX, BX), no check.
		if addr64 {
			b.WriteString("\tMOVQ BX, R10\n")
			b.WriteString("\tADDQ CX, R10\n")
			fmt.Fprintf(b, "\tMOVQ %d(AX), R11\n", offs.M)
			b.WriteString("\tADDQ R10, R11\n")
			b.WriteString("\tMOVQ (R11), AX\n")
			b.WriteString("\tMOVQ 8(R11), BX\n")
			return true, false, nil
		}
		b.WriteString("\tMOVL BX, R10\n")
		b.WriteString("\tMOVL CX, R11\n")
		b.WriteString("\tADDQ R11, R10\n")
		fmt.Fprintf(b, "\tMOVQ %d(AX), R11\n", offs.M)
		b.WriteString("\tADDQ R10, R11\n")
		b.WriteString("\tMOVQ (R11), AX\n")
		b.WriteString("\tMOVQ 8(R11), BX\n")
		return true, false, nil
	}
	if lines, ok := x64SimdPairSpliceTab[op]; ok {
		lines, ok := simdSpliceRewriteConsts(lines, pool)
		if !ok {
			return false, false, fmt.Errorf("simd pair splice %s: unknown const reference", op)
		}
		for _, l := range lines {
			fmt.Fprintf(b, "\t%s\n", l)
		}
		return true, false, nil
	}
	if ent, ok := x64SimdPairMemSpliceTab[op]; ok {
		if offs == nil {
			return false, false, fmt.Errorf("simd pair splice %s: no Module offsets (probe missing from capture)", op)
		}
		for _, l := range ent.Pre {
			fmt.Fprintf(b, "\t%s\n", l)
		}
		x64MemPreamble(b, ent.Size, offs, addr64)
		for _, l := range ent.Lines {
			fmt.Fprintf(b, "\t%s\n", l)
		}
		return true, true, nil
	}
	return false, false, fmt.Errorf("simd pair splice: no amd64 table entry for %q", op)
}
