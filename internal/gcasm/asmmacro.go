package gcasm

import (
	"sort"
	"strings"
	"unicode"
)

// asmMacros names, for one assembly file, the long symbols its
// instructions reference by short macros: each macro is defined once
// before them (#define Fn12 github·com∕user∕mod∕p3·Fn12, see writeAsm),
// and every reference spells the macro (CALL Fn12(SB)). The assembler's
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
//   - labels start with a lower-case letter (branchLabelName, gcasmsimdoob,
//     ovr_oob) or are upper case, digits and underscores (T, L12,
//     DIVS32_DONE_3, PHI_4_else);
//   - argument and result names (m, l0, r0) are lower case;
//   - symbols hold a "·", which the lexer reads as a letter of the
//     identifier, so a macro cannot match a part of one (·Fn12 and
//     runtime·x86HasPOPCNT are single tokens, unlike Fn12).
//
// The macros themselves are told apart by their stems: Fn<index> (a
// function of another package, named after it), Hp<n> (a helper of
// another package, or its wrapper), Ty<n> (a type descriptor var), the trap
// helpers' names in gcasmTraps, and the runtime feature variables'
// names in runtimeDataMacros. A macro that stands for what instructions
// repeat (asmText) has a name that is no identifier of the file's text
// and no other macro's name.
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

// isAsmIdentRune reports whether the assembler's lexer reads r as part
// of an identifier (cmd/asm/internal/lex's isIdentRune, without its rule
// that a digit does not start one).
func isAsmIdentRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '·' || r == '∕'
}

// macroPays reports whether naming sym by macro makes a file with refs
// references to sym shorter.
func macroPays(refs int, macro, sym string) bool {
	return macroSaves(refs, len(sym), len(macro), len(sym)) > 0
}

// macroSaves returns by how many bytes a macro makes a file shorter that
// has refs references, of spelled bytes each without it: each saves the
// difference to the macro's name, and the #define line costs its own.
func macroSaves(refs, spelled, name, body int) int {
	return refs*(spelled-name) - (len("#define ") + name + 1 + body + 1)
}

// gcasmTrap is a never-returning trap helper of the decls file: the Go
// function name and the macro the assembly calls it by.
type gcasmTrap struct{ fn, macro string }

// The trap helpers every package's decls file can define (see buildPkg).
var (
	trapMemoryOOB   = gcasmTrap{"gcasmTrapMemoryOOB", "Toob"}
	trapUnaligned   = gcasmTrap{"gcasmTrapUnaligned", "Tuna"}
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
