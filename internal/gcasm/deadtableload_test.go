package gcasm

import (
	"errors"
	"strings"
	"testing"
)

// jtInsns numbers txts by their position, times ten.
func jtInsns(txts ...string) []Insn {
	insns := make([]Insn, len(txts))
	for i, txt := range txts {
		insns[i] = Insn{Off: i * 10, Text: txt}
	}
	return insns
}

func noCallee(string) ([]ArgKind, bool, ArgKind, string, bool) { return nil, false, 0, "", false }

// TestDropDeadTableLoads pins which jump-table loads that do not dispatch
// are left out: those whose register is provably overwritten, or never
// used, on every path.
func TestDropDeadTableLoads(t *testing.T) {
	takesAX := func(string) ([]ArgKind, bool, ArgKind, string, bool) {
		return []ArgKind{ArgI64}, false, 0, "", true
	}
	const load = "LEAQ\tlib.F.jump0(SB), R9"
	for _, tc := range []struct {
		name    string
		insns   []string
		resolve func(string) ([]ArgKind, bool, ArgKind, string, bool)
		dropped bool
	}{
		// What go1.27.5 emits (offsets aside).
		{"overwritten", []string{load, "MOVQ\tlib.x+184(SP), R11", "MOVBLZX\truntime.x86HasPOPCNT(SB), R13", "MOVQ\tAX, R10", "MOVQ\tlib.y+192(SP), R9", "RET"}, noCallee, true},
		{"never used", []string{load, "ADDQ\tAX, BX", "IMULQ\tCX, BX", "RET"}, noCallee, true},
		{"overwritten on both paths", []string{load, "TESTQ\tAX, AX", "JEQ\t50", "MOVL\t$1, R9", "RET", "LEAQ\t(AX)(BX*1), R9", "RET"}, noCallee, true},
		{"loop", []string{load, "DECQ\tAX", "JNE\t10", "RET"}, noCallee, true},
		{"call not taking it", []string{load, "CALL\tlib.G(SB)", "ADDQ\tR9, AX", "RET"}, takesAX, true},
		{"trap", []string{load, memTrapCall}, noCallee, true},

		{"dispatch", []string{load, "NOP", "JMP\t(R9)(CX*8)"}, noCallee, false},
		{"dispatch further on", []string{load, "MOVQ\tAX, R10", "JMP\t(R9)(CX*8)"}, noCallee, false},
		{"read", []string{load, "MOVQ\tR9, R10", "RET"}, noCallee, false},
		{"read by its overwrite", []string{load, "MOVQ\t8(R9), R9", "RET"}, noCallee, false},
		{"byte read", []string{load, "MOVBLZX\tR9B, R10", "RET"}, noCallee, false},
		{"partly overwritten", []string{load, "MOVW\tAX, R9", "RET"}, noCallee, false},
		{"read on one path", []string{load, "TESTQ\tAX, AX", "JEQ\t50", "MOVL\t$1, R9", "RET", "ADDQ\tR9, AX", "RET"}, noCallee, false},
		{"unknown branch target", []string{load, "JMP\t999"}, noCallee, false},
		{"unknown callee", []string{load, "CALL\tlib.G(SB)", "RET"}, noCallee, false},
		{"unknown instruction", []string{load, "FROB\tAX", "RET"}, noCallee, false},
		{"end of body", []string{load, "MOVQ\tAX, R10"}, noCallee, false},
		{"byte of AX read", []string{"LEAQ\tlib.F.jump0(SB), AX", "MOVBLZX\tAL, R10", "RET"}, noCallee, false},
		{"argument of the call", []string{"LEAQ\tlib.F.jump0(SB), AX", "CALL\tlib.G(SB)", "RET"}, takesAX, false},
		{"argument of the trap", []string{"LEAQ\tlib.F.jump0(SB), BX", memTrapCall}, noCallee, false},
		{"implicit read", []string{"LEAQ\tlib.F.jump0(SB), AX", "MULQ\tR10", "RET"}, noCallee, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			insns := jtInsns(tc.insns...)
			out := dropDeadTableLoads(insns, tc.resolve)
			if got := out[0].Text == "NOP"; got != tc.dropped {
				t.Fatalf("dropped = %v, want %v", got, tc.dropped)
			}
			if insns[0].Text != tc.insns[0] {
				t.Fatal("the captured listing was changed")
			}
			if len(out) != len(insns) || out[0].Off != insns[0].Off {
				t.Fatal("the offsets were changed")
			}
		})
	}
}

// TestA64DropDeadTableLoads is the arm64 counterpart.
func TestA64DropDeadTableLoads(t *testing.T) {
	const load = "MOVD\t$lib.F.jump0(SB), R16"
	for _, tc := range []struct {
		name    string
		insns   []string
		dropped bool
	}{
		{"overwritten", []string{load, "ADD\t$1, R0, R2", "MOVD\t8(RSP), R16", "RET\t(R30)"}, true},
		{"dispatch", []string{load, "MOVD\t(R16)(R1<<3), R17", "JMP\t(R17)"}, false},
		{"read", []string{load, "ADD\tR16, R0, R2", "RET\t(R30)"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := a64DropDeadTableLoads(jtInsns(tc.insns...), noCallee, "R0")
			if got := out[0].Text == "NOP"; got != tc.dropped {
				t.Fatalf("dropped = %v, want %v", got, tc.dropped)
			}
		})
	}
}

// TestDetachedTableLoadFallsBack pins that a table load that is not part of
// a dispatch leaves the function to its Go body, not the whole translation
// to an error.
func TestDetachedTableLoadFallsBack(t *testing.T) {
	for _, tail := range [][]string{{}, {"MOVQ\tR9, R10", "RET"}} {
		insns := jtInsns(append([]string{"LEAQ\tlib.F.jump0(SB), R9"}, tail...)...)
		if _, err := findJumpTables("lib.F", insns, nil, true); !errors.Is(err, errUnsupportedJumpTable) {
			t.Errorf("amd64 %v: err = %v, want errUnsupportedJumpTable", tail, err)
		}
	}
	for _, tail := range [][]string{{}, {"ADD\tR16, R0, R2", "RET\t(R30)"}} {
		insns := jtInsns(append([]string{"MOVD\t$lib.F.jump0(SB), R16"}, tail...)...)
		if _, err := a64FindJumpTables("lib.F", insns, nil, true); !errors.Is(err, errUnsupportedJumpTable) {
			t.Errorf("arm64 %v: err = %v, want errUnsupportedJumpTable", tail, err)
		}
	}
}

// TestTransformDeadTableLoad transforms a body that dispatches once and
// loads the table's address once more for nothing: the dispatch is
// rewritten and nothing names the table, which the asm does not define.
func TestTransformDeadTableLoad(t *testing.T) {
	const f, table = "lib.F", "lib.F.jump0"
	insns := jtInsns(
		"CMPQ\tAX, $1",
		"JHI\t60",
		"LEAQ\tlib.F.jump0(SB), R9",
		"JMP\t(R9)(AX*8)",
		"MOVL\t$7, AX",
		"RET",
		"LEAQ\tlib.F.jump0(SB), R9",
		"MOVQ\tAX, R10",
		"MOVQ\tR10, R9",
		"MOVQ\tR9, AX",
		"RET",
	)
	fn := &Fn{Name: f, Flags: []string{"NOSPLIT", "NOFRAME"}, Insns: insns}
	for _, jt := range []*JTTable{nil, {}} {
		body, err := Transform(fn, TransformOptions{
			SymName:   "f",
			CalleeSig: noCallee,
			Params:    []ArgKind{ArgI64},
			HasResult: true,
			Result:    ArgI64,
			ArgNames:  []string{"l0"},
			Datas: map[string]*DataSym{table: {Name: table, Size: 16, Relocs: []DataReloc{
				{Off: 0, Sym: f, Addend: 40},
				{Off: 8, Sym: f, Addend: 60},
			}}},
			JT: jt,
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(body, ".jump") {
			t.Errorf("the body still names the table:\n%s", body)
		}
		if !strings.Contains(body, "MOVQ\tR10, R9") {
			t.Errorf("the code after the dead load is gone:\n%s", body)
		}
	}
}
