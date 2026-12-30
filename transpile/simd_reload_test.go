package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestVectorsWithoutMemory: a module needs no memory to compute with vectors.
func TestVectorsWithoutMemory(t *testing.T) {
	const wat = `(module
  (func $step (param v128 v128) (result v128)
    (i32x4.add (i32x4.mul (local.get 0) (local.get 1)) (v128.const i32x4 1 2 3 4)))
  (func (export "run") (param $n i32) (result i32)
    (local $v v128)
    (loop $again
      (local.set $v (call $step (local.get $v) (i32x4.splat (local.get $n))))
      (local.set $v (i8x16.shuffle 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 (local.get $v) (f32x4.convert_i32x4_s (local.get $v))))
      (br_if $again (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32.add (i32x4.extract_lane 3 (local.get $v)) (i8x16.bitmask (local.get $v)))))`
	requireSameAsPure(t, testfixture.WasmOf(t, wat), transpile.Options{}, `package main

import "prog/pkg"

func main() {
	m := pkg.New()
	if got := $CALL{Run}(9); got != -778050238 {
		panic(got)
	}
}
`)
}

// TestLoadAfterVectorStore: a scalar load reads what a vector store wrote,
// also if an earlier load or store of the same address had another value.
func TestLoadAfterVectorStore(t *testing.T) {
	requireSameAsPure(t, testfixture.Wasm(t, "cg_simd_reload.wasm"), transpile.Options{}, `package main

import (
	"fmt"

	"prog/pkg"
)

func main() {
	m := pkg.New()
	got := []int32{
		$CALL{Same}(64, 5),
		$CALL{Same}(64, 6),
		$CALL{Other}(64, 52, 7),
		$CALL{Other}(64, 68, 8),
		$CALL{Over}(64, 9),
		$CALL{Lane}(64, 3),
		$CALL{Next}(52, 4),
	}
	for i, want := range []int32{5, 5006, 6007, 7007, 9, 9003, 3003} {
		if got[i] != want {
			panic(fmt.Sprintf("call %d returns %d, not %d", i, got[i], want))
		}
	}
}
`)
}
