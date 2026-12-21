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
	if got := compactAsm(in); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
