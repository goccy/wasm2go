package gcasm

import (
	"sort"
	"strings"
	"unicode"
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
// names in runtimeDataMacros. A macro that stands for a whole instruction
// (instructionMacros) has a name that is no identifier of the file's
// text and no other macro's name.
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

const (
	asmUpper    = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	asmLower    = "abcdefghijklmnopqrstuvwxyz"
	asmAlphanum = asmLower + asmUpper + "0123456789"
)

// instructionMacroName returns the n-th name an instruction macro can
// have, the shortest first: an upper-case letter, a lower-case letter,
// then letters and digits (Aa, Ab, ..., Zz, Aaa, ...).
func instructionMacroName(n int) string {
	// tail is the number of letters and digits after the first two
	// characters; span the number of names of that length.
	tail, span := 0, len(asmUpper)*len(asmLower)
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
	name[0] = asmUpper[n/len(asmLower)]
	return string(name)
}

// isAsmIdentRune reports whether the assembler's lexer reads r as part
// of an identifier (cmd/asm/internal/lex's isIdentRune, without its rule
// that a digit does not start one).
func isAsmIdentRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '·' || r == '∕'
}

// asmIdentifiers adds to set every identifier of text that an instruction
// macro's name could be: a name starts with an upper-case letter, so each
// run of identifier characters is added from each of its upper-case
// letters on. The lexer reads a run as one identifier, or as a number
// and then an identifier (1e5Aa, and 1.e5Aa, of which the run is e5Aa);
// where the number ends depends on its form, so every such start is
// taken. Comments and strings are not told apart from code. The set can
// so hold more than the lexer's identifiers, never less.
func asmIdentifiers(set map[string]bool, text string) {
	end := 0 // the end of the run of identifier characters that holds i
	for i, r := range text {
		if i >= end {
			end = len(text)
			if n := strings.IndexFunc(text[i:], func(r rune) bool { return !isAsmIdentRune(r) }); n >= 0 {
				end = i + n
			}
		}
		if 'A' <= r && r <= 'Z' {
			set[text[i:end]] = true
		}
	}
}

// macroNamesInstruction reports whether a line of a joinable body may be
// named by an instruction macro: it is an instruction, not a label.
func macroNamesInstruction(line string) bool {
	return line != "" && !strings.HasSuffix(line, ":")
}

// instructionMacros names by macros the instructions a file repeats:
// count holds how many times the file has each instruction (the text of
// one line of a function's body, which may reference symbol macros; the
// preprocessor expands those after the instruction's own macro). The
// result maps an instruction to its macro, for those a macro shortens.
// The instructions the file has most get the shortest names.
//
// The preprocessor replaces a macro's name wherever the file has it as
// an identifier, so a name is given only if it is not in taken: the
// identifiers of the file's text, and the names and the bodies of its
// other macros (the preprocessor expands a macro's body too). A macro
// then stands nowhere but where compactAsm wrote it, whatever the file
// holds (a label of a hand-written body, a part of a symbol a character
// that is not an identifier's sets apart, a symbol macro).
//
// The macros of the headers the file includes (textflag.h, funcdata.h)
// are not in its text. Were a name one of them, the assembler would
// refuse the file ("redefinition of macro") instead of replacing
// anything; the one such macro of a name's shape, ArgsSizeUnknown, is
// longer than any name a file's instructions can reach.
func instructionMacros(count map[string]int, taken map[string]bool) map[string]string {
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
	next := 0
	for _, instr := range instrs {
		for taken[instructionMacroName(next)] {
			next++
		}
		name := instructionMacroName(next)
		if macroPays(count[instr], name, instr) {
			named[instr] = name
			next++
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
