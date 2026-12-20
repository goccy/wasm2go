package gcasm

import (
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"testing"
)

// listing builds instructions from "offset text" lines.
func listing(lines ...string) []Insn {
	var out []Insn
	for _, l := range lines {
		var in Insn
		var txt string
		if _, err := fmt.Sscanf(l, "%d %s", &in.Off, &txt); err != nil {
			panic(err)
		}
		in.Text = l[len(fmt.Sprint(in.Off))+1:]
		out = append(out, in)
	}
	return out
}

var testBranchRe = regexp.MustCompile(`^(J[A-Z]+)\t(\d+)$`)

func testBranchTarget(txt string) (int, bool) {
	m := testBranchRe.FindStringSubmatch(txt)
	if m == nil {
		return 0, false
	}
	t, err := strconv.Atoi(m[2])
	return t, err == nil
}

// TestFindMemTraps pins which instructions of a listing make an
// out-of-bounds trap block: the helper's call with the padding before it,
// and the no-op and the jump after it unless a branch from elsewhere names
// them.
func TestFindMemTraps(t *testing.T) {
	const call = "CALL\tm/pkg.wasm_trap_memory_oob(SB)"
	for _, tc := range []struct {
		name   string
		insns  []Insn
		tables map[int]bool
		last   map[int]int
		starts map[int]bool
		loops  map[int]bool
	}{
		{
			name: "a trap after a return",
			insns: listing("0 CMPQ\tAX, BX", "3 JCC\t20", "5 RET",
				"20 PCDATA\t$1, $1", "20 "+call, "25 "+nopAMD64, "26 JMP\t25", "28 RET"),
			last: map[int]int{4: 6}, starts: map[int]bool{20: true}, loops: map[int]bool{25: true},
		},
		{
			name:  "padding before the call belongs to the block",
			insns: listing("0 JCC\t16", "2 RET", "16 NOP", "20 "+call, "25 "+nopAMD64, "26 NOP", "32 JMP\t25"),
			last:  map[int]int{2: 6}, starts: map[int]bool{16: true, 20: true}, loops: map[int]bool{25: true},
		},
		{
			name:  "padding after the no-op that a branch names keeps the loop",
			insns: listing("0 JCC\t26", "2 RET", "20 "+call, "25 "+nopAMD64, "26 NOP", "32 JMP\t25"),
			last:  map[int]int{2: 2}, starts: map[int]bool{20: true}, loops: map[int]bool{},
		},
		{
			name:  "the base package's exported helper",
			insns: listing("0 CALL\tm/pkg/base.Wasm_trap_memory_oob(SB)", "5 "+nopAMD64, "6 JMP\t5"),
			last:  map[int]int{0: 2}, starts: map[int]bool{0: true}, loops: map[int]bool{5: true},
		},
		{
			name:  "another trap's loop is left alone",
			insns: listing("0 CALL\tm/pkg.wasm_trap_unreachable(SB)", "5 "+nopAMD64, "6 JMP\t5"),
			last:  map[int]int{}, starts: map[int]bool{}, loops: map[int]bool{},
		},
		{
			name:  "code after the call that is no jump stays",
			insns: listing("0 "+call, "5 "+nopAMD64, "6 MOVQ\tAX, BX", "9 RET"),
			last:  map[int]int{0: 1}, starts: map[int]bool{0: true}, loops: map[int]bool{},
		},
		{
			name:  "a jump to the loop of another block",
			insns: listing("0 "+call, "5 JMP\t40", "7 "+call, "12 "+nopAMD64, "13 JMP\t40", "40 "+nopAMD64, "41 JMP\t40"),
			last:  map[int]int{0: 1, 2: 4}, starts: map[int]bool{0: true, 7: true}, loops: map[int]bool{12: true},
		},
		{
			name:  "a no-op that another branch names stays with its jump",
			insns: listing("0 JCC\t7", "2 "+call, "7 "+nopAMD64, "8 JMP\t7"),
			last:  map[int]int{1: 1}, starts: map[int]bool{2: true}, loops: map[int]bool{},
		},
		{
			name:   "a no-op that a jump table names stays with its jump",
			insns:  listing("0 "+call, "5 "+nopAMD64, "6 JMP\t5"),
			tables: map[int]bool{5: true},
			last:   map[int]int{0: 0}, starts: map[int]bool{0: true}, loops: map[int]bool{},
		},
		{
			name:  "a jump that another branch names stays",
			insns: listing("0 JCC\t6", "2 "+call, "5 "+nopAMD64, "6 JMP\t5"),
			last:  map[int]int{1: 1}, starts: map[int]bool{2: true}, loops: map[int]bool{},
		},
		{
			name:   "a call that a jump table names",
			insns:  listing("0 "+call, "5 "+nopAMD64, "6 JMP\t5"),
			tables: map[int]bool{0: true},
			last:   map[int]int{0: 2}, starts: map[int]bool{0: true}, loops: map[int]bool{5: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := findMemTraps(tc.insns, nopAMD64, testBranchTarget, tc.tables)
			if !reflect.DeepEqual(got.last, tc.last) || !reflect.DeepEqual(got.starts, tc.starts) || !reflect.DeepEqual(got.loops, tc.loops) {
				t.Errorf("got last %v starts %v loops %v, want last %v starts %v loops %v", got.last, got.starts, got.loops, tc.last, tc.starts, tc.loops)
			}
		})
	}
}

// TestIsInlineMark pins which no-ops the transforms leave out: those that
// do not follow a call, across the listing's data lines and padding.
func TestIsInlineMark(t *testing.T) {
	insns := listing("0 MOVQ\tAX, BX", "3 "+nopAMD64, "4 CALL\tm/pkg.f(SB)", "9 "+nopAMD64,
		"10 CALL\tm/pkg.f(SB)", "15 PCDATA\t$1, $-1", "15 NOP", "16 "+nopAMD64, "17 RET", "18 "+nopARM64)
	for idx, want := range map[int]bool{1: true, 3: false, 7: false, 8: false, 9: false} {
		if got := isInlineMark(insns, idx, nopAMD64); got != want {
			t.Errorf("instruction %d (%q): inline mark %v, want %v", idx, insns[idx].Text, got, want)
		}
	}
}
