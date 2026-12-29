package gcasm

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// dropDeadTableLoads returns insns, an amd64 listing, with the jump-table
// LEAQs whose register nothing reads replaced by NOPs. gc (seen with
// go1.27.5) leaves such a load where the register allocator has
// rematerialized a table's address on an edge that does not dispatch:
//
//	LEAQ F.jump1(SB), R9
//	MOVQ x+184(SP), R11
//	MOVQ y+192(SP), R9
//
// It is no dispatch, and the table's symbol does not exist in hand-written
// asm, so the load must go. A load that neither dispatches nor is provably
// dead stays, and findJumpTables refuses it.
//
// The NOP keeps the offset, which a branch may name.
func dropDeadTableLoads(insns []Insn, resolve func(string) ([]ArgKind, bool, ArgKind, string, bool)) []Insn {
	return dropTableLoads(insns, jtLeaqRe, func(next, reg string) bool {
		m := jtJmpRe.FindStringSubmatch(next)
		return m != nil && m[1] == reg
	}, func(i int, reg string) bool {
		return regDeadAfter(insns, i, reg, resolve)
	})
}

// a64DropDeadTableLoads is dropDeadTableLoads for arm64, where the load is
// `MOVD $table(SB), Rb`.
func a64DropDeadTableLoads(insns []Insn, resolve func(string) ([]ArgKind, bool, ArgKind, string, bool), resultReg string) []Insn {
	return dropTableLoads(insns, a64JtLeaqRe, func(next, reg string) bool {
		m := a64JtLdrRe.FindStringSubmatch(next)
		return m != nil && m[1] == reg
	}, func(i int, reg string) bool {
		return f16DeadAfter(insns, i, reg, resolve, resultReg)
	})
}

// dropTableLoads replaces by a NOP each instruction load matches (its
// second group is the register) that dispatches does not find used by the
// next instruction and dead reports dead. insns itself is left as it is.
func dropTableLoads(insns []Insn, load *regexp.Regexp, dispatches func(next, reg string) bool, dead func(i int, reg string) bool) []Insn {
	out := insns
	for i, in := range insns {
		m := load.FindStringSubmatch(in.Text)
		if m == nil {
			continue
		}
		j := i + 1
		for j < len(insns) && insns[j].Text == "NOP" {
			j++
		}
		if j < len(insns) && dispatches(insns[j].Text, m[2]) || !dead(i, m[2]) {
			continue
		}
		if &out[0] == &insns[0] {
			out = slices.Clone(insns)
		}
		out[i].Text = "NOP"
	}
	return out
}

var (
	// regOverwriteRe matches the amd64 instructions that set the whole of
	// their last operand from the others.
	regOverwriteRe = regexp.MustCompile(`^(?:MOV[LQ]|LEA[LQ]|MOV[BW][LQ][SZ]X|MOVLQ[SZ]X)\t(.*), ([A-Z][A-Z0-9]*)$`)
	// regExplicitRe matches the amd64 instructions known to use no general
	// register but those their operands name. String instructions,
	// divisions, multiplications of one operand and the like are not among
	// them.
	regExplicitRe = regexp.MustCompile(`^(?:MOV[A-Z0-9]*|LEA[LQ]|(?:ADD|SUB|ADC|SBB|AND|OR|XOR|CMP|TEST|INC|DEC|NEG|NOT|SHL|SHR|SAR|ROL|ROR|BT|BTS|BTR|BSR|BSF|POPCNT|LZCNT|TZCNT)[BWLQ]|SET[A-Z]+|CMOV[A-Z]+)\t|^IMUL3?[LQ]\t.*,`)
)

// regDeadAfter reports whether no path from insns[from] reads the general
// register reg before it is overwritten or the function ends. It is
// conservative: whatever it does not know counts as a read.
func regDeadAfter(insns []Insn, from int, reg string, resolve func(string) ([]ArgKind, bool, ArgKind, string, bool)) bool {
	index := make(map[int]int, len(insns))
	for i, in := range insns {
		if _, ok := index[in.Off]; !ok {
			index[in.Off] = i
		}
	}
	visited := map[int]bool{}
	work := []int{from + 1}
	for len(work) > 0 {
		i := work[len(work)-1]
		work = work[:len(work)-1]
		if i >= len(insns) {
			return false
		}
		if visited[i] {
			continue
		}
		visited[i] = true
		txt := insns[i].Text
		switch {
		case txt == "NOP" || txt == nopAMD64 || isListingData(txt):
			work = append(work, i+1)
			continue
		case txt == memTrapCall:
			if reg == "AX" || reg == "BX" {
				return false // the panic's argument
			}
			continue // does not return
		case strings.HasPrefix(txt, "RET"):
			continue // a table's address is no result
		}
		if m := branchNumRe.FindStringSubmatch(txt); m != nil {
			off, err := strconv.Atoi(m[2])
			if err != nil {
				return false
			}
			target, ok := index[off]
			if !ok {
				return false
			}
			work = append(work, target)
			if m[1] != "JMP" {
				work = append(work, i+1)
			}
			continue
		}
		if m := callRe.FindStringSubmatch(txt); m != nil {
			params, hasRes, res, _, ok := resolve(m[1])
			if !ok {
				return false
			}
			args, _, err := AssignABIInternal(params, hasRes, res)
			if err != nil || slices.ContainsFunc(args, func(a RegAssignment) bool { return a.Reg == reg }) {
				return false
			}
			continue // every register is the callee's to overwrite
		}
		if m := regOverwriteRe.FindStringSubmatch(txt); m != nil && m[2] == reg && !namesReg(m[1], reg) {
			continue
		}
		if !regExplicitRe.MatchString(txt) || namesReg(txt, reg) {
			return false
		}
		work = append(work, i+1)
	}
	return true
}

// namesReg reports whether txt names the amd64 general register reg, or a
// byte of it (AL and AH of AX, SIB of SI, R9B of R9).
func namesReg(txt, reg string) bool {
	names := []string{reg, reg + "B"}
	if len(reg) == 2 && reg[1] == 'X' {
		names = []string{reg, reg[:1] + "L", reg[:1] + "H"}
	}
	return slices.ContainsFunc(strings.FieldsFunc(txt, func(r rune) bool {
		return (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	}), func(word string) bool { return slices.Contains(names, word) })
}
