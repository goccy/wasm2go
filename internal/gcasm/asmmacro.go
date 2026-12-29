package gcasm

import (
	"sort"
	"strings"
)

// asmMacros names, for one assembly file, the long symbols its
// instructions reference by short macros: the file defines each macro
// once at its top (#define Fn12 github·com∕user∕mod∕p3·Fn12), and every
// reference spells the macro (CALL Fn12(SB)). The assembler's
// preprocessor puts the symbol back in place of the macro before it
// parses an instruction, so the machine code and relocations are those
// of the spelled-out symbol; only the text is shorter.
//
// A macro name is an upper-case letter, a lower-case letter, then letters
// and digits. Nothing else a file gcasm writes holds an identifier of
// that shape, so no macro can replace anything but a reference made
// through it:
//
//   - mnemonics, registers, condition codes, arrangement specifiers
//     (V0.H8) and the macros of textflag.h and funcdata.h are upper case,
//     digits and underscores (the one lower-case register is g);
//   - labels start with a lower-case letter (branchLabelName, gcasmdivd12,
//     ovr_oob) or are upper case, digits and underscores (T, L12,
//     DIVS32_DONE_3, PHI_4_else);
//   - argument and result names (m, l0, r0) are lower case;
//   - symbols hold a "·", which the lexer reads as a letter of the
//     identifier, so a macro cannot match a part of one (·Fn12 and
//     runtime·x86HasPOPCNT are single tokens, unlike Fn12).
//
// The macros themselves are told apart by their stems: Fn<index> (a
// function of another package, named after it), Hp<n> (the wrapper of a
// helper of another package), Ty<n> (a type descriptor var), the trap
// helpers' names in gcasmTraps, and the runtime feature variables'
// names in runtimeDataMacros. Those stems start with F, H, L, P, S or T;
// a macro that stands for a whole instruction (instructionMacros) starts
// with another letter.
//
// Assembly a module's project supplies (asmoverride.go) is written into
// the same file and may use any name; a package that holds such a body
// has no macros (a nil asmMacros), and every reference spells its
// symbol.
type asmMacros map[string]string

// name returns how a reference spells sym: the macro, which it records
// for the file to define, or sym itself when the file has no macros.
func (m asmMacros) name(macro, sym string) string {
	if m == nil {
		return sym
	}
	m[macro] = sym
	return macro
}

// defines returns the #define line of every macro used, in name order.
func (m asmMacros) defines() string {
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, k := range names {
		b.WriteString("#define " + k + " " + m[k] + "\n")
	}
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	return b.String()
}

// instructionMacroInitials are the letters an instruction macro's name
// starts with: the upper-case letters no symbol macro's stem starts with.
const instructionMacroInitials = "ABCDEGIJKMNOQRUVWXYZ"

const (
	asmLower    = "abcdefghijklmnopqrstuvwxyz"
	asmAlphanum = asmLower + "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
)

// instructionMacroName returns the n-th name of an instruction macro,
// the shortest first: an initial, a lower-case letter, then letters and
// digits (Aa, Ab, ..., Zz, Aaa, ...).
func instructionMacroName(n int) string {
	first := len(instructionMacroInitials) * len(asmLower)
	// tail is the number of letters and digits after the first two
	// characters; span the number of names of that length.
	tail, span := 0, first
	for n >= span {
		n -= span
		tail++
		span *= len(asmAlphanum)
	}
	name := make([]byte, 2+tail)
	for i := len(name) - 1; i >= 2; i-- {
		name[i] = asmAlphanum[n%len(asmAlphanum)]
		n /= len(asmAlphanum)
	}
	name[1] = asmLower[n%len(asmLower)]
	name[0] = instructionMacroInitials[n/len(asmLower)]
	return string(name)
}

// macroNamesInstruction reports whether a line of a joinable body may be
// named by an instruction macro: it is an instruction, not a label, and
// go vet's asmdecl does not read it (asmdecl reads the text of the file,
// where a macro would hide the instruction from it).
func macroNamesInstruction(line string) bool {
	return line != "" && !strings.HasSuffix(line, ":") && !asmdeclReads(line)
}

// instructionMacros names by macros the instructions a file repeats:
// count holds how many times the file has each instruction (the text of
// one line of a function's body, which may reference symbol macros; the
// preprocessor expands those after the instruction's own macro). The
// result maps an instruction to its macro, for those a macro shortens.
// The instructions the file has most get the shortest names.
func instructionMacros(count map[string]int) map[string]string {
	instrs := make([]string, 0, len(count))
	for instr, n := range count {
		if n > 1 {
			instrs = append(instrs, instr)
		}
	}
	sort.Slice(instrs, func(i, j int) bool {
		if count[instrs[i]] != count[instrs[j]] {
			return count[instrs[i]] > count[instrs[j]]
		}
		return instrs[i] < instrs[j]
	})
	named := map[string]string{}
	for _, instr := range instrs {
		name := instructionMacroName(len(named))
		if macroPays(count[instr], name, instr) {
			named[instr] = name
		}
	}
	return named
}

// macroPays reports whether naming sym by macro makes a file with refs
// references to sym shorter: each reference saves the difference in
// length, and the #define line costs its own.
func macroPays(refs int, macro, sym string) bool {
	return refs*(len(sym)-len(macro)) > len("#define ")+len(macro)+1+len(sym)+1
}

// gcasmTrap is a never-returning trap helper of the decls file: the Go
// function name and the macro the assembly calls it by.
type gcasmTrap struct{ fn, macro string }

// The trap helpers every package's decls file can define (see buildPkg).
var (
	trapMemoryOOB   = gcasmTrap{"gcasmTrapMemoryOOB", "Toob"}
	trapBounds      = gcasmTrap{"gcasmTrapBounds", "Tbnd"}
	trapIndirectSig = gcasmTrap{"gcasmTrapIndirectSig", "Tsig"}
	trapDivZero     = gcasmTrap{"gcasmTrapDivZero", "Tdiv"}
	trapOverflow    = gcasmTrap{"gcasmTrapOverflow", "Tovf"}
	trapUnreachable = gcasmTrap{"gcasmTrapUnreachable", "Tunr"}
)

// callName returns how a CALL operand names the trap in a file with the
// given macros.
func (t gcasmTrap) callName(m asmMacros) string {
	return m.name(t.macro, "·"+t.fn)
}

// runtimeDataMacros names the runtime CPU-feature variables gc's
// intrinsics read (on arm64 an atomic operation tests the one for the
// LSE atomics each time), by the macro a file references each with.
var runtimeDataMacros = map[string]string{
	"arm64HasATOMICS": "Lse",
	"x86HasPOPCNT":    "Popcnt",
	"x86HasSSE41":     "Sse41",
	"x86HasFMA":       "Fma",
}

// runtimeDataName returns how an operand names the runtime data symbol
// runtime.<name>.
func runtimeDataName(m asmMacros, name string) string {
	sym := "runtime·" + name
	if macro, ok := runtimeDataMacros[name]; ok {
		return m.name(macro, sym)
	}
	return sym
}
