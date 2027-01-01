package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// operationsWat has functions that compute with vectors and do what assembly has
// no instructions for, each with vectors that it needs again afterwards.
const operationsWat = `(module
  (type $scalar (func (param i32 i64) (result i64)))
  (type $vector (func (param v128 i32) (result v128)))
  (type $several (func (param i32 v128) (result f32 v128 i32)))
  (import "env" "scale" (func $scale (param i32 f64) (result f64)))
  (import "env" "split" (func $split (param v128) (result i64 f32 i64)))
  (import "env" "note" (func $note (param i64)))
  (memory 1 8)
  (data $letters "abcdefghijklmnopqrstuvwxyz")
  (table $t 8 funcref)
  (elem (i32.const 0) $sum $difference $negate $three)
  (table $u 8 funcref)
  (elem $late func $difference $sum)
  (tag $e (param i32 f64 v128))

  (func $sum (param i32 i64) (result i64) (i64.add (i64.extend_i32_s (local.get 0)) (local.get 1)))
  (func $difference (param i32 i64) (result i64) (i64.sub (i64.extend_i32_s (local.get 0)) (local.get 1)))
  (func $negate (param $v v128) (param $x i32) (result v128)
    (i32x4.neg (i32x4.replace_lane 2 (local.get $v) (local.get $x))))

  ;; Several results, of a function that calls itself and through a table.
  (func $three (export "three") (param $n i32) (param $v v128) (result f32 v128 i32) (local $f f32) (local $w v128) (local $x i32)
    (v128.store (i32.const 64) (i32x4.add (local.get $v) (v128.load (i32.const 64))))
    (if (i32.eqz (local.get $n))
      (then (return (f32.const 1.5) (v128.load (i32.const 64)) (i32.const 7))))
    (call $three (i32.sub (local.get $n) (i32.const 1)) (v128.not (local.get $v)))
    (local.set $x) (local.set $w) (local.set $f)
    (f32.add (local.get $f) (f32.const 0.25))
    (i32x4.add (local.get $v) (local.get $w))
    (i32.mul (local.get $x) (i32.const 3)))
  ;; One whose assembly comes from its Go body, as it has no vectors.
  (func $two (param $n i32) (param $x i64) (result i64 i32)
    (if (i32.eqz (local.get $n)) (then (return (local.get $x) (i32.const 5))))
    (call $two (i32.sub (local.get $n) (i32.const 1)) (i64.mul (local.get $x) (i64.const 3)))
    (i32.add (local.get $n)))
  (func (export "two") (param $n i32) (result i64) (local $v v128) (local $x i32)
    (local.set $v (v128.not (v128.load (i32.const 64))))
    (call $two (local.get $n) (i64.const 7))
    (local.set $x)
    (i64.add (i64.extend_i32_s (local.get $x)))
    (v128.store (i32.const 64) (local.get $v)))
  (func (export "threeOfTable")(param $n i32) (param $v v128) (result i32 v128) (local $w v128) (local $x i32)
    (call_indirect $t (type $several) (local.get $n) (local.get $v) (i32.const 3))
    (local.set $x) (local.set $w)
    (i32.add (i32.trunc_sat_f32_s) (local.get $x))
    (v128.store (i32.const 64) (local.get $v))
    (v128.xor (local.get $v) (local.get $w)))

  (func (export "table") (param $at i32) (param $x i64) (result i64) (local $v v128)
    (local.set $v (v128.not (v128.load (i32.const 0))))
    (local.set $x (call_indirect $t (type $scalar) (local.get $at) (local.get $x) (local.get $at)))
    (v128.store (i32.const 0) (local.get $v))
    (i64.add (local.get $x) (i64.load (i32.const 8))))
  (func (export "vectorTable") (param $at i32) (param $v v128) (result v128) (local $w v128)
    (local.set $w (v128.xor (local.get $v) (v128.load (i32.const 16))))
    (v128.xor (local.get $w) (call_indirect $t (type $vector) (local.get $v) (i32.const 9) (local.get $at))))
  (func (export "changeTable") (param $at i32) (result i32)
    (v128.store (i32.const 0) (v128.not (v128.load (i32.const 0))))
    (table.init $u $late (local.get $at) (i32.const 0) (i32.const 2))
    (elem.drop $late)
    (table.copy $t $u (i32.const 4) (i32.const 0) (i32.const 4))
    (i32.add (table.size $t) (i32.load (i32.const 0))))

  (func (export "host") (param $x i32) (param $y f64) (result f64) (local $v v128) (local $a i64) (local $f f32) (local $b i64)
    (local.set $v (v128.not (v128.load (i32.const 0))))
    (local.set $y (f64.add (local.get $y) (call $scale (local.get $x) (local.get $y))))
    (call $split (local.get $v))
    (local.set $b) (local.set $f) (local.set $a)
    (call $note (i64.sub (local.get $a) (local.get $b)))
    (v128.store (i32.const 0) (local.get $v))
    (f64.add (local.get $y) (f64.promote_f32 (local.get $f))))

  ;; The memory moves while it grows. A segment that is dropped is empty.
  (func (export "segment")(param $pages i32) (param $to i32) (param $n i32) (result i64) (local $v v128) (local $size i32)
    (local.set $v (v128.load (i32.const 0)))
    (local.set $size (i32.mul (memory.size) (i32.const 1000)))
    (local.set $size (i32.add (local.get $size) (memory.grow (local.get $pages))))
    (memory.init $letters (local.get $to) (i32.const 2) (local.get $n))
    (v128.store (i32.const 32) (i8x16.add (local.get $v) (v128.load (local.get $to))))
    (i64.add (i64.extend_i32_s (i32.add (local.get $size) (memory.size))) (i64.load (i32.const 32))))
  (func (export "drop") (v128.store (i32.const 0) (v128.not (v128.load (i32.const 0)))) (data.drop $letters))

  (func (export "truncate") (param $x f64) (result i64) (local $v v128)
    (local.set $v (v128.not (v128.load (i32.const 0))))
    (local.set $v (i32x4.splat (i32.add (i32.trunc_f64_s (local.get $x)) (i32.trunc_f32_u (f32.demote_f64 (f64.abs (local.get $x)))))))
    (v128.store (i32.const 0) (local.get $v))
    (i64.add (i64.load (i32.const 0)) (i64.add (i64.trunc_f64_u (f64.abs (local.get $x))) (i64.trunc_f32_s (f32.demote_f64 (local.get $x))))))

  (func (export "atomics") (param $at i32) (param $x i64) (result i64) (local $v v128)
    (local.set $v (v128.not (v128.load (i32.const 0))))
    (local.set $x (i64.add (local.get $x) (i64.extend_i32_u (i32.atomic.rmw.add offset=128 (local.get $at) (i32.wrap_i64 (local.get $x))))))
    (local.set $x (i64.add (local.get $x) (i64.atomic.rmw.cmpxchg offset=8192 (local.get $at) (i64.const 0) (local.get $x))))
    (local.set $x (i64.add (local.get $x) (i64.atomic.load16_u offset=8192 (local.get $at))))
    (i32.atomic.store8 offset=130 (local.get $at) (i32.const 77))
    (i64.atomic.store offset=136 (local.get $at) (local.get $x))
    (i32.atomic.store offset=140 (local.get $at) (i32.const -5))
    (local.set $x (i64.add (local.get $x) (i64.atomic.load offset=136 (local.get $at))))
    (local.set $x (i64.add (local.get $x) (i64.extend_i32_u (memory.atomic.notify offset=128 (local.get $at) (i32.const 1)))))
    (v128.store (i32.const 0) (local.get $v))
    (i64.add (local.get $x) (i64.load (i32.const 128))))

  ;; An exception that a function of its own throws, one that it catches and throws
  ;; again, and one that it lets pass.
  (func $throw (param $x i32) (param $v v128)
    (v128.store (i32.const 0) (v128.not (local.get $v)))
    (if (i32.gt_s (local.get $x) (i32.const 1))
      (then (throw $e (local.get $x) (f64.const 2.5) (i32x4.neg (local.get $v))))))
  (func $pass (param $x i32) (param $v v128)
    (v128.store (i32.const 16) (i8x16.add (local.get $v) (v128.load (i32.const 0))))
    (call $throw (local.get $x) (local.get $v))
    (v128.store (i32.const 48) (i8x16.add (local.get $v) (v128.load (i32.const 0)))))
  (func $again (param $x i32) (param $v v128)
    try
      (call $pass (local.get $x) (local.get $v))
    catch_all
      (v128.store (i32.const 80) (v128.not (local.get $v)))
      (if (i32.and (local.get $x) (i32.const 1)) (then (return)))
      rethrow 0
    end)
  (func (export "exceptions") (param $x i32) (param $v v128) (result i64) (local $f f64) (local $w v128)
    try
      (call $again (local.get $x) (local.get $v))
      (local.set $w (i32x4.splat (local.get $x)))
    catch $e
      (local.set $w) (local.set $f) (local.set $x)
      (local.set $w (i8x16.add (local.get $v) (local.get $w)))
    end
    (v128.store (i32.const 96) (v128.xor (local.get $w) (v128.load (i32.const 80))))
    (i64.add (i64.add (i64.load (i32.const 96)) (i64.load (i32.const 104))) (i64.add (i64.extend_i32_s (local.get $x)) (i64.trunc_sat_f64_s (local.get $f)))))
)`

// TestVectorAsmGoOperations runs functions with what the assembly leaves to Go
// functions: calls through a table and of the host, the growth of the memory, its
// segments, atomic accesses, conversions that trap, exceptions, and several
// results.
func TestVectorAsmGoOperations(t *testing.T) {
	single, multi := requireSameAsPure(t, testfixture.WasmOf(t, operationsWat), transpile.Options{}, `package main

import (
	"fmt"
	"math"

	"prog/pkg"
)

type host[M any] struct{ notes []int64 }

func (h *host[M]) Scale(_ M, x int32, y float64) float64 { return float64(x) * y }
func (h *host[M]) Split(_ M, v [2]uint64) (int64, float32, int64) {
	return int64(v[0]), float32(v[1]&7) + 0.5, int64(v[1])
}
func (h *host[M]) Note(_ M, x int64) { h.notes = append(h.notes, x) }

// newHost infers the type of the module, whose package depends on the output.
func newHost[I, M any](func(I) M) *host[M] { return new(host[M]) }

func main() {
	h := newHost(pkg.New)
	m := pkg.New(h)
	v := [2]uint64{0x0123456789abcdef, 0xfedcba9876543210}
	for n := range int32(4) {
		fmt.Println($CALL{Three}(n, v))
		fmt.Println($CALL{ThreeOfTable}(n, v))
		fmt.Println($CALL{Two}(n))
	}
	tables := func() {
		for at := range int32(10) {
			run(func() any { return $CALL{Table}(at-1, 40) })
			run(func() any { return $CALL{VectorTable}(at-1, v) })
		}
	}
	tables()
	for _, at := range []int32{1, 7, 0} {
		run(func() any { return $CALL{ChangeTable}(at) })
	}
	tables()
	for x := range int32(3) {
		fmt.Println($CALL{Host}(x, 1.75), h.notes)
	}
	for _, x := range []float64{0, 1.5, -7.25, 2147483647.5, 2147483648, -2147483649, 4294967296, math.NaN(), math.Inf(-1)} {
		run(func() any { return $CALL{Truncate}(x) })
	}
	for _, at := range []int32{0, 8, 4, 65400, 65536, -8} {
		run(func() any { return $CALL{Atomics}(at, 1<<40+5) })
	}
	for x := range int32(6) {
		run(func() any { return $CALL{Exceptions}(x, v) })
	}
	for _, n := range []int32{16, 24, 25} {
		run(func() any { return $CALL{Segment}(1, 65536+100, n) })
	}
	run(func() any { return $CALL{Segment}(100, 200, 3) })
	$CALL{Drop}()
	run(func() any { return $CALL{Segment}(0, 200, 0) })
	run(func() any { return $CALL{Segment}(0, 200, 1) })
}

func run(f func() any) {
	defer printTrap()
	fmt.Println(f())
}

func printTrap() {
	// The text of a trap of a call through a table depends on whether the body is
	// assembly.
	if recover() != nil {
		fmt.Println("trap")
	}
}
`)
	// Every function with an export, and $throw, $pass and $again.
	requireVectorAsm(t, 15, single, multi)
}

// TestVectorAsmPathWithHyphen calls functions of other packages whose path the
// assembler cannot read, and that have several results.
func TestVectorAsmPathWithHyphen(t *testing.T) {
	single, multi := requireSameAsPure(t, testfixture.WasmOf(t, `(module
  (memory 1)
  (func $vectors (export "vectors") (param $n i32) (param $v v128) (result i64 v128 f32) (local $w v128) (local $x f32)
    (v128.store (i32.const 16) (i8x16.add (local.get $v) (v128.load (i32.const 16))))
    (if (i32.eqz (local.get $n)) (then (return (i64.const -3) (local.get $v) (f32.const 2.5))))
    (call $vectors (i32.sub (local.get $n) (i32.const 1)) (i32x4.add (local.get $v) (i32x4.splat (local.get $n))))
    (local.set $x) (local.set $w)
    (call $numbers (local.get $n))
    (local.set $v (i32x4.add (i32x4.splat) (local.get $v)))
    (local.set $w (i32x4.add (local.get $w)))
    (local.set $x (f32.add (local.get $x)))
    (i32x4.add (local.get $v) (local.get $w))
    (f32.add (local.get $x) (call $sum (local.get $n) (f32.const 0.5))))
  (func $numbers (param $n i32) (result f32 v128 i32)
    (if (i32.eqz (local.get $n)) (then (return (f32.const 1) (i8x16.neg (v128.load (i32.const 16))) (i32.const 5))))
    (call $numbers (i32.sub (local.get $n) (i32.const 1))))
  (func $sum (export "sum") (param $n i32) (param $x f32) (result f32)
    (if (i32.eqz (local.get $n)) (then (return (local.get $x))))
    (call $sum (i32.sub (local.get $n) (i32.const 1)) (f32.add (local.get $x) (local.get $x)))))`),
		transpile.Options{OutputImportPath: "prog/of-several/pkg"}, `package main

import (
	"fmt"

	"prog/of-several/pkg"
)

func main() {
	m := pkg.New()
	for n := range int32(5) {
		fmt.Println($CALL{Vectors}(n, [2]uint64{1 << 40, 7}))
		fmt.Println($CALL{Sum}(n, 1.5))
	}
}
`)
	requireVectorAsm(t, 2, single, multi)
}

// loops64Wat has functions whose accesses to a memory with 64-bit addresses leave
// the tests of these to what comes before: to the edges that enter a loop, or to
// another access.
const loops64Wat = `(module
  (memory i64 3 5)
  (tag $e)
  (func (export "hash") (result i64) (local $i i64) (local $sum i64)
    (loop $again
      (local.set $sum (i64.add (i64.mul (local.get $sum) (i64.const 31)) (i64.load (local.get $i))))
      (br_if $again (i64.lt_u (local.tee $i (i64.add (local.get $i) (i64.const 8))) (i64.const 196608))))
    (local.get $sum))

  ;; Both addresses advance by a vector.
  (func (export "invert") (param $from i64) (param $to i64) (param $n i64) (local $i i64)
    (loop $again
      (v128.store (i64.add (local.get $to) (local.get $i)) (v128.not (v128.load (i64.add (local.get $from) (local.get $i)))))
      (br_if $again (i64.lt_u (local.tee $i (i64.add (local.get $i) (i64.const 16))) (local.get $n)))))
  ;; The first access of an iteration is a store, so the load is tested in each.
  (func (export "storeFirst") (param $from i64) (param $to i64) (param $n i64) (local $i i64)
    (loop $again
      (v128.store offset=32 (local.get $to) (i64x2.splat (local.get $i)))
      (v128.store (local.get $to) (i8x16.add (v128.load (local.get $to)) (v128.load (i64.add (local.get $from) (local.get $i)))))
      (br_if $again (i64.lt_u (local.tee $i (i64.add (local.get $i) (i64.const 16))) (local.get $n)))))
  ;; An index with a factor and constants, in a loop that a branch enters or not,
  ;; and that begins with one of two values.
  (func (export "scaled") (param $from i64) (param $n i64) (param $less i64) (result i64) (local $i i64) (local $v v128)
    (if (i64.gt_s (local.get $less) (i64.const 3)) (then (local.set $i (local.get $less))))
    (if (i64.ne (local.get $n) (i64.const 0))
      (then
        (loop $again
          (local.set $v (i32x4.add (local.get $v)
            (v128.load offset=48 (i64.sub (i64.add (i64.shl (local.get $i) (i64.const 4)) (local.get $from)) (i64.const 48)))))
          (local.set $v (i32x4.add (local.get $v)
            (v128.load offset=8 (i64.add (i64.add (i64.mul (local.get $i) (i64.const 16)) (local.get $from)) (i64.const 24)))))
          (br_if $again (i64.lt_u (local.tee $i (i64.add (local.get $i) (i64.const 1))) (local.get $n))))))
    (i64.xor (i64x2.extract_lane 0 (local.get $v)) (i64x2.extract_lane 1 (local.get $v))))
  ;; Pages, and steps that are wider than what follows the memory.
  (func (export "pages") (param $p i64) (param $n i64) (result i64) (local $v v128)
    (loop $again
      (local.set $v (i8x16.add (local.get $v) (v128.load (local.get $p))))
      (local.set $p (i64.add (local.get $p) (i64.const 65536)))
      (br_if $again (i64.ne (local.tee $n (i64.sub (local.get $n) (i64.const 1))) (i64.const 0))))
    (i64x2.extract_lane 0 (local.get $v)))
  (func (export "far") (param $p i64) (param $n i64) (result i64) (local $v v128)
    (loop $again
      (local.set $v (i8x16.add (local.get $v) (v128.load (local.get $p))))
      (local.set $p (i64.add (local.get $p) (i64.const 0x180000000)))
      (br_if $again (i64.ne (local.tee $n (i64.sub (local.get $n) (i64.const 1))) (i64.const 0))))
    (i64x2.extract_lane 0 (local.get $v)))
  ;; An access that not every iteration does.
  (func (export "sometimes") (param $p i64) (param $n i64) (result i64) (local $v v128) (local $i i64)
    (loop $again
      (if (i64.eqz (i64.and (local.get $i) (i64.const 3)))
        (then (local.set $v (i8x16.add (local.get $v) (v128.load (i64.add (local.get $p) (i64.shl (local.get $i) (i64.const 14))))))))
      (br_if $again (i64.lt_u (local.tee $i (i64.add (local.get $i) (i64.const 1))) (local.get $n))))
    (i64x2.extract_lane 0 (local.get $v)))

  (func (export "move") (param $from i64) (param $to i64) (param $n i64)
    (v128.store (i64.const 32) (i64x2.splat (local.get $n)))
    (memory.fill (i64.const 8) (i32.const 0x15a) (i64.const 11))
    (memory.copy (local.get $to) (local.get $from) (local.get $n)))

  (func (export "atomics") (param $p i64) (param $x i64) (result i64) (local $v v128)
    (local.set $v (v128.not (v128.load (i64.const 0))))
    (i64.atomic.store offset=24 (local.get $p) (local.get $x))
    (i32.atomic.store offset=4294967296 (i64.sub (local.get $p) (i64.const 4294967272)) (i32.const 9))
    (local.set $x (i64.add (local.get $x) (i64.atomic.rmw.add offset=24 (local.get $p) (i64.const 3))))
    (v128.store offset=16 (local.get $p) (local.get $v))
    (i64.add (local.get $x) (i64.atomic.rmw32.xchg_u offset=4 (local.get $p) (i64.const -2))))

  ;; Accesses near one that is tested, some of which are in a handler.
  (func (export "near") (param $p i64) (result i64) (local $v v128)
    (local.set $v (v128.load offset=16 (local.get $p)))
    (if (i64.eqz (i64x2.extract_lane 0 (local.get $v))) (then (return (i64.const 1))))
    (v128.store offset=64 (local.get $p) (i8x16.add (v128.load (local.get $p)) (v128.load (i64.add (local.get $p) (i64.const 40)))))
    (v128.store (i64.sub (local.get $p) (i64.const 16)) (i8x16.add (local.get $v) (v128.load offset=4294967200 (local.get $p))))
    (i64.load32_u (i64.add (local.get $p) (i64.const 88))))
  (func $throw (param $p i64)
    (v128.store offset=128 (local.get $p) (i64x2.splat (local.get $p)))
    (if (i64.eqz (i64.and (local.get $p) (i64.const 1))) (then (throw $e))))
  (func (export "handler") (param $p i64) (result i64) (local $v v128)
    (local.set $v (v128.load (local.get $p)))
    try
      (call $throw (local.get $p))
      (local.set $v (i8x16.add (local.get $v) (v128.load offset=32 (local.get $p))))
    catch_all
      (local.set $v (i8x16.sub (local.get $v) (v128.load offset=48 (local.get $p))))
      (v128.store offset=65536 (local.get $p) (local.get $v))
    end
    (v128.store offset=8 (local.get $p) (local.get $v))
    (i64.load offset=12 (local.get $p)))
)`

// TestVectorAsmTestsOfAddresses runs loops and sequences of accesses of which only
// some are tested, in and out of the bounds of a memory with 64-bit addresses, and
// requires the same of the memory afterwards.
func TestVectorAsmTestsOfAddresses(t *testing.T) {
	single, multi := requireSameAsPure(t, testfixture.WasmOf(t, loops64Wat), transpile.Options{}, `package main

import (
	"fmt"

	"prog/pkg"
)

const end = 3 << 16

func main() {
	m := pkg.New()
	run := func(p, n int64, f func() any) {
		defer printHash(p, n, func() int64 { return $CALL{Hash}() })
		fmt.Println(f())
	}
	for i := range int64(40) {
		for _, p := range []int64{0, 1 << 16, end - 640} {
			$CALL{Invert}(p+16*(i*7%40), p+16*i, 16)
			$CALL{StoreFirst}(p, p+8*i, 32)
		}
	}
	for _, p := range []int64{64, 1 << 16, end - 160, end - 80, end - 48, end - 16, end - 15, end, end + 8, 5<<16 - 8, 5 << 16, 1 << 32, 1<<32 + 1<<17, 1 << 50, -8, -16, -64, -1 << 32} {
		for _, n := range []int64{1, 2, 5, 9} {
			run(p, n, func() any { $CALL{Invert}(p, 4096, 16*n); return 0 })
			run(p, n, func() any { $CALL{Invert}(4096, p, 16*n); return 0 })
			run(p, n, func() any { $CALL{StoreFirst}(p, 8192, 16*n); return 0 })
			run(p, n, func() any { $CALL{StoreFirst}(8192, p, 16*n); return 0 })
			run(p, n, func() any { $CALL{Move}(p, 16, 9*n); return 0 })
			run(p, n, func() any { $CALL{Move}(16, p, 9*n); return 0 })
			run(p, n, func() any { return $CALL{Scaled}(p, n, 0) })
			run(p, n, func() any { return $CALL{Scaled}(p, n-1, 4) })
			run(p, n, func() any { return $CALL{Pages}(p, n) })
			run(p, n, func() any { return $CALL{Far}(p, n) })
			run(p, n, func() any { return $CALL{Sometimes}(p, n) })
		}
		for _, p := range []int64{p, p + 1} {
			run(p, 0, func() (x any) {
				defer trapText(&x)
				return $CALL{Atomics}(p, 1<<40+5)
			})
		}
		run(p, 0, func() any { return $CALL{Near}(p) })
		run(p, 0, func() any { return $CALL{Handler}(p) })
		run(p, 1, func() any { return $CALL{Handler}(p + 1) })
	}
}

// trapText sets x to the text of a trap: an unaligned atomic access has its own.
func trapText(x *any) {
	if r := recover(); r != nil {
		*x = fmt.Sprint(r)
	}
}

func printHash(p, n int64, hash func() int64) {
	fmt.Println(p, n, recover() != nil, hash())
}
`)
	// Every function with an export but hash, and $throw.
	requireVectorAsm(t, 11, single, multi)
}
