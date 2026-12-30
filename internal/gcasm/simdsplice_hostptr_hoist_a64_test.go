package gcasm

import (
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/simdfuse"
)

// hoistLoop builds a store-free do-while accumulate loop with two
// bump-carried pointers, two loads each (the carry threshold), and a
// carried accumulator.
func hoistLoop(exitGT bool) *simdfuse.Loop {
	sc := func(i int) simdfuse.Arg { return simdfuse.Arg{Kind: simdfuse.ArgScalar, Index: i} }
	cst := func(c int32) simdfuse.Arg { return simdfuse.Arg{Kind: simdfuse.ArgConst, Const: c} }
	nd := func(i int) simdfuse.Arg { return simdfuse.Arg{Kind: simdfuse.ArgNode, Index: i} }
	tree := &simdfuse.Tree{
		Name:       "simd_p_fxhoist",
		NumScalars: 2,
		NumPairs:   1,
		NeedsMem:   true,
		Nodes: []simdfuse.Node{
			{Op: "v128_load", Args: []simdfuse.Arg{sc(0), cst(0)}},
			{Op: "v128_load", Args: []simdfuse.Arg{sc(0), cst(16)}},
			{Op: "i32x4_add", Args: []simdfuse.Arg{nd(0), nd(1)}},
			{Op: "v128_load32_splat", Args: []simdfuse.Arg{sc(1), cst(0)}},
			{Op: "v128_load32_splat", Args: []simdfuse.Arg{sc(1), cst(4)}},
			{Op: "i32x4_add", Args: []simdfuse.Arg{nd(3), nd(4)}},
			{Op: "i32x4_add", Args: []simdfuse.Arg{nd(2), nd(5)}},
			{Op: "i32x4_add", Args: []simdfuse.Arg{{Kind: simdfuse.ArgPairIn, Index: 0}, nd(6)}},
		},
		Roots: []int{7},
	}
	l := &simdfuse.Loop{
		Tree:          tree,
		CarriedPairs:  [][2]int{{0, 7}},
		Bumps:         []simdfuse.LoopBump{{Scalar: 0, Delta: 32, DeltaScalar: -1}, {Scalar: 1, Delta: 8, DeltaScalar: -1}},
		CounterScalar: 2,
		Dec:           1,
		ExitScalars:   []int{0, 1, 2},
	}
	if exitGT {
		l.ExitGT = true
		l.ExitThresh = 1
	}
	return l
}

// prologueAndBody splits the emitted splice at its loop label.
func prologueAndBody(t *testing.T, body string) (string, string) {
	t.Helper()
	at := strings.Index(body, "gcasmfxl")
	if at < 0 {
		t.Fatalf("no loop label:\n%s", body)
	}
	return body[:at], body[at:]
}

func TestA64LoopCheckHoisting(t *testing.T) {
	for _, exitGT := range []bool{false, true} {
		var b strings.Builder
		spliced, wantsTrap, err := a64SpliceLoop(&b, hoistLoop(exitGT), &ConstPool{}, fuseTestOffs, "0", false)
		if err != nil || !spliced {
			t.Fatalf("exitGT=%v: spliced=%v err=%v", exitGT, spliced, err)
		}
		if !wantsTrap {
			t.Fatalf("exitGT=%v: hoisted checks need the trap stub", exitGT)
		}
		pro, body := prologueAndBody(t, b.String())
		// One whole-loop check per carried pointer, in the prologue.
		if c := strings.Count(pro, "CMP R27, R21"); c != 2 {
			t.Fatalf("exitGT=%v: want 2 hoisted checks, got %d:\n%s", exitGT, c, pro)
		}
		// The loop body carries no per-load checks.
		if strings.Contains(body, "CMP R27, R21") {
			t.Fatalf("exitGT=%v: per-load check left in body:\n%s", exitGT, body)
		}
		if exitGT {
			if !strings.Contains(pro, "CSEL GE, R27, ZR, R27") {
				t.Fatalf("floor trip count not clamped:\n%s", pro)
			}
		}
	}
}

// The address operand of a load may wrap at 2^32 while the lowest one of the
// pointer is in memory only if it is more than 2^17 ahead of it. The loads
// then keep their own range tests. The offset of an access never wraps.
func TestLoopTestWithFarLoad(t *testing.T) {
	for _, tt := range []struct {
		name            string
		operand, offset int32
		addr64          bool
		tests           int
	}{
		{"operand 2^17 ahead", 1 << 17, 0, false, 2},
		{"operand further ahead", 1<<17 + 1, 0, false, 1},
		{"operand further ahead, memory64", 1<<17 + 1, 0, true, 2},
		{"offset further ahead", 0, 1<<17 + 1, false, 2},
	} {
		loop := hoistLoop(false)
		loop.Tree.Addr64 = tt.addr64
		loop.Tree.Nodes[1].Args = []simdfuse.Arg{
			{Kind: simdfuse.ArgSum, Index: 0, Const: tt.operand}, {Kind: simdfuse.ArgConst, Const: tt.offset},
		}
		var b strings.Builder
		spliced, _, err := a64SpliceLoop(&b, loop, &ConstPool{}, fuseTestOffs, "0", false)
		if err != nil || !spliced {
			t.Fatalf("%s: spliced=%v err=%v", tt.name, spliced, err)
		}
		if pro, _ := prologueAndBody(t, b.String()); strings.Count(pro, "BLO "+a64SimdMemTrapLabel) != tt.tests {
			t.Errorf("%s: want the tests of %d pointers before the loop:\n%s", tt.name, tt.tests, pro)
		}
	}
}

// A load that relies on the range test of the load before it must not start
// from an address that only a later load tests: the sum of the later one may
// wrap at another address, and the load would then read 4 GiB too far.
func TestHostPointerStartsFromTestedAddress(t *testing.T) {
	cst := func(c int32) simdfuse.Arg { return simdfuse.Arg{Kind: simdfuse.ArgConst, Const: c} }
	load := func(op string, at int32, window ...simdfuse.Arg) simdfuse.Node {
		return simdfuse.Node{Op: op, Args: append([]simdfuse.Arg{{Kind: simdfuse.ArgSum, Const: at}, cst(0)}, window...)}
	}
	for _, tt := range []struct {
		name  string
		nodes []simdfuse.Node
		low   int64
	}{
		{"a group of loads", []simdfuse.Node{
			load("v128_load_rng", 48, cst(-48), cst(64)), load("v128_load_nc", 32), load("v128_load_nc", 0),
		}, 0},
		{"a load after the group", []simdfuse.Node{
			load("v128_load_rng", 48, cst(-16), cst(32)), load("v128_load_nc", 32), load("v128_load32_splat", 0),
		}, 32},
		{"two groups", []simdfuse.Node{
			load("v128_load_rng", 48, cst(-16), cst(32)), load("v128_load_nc", 32),
			load("v128_load_rng", 16, cst(-16), cst(32)), load("v128_load_nc", 0),
		}, 32},
	} {
		loop := &simdfuse.Loop{
			Tree:  &simdfuse.Tree{NumScalars: 1, Nodes: tt.nodes},
			Bumps: []simdfuse.LoopBump{{Scalar: 0, Delta: 64, DeltaScalar: -1}},
		}
		if hp := a64LoopHostPtrs(loop, []string{"R11"})[0]; hp == nil || hp.low != tt.low {
			t.Errorf("%s: the pointer is %+v, want it to start at %d", tt.name, hp, tt.low)
		}
	}
}

// A loop may run so often that a pointer goes 2^64 or further. It then traps
// at the pages past the memory, also where the test before the loop takes the
// distance for a short one: only the text shows whether the test sees it.
func TestLoopTestOfLongDistance(t *testing.T) {
	wide, narrow := hoistLoop(true), hoistLoop(true)
	wide.CounterWide, wide.Tree.Addr64 = true, true
	narrow.Tree.Addr64 = true
	for _, tt := range []struct {
		name   string
		splice func(*strings.Builder) (bool, bool, error)
		want   string
	}{
		{"amd64", func(b *strings.Builder) (bool, bool, error) {
			return x64SpliceLoop(b, wide, &ConstPool{}, fuseTestOffs, "0", false, 0)
		}, "\tIMUL3Q $32, AX, AX\n\tJCS " + x64SimdMemTrapLabel + "\n"},
		{"arm64", func(b *strings.Builder) (bool, bool, error) {
			return a64SpliceLoop(b, wide, &ConstPool{}, fuseTestOffs, "0", false)
		}, "\tUMULH R26, R27, R22\n\tCBNZ R22, " + a64SimdMemTrapLabel + "\n"},
		// A counter of 32 bits that starts at 0 stands for 2^32 iterations.
		{"arm64, from 0", func(b *strings.Builder) (bool, bool, error) {
			return a64SpliceLoop(b, hoistLoop(false), &ConstPool{}, fuseTestOffs, "0", false)
		}, "\tSUBW $1, " + a64FusedArgReg(3) + ", R27\n"},
		// The lowest counter is the highest one after the first iteration.
		{"amd64, to a floor", func(b *strings.Builder) (bool, bool, error) {
			return x64SpliceLoop(b, narrow, &ConstPool{}, fuseTestOffs, "0", false, 0)
		}, "\tLEAL -1(" + x64FusedArgRegs[3] + "), AX\n\tSUBL $1, AX\n\tJLT "},
		{"arm64, to a floor", func(b *strings.Builder) (bool, bool, error) {
			return a64SpliceLoop(b, narrow, &ConstPool{}, fuseTestOffs, "0", false)
		}, "\tSUBW $1, " + a64FusedArgReg(3) + ", R27\n\tSUBSW $1, R27, R27\n\tCSEL GE, R27, ZR, R27\n"},
	} {
		var b strings.Builder
		spliced, _, err := tt.splice(&b)
		if err != nil || !spliced {
			t.Fatalf("%s: spliced=%v err=%v", tt.name, spliced, err)
		}
		if pro, _ := prologueAndBody(t, b.String()); !strings.Contains(pro, tt.want) {
			t.Errorf("%s: no\n%sbefore the loop:\n%s", tt.name, tt.want, pro)
		}
	}
}

func TestA64LoopCheckHoistingSkipsPreTest(t *testing.T) {
	l := hoistLoop(false)
	l.PreTest = true
	var b strings.Builder
	spliced, _, err := a64SpliceLoop(&b, l, &ConstPool{}, fuseTestOffs, "0", false)
	if err != nil || !spliced {
		t.Fatalf("spliced=%v err=%v", spliced, err)
	}
	pro, body := prologueAndBody(t, b.String())
	// A pre-tested loop may run zero trips: checks stay per load.
	if strings.Contains(pro, "CMP R27, R21") {
		t.Fatalf("hoisted check on a pre-tested loop:\n%s", pro)
	}
	if !strings.Contains(body, "CMP R27, R21") {
		t.Fatalf("per-load checks missing from body:\n%s", body)
	}
}

func TestA64LoopCheckHoistingSkipsStores(t *testing.T) {
	l := hoistLoop(false)
	l.Tree.Nodes = append(l.Tree.Nodes, simdfuse.Node{Op: "v128_store", Args: []simdfuse.Arg{
		{Kind: simdfuse.ArgScalar, Index: 0}, {Kind: simdfuse.ArgConst, Const: 0},
		{Kind: simdfuse.ArgNode, Index: 7},
	}})
	l.Tree.NoResult = true
	l.Tree.Roots = nil
	l.CarriedPairs = nil
	var b strings.Builder
	spliced, _, err := a64SpliceLoop(&b, l, &ConstPool{}, fuseTestOffs, "0", false)
	if err != nil || !spliced {
		t.Skipf("store loop refused outright (acceptable): spliced=%v err=%v", spliced, err)
	}
	pro, _ := prologueAndBody(t, b.String())
	if strings.Contains(pro, "CMP R27, R21") {
		t.Fatalf("hoisted check on a store-carrying loop:\n%s", pro)
	}
}

// Register assignment must not depend on map iteration order: the
// carried pointers' scalars get freeRegs in ascending scalar order,
// every run.
func TestA64LoopHostPtrsAssignmentOrder(t *testing.T) {
	for i := 0; i < 64; i++ {
		ptrs := a64LoopHostPtrs(hoistLoop(false), []string{"R7", "R8"})
		if ptrs == nil {
			t.Fatal("no carried pointers")
		}
		if got := ptrs[0].reg; got != "R7" {
			t.Fatalf("scalar 0 got %s, want R7", got)
		}
		if got := ptrs[1].reg; got != "R8" {
			t.Fatalf("scalar 1 got %s, want R8", got)
		}
	}
}
