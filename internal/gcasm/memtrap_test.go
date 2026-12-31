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

// TestFindMemTraps pins which instructions of a listing make a trap block:
// the call of gopanic with the loads of its arguments, the type of a trap
// value and runtime.zerobase, the padding before and between them, and the
// no-op after the call unless a branch names it; and that no other panic
// makes one.
func TestFindMemTraps(t *testing.T) {
	const (
		typ   = "LEAQ\ttype:m/pkg.memoryOutOfBounds(SB), AX"
		una   = "LEAQ\ttype:m/pkg.unalignedAtomic(SB), AX"
		zero  = "LEAQ\truntime.zerobase(SB), BX"
		call  = "CALL\truntime.gopanic(SB)"
		typ64 = "MOVD\t$type:m/pkg/base.memoryOutOfBounds(SB), R0"
		zer64 = "MOVD\t$runtime.zerobase(SB), R1"
	)
	for _, tc := range []struct {
		name   string
		arch   memTrapArch
		insns  []Insn
		tables map[int]bool
		last   map[int]int
		starts map[int]bool // the offsets of the out-of-bounds blocks
		una    map[int]bool // the offsets of the other type's blocks
	}{
		{
			name: "a trap after a return",
			insns: listing("0 CMPQ\tAX, BX", "3 JCC\t20", "5 RET",
				"20 "+typ, "27 "+zero, "34 PCDATA\t$1, $1", "34 "+call, "39 "+nopAMD64, "40 RET"),
			last: map[int]int{3: 7}, starts: map[int]bool{20: true, 27: true, 34: true},
		},
		{
			name:  "padding before and between the loads belongs to the block",
			insns: listing("0 JCC\t16", "2 RET", "16 NOP", "20 "+typ, "27 NOP", "28 "+zero, "35 NOP", "40 "+call),
			last:  map[int]int{2: 7}, starts: map[int]bool{16: true, 20: true, 27: true, 28: true, 35: true, 40: true},
		},
		{
			name:  "the loads in the other order",
			insns: listing("0 "+zero, "7 "+typ, "14 "+call),
			last:  map[int]int{0: 2}, starts: map[int]bool{0: true, 7: true, 14: true},
		},
		{
			name:  "two blocks in a row",
			insns: listing("0 "+typ, "7 "+zero, "14 "+call, "19 "+typ, "26 "+zero, "33 "+call, "38 "+nopAMD64),
			last:  map[int]int{0: 2, 3: 6}, starts: map[int]bool{0: true, 7: true, 14: true, 19: true, 26: true, 33: true},
		},
		{
			name:  "a block of each type",
			insns: listing("0 "+typ, "7 "+zero, "14 "+call, "19 "+una, "26 "+zero, "33 "+call, "38 "+nopAMD64),
			last:  map[int]int{0: 2, 3: 6}, starts: map[int]bool{0: true, 7: true, 14: true},
			una: map[int]bool{19: true, 26: true, 33: true},
		},
		{
			name:  "arm64, with the base package's type",
			arch:  memTrapARM64,
			insns: listing("0 "+typ64, "8 "+zer64, "16 "+call, "20 "+nopARM64),
			last:  map[int]int{0: 3}, starts: map[int]bool{0: true, 8: true, 16: true},
		},
		{
			name:  "a panic with another type is left alone",
			insns: listing("0 LEAQ\ttype:m/pkg.other(SB), AX", "7 "+zero, "14 "+call),
			last:  map[int]int{}, starts: map[int]bool{},
		},
		{
			name: "a panic with a pointer to the type, or an array of it, is left alone",
			insns: listing("0 LEAQ\ttype:*m/pkg.memoryOutOfBounds(SB), AX", "7 "+zero, "14 "+call,
				"19 LEAQ\ttype:[0]m/pkg.memoryOutOfBounds(SB), AX", "26 "+zero, "33 "+call),
			last: map[int]int{}, starts: map[int]bool{},
		},
		{
			name:  "a panic with another value is left alone",
			insns: listing("0 "+typ, "7 MOVQ\tCX, BX", "10 "+call),
			last:  map[int]int{}, starts: map[int]bool{},
		},
		{
			name:  "the type in another register is left alone",
			insns: listing("0 LEAQ\ttype:m/pkg.memoryOutOfBounds(SB), CX", "7 "+zero, "14 "+call),
			last:  map[int]int{}, starts: map[int]bool{},
		},
		{
			name:  "a panic that a branch reaches past its first load is left alone",
			insns: listing("0 JCC\t12", "2 RET", "5 "+typ, "12 "+zero, "19 "+call),
			last:  map[int]int{}, starts: map[int]bool{},
		},
		{
			name:  "another call is left alone",
			insns: listing("0 "+typ, "7 "+zero, "14 CALL\tm/pkg.f(SB)"),
			last:  map[int]int{}, starts: map[int]bool{},
		},
		{
			name:  "code after the call stays",
			insns: listing("0 "+typ, "7 "+zero, "14 "+call, "19 MOVQ\tAX, BX", "22 RET"),
			last:  map[int]int{0: 2}, starts: map[int]bool{0: true, 7: true, 14: true},
		},
		{
			name:  "a no-op that a branch names stays",
			insns: listing("0 JCC\t21", "2 RET", "3 "+typ, "10 "+zero, "16 "+call, "21 "+nopAMD64, "22 RET"),
			last:  map[int]int{2: 4}, starts: map[int]bool{3: true, 10: true, 16: true},
		},
		{
			name:   "a no-op that a jump table names stays",
			insns:  listing("0 "+typ, "7 "+zero, "14 "+call, "19 "+nopAMD64),
			tables: map[int]bool{19: true},
			last:   map[int]int{0: 2}, starts: map[int]bool{0: true, 7: true, 14: true},
		},
		{
			name:   "a block that a jump table names",
			insns:  listing("0 "+typ, "7 "+zero, "14 "+call, "19 "+nopAMD64),
			tables: map[int]bool{0: true},
			last:   map[int]int{0: 3}, starts: map[int]bool{0: true, 7: true, 14: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arch := tc.arch
			if arch.nop == "" {
				arch = memTrapAMD64
			}
			labels := map[int]string{}
			for off := range tc.starts {
				labels[off] = "T"
			}
			for off := range tc.una {
				labels[off] = "U"
			}
			got := findMemTraps(tc.insns, arch, testBranchTarget, tc.tables)
			if !reflect.DeepEqual(got.last, tc.last) || !reflect.DeepEqual(got.labels, labels) {
				t.Errorf("got last %v labels %v, want last %v labels %v", got.last, got.labels, tc.last, labels)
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
