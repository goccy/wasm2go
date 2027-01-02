package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
)

// A product with 1 or -1, and a quotient by it, make a signaling NaN a quiet one,
// as every other operation does.
func TestUnitFactorsMakeNaNsQuiet(t *testing.T) {
	t.Parallel()
	bin := testfixture.WasmOf(t, `(module
  (func (export "f32") (param $bits i32) (result i32) (local $x f32) (local $y f32)
    (local.set $x (f32.reinterpret_i32 (local.get $bits)))
    (i32.and
      (i32.and (i32.reinterpret_f32 (f32.mul (local.get $x) (f32.const 1))) (i32.reinterpret_f32 (f32.mul (f32.const -1) (local.get $x))))
      (i32.and (i32.reinterpret_f32 (f32.div (local.get $x) (f32.const 1))) (i32.reinterpret_f32 (f32.div (local.get $x) (f32.const -1))))))
  (func (export "f64") (param $bits i64) (result i64) (local $x f64)
    (local.set $x (f64.reinterpret_i64 (local.get $bits)))
    (i64.and
      (i64.and (i64.reinterpret_f64 (f64.mul (local.get $x) (f64.const 1))) (i64.reinterpret_f64 (f64.mul (f64.const -1) (local.get $x))))
      (i64.and (i64.reinterpret_f64 (f64.div (local.get $x) (f64.const 1))) (i64.reinterpret_f64 (f64.div (local.get $x) (f64.const -1))))))
  (func (export "numbers") (param $x f64) (result f64)
    (f64.add (f64.mul (local.get $x) (f64.const -1)) (f64.div (f64.const 1) (local.get $x)))))`)
	requireOfEachLayout(t, bin, `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	fmt.Printf("%#x %#x %v", pkg.F32(m, 0x7fa00001), pkg.F64(m, 0x7ff4000000000001), pkg.Numbers(m, 4))
}
`, "0x7fe00001 0x7ffc000000000001 -3.75")
}
