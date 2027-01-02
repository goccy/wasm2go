package gcasm

import (
	"fmt"
	"go/token"
	"maps"
	"strings"
	"testing"
)

// TestCompactAsm pins the shipped form of the assembly: no leading tabs,
// and each function's instructions joined on one line, except in the
// bodies that hold a comment, a preprocessor line or a continued line.
func TestCompactAsm(t *testing.T) {
	in := "//go:build arm64\n\n#include \"textflag.h\"\n\n" +
		"TEXT ·a(SB), $16-8\n\tNO_LOCAL_POINTERS\n\tMOVD x+0(FP), R0\npc4:\n\tCBZ R0, pc4\n\tADD R1, R0\n\tRET\n\n" +
		"// A comment between functions.\nTEXT ·b(SB), NOSPLIT, $0-0\n\tJMP ·a(SB)\n\n" +
		"TEXT ·c(SB), $0-0\n\tMOVD $1, R0 // why\n\tRET\n\n" +
		"TEXT ·d(SB), $0-0\n#ifdef X\n\tRET\n#endif\n\tRET\n\n" +
		"DATA ·k+0(SB)/8, $1\nGLOBL ·k(SB), RODATA, $8\n"
	want := "//go:build arm64\n\n#include \"textflag.h\"\n\n" +
		"TEXT ·a(SB), $16-8\nNO_LOCAL_POINTERS;MOVD x+0(FP), R0;pc4:;CBZ R0, pc4;ADD R1, R0;RET\n\n" +
		"// A comment between functions.\nTEXT ·b(SB), NOSPLIT, $0-0\nJMP ·a(SB)\n\n" +
		"TEXT ·c(SB), $0-0\nMOVD $1, R0 // why\nRET\n\n" +
		"TEXT ·d(SB), $0-0\n#ifdef X\nRET\n#endif\nRET\n\n" +
		"DATA ·k+0(SB)/8, $1\nGLOBL ·k(SB), RODATA, $8\n"
	if got := compactAsm(in, nil); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// TestCompactAsmTabOnlyLine: only an empty line ends a body; a line that
// holds a tab alone is a line of it.
func TestCompactAsmTabOnlyLine(t *testing.T) {
	in := "TEXT ·a(SB), $0-0\n\tNOP\n\t\n\tNOP\n\tRET\n"
	want := "TEXT ·a(SB), $0-0\nNOP;;NOP;RET\n"
	if got := compactAsm(in, nil); got != want {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
}

// TestCompactAsmTextMacros: what the joinable bodies of a file repeat often
// is named by macros, an instruction or a part of it: a token alone, or some
// that follow each other. The lines of a body that keeps its lines, and the
// other lines, are spelled.
func TestCompactAsmTextMacros(t *testing.T) {
	const (
		whole = "MOVD 123456789(R1), R3"
		some  = "VMOVUPS 123456789(AX)(BX*1), "
		token = "VFMADD231PS"
	)
	in := "TEXT ·a(SB), $16-8\n\tMOVD x+0(FP), R0\nloop:\n\t" + whole + "\n\t" + some + "X1\n\t" + whole + "\n\t" + token + " X4, X5, X6\n\t" + whole + "\n\tRET\n\n" +
		"TEXT ·b(SB), $16-8\n\tMOVD x+0(FP), R0\nloop:\n\t" + whole + "\n\t" + some + "X2\n\t" + token + " 8(CX), X7, X8\n\t" + some + "X3\n\t" + token + " X9, X10, X11\n\tRET\n\n" +
		"TEXT ·c(SB), $0-0\n\t" + whole + " // why\n\t" + token + " X1, X2, X3\n\tRET\n"
	want := "TEXT ·a(SB), $16-8\nMOVD x+0(FP),R0;loop:;A;C X1;A;B X4,X5,X6;A;RET\n\n" +
		"TEXT ·b(SB), $16-8\nMOVD x+0(FP),R0;loop:;A;C X2;B 8(CX),X7,X8;C X3;B X9,X10,X11;RET\n\n" +
		"TEXT ·c(SB), $0-0\n" + whole + " // why\n" + token + " X1, X2, X3\nRET\n"
	macros := asmMacros{}
	if got := compactAsm(in, macros); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if want := (asmMacros{"A": "MOVD 123456789(R1),R3", "B": token, "C": "VMOVUPS 123456789(AX)(BX*1),"}); !maps.Equal(macros, want) {
		t.Errorf("macros = %v, want %v", macros, want)
	}
}

// TestCompactAsmTextMacroNamesAreFree: a macro is not given a name the file
// has as an identifier, wherever it has it: a label, a part of a symbol a
// hyphen sets apart, a symbol macro's name, an identifier of a symbol
// macro's body, an identifier after a number (whatever the number's form:
// 1, 0b1, 1.e5) or after an operator and a blank, a line of a body that keeps
// its lines.
func TestCompactAsmTextMacroNamesAreFree(t *testing.T) {
	const long = "NO_LOCAL_POINTERS"
	in := "TEXT ·a(SB), $16-8\nA:\n\t" + long + "\n\t" + long + "\n\tCALL example·com∕my-B-lib·f(SB)\n\tCALL D(SB)\n\tRET\n\n" +
		"TEXT ·b(SB), $0-0\n\t" + long + "\n\tCBZ R0,A\n\tMOVD $(8 + I), R0\n\tRET\n\n" +
		"TEXT ·c(SB), $0-0\n\tJMP H // not J\n\tRET\n\n" +
		"DATA ·k+0(SB)/8, $1C\nDATA ·l+0(SB)/8, $0b1F\nDATA ·m+0(SB)/8, $1.e5G\n"
	want := "TEXT ·a(SB), $16-8\nA:;J;J;CALL example·com∕my-B-lib·f(SB);CALL D(SB);RET\n\n" +
		"TEXT ·b(SB), $0-0\nJ;CBZ R0,A;MOVD$(8 + I),R0;RET\n\n" +
		"TEXT ·c(SB), $0-0\nJMP H // not J\nRET\n\n" +
		"DATA ·k+0(SB)/8, $1C\nDATA ·l+0(SB)/8, $0b1F\nDATA ·m+0(SB)/8, $1.e5G\n"
	macros := asmMacros{"D": "example·com∕my-E-lib·g"}
	if got := compactAsm(in, macros); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if len(macros) != 2 || macros["J"] != long {
		t.Errorf("macros = %v, want J for %q beside D", macros, long)
	}
}

// TestCompactAsmTextMacroAfterNumber: a macro's name is not read as the exponent
// of a number before it.
func TestCompactAsmTextMacroAfterNumber(t *testing.T) {
	var in, want strings.Builder
	in.WriteString("TEXT ·a(SB), $0-0\nA:\nB:\nC:\n")
	want.WriteString("TEXT ·a(SB), $0-0\nA:;B:;C:;")
	for i := range 20 {
		fmt.Fprintf(&in, "\tFMOVD $%d., F0\n", i)
		fmt.Fprintf(&want, "D %d. E;", i)
	}
	in.WriteString("\tRET\n")
	want.WriteString("RET\n")
	macros := asmMacros{}
	if got := compactAsm(in.String(), macros); got != want.String() {
		t.Errorf("got:\n%s\nwant:\n%s", got, want.String())
	}
	if want := (asmMacros{"D": "FMOVD$", "E": ",F0"}); !maps.Equal(macros, want) {
		t.Errorf("macros = %v, want %v", macros, want)
	}
}

// TestCompactAsmTextMacroThatDoesNotPay: a macro whose name has three
// characters is only defined where the file is shorter with that name.
func TestCompactAsmTextMacroThatDoesNotPay(t *testing.T) {
	var in strings.Builder
	in.WriteString("TEXT ·a(SB), $0-0\n")
	for i := range 5000 {
		// Each is repeated so often that a name of two characters just pays.
		for range 7 {
			fmt.Fprintf(&in, "\tB%04d\n", i)
		}
	}
	macros := asmMacros{}
	out := compactAsm(in.String(), macros)
	names := map[int]int{}
	for name, body := range macros {
		names[len(name)]++
		if uses := strings.Count(out, name); len(name) > 2 {
			t.Errorf("macro %s for %s, used %d times, does not pay", name, body, uses)
		}
	}
	if names[1] == 0 || names[2] == 0 {
		t.Errorf("names by length: %v, want such of one and two characters", names)
	}
}

// TestCompactAsmTextMacroOfOperators: a macro does not begin within an operator,
// which the lexer would then read as two.
func TestCompactAsmTextMacroOfOperators(t *testing.T) {
	in := "TEXT ·a(SB), $0-0\n\tCMP R2, R1->1234567890123\n\tCMN R3, R1@>1234567890123\n\tTST R4, R1>>1234567890123\n"
	want := "TEXT ·a(SB), $0-0\nCMP R2,R1->A;CMN R3,R1@>A;TST R4,R1>>A\n"
	macros := asmMacros{}
	if got := compactAsm(in, macros); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if want := (asmMacros{"A": "1234567890123"}); !maps.Equal(macros, want) {
		t.Errorf("macros = %v, want %v", macros, want)
	}
}

// TestCompactAsmBlanks: an instruction keeps the blanks without which the
// lexer reads other tokens.
func TestCompactAsmBlanks(t *testing.T) {
	for in, want := range map[string]string{
		"MOVD $1 , R0":                "MOVD$1 ,R0",
		"MOVD R1<<2, R0":              "MOVD R1<<2,R0",
		"MOVD $(1 < <2), R0":          "MOVD$(1 < <2),R0",
		"MOVD $(1 > >2), R0":          "MOVD$(1 > >2),R0",
		"ADD R1- >2, R0":              "ADD R1- >2,R0",
		"ADD R1@ >2, R0":              "ADD R1@ >2,R0",
		"ADD  R1->2,\tR0":             "ADD R1->2,R0",
		"ADD R1@>2, R0":               "ADD R1@>2,R0",
		"MOVD -8 (R1), R0":            "MOVD-8 (R1),R0",
		"VLD1.P 16(R0), [V0.B16]":     "VLD1.P 16(R0),[V0.B16]",
		"MOVQ (AX)(BX*1), CX":         "MOVQ(AX)(BX*1),CX",
		"PCDATA $1, $0":               "PCDATA$1,$0",
		"WORD $0x1p-2":                "WORD$0x1p-2",
		"MOVD $1. e5, R0":             "MOVD$1. e5,R0",
		"CALL runtime·memmove(SB)":    "CALL runtime·memmove(SB)",
		"CALL example·com∕x-2y·f(SB)": "CALL example·com∕x-2 y·f(SB)",
	} {
		const head = "TEXT ·a(SB), $0-0\n"
		if got := compactAsm(head+"\t"+in+"\n", asmMacros{}); got != head+want+"\n" {
			t.Errorf("%q: got %q, want %q", in, strings.TrimPrefix(got, head), want)
		}
	}
}

// TestCompactAsmBlockComment: a body that holds a block comment, or
// whose TEXT line opens one, keeps its lines, as one that holds a line
// comment does.
func TestCompactAsmBlockComment(t *testing.T) {
	const long = "MOVD 123456789(R1)(R2), R3"
	for _, in := range []string{
		"TEXT ·a(SB), $0-0\n\tNOP\n\t/* why\n\t" + long + "\n\t" + long + "\n\t*/\n\tRET\n",
		"TEXT ·a(SB), $0-0 /* why\n\tNOP\n\t" + long + "\n\t" + long + "\n\tRET\n",
	} {
		want := strings.ReplaceAll(in, "\t", "")
		macros := asmMacros{}
		if got := compactAsm(in, macros); got != want {
			t.Errorf("got:\n%s\nwant:\n%s", got, want)
		}
		if len(macros) != 0 {
			t.Errorf("macros = %v, want none", macros)
		}
	}
}

// TestAsmMacroName: the names are distinct identifiers, the shortest first.
func TestAsmMacroName(t *testing.T) {
	seen := map[string]bool{}
	last := ""
	for n := range 250000 {
		name := asmMacroName(n)
		if seen[name] {
			t.Fatalf("name %d, %s, is given twice", n, name)
		}
		seen[name] = true
		if !token.IsIdentifier(name) && !token.IsKeyword(name) {
			t.Fatalf("name %d, %s, is no identifier", n, name)
		}
		if len(name) < len(last) {
			t.Fatalf("name %d, %s, is shorter than the one before, %s", n, name, last)
		}
		last = name
	}
	for n, want := range map[int]string{0: "A", 51: "z", 52: "AA", 52 + 52*62: "AAA", 52 + 52*62 + 52*62*62: "AAAA"} {
		if got := asmMacroName(n); got != want {
			t.Errorf("name %d is %s, want %s", n, got, want)
		}
	}
}
