package gcasm

import "testing"

// TestCompactAsm pins the shipped form of the assembly: no leading tabs,
// and each function's instructions joined on lines, except those go vet's
// asmdecl reads and the bodies that hold a comment, a preprocessor line or a
// continued line.
func TestCompactAsm(t *testing.T) {
	in := "//go:build arm64\n\n#include \"textflag.h\"\n\n" +
		"TEXT ·a(SB), $16-8\n\tNO_LOCAL_POINTERS\n\tMOVD x+0(FP), R0\npc4:\n\tCBZ R0, pc4\n\tADD R1, R0\n\tRET\n\n" +
		"// A comment between functions.\nTEXT ·b(SB), NOSPLIT, $0-0\n\tJMP ·a(SB)\n\n" +
		"TEXT ·c(SB), $0-0\n\tMOVD $1, R0 // why\n\tRET\n\n" +
		"TEXT ·d(SB), $0-0\n#ifdef X\n\tRET\n#endif\n\tRET\n\n" +
		"DATA ·k+0(SB)/8, $1\nGLOBL ·k(SB), RODATA, $8\n"
	want := "//go:build arm64\n\n#include \"textflag.h\"\n\n" +
		"TEXT ·a(SB), $16-8\nNO_LOCAL_POINTERS\nMOVD x+0(FP), R0\npc4:;CBZ R0, pc4;ADD R1, R0\nRET\n\n" +
		"// A comment between functions.\nTEXT ·b(SB), NOSPLIT, $0-0\nJMP ·a(SB)\n\n" +
		"TEXT ·c(SB), $0-0\nMOVD $1, R0 // why\nRET\n\n" +
		"TEXT ·d(SB), $0-0\n#ifdef X\nRET\n#endif\nRET\n\n" +
		"DATA ·k+0(SB)/8, $1\nGLOBL ·k(SB), RODATA, $8\n"
	if got := compactAsm(in, nil); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// TestCompactAsmInstructionMacros: an instruction that the joinable
// bodies of a file repeat is named by a macro where that shortens the
// file; an instruction go vet's asmdecl reads, a label, and the lines of
// a body that keeps its lines are spelled.
func TestCompactAsmInstructionMacros(t *testing.T) {
	const long = "MOVD 123456789(R1)(R2), R3"
	in := "TEXT ·a(SB), $16-8\n\tMOVD x+0(FP), R0\nloop:\n\t" + long + "\n\t" + long + "\n\tADD R1, R0\n\tRET\n\n" +
		"TEXT ·b(SB), $16-8\n\tMOVD x+0(FP), R0\nloop:\n\t" + long + "\n\tRET\n\n" +
		"TEXT ·c(SB), $0-0\n\t" + long + " // why\n\t" + long + "\n\tRET\n"
	want := "TEXT ·a(SB), $16-8\nMOVD x+0(FP), R0\nloop:;Aa;Aa;ADD R1, R0\nRET\n\n" +
		"TEXT ·b(SB), $16-8\nMOVD x+0(FP), R0\nloop:;Aa\nRET\n\n" +
		"TEXT ·c(SB), $0-0\n" + long + " // why\n" + long + "\nRET\n"
	macros := asmMacros{}
	if got := compactAsm(in, macros); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if len(macros) != 1 || macros["Aa"] != long {
		t.Errorf("macros = %v, want Aa for %q", macros, long)
	}
}

// TestInstructionMacroName: the names are distinct, start with a letter
// no symbol macro's stem starts with, and have a macro's shape.
func TestInstructionMacroName(t *testing.T) {
	seen := map[string]bool{}
	for n := 0; n < 40000; n++ {
		name := instructionMacroName(n)
		if seen[name] {
			t.Fatalf("name %d, %s, is given twice", n, name)
		}
		seen[name] = true
		if m := macroShapeRe.FindStringSubmatch(name); m == nil || m[2] != name {
			t.Fatalf("name %d, %s, does not have a macro's shape", n, name)
		}
		switch name[0] {
		case 'F', 'H', 'L', 'P', 'S', 'T':
			t.Fatalf("name %d, %s, starts as a symbol macro does", n, name)
		}
	}
	if got := instructionMacroName(0); got != "Aa" {
		t.Errorf("the first name is %s, want Aa", got)
	}
	if got := instructionMacroName(20 * 26); got != "Aaa" {
		t.Errorf("the first three-character name is %s, want Aaa", got)
	}
}
