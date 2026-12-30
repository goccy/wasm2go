package gcasm

import (
	"maps"
	"testing"
)

// Only the stores between an indirect call and the call before it are left
// where gc puts them: not a load of the result of that call before, and not a
// store for a direct call or into a local.
func TestIndirectStackArgs(t *testing.T) {
	var insns []Insn
	want := map[int]bool{}
	for i, in := range []struct {
		text string
		kept bool
	}{
		{"MOVW\tR16, 8(RSP)", false},
		{"CALL\texample.com/m.f(SB)", false},
		{"LDP\t40(RSP), (R1, R2)", false},
		{"MOVD\tR3, example.com/m.v-8(SP)", false},
		{"MOVW\tR16, 8(RSP)", true},
		{"FMOVD\tF16, 16(RSP)", true},
		{"STP\t(R1, R2), 24(RSP)", true},
		{"CALL\t(R17)", false},
		{"MOVW\tR16, 8(RSP)", true},
		{"CALL\t(R1)", false},
		{"MOVW\tR16, 8(RSP)", false},
		{"CALL\texample.com/m.g(SB)", false},
		{"MOVW\tR16, 8(RSP)", false},
	} {
		insns = append(insns, Insn{Text: in.text})
		if in.kept {
			want[i] = true
		}
	}
	if got := indirectStackArgs(insns); !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// TestA64RewriteSlotsHyphenImportPath: gc names arm64 args/locals with
// the full import path, which may contain `-`. The slot regexes used to
// stop at the hyphen and leave the path prefix behind
// (`MOVD R0, github.com/mattn/go-tflite-p+0(FP)`), which the assembler
// rejects. Negative virtual-SP offsets (`name-1024(SP)`) must still bind
// to the offset group.
func TestA64RewriteSlotsHyphenImportPath(t *testing.T) {
	const local, delta = 1024, 16 // virtual off v -> hardware v+local+8+delta
	args := []RegAssignment{{Kind: ArgI64, StackOf: 0}, {Kind: ArgI64, StackOf: 8}}
	opts := TransformOptions{ArgNames: []string{"p", "q"}, ResName: "ret"}
	cases := []struct{ in, want string }{
		{"MOVD\tR0, github.com/mattn/go-tflite-wasm2go/internal/engine/p0.m+0(FP)", "MOVD\tR0, p+0(FP)"},
		{"MOVD\texample.com/hy-phen/mod.x(FP), R3", "MOVD\tp+0(FP), R3"},
		{"MOVD\tR1, example.com/hy-phen/mod.~r0+8(FP)", "MOVD\tR1, q+8(FP)"},
		{"MOVD\tR1, example.com/hy-phen/mod.~r0+16(FP)", "MOVD\tR1, ret+16(FP)"},
		{"MOVD\tR5, example.com/hy-phen/mod..autotmp_9-8(SP)", "MOVD\tR5, 1040(RSP)"},
		{"MOVD\t$example.com/hy-phen/mod.buf-1024(SP), R2", "MOVD\t$24(RSP), R2"},
		{"FMOVD\tF0, example.com/a-b/c-d.f-512(SP)", "FMOVD\tF0, 536(RSP)"},
		{"MOVD\thy-phen.v-8(SP), R0", "MOVD\t1040(RSP), R0"},
		{"STP\t(R1, R2), github.com/x/y.~408-24(SP)", "STP\t(R1, R2), 1024(RSP)"},
		// Unchanged behaviour for hyphen-free names.
		{"MOVD\tR1, x-16(SP)", "MOVD\tR1, 1032(RSP)"},
		{"MOVD\tR1, github.com/x/y.v(SP)", "MOVD\tR1, 1048(RSP)"},
		{"MOVD\tR1, 8(RSP)", "MOVD\tR1, 24(RSP)"},
	}
	for _, c := range cases {
		if got := a64RewriteSlots(c.in, local, delta, args, opts); got != c.want {
			t.Errorf("a64RewriteSlots(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

// TestCrossSymReHyphenImportPath: the amd64 cross-package symbol regex
// must cover the whole import path, hyphens included, so a hyphenated
// path is diagnosed as unrepresentable instead of being half-respelt.
func TestCrossSymReHyphenImportPath(t *testing.T) {
	cases := []struct{ in, sym, off string }{
		{"MOVQ\texample.com/hy-phen/base.X+8(SB), AX", "example.com/hy-phen/base.X", "+8(SB)"},
		{"CMPB\tinternal/cpu.X86+108(SB), $0", "internal/cpu.X86", "+108(SB)"},
		{"MOVQ\thy-phen/base.Y(SB), AX", "hy-phen/base.Y", "(SB)"},
	}
	for _, c := range cases {
		m := crossSymRe.FindStringSubmatch(c.in)
		if m == nil || m[1] != c.sym || m[2] != c.off {
			t.Errorf("crossSymRe on %q = %q, want [%q %q]", c.in, m, c.sym, c.off)
		}
	}
}
