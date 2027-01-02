package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// A function whose region of SIMD instructions needs more registers than there
// are for it keeps its Go body: here each loop multiplies a vector by a product
// of five loads, of which four wait in registers for the last one. The waiting
// loop in front has the assembly made from the region by default, too.
func TestSimdRegionPastTheRegisters(t *testing.T) {
	t.Parallel()
	const product = `(f32x4.mul (v128.load offset=16 (local.get $q)) (f32x4.splat
		(f32.mul (f32.load (local.get $x))
			(f32.mul (f32.load offset=4 (local.get $x))
				(f32.mul (f32.load offset=8 (local.get $x))
					(f32.mul (f32.load offset=12 (local.get $x)) (f32.load offset=16 (local.get $x))))))))`
	bin := testfixture.WasmOf(t, `(module
  (memory 1 1 shared)
  (func (export "set") (param $a i32) (param $x f32) (f32.store (local.get $a) (local.get $x)))
  (func (export "get") (param $a i32) (result f32) (f32.load (local.get $a)))
  (func (export "scale") (param $q i32) (param $x i32) (param $n i32) (local $k i32)
    (local.set $k (local.get $n))
    (loop $wait (br_if $wait (i32.eqz (i32.atomic.load (local.get $x)))))
    (loop $add
      (v128.store (local.get $q) (f32x4.add (v128.load (local.get $q)) `+product+`))
      (local.set $q (i32.add (local.get $q) (i32.const 32)))
      (br_if $add (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (loop $sub
      (v128.store (local.get $q) (f32x4.sub (v128.load (local.get $q)) `+product+`))
      (local.set $q (i32.add (local.get $q) (i32.const 32)))
      (br_if $sub (local.tee $k (i32.sub (local.get $k) (i32.const 1)))))))`)
	for name, opts := range map[string]transpile.Options{
		"default": {},
		"steps":   {StepBudget: true},
		"pure":    {PureOnly: true},
	} {
		for layout, multi := range map[string]bool{"single": false, "multi": true} {
			t.Run(name+"/"+layout, func(t *testing.T) {
				t.Parallel()
				dir, _ := writeProgram(t, bin, opts, multi, `package main

import (
	"fmt"

	"prog/pkg"
)

func main() {
	m := pkg.New()
	const x, q = 64, 128
	for i := range int32(5) {
		$CALL{Set}(x+4*i, float32(i+1)) // the product is 120
	}
	for i := range int32(8) {
		for j := range int32(4) {
			$CALL{Set}(q+16*i+4*j, float32(i%2+j))
		}
	}
	$CALL{Scale}(q, x, 2)
	for i := range int32(4) {
		fmt.Println($CALL{Get}(q+32*i), $CALL{Get}(q+32*i+4), $CALL{Get}(q+32*i+8), $CALL{Get}(q+32*i+12))
	}
}
`)
				requireOutput(t, dir, "120 241 362 483\n120 241 362 483\n-120 -239 -358 -477\n-120 -239 -358 -477\n")
			})
		}
	}
}
