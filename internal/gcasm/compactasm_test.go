package gcasm

import (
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

// TestCompactAsmInstructionMacros: an instruction that the joinable
// bodies of a file repeat is named by a macro where that shortens the
// file; a label and the lines of a body that keeps its lines are
// spelled.
func TestCompactAsmInstructionMacros(t *testing.T) {
	const long = "MOVD 123456789(R1)(R2), R3"
	in := "TEXT ·a(SB), $16-8\n\tMOVD x+0(FP), R0\nloop:\n\t" + long + "\n\t" + long + "\n\tADD R1, R0\n\tRET\n\n" +
		"TEXT ·b(SB), $16-8\n\tMOVD x+0(FP), R0\nloop:\n\t" + long + "\n\tRET\n\n" +
		"TEXT ·c(SB), $0-0\n\t" + long + " // why\n\t" + long + "\n\tRET\n"
	want := "TEXT ·a(SB), $16-8\nMOVD x+0(FP), R0;loop:;Aa;Aa;ADD R1, R0;RET\n\n" +
		"TEXT ·b(SB), $16-8\nMOVD x+0(FP), R0;loop:;Aa;RET\n\n" +
		"TEXT ·c(SB), $0-0\n" + long + " // why\n" + long + "\nRET\n"
	macros := asmMacros{}
	if got := compactAsm(in, macros); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if len(macros) != 1 || macros["Aa"] != long {
		t.Errorf("macros = %v, want Aa for %q", macros, long)
	}
}

// TestCompactAsmInstructionMacroNamesAreFree: an instruction macro is
// not given a name the file has as an identifier, wherever it has it: a
// label, a part of a symbol a hyphen sets apart, a symbol macro's name,
// an identifier of a symbol macro's body, an identifier after a number
// (whatever the number's form: 1, 0b1, 1.e5).
func TestCompactAsmInstructionMacroNamesAreFree(t *testing.T) {
	const long = "MOVD 123456789(R1)(R2), R3"
	in := "TEXT ·a(SB), $16-8\nAa:\n\t" + long + "\n\t" + long + "\n\tCALL example·com∕my-Ab-lib·f(SB)\n\tCALL Ad(SB)\n\tRET\n\n" +
		"TEXT ·b(SB), $0-0\n\t" + long + "\n\tCBZ R0, Aa\n\tRET\n\n" +
		"DATA ·k+0(SB)/8, $1Ac\nDATA ·l+0(SB)/8, $0b1Af\nDATA ·m+0(SB)/8, $1.e5Ag\n"
	want := "TEXT ·a(SB), $16-8\nAa:;Ah;Ah;CALL example·com∕my-Ab-lib·f(SB);CALL Ad(SB);RET\n\n" +
		"TEXT ·b(SB), $0-0\nAh;CBZ R0, Aa;RET\n\n" +
		"DATA ·k+0(SB)/8, $1Ac\nDATA ·l+0(SB)/8, $0b1Af\nDATA ·m+0(SB)/8, $1.e5Ag\n"
	macros := asmMacros{"Ad": "example·com∕my-Ae-lib·g"}
	if got := compactAsm(in, macros); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if len(macros) != 2 || macros["Ah"] != long {
		t.Errorf("macros = %v, want Ah for %q beside Ad", macros, long)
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

// TestInstructionMacroName: the names are distinct and have a macro's
// shape.
func TestInstructionMacroName(t *testing.T) {
	seen := map[string]bool{}
	for n := 0; n < 50000; n++ {
		name := instructionMacroName(n)
		if seen[name] {
			t.Fatalf("name %d, %s, is given twice", n, name)
		}
		seen[name] = true
		if m := macroShapeRe.FindStringSubmatch(name); m == nil || m[2] != name {
			t.Fatalf("name %d, %s, does not have a macro's shape", n, name)
		}
	}
	if got := instructionMacroName(0); got != "Aa" {
		t.Errorf("the first name is %s, want Aa", got)
	}
	if got := instructionMacroName(26 * 26); got != "Aaa" {
		t.Errorf("the first three-character name is %s, want Aaa", got)
	}
}
