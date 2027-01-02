package transpile_test

import (
	"fmt"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestLeavesOfTables: a function that only calls through a table reach, that
// calls none itself and that has no loops and vectors keeps its Go body, which
// takes its arguments in registers as such a call passes them. Any other one is
// assembly.
func TestLeavesOfTables(t *testing.T) {
	const wat = `(module
  (type $op (func (param i32 i32) (result i32)))
  (memory 1)
  (global $n (mut i32) (i32.const 0))
  (table 10 10 funcref)
  (elem (i32.const 0) func $less $load $through $direct $calls $exported $vector $trap $copy $loop)
  (func $less (type $op) (i32.lt_s (local.get 0) (local.get 1)))
  (func $load (type $op) (global.set $n (i32.add (global.get $n) (i32.const 1)))
    (i32.store (local.get 0) (local.get 1))
    (i32.add (i32.load8_u offset=1 (local.get 0)) (global.get $n)))
  (func $through (type $op) (call_indirect (type $op) (local.get 1) (local.get 0) (i32.const 0)))
  (func $direct (type $op) (i32.div_s (local.get 0) (local.get 1)))
  (func $calls (type $op) (local $i i32) (local $sum i32)
    (loop $again
      (local.set $sum (i32.add (local.get $sum) (call $direct (i32.add (local.get 0) (local.get $i)) (local.get 1))))
      (br_if $again (i32.lt_u (local.tee $i (i32.add (local.get $i) (i32.const 1))) (i32.const 9))))
    (i32.add (local.get $sum) (call $direct (local.get 1) (local.get 0))))
  (func $exported (export "exported") (type $op) (i32.sub (local.get 0) (local.get 1)))
  (func $vector (type $op) (i32x4.extract_lane 2 (i32x4.mul (i32x4.splat (local.get 0)) (i32x4.splat (local.get 1)))))
  (func $trap (type $op) (if (local.get 0) (then (unreachable))) (local.get 1))
  (func $copy (type $op) (v128.store (local.get 0) (v128.load (local.get 1))) (i32.load offset=12 (local.get 0)))
  (func $loop (type $op)
    (loop $again
      (local.set 1 (i32.xor (i32.mul (local.get 1) (i32.const 31)) (local.get 0)))
      (br_if $again (local.tee 0 (i32.shr_u (local.get 0) (i32.const 3)))))
    (local.get 1))
  (func (export "apply") (param $op i32) (param i32 i32) (result i32)
    (call_indirect (type $op) (local.get 1) (local.get 2) (local.get $op))))`
	single, multi := requireSameAsPure(t, testfixture.WasmOf(t, wat), transpile.Options{}, `package main

import (
	"fmt"

	"prog/pkg"
)

func ignore() { recover() }

func try(f func() int32) (result any) {
	result = "trap"
	defer ignore()
	return f()
}

func main() {
	m := pkg.New()
	for op := range int32(11) {
		for _, x := range []int32{0, 1, -5, 300, 65535, 1 << 20} {
			for _, y := range []int32{7, 0, x} {
				fmt.Println(op, x, y, try(func() int32 { return $CALL{Apply}(op, x, y) }))
			}
		}
	}
}
`)
	for layout, asm := range map[string]map[string]string{"single": single, "multi": multi} {
		for i, want := range []bool{false, false, false, true, true, true, true, false, true, true, true} {
			text := regexp.MustCompile(fmt.Sprintf(`(?m)^TEXT ·[Ff]n%d\(SB\)`, i))
			if got := text.MatchString(asm[runtime.GOARCH+".s"]); got != want {
				t.Errorf("%s: function %d is assembly: %v, want %v", layout, i, got, want)
			}
		}
	}
	// The body for CPUs without AVX is made from the Go body.
	if runtime.GOARCH == "amd64" && !strings.Contains(multi["amd64.s"], "TEXT ·Fn6noavx(SB)") {
		t.Error("no assembly of the function with vectors for CPUs without AVX")
	}
}
