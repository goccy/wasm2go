package transpile_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// f16Conversion returns the conversion of x, whose bits are w, to the bits of an
// f16, as C compilers write it with the locals f16ConversionLocals.
func f16Conversion(x, w string) string {
	return fmt.Sprintf(`(i32.or
      (select (i32.const 0x7e00)
        (i32.add
          (i32.and (i32.shr_u (local.tee $v (i32.reinterpret_f32 (f32.add
            (f32.mul (f32.mul (f32.abs %s) (f32.const 0x1p+112)) (f32.const 0x1p-110))
            (f32.reinterpret_i32 (i32.add (i32.const 0x07800000) (i32.and (i32.const 0x7f800000) (i32.shr_u
              (select (i32.const 0x71000000) (local.tee $double (i32.shl (local.tee $w %s) (i32.const 1)))
                (i32.le_u (local.get $double) (i32.const 0x71000000)))
              (i32.const 1))))))))
            (i32.const 13)) (i32.const 0x7c00))
          (i32.and (local.get $v) (i32.const 0xfff)))
        (i32.gt_u (local.get $double) (i32.const 0xff000000)))
      (i32.and (i32.shr_u (local.get $w) (i32.const 16)) (i32.const 0x8000)))`, x, w)
}

const f16ConversionLocals = `(local $v i32) (local $w i32) (local $double i32)`

// The software conversion of an f32 to the bits of an f16 becomes an addition
// that a table decides. Each package has a table of its own, so it works, too,
// where the assembler cannot spell the import path. What is converted is
// a parameter, a value from the memory of which only the bits are there, and a
// product, which must be rounded before the conversion adds something to it.
func TestF16Conversion(t *testing.T) {
	single, multi := requireSameAsPure(t, testfixture.WasmOf(t, `(module
  (memory (export "memory") 1)
  (func (export "half") (param $x f32) (result i32) `+f16ConversionLocals+`
    `+f16Conversion(`(local.get $x)`, `(i32.reinterpret_f32 (local.get $x))`)+`)
  (func (export "loaded") (param $x f32) (result i32) `+f16ConversionLocals+` (local $bits i32)
    (f32.store (i32.const 8) (local.get $x))
    (local.set $bits (i32.load (i32.const 8)))
    `+f16Conversion(`(f32.reinterpret_i32 (local.get $bits))`, `(local.get $bits)`)+`)
  (func (export "product") (param $x f32) (param $y f32) (result i32) `+f16ConversionLocals+` (local $p f32)
    (local.set $p (f32.mul (local.get $x) (local.get $y)))
    `+f16Conversion(`(local.get $p)`, `(i32.reinterpret_f32 (local.get $p))`)+`))`), transpile.Options{OutputImportPath: "prog/go-pkg"}, `package main

import (
	"fmt"
	"math"

	"prog/go-pkg"
)

// half is the conversion by its definition, for the x that an f16 has no NaN for:
// the multiple of the last place that is the nearest, in float64 without an error.
func half(x float32) int32 {
	sign := int32(math.Float32bits(x)>>31) << 15
	a := math.Abs(float64(x))
	if x != x {
		return sign | 0x7e00
	}
	if a >= 65520 {
		return sign | 0x7c00
	}
	exp := -24
	if a >= 0x1p-14 {
		_, exp = math.Frexp(a)
		exp -= 11
	}
	return sign | (int32(exp+24)<<10 + int32(math.RoundToEven(math.Ldexp(a, -exp))))
}

func main() {
	m := pkg.New()
	// every sign, exponent and mantissa of an f16, each with what decides how the
	// 13 bits below it round: nothing, a little, and around the half
	for high := range uint32(1 << 19) {
		for _, low := range []uint32{0, 1, 0xfff, 0x1000, 0x1001, 0x1fff} {
			x, y := math.Float32frombits(high<<13 | low), float32(1.2345678)
			want, product := half(x), half(float32(x*y))
			if a, b, c := $CALL{Half}(x), $CALL{Loaded}(x), $CALL{Product}(x, y); a != want || b != want || c != product {
				panic(fmt.Sprint(x, ": ", a, b, c, ", want ", want, want, product))
			}
		}
	}
}
`)
	for name, asm := range map[string]map[string]string{"one package": single, "several": multi} {
		if !strings.Contains(asm[runtime.GOARCH+".s"], "f16Rounding") {
			t.Errorf("%s: the assembly does not read the table", name)
		}
	}
}

// The table is there for assembly that runs while the variables of its package
// are still being initialized.
func TestF16ConversionInInitialization(t *testing.T) {
	t.Parallel()
	dir, _ := writeProgram(t, testfixture.WasmOf(t, `(module
  (func (export "half") (param $x f32) (result i32) `+f16ConversionLocals+`
    `+f16Conversion(`(local.get $x)`, `(i32.reinterpret_f32 (local.get $x))`)+`))`), transpile.Options{}, false, `package main

import (
	"fmt"

	"prog/pkg"
)

func main() { fmt.Println(pkg.Early) }
`)
	if err := os.WriteFile(filepath.Join(dir, "pkg", "early.go"), []byte("package pkg\n\nvar Early = New().Half(1)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	requireOutput(t, dir, "15360\n")
}

// The divisions and the conversion are in the function itself also where it is so
// large that Go's compiler inlines only the smallest functions: from 5,000 nodes
// on.
func TestDivisionAndF16ConversionInLargeFunction(t *testing.T) {
	single, multi := requireSameAsPure(t, testfixture.WasmOf(t, `(module
  (func (export "large") (param $a i32) (param $b i32) (result i32) `+f16ConversionLocals+` (local $x f32)
    `+strings.Repeat(`(local.set $a (i32.add (i32.mul (local.get $a) (local.get $b)) (i32.const 3)))
    `, 2000)+`
    (local.set $x (f32.convert_i32_s (i32.div_s (local.get $a) (local.get $b))))
    (i32.add (i32.div_u (local.get $a) (local.get $b))
      `+f16Conversion(`(local.get $x)`, `(i32.reinterpret_f32 (local.get $x))`)+`)))`), transpile.Options{}, `package main

import (
	"fmt"

	"prog/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println($CALL{Large}(5, 7), $CALL{Large}(-5, 1<<20))
}
`)
	want := map[string][]string{"arm64": {"SDIVW", "UDIVW", "f16Rounding"}, "amd64": {"IDIVL", "DIVL", "f16Rounding"}}
	for name, asm := range map[string]map[string]string{"one package": single, "several": multi} {
		for _, word := range want[runtime.GOARCH] {
			if !regexp.MustCompile(`\b` + word + `\b`).MatchString(asm[runtime.GOARCH+".s"]) {
				t.Errorf("%s: the assembly has no %s", name, word)
			}
		}
	}
}

// The divisions of all types, with their traps, with constants on both sides, in
// a loop, and of numbers from vectors.
func TestDivision(t *testing.T) {
	requireSameAsPure(t, testfixture.WasmOf(t, `(module
  (func (export "div32s") (param i32 i32) (result i32) (i32.div_s (local.get 0) (local.get 1)))
  (func (export "div32u") (param i32 i32) (result i32) (i32.div_u (local.get 0) (local.get 1)))
  (func (export "div64s") (param i64 i64) (result i64) (i64.div_s (local.get 0) (local.get 1)))
  (func (export "div64u") (param i64 i64) (result i64) (i64.div_u (local.get 0) (local.get 1)))
  (func (export "constants") (param $x i32) (result i32)
    (i32.add (i32.div_s (local.get $x) (i32.const -1)) (i32.add (i32.div_s (local.get $x) (i32.const 10))
      (i32.add (i32.div_u (i32.const -2147483648) (local.get $x)) (i32.div_u (local.get $x) (i32.const -1))))))
  (func (export "by0s") (result i32) (i32.div_s (i32.const 1) (i32.const 0)))
  (func (export "by0u") (result i64) (i64.div_u (i64.const -1) (i64.const 0)))
  (func (export "overflow") (result i64) (i64.div_s (i64.const 0x8000000000000000) (i64.const -1)))
  (func (export "lanes") (param $x i32) (param $y i32) (result i32)
    (i32.add
      (i32.div_s (i32x4.extract_lane 1 (i32x4.add (i32x4.splat (local.get $x)) (i32x4.splat (local.get $y))))
        (i32x4.extract_lane 2 (i32x4.sub (i32x4.splat (local.get $x)) (i32x4.splat (local.get $y)))))
      (i32.div_u (i32x4.extract_lane 3 (i32x4.splat (local.get $x))) (i32x4.extract_lane 0 (i32x4.splat (local.get $y))))))
  (func (export "sum") (param $x i32) (param $y i32) (result i64) (local $sum i64)
    (loop $next
      (local.set $sum (i64.add (local.get $sum) (i64.extend_i32_s (i32.div_s (local.get $x) (local.get $y)))))
      (local.set $sum (i64.add (local.get $sum) (i64.extend_i32_s (i32.div_s (local.get $y) (local.get $x)))))
      (local.set $sum (i64.add (local.get $sum) (i64.div_s (i64.extend_i32_s (local.get $x)) (i64.extend_i32_s (local.get $y)))))
      (br_if $next (local.tee $x (i32.sub (local.get $x) (i32.const 1)))))
    (local.get $sum)))`), transpile.Options{OutputImportPath: "prog/pkg"}, `package main

import (
	"fmt"
	"math"

	"prog/pkg"
)

// result returns what f does, or its trap.
func result(f func() int64) (result any) {
	defer setTrap(&result)
	return f()
}

func setTrap(result *any) {
	if r := recover(); r != nil {
		*result = r
	}
}

// quotient returns what the division of x by y has to give, of numbers of which
// least is the smallest.
func quotient(x, y, least int64) any {
	switch {
	case y == 0:
		return "wasm: integer divide by zero"
	case y == -1 && x == least:
		return "wasm: integer overflow"
	}
	return x / y
}

func main() {
	m := pkg.New()
	numbers := []int64{math.MinInt64, math.MinInt64 + 1, math.MinInt32, math.MinInt32 + 1, -7, -2, -1, 0, 1, 2, 7, math.MaxInt32, math.MaxInt64}
	for _, x := range numbers {
		for _, y := range numbers {
			x32, y32 := int32(x), int32(y)
			got := result(func() int64 { return int64($CALL{Div32s}(x32, y32)) })
			if want := quotient(int64(x32), int64(y32), math.MinInt32); got != want {
				panic(fmt.Sprint(x32, "/", y32, " = ", got, ", want ", want))
			}
			got = result(func() int64 { return $CALL{Div64s}(x, y) })
			if want := quotient(x, y, math.MinInt64); got != want {
				panic(fmt.Sprint(x, "/", y, " = ", got, ", want ", want))
			}
			got = result(func() int64 { return int64(uint32($CALL{Div32u}(x32, y32))) })
			if want := quotient(int64(uint32(x32)), int64(uint32(y32)), math.MinInt64); got != want {
				panic(fmt.Sprint(uint32(x32), "/", uint32(y32), " = ", got, ", want ", want))
			}
			fmt.Println(result(func() int64 { return $CALL{Div64u}(x, y) }))
		}
		fmt.Println(result(func() int64 { return $CALL{Sum}(1000, int32(x)) }))
		fmt.Println(result(func() int64 { return int64($CALL{Constants}(int32(x))) }))
	}
	got, sum, lanes := $CALL{Div64u}(-1, 10), $CALL{Constants}(7), $CALL{Lanes}(30, 10)
	if got != math.MaxUint64/10 || sum != -7+0+306783378+0 || lanes != 40/20+30/10 {
		panic(fmt.Sprint(got, sum, lanes))
	}
	fmt.Println(result(func() int64 { return int64($CALL{By0s}()) }), result(func() int64 { return $CALL{By0u}() }))
	fmt.Println(result(func() int64 { return $CALL{Overflow}() }))
}
`)
}
