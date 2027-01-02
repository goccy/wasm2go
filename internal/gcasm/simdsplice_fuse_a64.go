package gcasm

// Fused-region splicing, arm64 (see internal/simdfuse for the
// descriptor and internal/codegen/simd_fuse.go for the producer).
//
// A fused call replaces a whole tree of SIMD ops with one splice whose
// internal edges never leave the vector register file. The synthesis
// reuses the pair tables VERBATIM: every table body reads its v128
// operands from v0..v2, keeps scratch within v0..v3, and leaves its
// result in v0 — so composing bodies only needs the operand-building
// prefix and result-moving suffix replaced by vector copies. Values
// that outlive the immediate chain are parked in v16..v30: the Go ABI
// makes every float/vector register caller-saved, so within the one
// CALL being replaced the whole file is scratch.
//
// GPR budget inside the body: R0 (staging for table cores that read a
// scalar in w0/x0), R22 (constant staging), R23 (the saved m pointer),
// R24–R27 (memory-preamble scratch). Fused-signature arguments occupy
// R0..R6 at entry (see fusedMaxIntRegs) and are never clobbered before
// their last read except R0=m, which is saved to R23 first.

import (
	"fmt"
	"strings"

	"github.com/goccy/wasm2go/internal/simdfuse"
)

// a64FusedArgReg is the ABIInternal integer register holding fused
// argument i (0 = m).
func a64FusedArgReg(i int) string { return fmt.Sprintf("R%d", i) }

// a64VregMovEnc encodes `mov v<dst>.16b, v<src>.16b` (ORR), if both
// registers exist: the register fields are five bits wide.
func a64VregMovEnc(dst, src int) (uint32, bool) {
	if dst < 0 || dst > 31 || src < 0 || src > 31 {
		return 0, false
	}
	return 0x4EA01C00 | uint32(src)<<16 | uint32(src)<<5 | uint32(dst), true
}

// a64VecCopy emits `mov v<dst>.16b, v<src>.16b` (ORR).
func a64VecCopy(b *strings.Builder, dst, src int) error {
	if dst == src {
		return nil
	}
	enc, ok := a64VregMovEnc(dst, src)
	if !ok {
		return fmt.Errorf("%w: a copy of v%d to v%d", errFusedCapacity, src, dst)
	}
	fmt.Fprintf(b, "\tWORD $0x%08x // mov v%d.16b, v%d.16b (fuse)\n", enc, dst, src)
	return nil
}

// errFusedCapacity marks a fused splice that exceeded this
// architecture's register capacity: the transform keeps the helper
// CALL instead of failing the build (the pure body is always
// correct). Planned capacity normally prevents this; the arm64-pool
// budget opt-in makes it expected on amd64.
var errFusedCapacity = fmt.Errorf("fused splice capacity")

// fusedLoc says where a node's result currently lives.
type fusedLoc struct {
	chained bool // still in v0, immediately consumed by the next node
	pool    int  // pool V register otherwise
}

// a64ClassifyPair splits a pair-table body into the operand-building
// prefix (per-operand target V registers) and the core, dropping the
// trailing result moves. nV128 is the member's v128 operand count —
// classification is arity-DRIVEN because a splat's scalar staging is
// textually indistinguishable from a build prefix. An optional
// standalone scalar-staging move (`mov x0, x<n>`) after the builds is
// dropped too: the fused emitter stages scalars itself. The line
// shapes are this generator's own output contract (WORD lines carry
// their disassembly), the same one the forwarding passes read.
func a64ClassifyPair(lines []string, nV128 int) (opTargets []int, core []string, err error) {
	i := 0
	for ; i < len(lines) && len(opTargets) < nV128; i++ {
		dis := a64WordDis(lines[i])
		m := pfBuildLoRe.FindStringSubmatch(dis)
		if m == nil {
			return nil, nil, fmt.Errorf("fuse classify: expected %d operand builds, found %d before %q", nV128, len(opTargets), lines[i])
		}
		vk := pfNum(m[1])
		if vk < 0 {
			return nil, nil, fmt.Errorf("fuse classify: bad register capture in %q", lines[i])
		}
		// The matching build-hi follows; require and skip it.
		if i+1 >= len(lines) || pfBuildHiRe.FindStringSubmatch(a64WordDis(lines[i+1])) == nil {
			return nil, nil, fmt.Errorf("fuse classify: build-lo without build-hi: %q", lines[i])
		}
		opTargets = append(opTargets, vk)
		i++
	}
	if i < len(lines) {
		if dis := a64WordDis(lines[i]); strings.HasPrefix(dis, "mov x0, x") {
			i++ // the fused emitter stages the scalar into x0 itself
		}
	}
	for ; i < len(lines); i++ {
		dis := a64WordDis(lines[i])
		if pfOutLoRe.MatchString(dis) || pfOutHiRe.MatchString(dis) {
			continue // result moves: the fused body keeps results in v0
		}
		// The fused frame keeps live arguments in R1.. — a core that
		// touches any GPR beyond the sanctioned x0/w0 staging register
		// would clobber them. Today only the (unfusable) bitmask ops
		// do; make drift a build error, not a silent clobber.
		for _, g := range pfGprTokRe.FindAllStringSubmatch(dis, -1) {
			if g[1] != "0" {
				return nil, nil, fmt.Errorf("fuse classify: core line touches R%s: %q", g[1], lines[i])
			}
		}
		core = append(core, lines[i])
	}
	return opTargets, core, nil
}

// a64WordDis extracts the disassembly comment of a WORD line, or
// returns the line itself for plain Go-asm lines.
func a64WordDis(l string) string {
	if m := pfWordRe.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
		return m[1]
	}
	return strings.TrimSpace(l)
}

// a64SpliceFused synthesizes the inline body of a fused-region call.
// Arguments ride R0..R6 per fusedMaxIntRegs; results in (R0, R1).
func a64SpliceFused(b *strings.Builder, tree *simdfuse.Tree, pool *ConstPool, offs *ModuleOffsets, portable bool) (bool, bool, error) {
	loc, needsTrap, err := a64SpliceFusedCore(b, tree, pool, offs, portable)
	if err != nil {
		return false, false, err
	}
	// Result epilogue: two uint64s per root, in ABI result order.
	for k, r := range tree.RootList() {
		src := 0
		if !loc[r].chained {
			src = loc[r].pool
		}
		fmt.Fprintf(b, "\tFMOVD F%d, R%d\n", src, 2*k)
		fmt.Fprintf(b, "\tVMOV V%d.D[1], R%d\n", src, 2*k+1)
	}
	return true, needsTrap, nil
}

// a64FusedProlog emits the shared region prologue: m saved, the
// memory bounds hoisted, leaf float arguments packed into their
// homes.
func a64FusedProlog(b *strings.Builder, tree *simdfuse.Tree, offs *ModuleOffsets) error {
	if tree.NeedsMem && offs == nil {
		return fmt.Errorf("fused splice %s: no Module offsets", tree.Name)
	}
	b.WriteString("\tMOVD R0, R23\n") // m survives R0 staging clobbers
	if tree.NeedsMem {
		fmt.Fprintf(b, "\tMOVD %d(R23), R21\n", offs.MemSize)
		b.WriteString("\tMOVD (R21), R21\n")
		fmt.Fprintf(b, "\tMOVD %d(R23), R20\n", offs.M)
	}
	for i := 0; i < tree.NumFloats; i++ {
		if err := a64VecCopy(b, 15-i, i); err != nil { // v15 downward: float homes
			return err
		}
	}
	return nil
}

// a64EmitSdotIdx materializes the TBL permutation constant for SDOT
// selection (see a64OpSdot16) into V<reg>. R22 is the sanctioned
// constant-staging scratch.
func a64EmitSdotIdx(b *strings.Builder, reg int) {
	fmt.Fprintf(b, "\tMOVD $0x0b0a030209080100, R22\n")
	fmt.Fprintf(b, "\tFMOVD R22, F%d\n", reg)
	fmt.Fprintf(b, "\tMOVD $0x0f0e07060d0c0504, R22\n")
	fmt.Fprintf(b, "\tVMOV R22, V%d.D[1]\n", reg)
}

// a64SpliceFusedCore emits the prologue and the node body.
func a64SpliceFusedCore(b *strings.Builder, tree *simdfuse.Tree, pool *ConstPool, offs *ModuleOffsets, portable bool) ([]fusedLoc, bool, error) {
	tree = a64Dot8Rewrite(tree, portable)
	if err := a64FusedProlog(b, tree, offs); err != nil {
		return nil, false, err
	}
	// Consumer counts drive pool lifetimes; the walk below relies on
	// post-order (every ArgNode refers backward).
	uses := make([]int, len(tree.Nodes))
	for _, n := range tree.Nodes {
		for _, a := range n.Args {
			if a.Kind == simdfuse.ArgNode {
				uses[a.Index]++
			}
		}
	}
	// Each root is one extra consumer (the result epilogue), which also
	// keeps its pool register alive to the end.
	roots := tree.RootList()
	for _, r := range roots {
		uses[r]++
	}
	floatHome := make([]int, tree.NumFloats)
	for i := 0; i < tree.NumFloats; i++ {
		floatHome[i] = 15 - i // v15 downward: float homes (see prolog)
	}

	scalarReg := func(a simdfuse.Arg) string {
		return a64FusedArgReg(1 + a.Index)
	}
	// Arguments are confined to R0..R15, the arm64 ABIInternal
	// integer-argument registers — gc passes any further argument on
	// the stack, which this register-only splice cannot see (R16/R17
	// are the linker temporaries, R18 the platform register). The
	// producer enforces this at the intern point; re-check here so a
	// miscounted signature degrades to the helper call instead of
	// emitting a garbage-reading body.
	regErr := error(nil)
	pairRegs := func(a simdfuse.Arg) (string, string) {
		base := 1 + tree.NumScalars + 2*a.Index
		if base+1 > 15 && regErr == nil {
			regErr = fmt.Errorf("fused splice %s: %w: pair argument past R15 (scalars=%d pairs=%d pair#%d)",
				tree.Name, errFusedCapacity, tree.NumScalars, tree.NumPairs, a.Index)
		}
		return a64FusedArgReg(base), a64FusedArgReg(base + 1)
	}
	vecCopy := func(dst, src int) {
		if err := a64VecCopy(b, dst, src); err != nil && regErr == nil {
			regErr = fmt.Errorf("fused splice %s: %w", tree.Name, err)
		}
	}

	loc := make([]fusedLoc, len(tree.Nodes))
	var freePool []int
	for v := 30; v >= 16; v-- {
		freePool = append(freePool, v)
	}
	sdotIdx := -1 // the TBL permutation register of the permuted SDOTs
	needsTrap := false

	chains := newA64ScalarChain(b, tree, scalarReg, uses)

	// memAddrReg consumes a chain-computed ADDRESS operand (Args[0]
	// as an ArgNode): the glued scalar chain just evaluated it into
	// scratch, and the mem emitters move it into the address slot
	// before clobbering anything. Empty when the address is a classic
	// folded form.
	memAddrReg := func(n simdfuse.Node) (string, error) {
		if len(n.Args) == 0 || n.Args[0].Kind != simdfuse.ArgNode {
			return "", nil
		}
		return chains.takeAddrSource(n.Args[0].Index)
	}

	for i, n := range tree.Nodes {
		if n.Op == a64OpElided {
			// Absorbed into a synthetic 8-bit dot: nothing to emit,
			// nothing referenced, nothing to free.
			loc[i] = fusedLoc{chained: true}
			continue
		}
		if n.Class() != simdfuse.ClassV128 {
			// Inline scalar-chain node: evaluated here, right before its
			// vector consumer, in scratch that never touches v0 or the
			// pool.
			if err := chains.emitNode(i, &tree.Nodes[i]); err != nil {
				return nil, false, err
			}
			loc[i] = fusedLoc{chained: true} // never freed into the pool
			continue
		}
		// The TBL permutation register of a permuted SDOT is materialized
		// at the first such node, from the pool, and never freed. It is
		// written before the node reads its operands, so it is taken while
		// the registers of those that die here are not free yet.
		if (n.Op == a64OpSdot16 || n.Op == a64OpSdotAcc) && sdotIdx < 0 {
			if len(freePool) == 0 {
				return nil, false, fmt.Errorf("fused splice %s: %w: vector pool exhausted", tree.Name, errFusedCapacity)
			}
			sdotIdx = freePool[len(freePool)-1]
			freePool = freePool[:len(freePool)-1]
			a64EmitSdotIdx(b, sdotIdx)
		}
		// Placement first: freeing dying operands before allocating
		// this node's destination lets their registers be reused, and
		// loads/splats can then write their pool register DIRECTLY
		// instead of parking a copy out of v0.
		for _, a := range n.Args {
			if a.Kind != simdfuse.ArgNode {
				continue
			}
			uses[a.Index]--
			if uses[a.Index] == 0 && !loc[a.Index].chained {
				freePool = append(freePool, loc[a.Index].pool)
			}
		}
		if simdfuse.IsStore(n.Op) {
			areg, err := memAddrReg(n)
			if err != nil {
				return nil, false, err
			}
			if err := a64FusedStore(b, n, scalarReg, pairRegs, loc, dst0Src(loc, n), tree.Addr64, areg); err != nil {
				return nil, false, err
			}
			needsTrap = true
			loc[i] = fusedLoc{chained: true} // nothing to park or free
			continue
		}
		willChain := i == len(tree.Nodes)-1 || (uses[i] == 1 && a64ChainsIntoNext(tree, i))
		dst := 0
		if !willChain {
			if len(freePool) == 0 {
				return nil, false, fmt.Errorf("fused splice %s: %w: vector pool exhausted", tree.Name, errFusedCapacity)
			}
			dst = freePool[len(freePool)-1]
			freePool = freePool[:len(freePool)-1]
		}
		if n.Op == "v128_load32_lane" {
			// The lane inserts into the value operand: place it in dst
			// first, then ld1 straight from memory into the lane.
			if src := dst0Src(loc, n); src < 0 {
				lo, hi := pairRegs(n.Args[3])
				fmt.Fprintf(b, "\tFMOVD %s, F%d\n", lo, dst)
				fmt.Fprintf(b, "\tVMOV %s, V%d.D[1]\n", hi, dst)
			} else {
				vecCopy(dst, src)
			}
			if n.Args[2].Kind != simdfuse.ArgConst {
				return nil, false, fmt.Errorf("fused splice %s: non-constant lane", tree.Name)
			}
			areg, aerr := memAddrReg(n)
			if aerr != nil {
				return nil, false, aerr
			}
			if err := a64FusedLaneAddr(b, n, scalarReg, tree.Addr64, areg); err != nil {
				return nil, false, err
			}
			lane := uint32(n.Args[2].Const) & 3
			enc := 0x0D408000 | (lane>>1)<<30 | (lane&1)<<12 | uint32(27)<<5 | uint32(dst)
			fmt.Fprintf(b, "\tWORD $0x%08x // ld1 {v%d.s}[%d], [x27]\n", enc, dst, lane)
			needsTrap = true
			loc[i] = fusedLoc{chained: willChain, pool: dst}
			continue
		}
		if _, isMem := fusedMemOpsA64[n.Op]; isMem {
			areg, aerr := memAddrReg(n)
			if aerr != nil {
				return nil, false, aerr
			}
			if err := a64FusedLoad(b, n, scalarReg, offs, dst, tree.Addr64, areg); err != nil {
				return nil, false, err
			}
			needsTrap = true
			loc[i] = fusedLoc{chained: willChain, pool: dst}
			continue
		} else if n.Op == "f32x4_splat" {
			// dup v<dst>.4s, v<src>.s[0] — a leaf float argument's home,
			// or a computed scalar terminal still in chain scratch.
			var home int
			switch {
			case len(n.Args) == 1 && n.Args[0].Kind == simdfuse.ArgFloat:
				home = floatHome[n.Args[0].Index]
			case len(n.Args) == 1 && n.Args[0].Kind == simdfuse.ArgNode && tree.Nodes[n.Args[0].Index].Class() == simdfuse.ClassF32:
				f, err := chains.takeSplatSource(n.Args[0].Index)
				if err != nil {
					return nil, false, err
				}
				home = f
			default:
				return nil, false, fmt.Errorf("fused splice %s: malformed f32x4_splat args", tree.Name)
			}
			enc := 0x4E040400 | uint32(home)<<5 | uint32(dst)
			fmt.Fprintf(b, "\tWORD $0x%08x // dup v%d.4s, v%d.s[0]\n", enc, dst, home)
			loc[i] = fusedLoc{chained: willChain, pool: dst}
			continue
		} else if n.Op == a64OpMulLane {
			// FMUL by element: vector operand times lane 0 of the
			// scalar source's register (a float home or chain scratch).
			var va int
			switch a := n.Args[0]; a.Kind {
			case simdfuse.ArgNode:
				if loc[a.Index].chained {
					va = 0
				} else {
					va = loc[a.Index].pool
				}
			case simdfuse.ArgPairIn:
				// Not in v1..v3, where the scalar source may be. v0 is free: a
				// value chained in it would be this operand.
				lo, hi := pairRegs(a)
				fmt.Fprintf(b, "\tFMOVD %s, F0\n", lo)
				fmt.Fprintf(b, "\tVMOV %s, V0.D[1]\n", hi)
				va = 0
			default:
				return nil, false, fmt.Errorf("fused splice %s: malformed %s args", tree.Name, n.Op)
			}
			var home int
			switch s := n.Args[1]; {
			case s.Kind == simdfuse.ArgFloat:
				home = floatHome[s.Index]
			case s.Kind == simdfuse.ArgNode && tree.Nodes[s.Index].Class() == simdfuse.ClassF32:
				f, err := chains.takeSplatSource(s.Index)
				if err != nil {
					return nil, false, err
				}
				home = f
			default:
				return nil, false, fmt.Errorf("fused splice %s: malformed %s source", tree.Name, n.Op)
			}
			enc := 0x4F809000 | uint32(home)<<16 | uint32(va)<<5 | uint32(dst)
			fmt.Fprintf(b, "\tWORD $0x%08x // fmul v%d.4s, v%d.4s, v%d.s[0]\n", enc, dst, va, home)
			loc[i] = fusedLoc{chained: willChain, pool: dst}
			continue
		} else if n.Op == a64OpDot8Acc {
			// sadalp: accumulate pairwise sums of arg1's int16 products
			// into arg0's int32 value. Both die here (rewrite
			// guarantee), so accumulating in arg0's register and
			// parking the result is clobber-safe.
			var srcs [2]int
			for k := 0; k < 2; k++ {
				a := n.Args[k]
				if a.Kind != simdfuse.ArgNode {
					return nil, false, fmt.Errorf("fused splice %s: malformed %s args", tree.Name, n.Op)
				}
				if loc[a.Index].chained {
					if k != 0 {
						return nil, false, fmt.Errorf("fused splice %s: chained value consumed at operand %d", tree.Name, k)
					}
					srcs[k] = 0
				} else {
					srcs[k] = loc[a.Index].pool
				}
			}
			// The accumulator dies here, so its register is back in the
			// pool: claim it as the destination and the accumulation
			// happens fully in place, no vector copy.
			if !willChain && srcs[0] != 0 && dst != srcs[0] {
				for fi, fr := range freePool {
					if fr == srcs[0] {
						freePool[fi] = dst
						dst = srcs[0]
						break
					}
				}
			}
			enc := 0x4E606800 | uint32(srcs[1])<<5 | uint32(srcs[0])
			fmt.Fprintf(b, "\tWORD $0x%08x // sadalp v%d.4s, v%d.8h\n", enc, srcs[0], srcs[1])
			vecCopy(dst, srcs[0])
			loc[i] = fusedLoc{chained: willChain, pool: dst}
			continue
		} else if n.Op == "f16x4_cvt" {
			// Four f16 values in the low 16 bits of each i32 lane -> f32
			// lanes: narrow, then widening convert. Bit-exact against the
			// verified conversion table (see pass.RecognizeF16Gather).
			var src int
			switch a := n.Args[0]; a.Kind {
			case simdfuse.ArgNode:
				if loc[a.Index].chained {
					src = 0
				} else {
					src = loc[a.Index].pool
				}
			case simdfuse.ArgPairIn:
				lo, hi := pairRegs(a)
				fmt.Fprintf(b, "\tFMOVD %s, F1\n", lo)
				fmt.Fprintf(b, "\tVMOV %s, V1.D[1]\n", hi)
				src = 1
			default:
				return nil, false, fmt.Errorf("fused splice %s: malformed %s args", tree.Name, n.Op)
			}
			enc := 0x0E612800 | uint32(src)<<5 | uint32(dst)
			fmt.Fprintf(b, "\tWORD $0x%08x // xtn v%d.4h, v%d.4s\n", enc, dst, src)
			enc = 0x0E217800 | uint32(dst)<<5 | uint32(dst)
			fmt.Fprintf(b, "\tWORD $0x%08x // fcvtl v%d.4s, v%d.4h\n", enc, dst, dst)
			loc[i] = fusedLoc{chained: willChain, pool: dst}
			continue
		} else if n.Op == "i8x16_shuffle_const" {
			// Shuffle with a descriptor-constant control vector: the
			// pattern materializes from immediates (no ABI slot), the
			// two sources route into the consecutive TBL table pair
			// v1/v2, and one two-register TBL produces the result.
			if len(n.Args) != 6 {
				return nil, false, fmt.Errorf("fused splice %s: malformed %s args", tree.Name, n.Op)
			}
			// Sources land in the sanctioned scratch v1/v2 (pool
			// registers live at V16+, the chain value at v0 — no
			// overlap); the pattern rides v3.
			for k := 0; k < 2; k++ {
				a := n.Args[k]
				tbl := 1 + k
				switch a.Kind {
				case simdfuse.ArgNode:
					if loc[a.Index].chained {
						if k != 0 {
							return nil, false, fmt.Errorf("fused splice %s: chained value consumed at operand %d", tree.Name, k)
						}
						vecCopy(tbl, 0)
					} else {
						vecCopy(tbl, loc[a.Index].pool)
					}
				case simdfuse.ArgPairIn:
					lo, hi := pairRegs(a)
					fmt.Fprintf(b, "\tFMOVD %s, F%d\n", lo, tbl)
					fmt.Fprintf(b, "\tVMOV %s, V%d.D[1]\n", hi, tbl)
				default:
					return nil, false, fmt.Errorf("fused splice %s: malformed %s args", tree.Name, n.Op)
				}
			}
			u32c := func(a simdfuse.Arg) uint64 { return uint64(uint32(a.Const)) }
			patLo := u32c(n.Args[2]) | u32c(n.Args[3])<<32
			patHi := u32c(n.Args[4]) | u32c(n.Args[5])<<32
			fmt.Fprintf(b, "\tMOVD $0x%016x, R22\n", patLo)
			b.WriteString("\tFMOVD R22, F3\n")
			fmt.Fprintf(b, "\tMOVD $0x%016x, R22\n", patHi)
			b.WriteString("\tVMOV R22, V3.D[1]\n")
			enc := 0x4E000000 | uint32(3)<<16 | 0x2000 | uint32(1)<<5 | uint32(dst)
			fmt.Fprintf(b, "\tWORD $0x%08x // tbl v%d.16b, {v1.16b, v2.16b}, v3.16b\n", enc, dst)
			loc[i] = fusedLoc{chained: willChain, pool: dst}
			continue
		} else if n.Op == a64OpSdot16 || n.Op == a64OpSdotAcc ||
			n.Op == a64OpSdotRaw || n.Op == a64OpSdotRawAcc {
			// Full 16-byte dot via TBL-permuted SDOT (see the rewrite for
			// the bit-identity argument). Byte sources are the last two
			// args; the _acc variants' arg0 is the int32 accumulator. The
			// _raw variants come from the cross-chain rewrite, whose
			// matched lane combine wants SDOT's natural grouping — never
			// permute those.
			raw := n.Op == a64OpSdotRaw || n.Op == a64OpSdotRawAcc
			base := 0
			if n.Op == a64OpSdotAcc || n.Op == a64OpSdotRawAcc {
				base = 1
			}
			var srcs [2]int
			scratch := 1 // v1/v2: body temp space, dead across nodes
			for k := 0; k < 2; k++ {
				a := n.Args[base+k]
				switch a.Kind {
				case simdfuse.ArgNode:
					if loc[a.Index].chained {
						if base+k != 0 {
							return nil, false, fmt.Errorf("fused splice %s: chained value consumed at operand %d", tree.Name, base+k)
						}
						srcs[k] = 0
					} else {
						srcs[k] = loc[a.Index].pool
					}
				case simdfuse.ArgPairIn:
					lo, hi := pairRegs(a)
					fmt.Fprintf(b, "\tFMOVD %s, F%d\n", lo, scratch)
					fmt.Fprintf(b, "\tVMOV %s, V%d.D[1]\n", hi, scratch)
					srcs[k] = scratch
					scratch++
				default:
					return nil, false, fmt.Errorf("fused splice %s: malformed %s args", tree.Name, n.Op)
				}
			}
			dotN, dotM := 1, 2
			if raw {
				// The lane combine proved SDOT's grouping: feed the raw
				// byte sources.
				dotN, dotM = srcs[0], srcs[1]
			} else {
				// TBL outputs live in v1/v2. When operand 1 was built into
				// v1 (operand 0 needed no scratch), permute it first so
				// the operand-0 TBL does not clobber it.
				emitTbl := func(d, s int) {
					enc := 0x4E000000 | uint32(sdotIdx)<<16 | uint32(s)<<5 | uint32(d)
					fmt.Fprintf(b, "\tWORD $0x%08x // tbl v%d.16b, {v%d.16b}, v%d.16b\n", enc, d, s, sdotIdx)
				}
				if srcs[1] == 1 {
					emitTbl(2, srcs[1])
					emitTbl(1, srcs[0])
				} else {
					emitTbl(1, srcs[0])
					emitTbl(2, srcs[1])
				}
			}
			acc := dst
			if n.Op == a64OpSdot16 || n.Op == a64OpSdotRaw {
				if acc == dotN || acc == dotM {
					// The freed register of a raw source can be
					// re-allocated as dst. Zero a scratch accumulator
					// instead and move at the end.
					acc = 3
				}
				enc := 0x4F000400 | uint32(acc)
				fmt.Fprintf(b, "\tWORD $0x%08x // movi v%d.4s, #0\n", enc, acc)
			} else {
				// arg0's accumulator dies here (rewrite guarantee):
				// accumulate in its register and park, clobber-safe. Same
				// register-claiming trick as the sadalp case.
				a := n.Args[0]
				if a.Kind != simdfuse.ArgNode {
					return nil, false, fmt.Errorf("fused splice %s: malformed %s args", tree.Name, n.Op)
				}
				if loc[a.Index].chained {
					acc = 0
				} else {
					acc = loc[a.Index].pool
				}
				if !willChain && acc != 0 && dst != acc {
					for fi, fr := range freePool {
						if fr == acc {
							freePool[fi] = dst
							dst = acc
							break
						}
					}
				}
			}
			enc := 0x4E809400 | uint32(dotM)<<16 | uint32(dotN)<<5 | uint32(acc)
			fmt.Fprintf(b, "\tWORD $0x%08x // sdot v%d.4s, v%d.16b, v%d.16b\n", enc, acc, dotN, dotM)
			vecCopy(dst, acc)
			loc[i] = fusedLoc{chained: willChain, pool: dst}
			continue
		} else if n.Op == a64OpDot8Low || n.Op == a64OpDot8High ||
			n.Op == a64OpDot8MulLow || n.Op == a64OpDot8MulHigh {
			// smull (smull2) multiplies the int8 lanes into exact int16
			// products; saddlp widens adjacent pairs into the dot's
			// int32 sums. Bit-identical to extend+dot (see the rewrite).
			var srcs [2]int
			scratch := 1 // v1/v2: body temp space, dead across nodes
			for k := 0; k < 2; k++ {
				a := n.Args[k]
				switch a.Kind {
				case simdfuse.ArgNode:
					if loc[a.Index].chained {
						if k != 0 {
							return nil, false, fmt.Errorf("fused splice %s: chained value consumed at operand %d", tree.Name, k)
						}
						srcs[k] = 0
					} else {
						srcs[k] = loc[a.Index].pool
					}
				case simdfuse.ArgPairIn:
					lo, hi := pairRegs(a)
					fmt.Fprintf(b, "\tFMOVD %s, F%d\n", lo, scratch)
					fmt.Fprintf(b, "\tVMOV %s, V%d.D[1]\n", hi, scratch)
					srcs[k] = scratch
					scratch++
				default:
					return nil, false, fmt.Errorf("fused splice %s: malformed %s args", tree.Name, n.Op)
				}
			}
			mul := uint32(0x0E20C000) // smull vD.8h, vN.8b, vM.8b
			mnem, half := "smull", "8b"
			if n.Op == a64OpDot8High || n.Op == a64OpDot8MulHigh {
				mul = 0x4E20C000 // smull2 vD.8h, vN.16b, vM.16b
				mnem, half = "smull2", "16b"
			}
			enc := mul | uint32(srcs[1])<<16 | uint32(srcs[0])<<5 | uint32(dst)
			fmt.Fprintf(b, "\tWORD $0x%08x // %s v%d.8h, v%d.%s, v%d.%s\n",
				enc, mnem, dst, srcs[0], half, srcs[1], half)
			if n.Op == a64OpDot8Low || n.Op == a64OpDot8High {
				enc = 0x4E602800 | uint32(dst)<<5 | uint32(dst)
				fmt.Fprintf(b, "\tWORD $0x%08x // saddlp v%d.4s, v%d.8h\n", enc, dst, dst)
			}
			loc[i] = fusedLoc{chained: willChain, pool: dst}
			continue
		} else {
			lines, ok := a64SimdPairSpliceTab[n.Op]
			if !ok {
				return nil, false, fmt.Errorf("fused splice %s: no pair table entry for %q", tree.Name, n.Op)
			}
			lines, ok = simdSpliceRewriteConsts(lines, pool)
			if !ok {
				return nil, false, fmt.Errorf("fused splice %s: unknown const reference in %q", tree.Name, n.Op)
			}
			// Route operands into the body's expected registers. A
			// chained value already sits in v0 and may only feed
			// operand 0 (codegen guarantees the chain shape).
			vArgs := make([]simdfuse.Arg, 0, len(n.Args))
			var sArg *simdfuse.Arg
			for ai := range n.Args {
				a := n.Args[ai]
				if a.Kind == simdfuse.ArgNode || a.Kind == simdfuse.ArgPairIn {
					vArgs = append(vArgs, a)
				} else {
					aa := a
					sArg = &aa
				}
			}
			opTargets, core, err := a64ClassifyPair(lines, len(vArgs))
			if err != nil {
				return nil, false, fmt.Errorf("fused splice %s, op %q: %w", tree.Name, n.Op, err)
			}
			// Resolve each operand's physical register. Pair inputs
			// still build into their classify target; node values are
			// read in place when the body renumbers.
			srcs := make([]int, len(vArgs))
			renumberable := true
			for k, a := range vArgs {
				switch a.Kind {
				case simdfuse.ArgNode:
					src := loc[a.Index]
					if src.chained {
						if k != 0 {
							return nil, false, fmt.Errorf("fused splice %s: chained value consumed at operand %d", tree.Name, k)
						}
						srcs[k] = 0
					} else {
						srcs[k] = src.pool
					}
				case simdfuse.ArgPairIn:
					lo, hi := pairRegs(a)
					fmt.Fprintf(b, "\tFMOVD %s, F%d\n", lo, opTargets[k])
					fmt.Fprintf(b, "\tVMOV %s, V%d.D[1]\n", hi, opTargets[k])
					srcs[k] = opTargets[k]
				}
				if opTargets[k] != k {
					// The dataflow map keys operands by position; a
					// body whose builds land off-position keeps copies.
					renumberable = false
				}
			}
			if sArg != nil {
				if sArg.Kind == simdfuse.ArgConst {
					fmt.Fprintf(b, "\tMOVD $%d, R0\n", int64(sArg.Const))
				} else {
					fmt.Fprintf(b, "\tMOVD %s, R0\n", scalarReg(*sArg))
				}
				// Scalar-consuming bodies stage through w0/x0 and often
				// dup into a vector; their logical v0 is NOT operand 0.
				renumberable = renumberable && len(vArgs) == 0
			}
			if renumberable {
				if renum, ok := a64RenumberBody(core, srcs, dst); ok {
					for _, l := range renum {
						fmt.Fprintf(b, "\t%s\n", l)
					}
					loc[i] = fusedLoc{chained: willChain, pool: dst}
					continue
				}
			}
			// Copy path: route operands into the body's expected
			// registers, run it verbatim, park the result.
			for k, a := range vArgs {
				if a.Kind != simdfuse.ArgNode {
					continue // pair inputs already built in place
				}
				src := loc[a.Index]
				if src.chained {
					continue // already in v0
				}
				vecCopy(opTargets[k], src.pool)
			}
			for _, l := range core {
				fmt.Fprintf(b, "\t%s\n", strings.TrimSpace(l))
			}
		}
		// Pure table bodies on the copy path leave their result in v0;
		// park it when the placement chose a pool register. (The
		// renumbered path continues before reaching here.)
		if !willChain {
			vecCopy(dst, 0)
		}
		loc[i] = fusedLoc{chained: willChain, pool: dst}
	}
	if regErr != nil {
		return nil, false, regErr
	}
	return loc, needsTrap, nil
}

// a64ChainsIntoNext reports whether node i's value is the FIRST v128
// operand of node i+1 (the only place a value can ride v0 across).
func a64ChainsIntoNext(tree *simdfuse.Tree, i int) bool {
	next := tree.Nodes[i+1]
	for _, a := range next.Args {
		if a.Kind == simdfuse.ArgNode || a.Kind == simdfuse.ArgPairIn {
			return a.Kind == simdfuse.ArgNode && a.Index == i
		}
	}
	return false
}

// fusedMemOpsA64 maps fused memory ops to their argument layout:
// (addr, offset) or (addr, offset, rlo, span), all after the m the
// descriptor omits.
var fusedMemOpsA64 = map[string]int{
	"v128_load":         2,
	"v128_load_nc":      2,
	"v128_load_rng":     4,
	"v128_load32_zero":  2,
	"v128_load64_zero":  2,
	"v128_load32_splat": 2,
	"v128_load16x4_u":   2,
	"v128_load32_lane":  3, // + the v128 operand the lane inserts into
}

// dst0Src resolves the register of the v128 VALUE operand of a store or
// of a lane load: a chained value sits in v0, a parked one in its pool
// register. Pair inputs return -1 (the caller builds them into scratch
// itself).
func dst0Src(loc []fusedLoc, n simdfuse.Node) int {
	a := n.Args[len(n.Args)-1]
	if a.Kind != simdfuse.ArgNode {
		return -1
	}
	if loc[a.Index].chained {
		return 0
	}
	return loc[a.Index].pool
}

// a64FusedAddr moves the address operand of a member into R25: an i32,
// zero-extended, or the i64 of a memory64 tree. A constant folded into the
// operand is part of the guest's address computation, and wraps as it does.
func a64FusedAddr(b *strings.Builder, n simdfuse.Node, scalarReg func(simdfuse.Arg) string, addr64 bool, addrReg string) error {
	a := n.Args[0]
	mov, add, c := "MOVWU", "ADDW", int64(uint32(a.Const))
	if addr64 {
		mov, add, c = "MOVD", "ADD", int64(a.Const)
	}
	switch {
	case addrReg != "":
		// Computed by a scalar chain, whose terminal this is.
		fmt.Fprintf(b, "\t%s %s, R25\n", mov, addrReg)
	case a.Kind == simdfuse.ArgConst && addr64:
		return fmt.Errorf("fused addr64 %s: folded address form", n.Op)
	case a.Kind == simdfuse.ArgConst:
		fmt.Fprintf(b, "\tMOVD $%d, R25\n", c)
	case c == 0:
		fmt.Fprintf(b, "\t%s %s, R25\n", mov, scalarReg(a))
	case c > 0 && c < 4096:
		fmt.Fprintf(b, "\t%s $%d, %s, R25\n", add, c, scalarReg(a))
	default:
		fmt.Fprintf(b, "\tMOVD $%d, R22\n", c)
		fmt.Fprintf(b, "\t%s R22, %s, R25\n", add, scalarReg(a))
	}
	return nil
}

// a64AddOff adds the offset operand of a member to the address in R25.
func a64AddOff(b *strings.Builder, off simdfuse.Arg, scalarReg func(simdfuse.Arg) string, addr64 bool) {
	c := int64(uint32(off.Const))
	switch {
	case off.Kind != simdfuse.ArgConst && addr64:
		fmt.Fprintf(b, "\tMOVD %s, R26\n", scalarReg(off))
	case off.Kind != simdfuse.ArgConst:
		fmt.Fprintf(b, "\tMOVWU %s, R26\n", scalarReg(off))
	case c == 0:
		return
	case c < 4096:
		fmt.Fprintf(b, "\tADD $%d, R25, R25\n", c)
		return
	default:
		fmt.Fprintf(b, "\tMOVD $%d, R26\n", c)
	}
	b.WriteString("\tADD R26, R25, R25\n")
}

// a64TrapPast traps unless the c bytes at the address in reg are in memory.
// It leaves their end in R27. An address of a 64-bit memory (carry) may be so
// close to 2^64 that the end wraps to a small number, so a carry traps too: it
// compares as lower.
func a64TrapPast(b *strings.Builder, reg string, c int64, carry bool) {
	add, cmp := "ADD", "CMP R27, R21"
	if carry {
		add, cmp = "ADDS", "CCMP LO, R21, R27, $0"
	}
	if c < 4096 {
		fmt.Fprintf(b, "\t%s $%d, %s, R27\n", add, c, reg)
	} else {
		fmt.Fprintf(b, "\tMOVD $%d, R27\n", c)
		fmt.Fprintf(b, "\t%s %s, R27, R27\n", add, reg)
	}
	fmt.Fprintf(b, "\t%s\n", cmp)
	fmt.Fprintf(b, "\tBLO %s\n", a64SimdMemTrapLabel)
}

// a64FusedEnd adds the offset operand of a member to the address in R25 and
// traps unless the size bytes there are in memory.
func a64FusedEnd(b *strings.Builder, off simdfuse.Arg, size int64, scalarReg func(simdfuse.Arg) string, addr64 bool) {
	switch {
	case !addr64:
		a64AddOff(b, off, scalarReg, addr64)
		a64TrapPast(b, "R25", size, false)
		return
	case off.Kind == simdfuse.ArgConst:
		a64TrapPast(b, "R25", int64(uint32(off.Const))+size, true)
		if off.Const == 0 {
			return
		}
	default:
		// An offset is at most mem64HardCap (see lower).
		fmt.Fprintf(b, "\tADD $%d, %s, R26\n", size, scalarReg(off))
		b.WriteString("\tADDS R26, R25, R27\n")
		b.WriteString("\tCCMP LO, R21, R27, $0\n")
		fmt.Fprintf(b, "\tBLO %s\n", a64SimdMemTrapLabel)
	}
	fmt.Fprintf(b, "\tSUB $%d, R27, R25\n", size)
}

// a64FusedStore emits one member store: address like a checked load,
// value from v0/pool/a pair build into v1 (dead between nodes), then
// the register-offset str.
func a64FusedStore(b *strings.Builder, n simdfuse.Node, scalarReg func(simdfuse.Arg) string,
	pairRegs func(simdfuse.Arg) (string, string), loc []fusedLoc, src int, addr64 bool, addrReg string) error {
	if len(n.Args) != 3 {
		return fmt.Errorf("fused store: %d args, want 3", len(n.Args))
	}
	if err := a64FusedAddr(b, n, scalarReg, addr64, addrReg); err != nil {
		return err
	}
	size := int64(16)
	if n.Op == "v128_f16x4_cvt_store" {
		size = 8
	}
	a64FusedEnd(b, n.Args[1], size, scalarReg, addr64)
	if src < 0 {
		// Pair input: build into v1, which is dead between node bodies.
		lo, hi := pairRegs(n.Args[2])
		fmt.Fprintf(b, "\tFMOVD %s, F1\n", lo)
		fmt.Fprintf(b, "\tVMOV %s, V1.D[1]\n", hi)
		src = 1
	}
	if n.Op == "v128_f16x4_cvt_store" {
		// Convert the four f32 lanes to f16 with the software idiom's
		// exact semantics (hardware rounding for non-NaN; NaN forced
		// to sign|0x7E00) and store the packed 8 bytes. Scratch:
		// v1 conv, v2 non-NaN mask, v3 forced arm, v0 constants —
		// v0 is written only after its (possible) source reads.
		if src >= 1 && src <= 3 {
			if err := a64VecCopy(b, 0, src); err != nil {
				return err
			}
			src = 0
		}
		word := func(enc uint32, dis string) {
			fmt.Fprintf(b, "\tWORD $0x%08x // %s\n", enc, dis)
		}
		word(0x0E216800|uint32(src)<<5|1, fmt.Sprintf("fcvtn v1.4h, v%d.4s", src))
		word(0x4E20E400|uint32(src)<<16|uint32(src)<<5|2, fmt.Sprintf("fcmeq v2.4s, v%d.4s, v%d.4s", src, src))
		word(0x6F300400|uint32(src)<<5|3, fmt.Sprintf("ushr v3.4s, v%d.4s, #16", src))
		word(0x4F042400, "movi v0.4s, #0x80, lsl #8")
		word(0x4E201C63, "and v3.16b, v3.16b, v0.16b")
		word(0x4F0327C0, "movi v0.4s, #0x7e, lsl #8")
		word(0x4EA01C63, "orr v3.16b, v3.16b, v0.16b")
		word(0x0E612842, "xtn v2.4h, v2.4s")
		word(0x0E612863, "xtn v3.4h, v3.4s")
		word(0x2E631C22, "bsl v2.8b, v1.8b, v3.8b")
		b.WriteString("\tADD R25, R20, R27\n")
		word(0xFC000000|uint32(27)<<5|2, "stur d2, [x27]")
		return nil
	}
	enc := 0x3CA06800 | uint32(25)<<16 | uint32(20)<<5 | uint32(src)
	fmt.Fprintf(b, "\tWORD $0x%08x // str q%d, [x20, x25]\n", enc, src)
	return nil
}

// a64FusedLaneAddr materializes a lane load's checked address:
// R25 = u32 effective address, bounds against a 4-byte window, and
// R27 = M-base plus address for the structure load (ld1 has no
// register-offset form).
func a64FusedLaneAddr(b *strings.Builder, n simdfuse.Node, scalarReg func(simdfuse.Arg) string, addr64 bool, addrReg string) error {
	if err := a64FusedAddr(b, n, scalarReg, addr64, addrReg); err != nil {
		return err
	}
	a64FusedEnd(b, n.Args[1], 4, scalarReg, addr64)
	b.WriteString("\tADD R25, R20, R27\n")
	return nil
}

// a64FusedLoad emits one member load, result in v<dst>. The region
// prologue holds memSize in R21 and the M base in R20; scratch R22,
// R24–R27.
func a64FusedLoad(b *strings.Builder, n simdfuse.Node, scalarReg func(simdfuse.Arg) string, offs *ModuleOffsets, dst int, addr64 bool, addrReg string) error {
	want := fusedMemOpsA64[n.Op]
	if len(n.Args) != want {
		return fmt.Errorf("fused load %s: %d args, want %d", n.Op, len(n.Args), want)
	}
	if err := a64FusedAddr(b, n, scalarReg, addr64, addrReg); err != nil {
		return err
	}
	off := n.Args[1]
	checked := func(size int64) { a64FusedEnd(b, off, size, scalarReg, addr64) }
	switch n.Op {
	case "v128_load":
		checked(16)
	case "v128_load32_zero":
		// ldr s<dst>, [x20, x25]: loads 4 bytes, upper lanes zeroed —
		// exactly the wasm op.
		checked(4)
		fmt.Fprintf(b, "\tFMOVS (R20)(R25), F%d\n", dst)
		return nil
	case "v128_load64_zero":
		// 8-byte load into the low half, upper lanes zeroed — exactly
		// the wasm op (ldr d writes the D register, clearing the top).
		checked(8)
		fmt.Fprintf(b, "\tFMOVD (R20)(R25), F%d\n", dst)
		return nil
	case "v128_load32_splat":
		// 4-byte load broadcast to every lane: ldr s + dup.
		checked(4)
		fmt.Fprintf(b, "\tFMOVS (R20)(R25), F%d\n", dst)
		enc := 0x4E040400 | uint32(dst)<<5 | uint32(dst)
		fmt.Fprintf(b, "\tWORD $0x%08x // dup v%d.4s, v%d.s[0]\n", enc, dst, dst)
		return nil
	case "v128_load16x4_u":
		// 8-byte load into the low half, then unsigned widen in place.
		// immh=0b0010 selects the 4h -> 4s widen (0x2F10A400, matching
		// the pair table); 0x2F08A400 is the 8b -> 8h form.
		checked(8)
		fmt.Fprintf(b, "\tFMOVD (R20)(R25), F%d\n", dst)
		enc := 0x2F10A400 | uint32(dst)<<5 | uint32(dst)
		fmt.Fprintf(b, "\tWORD $0x%08x // ushll v%d.4s, v%d.4h, #0\n", enc, dst, dst)
		return nil
	case "v128_load_nc":
		a64AddOff(b, off, scalarReg, addr64)
	case "v128_load_rng":
		// The window [address+rlo, address+rlo+span) covers the loads of a
		// group, this one included.
		rlo, span := n.Args[2], n.Args[3]
		if rlo.Kind != simdfuse.ArgConst || span.Kind != simdfuse.ArgConst {
			return fmt.Errorf("fused load %s: non-constant rng window (walker contract violated)", n.Op)
		}
		if rlo.Const < 0 {
			// A start below 0 stays out of memory in all the window.
			fmt.Fprintf(b, "\tMOVD $%d, R26\n", rlo.Const)
			b.WriteString("\tADD R26, R25, R26\n")
			fmt.Fprintf(b, "\tTBNZ $63, R26, %s\n", a64SimdMemTrapLabel)
			a64TrapPast(b, "R26", int64(uint32(span.Const)), false)
		} else {
			a64TrapPast(b, "R25", int64(rlo.Const)+int64(uint32(span.Const)), addr64)
		}
		a64AddOff(b, off, scalarReg, addr64)
	}
	// ldr q<dst>, [x20, x25] — the register-offset form the Go
	// assembler has no mnemonic for; one instruction instead of
	// ADD+FMOVQ.
	enc := 0x3CE06800 | uint32(25)<<16 | uint32(20)<<5 | uint32(dst)
	fmt.Fprintf(b, "\tWORD $0x%08x // ldr q%d, [x20, x25]\n", enc, dst)
	return nil
}
