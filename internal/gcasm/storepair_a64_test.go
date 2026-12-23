package gcasm

import "testing"

// TestA64StorePair pins when two argument stores of a marshalled call
// become one store-pair instruction: adjacent slots, one width class, an
// offset the instruction encodes.
func TestA64StorePair(t *testing.T) {
	reg := func(k ArgKind, r string, off int) RegAssignment {
		return RegAssignment{Kind: k, Reg: r, StackOf: off}
	}
	for _, tc := range []struct {
		name   string
		lo, hi RegAssignment
		want   string
	}{
		{"two int64", reg(ArgPtr, "R0", 0), reg(ArgI64, "R1", 8), "STP"},
		{"two int32", reg(ArgI32, "R2", 16), reg(ArgU32, "R3", 20), "STPW"},
		{"two float64", reg(ArgF64, "F0", 8), reg(ArgF64, "F1", 16), "FSTPD"},
		{"two float32", reg(ArgF32, "F0", 8), reg(ArgF32, "F1", 12), "FSTPS"},
		{"widths differ", reg(ArgI32, "R0", 0), reg(ArgI64, "R1", 8), ""},
		{"register files differ", reg(ArgI64, "R0", 0), reg(ArgF64, "F0", 8), ""},
		{"slots not adjacent", reg(ArgI32, "R0", 0), reg(ArgI32, "R1", 8), ""},
		{"stack argument", reg(ArgI64, "R0", 0), RegAssignment{Kind: ArgI64, StackOf: 8}, ""},
		{"offset out of reach", reg(ArgI32, "R0", 248), reg(ArgI32, "R1", 252), ""},
		{"offset at the reach", reg(ArgI64, "R0", 496), reg(ArgI64, "R1", 504), "STP"},
	} {
		got, ok := a64StorePair(tc.lo, tc.hi, 8)
		if ok != (tc.want != "") || got != tc.want {
			t.Errorf("%s: a64StorePair = %q, %v; want %q", tc.name, got, ok, tc.want)
		}
	}
}
