package gcasm

import (
	"errors"
	"strings"
	"testing"
)

// transformWithTable transforms a body of lib.F, whose instructions are at
// the offsets 0, 10, 20 and so on, with a jump table of the given targets.
func transformWithTable(transform func(*Fn, TransformOptions) (string, error), jt *JTTable, targets [2]int, texts []string) (string, error) {
	const fn, table = "lib.F", "lib.F.jump0"
	insns := make([]Insn, len(texts))
	for i, text := range texts {
		insns[i] = Insn{Off: 10 * i, Text: text}
	}
	return transform(&Fn{Name: fn, Flags: []string{"NOSPLIT", "NOFRAME"}, Insns: insns}, TransformOptions{
		SymName:   "f",
		CalleeSig: func(string) ([]ArgKind, bool, ArgKind, string, bool) { return nil, false, 0, "", false },
		Params:    []ArgKind{ArgI64},
		HasResult: true,
		Result:    ArgI64,
		ArgNames:  []string{"l0"},
		Datas: map[string]*DataSym{table: {Name: table, Size: 16, Relocs: []DataReloc{
			{Off: 0, Sym: fn, Addend: targets[0]},
			{Off: 8, Sym: fn, Addend: targets[1]},
		}}},
		JT: jt,
	})
}

// A load of a table's address that no dispatch uses is left out: the symbol
// does not exist in the assembly that is written.
func TestUnusedTableLoad(t *testing.T) {
	for _, tc := range []struct {
		arch      string
		transform func(*Fn, TransformOptions) (string, error)
		targets   [2]int
		texts     []string
		kept      string
	}{
		{"amd64", Transform, [2]int{40, 60}, []string{
			"CMPQ\tAX, $1",
			"JHI\t60",
			"LEAQ\tlib.F.jump0(SB), R9",
			"JMP\t(R9)(AX*8)",
			"MOVL\t$7, AX",
			"RET",
			"LEAQ\tlib.F.jump0(SB), R9", // as go1.27.5 leaves it
			"MOVQ\tAX, R10",
			"MOVQ\tR10, R9",
			"MOVQ\tR9, AX",
			"RET",
		}, "MOVQ\tR10, R9"},
		{"arm64", TransformARM64, [2]int{50, 70}, []string{
			"CMP\t$1, R0",
			"BHI\t70",
			"MOVD\t$lib.F.jump0(SB), R16",
			"MOVD\t(R16)(R0<<3), R17",
			"JMP\t(R17)",
			"MOVD\t$7, R0",
			"RET\t(R30)",
			"MOVD\t$lib.F.jump0(SB), R16",
			"MOVD\tR0, R2",
			"MOVD\tR2, R16",
			"MOVD\tR16, R0",
			"RET\t(R30)",
		}, "MOVD\tR2, R16"},
	} {
		for name, jt := range map[string]*JTTable{"tree": nil, "table": {}} {
			t.Run(tc.arch+"/"+name, func(t *testing.T) {
				body, err := transformWithTable(tc.transform, jt, tc.targets, tc.texts)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(body, "jump0") || !strings.Contains(body, tc.kept) {
					t.Errorf("the body names the table, or lacks %q:\n%s", tc.kept, body)
				}
			})
		}
	}
}

// A load of something else that is named like a table is not left out.
func TestLoadOfVariableNamedLikeTable(t *testing.T) {
	for arch, tc := range map[string]struct {
		transform func(*Fn, TransformOptions) (string, error)
		texts     []string
	}{
		"amd64": {Transform, []string{"LEAQ\tlib.jump3(SB), R9", "MOVQ\t(R9)(AX*8), AX", "RET"}},
		"arm64": {TransformARM64, []string{"MOVD\t$lib.jump3(SB), R16", "MOVD\t(R16)(R0<<3), R0", "RET\t(R30)"}},
	} {
		if body, err := transformWithTable(tc.transform, nil, [2]int{}, tc.texts); err == nil {
			t.Errorf("%s: no error, and the body\n%s", arch, body)
		}
	}
}

// A dispatch that does not get the table's address from the load right before
// it leaves the function to its Go body.
func TestDispatchApartFromTableLoad(t *testing.T) {
	for _, tc := range []struct {
		name      string
		transform func(*Fn, TransformOptions) (string, error)
		targets   [2]int
		texts     []string
	}{
		{"amd64, an instruction between", Transform, [2]int{30, 50}, []string{
			"LEAQ\tlib.F.jump0(SB), R9",
			"MOVQ\tBX, CX",
			"JMP\t(R9)(AX*8)",
			"MOVL\t$7, AX",
			"RET",
			"MOVL\t$8, AX",
			"RET",
		}},
		{"amd64, a branch to the jump", Transform, [2]int{50, 70}, []string{
			"TESTQ\tAX, AX",
			"JNE\t90",
			"LEAQ\tlib.F.jump0(SB), R9",
			"NOP",
			"JMP\t(R9)(AX*8)",
			"MOVL\t$7, AX",
			"RET",
			"MOVL\t$8, AX",
			"RET",
			"LEAQ\tlib.F.jump0(SB), R9",
			"JMP\t40",
		}},
		{"arm64, an instruction before the indexed load", TransformARM64, [2]int{40, 60}, []string{
			"MOVD\t$lib.F.jump0(SB), R16",
			"MOVD\tR1, R2",
			"MOVD\t(R16)(R0<<3), R17",
			"JMP\t(R17)",
			"MOVD\t$7, R0",
			"RET\t(R30)",
			"MOVD\t$8, R0",
			"RET\t(R30)",
		}},
		{"arm64, an instruction before the jump", TransformARM64, [2]int{40, 60}, []string{
			"MOVD\t$lib.F.jump0(SB), R16",
			"MOVD\t(R16)(R0<<3), R17",
			"MOVD\tR1, R2",
			"JMP\t(R17)",
			"MOVD\t$7, R0",
			"RET\t(R30)",
			"MOVD\t$8, R0",
			"RET\t(R30)",
		}},
		{"arm64, a branch to the indexed load", TransformARM64, [2]int{40, 60}, []string{
			"CBNZ\tR0, 80",
			"MOVD\t$lib.F.jump0(SB), R16",
			"MOVD\t(R16)(R0<<3), R17",
			"JMP\t(R17)",
			"MOVD\t$7, R0",
			"RET\t(R30)",
			"MOVD\t$8, R0",
			"RET\t(R30)",
			"MOVD\t$lib.F.jump0(SB), R16",
			"JMP\t20",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if body, err := transformWithTable(tc.transform, &JTTable{}, tc.targets, tc.texts); !errors.Is(err, errUnsupportedJumpTable) {
				t.Errorf("got the error %v and the body\n%s", err, body)
			}
		})
	}
}
