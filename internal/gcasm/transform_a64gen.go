package gcasm

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// a64SlotNamePat matches a gc frame-slot symbol name as printed in an
// arm64 listing: an optional import-path-qualified prefix ending at the
// last `.`/`·` (which may contain `-`), followed by a hyphen-free name.
const a64SlotNamePat = `[A-Za-z_.·~](?:[A-Za-z0-9_./·~\-]*[.·])?[A-Za-z0-9_·~]*`

var (
	// arm64 numeric branch: `B<cond>\t<off>` / `JMP\t<off>`. gc prints
	// conditional branches as BEQ/BNE/BLT/BHI/... and unconditional as
	// JMP. The stack-check branch is BLS.
	a64BranchRe = regexp.MustCompile(`^(B[A-Z]+|JMP|CBZ|CBNZ|CBZW|CBNZW|TBZ|TBNZ)\t(.*\b)(\d+)$`)
	a64CallRe   = regexp.MustCompile(`^CALL\t([^\s(]+)\(SB\)$`)
	// Jump table: `MOVD\t$pkg.fn.jumpN(SB), R0` then `MOVD\t(R0)(Ri<<3), R27`
	// then `JMP\t(R27)`.
	a64JtLeaqRe = regexp.MustCompile(`^MOVD\t\$([^\s(]+\.jump\d+)\(SB\), (R[0-9]+)$`)
	a64JtLdrRe  = regexp.MustCompile(`^MOVD\t\((R[0-9]+)\)\((R[0-9]+)<<3\), (R[0-9]+)$`)
	a64JtJmpRe  = regexp.MustCompile(`^JMP\t\((R[0-9]+)\)$`)
	// Load of a type descriptor's address.
	a64TypeRe = regexp.MustCompile(`^MOVD\t\$?type:(.+)\(SB\), (R[0-9]+)$`)
	// Float const rodata: `FMOVS\t$f32.<bits>(SB), Fn` / FMOVD f64.
	a64FconstRe = regexp.MustCompile(`\$f(32|64)\.([0-9a-f]+)\(SB\)`)
	// Named frame slot: `pkg.name<+->N(SP)` or `pkg.name(SP)`. gc's
	// local names include import paths and autotmp tildes
	// (`pkg.~408(SP)`), so the char class covers `~` too. The import
	// path may contain `-` (`example.com/hy-phen/mod.x-8(SP)`), but
	// arm64 also writes negative virtual-SP offsets with `-`, so `-`
	// is only accepted inside the path part that ends at the final
	// `.`/`·` separator; the name after it never contains `-`, which
	// keeps the offset group bound to the trailing `[+-]N`.
	a64NamedSlotRe = regexp.MustCompile(a64SlotNamePat + `(?:([+\-]\d+))?\(SP\)`)
	// FP-relative arg reference: `pkg.name(FP)` / `pkg.name+N(FP)`.
	a64FPRe = regexp.MustCompile(a64SlotNamePat + `(?:([+\-]\d+))?\(FP\)`)
	// Hardware-SP reference with a plain numeric offset, `N(RSP)`, that
	// is stored to. gc emits these for ABIInternal outgoing stack-args it
	// spills below a call (e.g. `MOVW R16, 8(RSP)`); base+index memory ops
	// like `(R4)(R20)` never contain `(RSP)` so this only matches real SP
	// slots. A load, of a result of a call, ends in its register.
	a64HWSPRe = regexp.MustCompile(`, (\d+)\(RSP\)$`)
	// runtime symbol (call or data).
	a64RuntimeRe = regexp.MustCompile(`\bruntime\.([A-Za-z0-9_]+)\(SB\)`)
)

// TransformARM64 rewrites one captured arm64 ABIInternal function into
// a shippable ABI0 .s body, mirroring the amd64 Transform: strip the
// captured prologue/epilogue/stacksplit and regenerate them from the
// declared frame; load FP args into ABIInternal registers at entry;
// marshal every internal CALL to the ABI0 stack convention; rewrite
// jump tables, float constants, runtime calls, and branch labels.
func TransformARM64(fn *Fn, opts TransformOptions) (string, error) {
	// DUFFZERO/DUFFCOPY cannot be hand-assembled (see errUnsupportedDuff);
	// such functions are routed to their pure fallback by Build.
	if hasDuffPseudo(fn.Insns) {
		return "", errUnsupportedDuff
	}
	var meat []Insn
	for _, in := range fn.Insns {
		if strings.HasPrefix(in.Text, "FUNCDATA") || strings.HasPrefix(in.Text, "PCDATA") {
			continue
		}
		meat = append(meat, in)
	}
	insns, err := a64StripPrologueEpilogue(meat)
	if err != nil {
		return "", fmt.Errorf("%s: %w", fn.Name, err)
	}

	resolveCallee := func(sym string) ([]ArgKind, bool, ArgKind, string, bool) {
		if params, hasRes, res, localSym, ok := opts.CalleeSig(sym); ok {
			return params, hasRes, res, localSym, true
		}
		if rm, ok := runtimeMarshalled[sym]; ok {
			return rm.params, rm.hasRes, rm.res, a64RuntimeRe.ReplaceAllString(sym+"(SB)", "runtime·$1"), true
		}
		return nil, false, 0, "", false
	}
	fnResultReg := ""
	if opts.HasResult {
		if _, r0 := assignARM64(nil, true, opts.Result); r0 != nil {
			fnResultReg = r0.Reg
		}
	}
	insns = a64F16Peephole(insns, resolveCallee, fnResultReg)

	// Outgoing ABI0 argument scratch: max over marshalled callees.
	maxOut := 0
	for _, in := range insns {
		if m := a64CallRe.FindStringSubmatch(in.Text); m != nil {
			if params, hasRes, res, _, ok := resolveCallee(m[1]); ok {
				if sz := abi0ArgSize(params, hasRes, res); sz > maxOut {
					maxOut = sz
				}
			}
		}
	}
	maxOut = (maxOut + 15) &^ 15 // 16-align the outgoing ABI0 area

	// Frame = gc's local frame + outgoing ABI0 scratch. Virtual-SP
	// locals are top-relative, so growing the frame by maxOut re-homes
	// them above the hardware-RSP outgoing area (0..maxOut) without any
	// per-operand shift. `local` is passed to a64RewriteSlots only for
	// signature symmetry with the amd64 path (unused).
	// gc's reported frame INCLUDES the 16-byte saved FP/LR pair, but a
	// hand-written arm64 TEXT $F is EXCLUSIVE of it (the assembler adds
	// the STP save on top). So the local size is fn.FrameSize-16;
	// declared frame = locals + outgoing scratch.
	local := fn.FrameSize
	if local >= 16 {
		local -= 16
	}
	// Frame layout (low→high): [0:saved LR][8:outgoing ABI0 args
	// (maxOut)][8+maxOut:locals][top:saved FP]. Declared frame excludes
	// the FP/LR pair (the assembler adds it), so = 8 + maxOut + locals.
	frame := (8 + maxOut + local + 15) &^ 15

	var b strings.Builder
	abi0Args := abi0ArgSize(opts.Params, opts.HasResult, opts.Result)
	fmt.Fprintf(&b, "TEXT ·%s(SB), $%d-%d\n", opts.SymName, frame, abi0Args)
	b.WriteString("\tNO_LOCAL_POINTERS\n")

	args, res := assignARM64(opts.Params, opts.HasResult, opts.Result)
	for i, a := range args {
		if a.Reg == "" {
			return "", fmt.Errorf("gcasm arm64: param %d exceeds ABIInternal registers (pure fallback)", i)
		}
		fmt.Fprintf(&b, "\t%s %s+%d(FP), %s\n", loadForARM64(a.Kind), opts.argName(i), a.StackOf, a.Reg)
	}

	jtSites, err := a64FindJumpTables(fn.Name, insns, opts.Datas, opts.JT != nil)
	if err != nil {
		return "", fmt.Errorf("%s: %w", fn.Name, err)
	}

	pool := opts.Consts
	ownPool := false
	if pool == nil {
		pool = &ConstPool{}
		ownPool = true
	}
	pkgPrefix := fn.Name[:strings.LastIndex(fn.Name, ".")+1]
	pkgSymRe, err := regexp.Compile(regexp.QuoteMeta(pkgPrefix) + `([A-Za-z_][A-Za-z0-9_]*)((?:[+\-]\d+)?\(SB\))`)
	if err != nil {
		return "", err
	}

	// Branch targets.
	targets := map[int]bool{}
	for _, in := range insns {
		if m := a64BranchRe.FindStringSubmatch(in.Text); m != nil {
			var t int
			if _, err := fmt.Sscanf(m[3], "%d", &t); err == nil {
				targets[t] = true
			}
		}
	}
	for _, site := range jtSites {
		for _, r := range site.runs {
			targets[r.target] = true
		}
	}
	jtTargets := map[int]bool{}
	for _, site := range jtSites {
		for _, r := range site.runs {
			jtTargets[r.target] = true
		}
	}
	// The out-of-bounds traps (memtrap.go): branches to them go to the
	// function's stub, so their own offsets get no label.
	oob := findMemTraps(insns, memTrapARM64, func(txt string) (int, bool) {
		m := a64BranchRe.FindStringSubmatch(txt)
		if m == nil {
			return 0, false
		}
		var t int
		if _, err := fmt.Sscanf(m[3], "%d", &t); err != nil {
			return 0, false
		}
		return t, true
	}, jtTargets)
	for off := range oob.starts {
		// A jump table names its targets by their own labels: a trap it
		// reaches keeps its label, and is a jump to the stub there.
		if !jtTargets[off] {
			delete(targets, off)
		}
	}
	targetList := make([]int, 0, len(targets))
	for off := range targets {
		targetList = append(targetList, off)
	}
	sort.Ints(targetList)
	labels := newBranchLabels(targetList)
	tptr := 0
	// emitPending reports whether it wrote a label: the instruction after
	// one is reached whatever came before it.
	emitPending := func(upTo int) bool {
		wrote := false
		for tptr < len(targetList) && targetList[tptr] <= upTo {
			fmt.Fprintf(&b, "%s:\n", labels[targetList[tptr]])
			tptr++
			wrote = true
		}
		return wrote
	}
	// entry: no instruction other than an argument's store into its own
	// slot has been written yet, and no label (see argSpills).
	entry := true
	spills := argSpills(args, opts, storeForARM64)

	// trapCallee, once set, marks that at least one memory splice
	// branched to the shared out-of-bounds stub, emitted after the body.
	trapCallee := ""
	// memTrap: a branch or jump goes to the out-of-bounds stub. ends: the
	// instruction emitted last never falls into the next one.
	memTrap, ends := false, false
	indirectArgs := indirectStackArgs(insns)
	for idx := 0; idx < len(insns); idx++ {
		in := insns[idx]
		if emitPending(in.Off) {
			ends = false
			entry = false
		}
		fell := !ends
		if !isListingData(in.Text) {
			ends = false
		}
		if last, ok := oob.last[idx]; ok {
			entry = false
			// A label inside the block (a jump table names the call past
			// its padding) stands before the jump to the stub.
			if emitPending(insns[last].Off) {
				fell = true
			}
			if fell {
				fmt.Fprintf(&b, "\tJMP %s\n", memTrapLabel)
				memTrap = true
			}
			ends = true
			idx = last
			continue
		}
		if site, ok := jtSites[idx]; ok {
			entry = false
			if opts.JT != nil {
				a64EmitJumpPad(&b, opts.JT, opts.SymName, site, in.Off, labels)
			} else {
				a64EmitJumpTree(&b, site, in.Off, labels)
			}
			idx = site.jmpIdx
			continue
		}
		if isInlineMark(insns, idx, nopARM64) || in.Text == "NOP" || a64JtLeaqRe.MatchString(in.Text) {
			// gc's NOP assembles to no bytes. The load of a table's
			// address outside the sites is unused (requireOwnLoads).
			ends = !fell
			continue
		}
		txt := in.Text
		if !isListingData(txt) {
			ends = strings.HasPrefix(txt, "JMP\t") || strings.HasPrefix(txt, "RET")
		}
		// Numeric branch → label.
		if m := a64BranchRe.FindStringSubmatch(txt); m != nil {
			var t int
			if _, err := fmt.Sscanf(m[3], "%d", &t); err == nil && oob.starts[t] {
				txt = m[1] + "\t" + m[2] + memTrapLabel
				memTrap = true
			} else if lbl, ok := labels[t]; err == nil && ok {
				txt = m[1] + "\t" + m[2] + lbl
			} else {
				return "", fmt.Errorf("%s: branch %q at +%d names no label", fn.Name, txt, in.Off)
			}
		}
		if !indirectArgs[idx] {
			txt = a64RewriteSlots(txt, local, maxOut, args, opts)
		}
		if entry && spills[txt] {
			continue
		}
		if !isListingData(txt) {
			entry = false
		}
		if m := a64CallRe.FindStringSubmatch(txt); m != nil {
			// Pair-form SIMD calls splice BEFORE callee resolution:
			// their two-result signatures have no marshalling, by the
			// simdPairOps contract. See simdsplice_pair_a64.go.
			if pop, addr64, isPair := a64SplicePairOp(m[1]); isPair {
				var spliced, wantsTrap bool
				var perr error
				if lp, isLoop := opts.FusedLoops["simd_p_"+pop]; isLoop && !addr64 {
					var fbuf strings.Builder
					spliced, wantsTrap, perr = a64SpliceLoop(&fbuf, lp, pool, opts.ModOffsets, fmt.Sprintf("%d", in.Off), opts.PortableSIMD)
					if errors.Is(perr, errFusedCapacity) {
						// Over-budget signature: keep the helper CALL —
						// the captured helper body is always correct.
						spliced, perr = false, nil
					}
					if spliced {
						b.WriteString(fbuf.String())
					}
				} else if tree, isFused := opts.FusedSimd["simd_p_"+pop]; isFused && !addr64 {
					var fbuf strings.Builder
					spliced, wantsTrap, perr = a64SpliceFused(&fbuf, tree, pool, opts.ModOffsets, opts.PortableSIMD)
					if errors.Is(perr, errFusedCapacity) {
						spliced, perr = false, nil
					}
					if spliced {
						b.WriteString(fbuf.String())
					}
				} else {
					spliced, wantsTrap, perr = a64SplicePair(&b, pop, addr64, pool, opts.ModOffsets)
				}
				if perr != nil {
					return "", fmt.Errorf("%s at +%d: %w", m[1], in.Off, perr)
				}
				if spliced {
					if wantsTrap && trapCallee == "" {
						trapSym := m[1][:strings.LastIndex(m[1], ".")+1] + "Wasm_trap_simd_oob"
						if strings.Contains(m[1], ".simd_") {
							trapSym = m[1][:strings.LastIndex(m[1], ".")+1] + "wasm_trap_simd_oob"
						}
						if _, _, _, localSym, ok := resolveCallee(trapSym); ok {
							trapCallee = localSym
						} else {
							return "", fmt.Errorf("simd mem splice: cannot resolve %s", trapSym)
						}
					}
					if opts.SpliceStats != nil {
						opts.SpliceStats.Spliced++
					}
					continue
				}
			}
			if params, hasRes, res2, localSym, ok := resolveCallee(m[1]); ok {
				// arm64 ABI0 outgoing args start at RSP+8 (RSP+0 holds
				// the saved LR), so every marshalled slot is offset +8.
				cargs, cres := assignARM64(params, hasRes, res2)
				if hasRes {
					// A result on the stack goes where gc has it, not
					// maxOut above, as the callee of an indirect call
					// leaves it: the loads are the same for both.
					cres.SeqOf -= maxOut
				}
				// A SIMD helper call is spliced inline instead of
				// marshalled: the op body replaces the call entirely.
				// See simdsplice_a64.go.
				if _, _, isSimd := simdSpliceOp(m[1]); isSimd {
					if ok, wantsTrap := a64SpliceSimd(&b, m[1], cargs, cres, hasRes, 8+maxOut, pool, opts.ModOffsets); ok {
						if wantsTrap && trapCallee == "" {
							// Resolve the oob trap through the same
							// package the helper lives in; the stub is
							// emitted after the last instruction.
							trapSym := m[1][:strings.LastIndex(m[1], ".")+1] + "Wasm_trap_simd_oob"
							if strings.Contains(m[1], ".simd_") {
								trapSym = m[1][:strings.LastIndex(m[1], ".")+1] + "wasm_trap_simd_oob"
							}
							if _, _, _, localSym, ok := resolveCallee(trapSym); ok {
								trapCallee = localSym
							} else {
								return "", fmt.Errorf("simd mem splice: cannot resolve %s", trapSym)
							}
						}
						if opts.SpliceStats != nil {
							opts.SpliceStats.Spliced++
						}
						continue
					}
					if opts.SpliceStats != nil {
						opts.SpliceStats.Kept++
					}
				}
				// Software fp32→fp16 conversion: this helper is only
				// injected where the SSA idiom pass proved the NaN
				// case is handled by a surrounding branch, so the
				// whole marshalled call collapses to one native
				// convert. Writing the H view zeroes the rest of the
				// vector register, so the S-view move reads the
				// zero-extended binary16 bits.
				if a64F16CvtOp(m[1]) && hasRes && len(cargs) == 1 &&
					cargs[0].Reg != "" && cres.Reg != "" {
					fmt.Fprintf(&b, "\tFCVTSH %s, %s\n", cargs[0].Reg, cargs[0].Reg)
					fmt.Fprintf(&b, "\tFMOVS %s, %s\n", cargs[0].Reg, cres.Reg)
					continue
				}
				// Wasm integer division: the marshalled helper call
				// (spill args, ABI0 wrapper, reload result) costs tens of
				// cycles for a one-instruction operation. Emit the divide
				// inline and keep the helper call as the slow path for
				// the inputs that need the trap checks (divisor 0, and
				// -1 for the signed overflow case). Kernel index math hits
				// the fast path essentially always.
				divSpliced := false
				if dk, isDiv := a64DivOp(m[1]); isDiv && hasRes &&
					len(cargs) == 2 && cargs[0].Reg != "" && cargs[1].Reg != "" && cres.Reg != "" {
					site := strconv.Itoa(in.Off)
					x, y := cargs[0].Reg, cargs[1].Reg
					cbz, cmn, div := "CBZW", "CMNW", "UDIVW"
					if dk.wide {
						cbz, cmn, div = "CBZ", "CMN", "UDIV"
					}
					fmt.Fprintf(&b, "\t%s %s, gcasmdivs%s\n", cbz, y, site)
					if dk.signed {
						div = "SDIVW"
						if dk.wide {
							div = "SDIV"
						}
						fmt.Fprintf(&b, "\t%s $1, %s\n", cmn, y)
						fmt.Fprintf(&b, "\tBEQ gcasmdivs%s\n", site)
					}
					fmt.Fprintf(&b, "\t%s %s, %s, %s\n", div, y, x, cres.Reg)
					fmt.Fprintf(&b, "\tB gcasmdivd%s\n", site)
					fmt.Fprintf(&b, "gcasmdivs%s:\n", site)
					divSpliced = true
				}
				for k := 0; k < len(cargs); k++ {
					ca := cargs[k]
					if ca.Kind == ArgV128 {
						fmt.Fprintf(&b, "\tMOVD %d(RSP), R27\n", ca.SeqOf+8+maxOut)
						fmt.Fprintf(&b, "\tMOVD R27, %d(RSP)\n", ca.StackOf+8)
						fmt.Fprintf(&b, "\tMOVD %d(RSP), R27\n", ca.SeqOf+8+maxOut+8)
						fmt.Fprintf(&b, "\tMOVD R27, %d(RSP)\n", ca.StackOf+8+8)
						continue
					}
					if k+1 < len(cargs) {
						if pair, ok := a64StorePair(ca, cargs[k+1], 8); ok {
							fmt.Fprintf(&b, "\t%s (%s, %s), %d(RSP)\n", pair, ca.Reg, cargs[k+1].Reg, ca.StackOf+8)
							k++
							continue
						}
					}
					if ca.Reg != "" {
						fmt.Fprintf(&b, "\t%s %s, %d(RSP)\n", storeForARM64(ca.Kind), ca.Reg, ca.StackOf+8)
						continue
					}
					mov := "MOVD"
					if ca.Kind == ArgI32 || ca.Kind == ArgU32 || ca.Kind == ArgF32 {
						mov = "MOVW"
					}
					fmt.Fprintf(&b, "\t%s %d(RSP), R27\n", mov, ca.SeqOf+8+maxOut)
					fmt.Fprintf(&b, "\t%s R27, %d(RSP)\n", mov, ca.StackOf+8)
				}
				fmt.Fprintf(&b, "\tCALL %s(SB)\n", localSym)
				if hasRes {
					if cres.Kind == ArgV128 {
						fmt.Fprintf(&b, "\tMOVD %d(RSP), R27\n", cres.StackOf+8)
						fmt.Fprintf(&b, "\tMOVD R27, %d(RSP)\n", cres.SeqOf+8+maxOut)
						fmt.Fprintf(&b, "\tMOVD %d(RSP), R27\n", cres.StackOf+8+8)
						fmt.Fprintf(&b, "\tMOVD R27, %d(RSP)\n", cres.SeqOf+8+maxOut+8)
					} else {
						fmt.Fprintf(&b, "\t%s %d(RSP), %s\n", loadForARM64(cres.Kind), cres.StackOf+8, cres.Reg)
					}
				}
				if divSpliced {
					fmt.Fprintf(&b, "gcasmdivd%d:\n", in.Off)
				}
				continue
			}
			if strings.HasPrefix(m[1], "runtime.") {
				if trap, ok := runtimeCallRewrites[m[1]]; ok {
					txt = "CALL\t" + trap.callName(opts.Macros) + "(SB)"
				} else if runtimeAsmCallees[m[1]] {
					txt = a64RuntimeRe.ReplaceAllString(txt, "runtime·$1(SB)")
				} else {
					return "", fmt.Errorf("unhandled runtime call %q at +%d", m[1], in.Off)
				}
			} else {
				return "", fmt.Errorf("unmarshalled direct call %q at +%d", m[1], in.Off)
			}
		}
		// gc static-temp rodata (see the amd64 twin).
		if strings.Contains(txt, "..stmp_") {
			var serr error
			if txt, serr = rewriteStmpRefs(txt, opts.Datas, pool); serr != nil {
				return "", fmt.Errorf("%w at +%d", serr, in.Off)
			}
		}
		// Type descriptor loads.
		if strings.Contains(txt, "type:") {
			m := a64TypeRe.FindStringSubmatch(txt)
			if m == nil {
				return "", fmt.Errorf("unhandled type-descriptor operand %q at +%d", txt, in.Off)
			}
			if opts.Types == nil {
				return "", fmt.Errorf("type reference %q at +%d with no TypeTable", m[1], in.Off)
			}
			txt = fmt.Sprintf("MOVD\t%s(SB), %s", opts.typeVarName(m[1]), m[2])
		}
		// Float constants.
		txt = a64FconstRe.ReplaceAllStringFunc(txt, func(m string) string {
			sub := a64FconstRe.FindStringSubmatch(m)
			return "·" + pool.add(sub[1], sub[2]) + "(SB)"
		})
		// runtime data operands.
		txt = a64RuntimeRe.ReplaceAllStringFunc(txt, func(s string) string {
			return runtimeDataName(opts.Macros, a64RuntimeRe.FindStringSubmatch(s)[1]) + "(SB)"
		})
		// In-package symbol operands.
		txt = pkgSymRe.ReplaceAllString(txt, "·$1$2")
		if strings.HasPrefix(txt, "RET") && opts.HasResult {
			fmt.Fprintf(&b, "\t%s %s, %s+%d(FP)\n", storeForARM64(res.Kind), res.Reg, opts.resName(), res.StackOf)
		}
		fmt.Fprintf(&b, "\t%s\n", txt)
	}
	if tptr < len(targetList) {
		return "", fmt.Errorf("branch target +%d beyond last surviving instruction", targetList[tptr])
	}
	if trapCallee != "" {
		// The shared out-of-bounds stub. The trap helper panics, so
		// control never returns; the RET only satisfies the assembler.
		fmt.Fprintf(&b, "%s:\n", a64SimdMemTrapLabel)
		fmt.Fprintf(&b, "\tCALL %s(SB)\n", trapCallee)
		b.WriteString("\tRET\n")
	}
	if memTrap {
		// The stub of the out-of-bounds traps (memtrap.go), likewise.
		fmt.Fprintf(&b, "%s:\n\tCALL %s(SB)\n\tRET\n", memTrapLabel, trapMemoryOOB.callName(opts.Macros))
	}
	if ownPool && len(pool.names) > 0 {
		b.WriteString("\n")
		b.WriteString(pool.Emit())
	}
	// Forward v128 values across the stack slots gc still routes them
	// through — see simdforward_a64.go. A body with no FMOVQ has no
	// v128 traffic and skips the pass outright.
	body := b.String()
	if strings.Contains(body, "FMOVQ") {
		body = a64ForwardSimdSlots(body)
		body = a64DeadArgStores(body)
	}
	// Pair-form splices: drop GPR→V rebuilds of values the V register
	// still holds. See simdforward_pair_a64.go.
	if strings.Contains(body, "// fmov d") {
		body = a64ForwardPairTransfers(body)
	}
	body = a64GuardLeafLR(body, frame)
	return body, nil
}

// a64GuardLeafLR protects the link register in call-free bodies. Under
// register pressure gc allocates R30 as an ordinary scratch (its own
// prologue saved LR, which the transform strips). The Go assembler
// reloads LR at RET only for bodies that contain a CALL; a fully
// spliced body is a leaf to the assembler, so a clobbered R30 becomes
// the return target — a jump into data. Give such bodies an explicit
// LR spill slot: save on entry, reload before every RET.
func a64GuardLeafLR(body string, frame int) string {
	if strings.Contains(body, "\tCALL\t") || strings.Contains(body, "\tCALL ") {
		return body
	}
	clobbers := false
	for _, l := range strings.Split(body, "\n") {
		if a64WritesR30(l) {
			clobbers = true
			break
		}
	}
	if !clobbers {
		return body
	}
	slot := frame
	lines := strings.Split(body, "\n")
	var out []string
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "TEXT ") {
			// Grow the declared frame by one aligned slot for the LR
			// save; existing offsets are below it and stay put.
			l = a64FrameRe.ReplaceAllString(l, fmt.Sprintf("$$%d-", frame+16))
			out = append(out, l)
			continue
		}
		if strings.HasPrefix(t, "NO_LOCAL_POINTERS") {
			out = append(out, l, fmt.Sprintf("\tMOVD R30, %d(RSP)", slot))
			continue
		}
		if strings.HasPrefix(t, "RET") {
			out = append(out, fmt.Sprintf("\tMOVD %d(RSP), R30", slot), l)
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

// a64FrameRe matches the declared frame size in a TEXT line.
var a64FrameRe = regexp.MustCompile(`\$\d+-`)

// a64WritesR30 reports whether an instruction line writes R30 (final
// destination operand, or an LDP destination pair member).
func a64WritesR30(l string) bool {
	t := strings.TrimSpace(l)
	if t == "" || strings.HasPrefix(t, "//") || strings.HasPrefix(t, "TEXT") {
		return false
	}
	if strings.HasSuffix(t, ", R30") {
		return strings.Contains(t, "\t") // an instruction, not a label
	}
	if strings.HasPrefix(t, "LDP") && (strings.Contains(t, ", R30)") || strings.Contains(t, "(R30,")) {
		return true
	}
	return false
}

// a64RewriteSlots rewrites arm64 stack operands. arm64 addresses locals
// via the VIRTUAL SP pseudo-register (offsets measured DOWN from the
// frame top, e.g. `buf-1024(SP)`) — unlike amd64's hardware-RSP
// low-address offsets. Growing the frame by the outgoing-scratch area
// automatically re-homes virtual-SP locals (their top-relative offsets
// are unchanged), so local offsets are NOT shifted; only the symbol
// name is stripped, keeping the virtual `(SP)`. Incoming args stay
// `(FP)`. The marshalled outgoing args are written separately at
// hardware `N(RSP)` (0..maxOut, frame bottom).
func a64RewriteSlots(txt string, local, delta int, args []RegAssignment, opts TransformOptions) string {
	txt = a64FPRe.ReplaceAllStringFunc(txt, func(m string) string {
		sub := a64FPRe.FindStringSubmatch(m)
		off := 0
		if sub[1] != "" {
			if _, err := fmt.Sscanf(sub[1], "%d", &off); err != nil {
				return m
			}
		}
		for i, a := range args {
			if a.StackOf == off {
				return fmt.Sprintf("%s+%d(FP)", opts.argName(i), off)
			}
		}
		return fmt.Sprintf("%s+%d(FP)", opts.resName(), off)
	})
	// Hardware-SP outgoing-arg stores. gc places ABIInternal
	// stack-spilled outgoing args at hardware `N(RSP)` in the low frame
	// (the first at 8(RSP): RSP+0 holds the saved LR). Our regenerated
	// frame reserves [8, 8+delta) for OUR ABI0 outgoing scratch, so
	// shift gc's stores up by delta to sit above it — this makes them
	// land exactly where the call marshaller re-reads the
	// spilled arg (`SeqOf+8+delta`). Must run BEFORE the named-slot pass
	// below, which itself emits `(RSP)` operands that must not be
	// re-shifted. Mirrors the amd64 `n+delta` shift in rewriteSPOffsets.
	// The stores of indirectStackArgs do not come here.
	txt = a64HWSPRe.ReplaceAllStringFunc(txt, func(m string) string {
		sub := a64HWSPRe.FindStringSubmatch(m)
		var n int
		if _, err := fmt.Sscanf(sub[1], "%d", &n); err != nil {
			return m
		}
		return fmt.Sprintf(", %d(RSP)", n+delta)
	})
	// Virtual-SP local → HARDWARE RSP offset. gc addresses locals via
	// the virtual SP (top-of-frame relative, negative offsets), whose
	// placement for hand-written asm differs systematically from
	// gc-generated code. Convert to an absolute hardware offset:
	// hw = virtualOff + local + delta, which lands the local above the
	// outgoing scratch [0,delta) and below the saved FP/LR pair (the
	// declared frame is local+delta, and the assembler saves FP/LR at
	// [frame, frame+16)).
	txt = a64NamedSlotRe.ReplaceAllStringFunc(txt, func(m string) string {
		sub := a64NamedSlotRe.FindStringSubmatch(m)
		off := 0
		if sub[1] != "" {
			if _, err := fmt.Sscanf(sub[1], "%d", &off); err != nil {
				return m
			}
		}
		return fmt.Sprintf("%d(RSP)", off+local+8+delta)
	})
	return txt
}

// indirectStackArgs returns the instructions of insns that store an argument
// of an indirect call on the stack. Such a call is made as gc makes it, not
// marshalled, so its callee reads the arguments where gc puts them: in what is
// our outgoing scratch, which holds nothing between the marshalled calls. gc
// stores the arguments of a call after the call before it.
func indirectStackArgs(insns []Insn) map[int]bool {
	args := map[int]bool{}
	var stores []int // since the last call
	for i, in := range insns {
		switch {
		case strings.HasPrefix(in.Text, "CALL\t"):
			if indirectCallRe.MatchString(in.Text) {
				for _, s := range stores {
					args[s] = true
				}
			}
			stores = nil
		case strings.HasSuffix(in.Text, "(RSP)"): // a load ends in its register
			stores = append(stores, i)
		}
	}
	return args
}

// a64StorePair returns the store-pair instruction that writes the registers
// of two arguments, lo and the one after it, into their ABI0 slots at base
// plus their StackOf: the same bytes as the two single stores, with one
// instruction. ok is false unless both are in registers of one width class,
// hi's slot follows lo's, and lo's offset is one the instruction encodes (a
// multiple of the width, at most 63 of them).
func a64StorePair(lo, hi RegAssignment, base int) (pair string, ok bool) {
	if lo.Reg == "" || hi.Reg == "" || lo.Kind == ArgV128 || hi.Kind == ArgV128 {
		return "", false
	}
	store := storeForARM64(lo.Kind)
	if storeForARM64(hi.Kind) != store {
		return "", false
	}
	size := 8
	switch store {
	case "MOVD":
		pair = "STP"
	case "MOVW":
		pair, size = "STPW", 4
	case "FMOVD":
		pair = "FSTPD"
	case "FMOVS":
		pair, size = "FSTPS", 4
	default:
		return "", false
	}
	off := base + lo.StackOf
	if hi.StackOf != lo.StackOf+size || off%size != 0 || off < 0 || off > 63*size {
		return "", false
	}
	return pair, true
}

// a64DivKind describes an inlineable wasm integer division helper.
type a64DivKind struct {
	signed bool
	wide   bool
}

// a64DivOp matches the base-package division helpers whose calls the
// transform inlines with a fast sdiv/udiv path (see the call site).
// Remainder ops stay marshalled: they never show up hot.
func a64DivOp(sym string) (a64DivKind, bool) {
	i := strings.LastIndex(sym, ".")
	if i < 0 || !strings.HasSuffix(sym[:i], "/base") && !strings.HasSuffix(sym[:i], ".base") {
		return a64DivKind{}, false
	}
	switch sym[i+1:] {
	case "I32_div_s":
		return a64DivKind{signed: true}, true
	case "I64_div_s":
		return a64DivKind{signed: true, wide: true}, true
	case "I32_div_u":
		return a64DivKind{}, true
	case "I64_div_u":
		return a64DivKind{wide: true}, true
	}
	return a64DivKind{}, false
}

// a64F16CvtOp matches the base-package fp32→fp16 conversion helper
// whose call the transform replaces entirely with a native FCVT (see
// the call site). The helper's NaN convention differs from FCVT's
// payload propagation, but every injection site guards NaN out before
// the call, so the fast path is bit-exact where its result is live.
func a64F16CvtOp(sym string) bool {
	i := strings.LastIndex(sym, ".")
	if i < 0 || !strings.HasSuffix(sym[:i], "/base") && !strings.HasSuffix(sym[:i], ".base") {
		return false
	}
	return sym[i+1:] == "F32_to_f16_bits"
}
