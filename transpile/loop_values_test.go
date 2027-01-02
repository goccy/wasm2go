package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// requireVectorLoopOutput makes the calls on the fixture, whose functions are
// vector loops, and requires the output of the pure Go bodies. With a step
// budget, the assembly of such a function comes from the compiler's listing,
// with fused regions.
func requireVectorLoopOutput(t *testing.T, fixture, calls string) {
	t.Helper()
	bin, main := testfixture.Wasm(t, fixture), resultMain(calls)
	want := pureOutput(t, bin, transpile.Options{}, main)
	own, _ := writeProgram(t, bin, transpile.Options{}, false, main)
	listing, _ := writeProgram(t, bin, transpile.Options{StepBudget: true}, false, main)
	listings, _ := writeProgram(t, bin, transpile.Options{StepBudget: true}, true, main)
	requireFusedRegion(t, fixture)
	for _, dir := range []string{own, listing, listings} {
		requireOutput(t, dir, want)
	}
}

// requireFusedRegion requires that the fixture has SIMD instructions that are
// fused if its functions count their steps.
func requireFusedRegion(t *testing.T, fixture string) {
	t.Helper()
	if len(translateFused(t, fixture, transpile.Options{StepBudget: true, PureOnly: true}).FusedSimd) == 0 {
		t.Error("no region of SIMD instructions is fused")
	}
}

// A vector loop uses the value that each iteration computes, not the one of
// the first iteration.
func TestVectorLoopsOfVaryingValues(t *testing.T) {
	t.Parallel()
	requireVectorLoopOutput(t, "cg_vector_loop_varying.wasm", `
	for i := range int32(256) {
		$CALL{Poke}(4*i, 1<<(i%29))
	}
	for _, n := range []int32{1, 2, 3, 7} {
		result(func() int32 { return $CALL{Nshl}(0x20, n) })
		result(func() int32 { return $CALL{Pshl}(0x20, n) })
		result(func() int32 { return $CALL{Pand}(0x20, n) })
		result(func() int32 { return $CALL{Nsub}(0x20, n) })
		result(func() int32 { return $CALL{Nsplat}(0x20, n) })
		result(func() int32 { return $CALL{Index}(0x20, n) })
		result(func() int32 { return $CALL{Plain}(0x20, 0x40, n) })
	}
`)
}

// The Go body of a function may be written with labels and gotos, with the
// vector loop in the function's list of statements or in an arm.
func TestVectorLoopsAmongGotos(t *testing.T) {
	t.Parallel()
	requireVectorLoopOutput(t, "cg_vector_goto_loops.wasm", `
	for f := range int32(2) {
		for _, p := range []int32{0, 1000, 65472, 65504, 65520, -32} {
			for _, rounds := range []int32{0, 1, 2, 3, 80} {
				for _, n := range []int32{1, 2, 3, 4, 9} {
					$CALL{Fill}()
					fmt.Print(f, p, rounds, n, ": ")
					run := func() {
						defer printTrap()
						fmt.Println($CALL{Run}(f, p, rounds, n))
					}
					run()
					fmt.Println($CALL{Seen}())
				}
			}
		}
	}
`)
}

// What is read after a vector loop has the value that the last iteration left
// in it, or the one before the loop if none ran, and what an iteration reads
// has the one of that iteration.
func TestVectorLoopValues(t *testing.T) {
	t.Parallel()
	requireVectorLoopOutput(t, "cg_vector_loop_values.wasm", `
	for f := range int32(33) {
		for _, a := range [][4]int32{
			{0, 8192, 256, 3},
			{1024, 1024, 1024, 1},
			{1024, 1032, 1040, 2},
			{4096, 4064, 4128, 5},
			{65472, 64, 32, 1},
			{65488, 65504, 65532, 1},
			{64, 65488, 65533, 4},
			{-16, 8192, 256, 3},
			{-32, 0, 64, 1},
			{-48, 16, -64, 2},
			{-64, 256, 64, 1},
			{8192, -16, 40, 1},
			{100, 200, -200, 2},
		} {
			for _, n := range []int32{0, 1, 2, 3, 4, 9} {
				if n == 0 && f > 7 {
					continue // 2^32 iterations
				}
				$CALL{Fill}()
				fmt.Print(f, a, n, ": ")
				run := func() {
					defer printTrap()
					fmt.Println($CALL{Run}(f, a[0], a[1], a[2], a[3], n))
				}
				run()
				fmt.Println($CALL{Sum}())
			}
		}
	}
`)
}
