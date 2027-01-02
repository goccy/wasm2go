package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
)

// TestKeptBodiesAccessMemory runs functions that the assembly output keeps as
// Go (two results, a vector parameter, more parameters than registers) and
// that use what such a body imports: unsafe for memory, math for a constant,
// sync/atomic, and base; and an offset from the constant table.
func TestKeptBodiesAccessMemory(t *testing.T) {
	t.Parallel()
	bin := testfixture.WasmOf(t, `(module
  (memory (export "memory") 1 1 shared)
  (data (i32.const 16) "\01\00\00\00\02\00\00\00\00\00\00\00\00\00\11\40")
  (data (i32.const 40000) "\07\00\00\00")
  (func (export "two") (param i32) (result i32 f64)
    (i32.add (i32.load (local.get 0)) (i32.load offset=39984 (local.get 0)))
    (f64.min (f64.const inf) (f64.floor (f64.load offset=8 (local.get 0)))))
  (func $lane (param v128 i32) (result i32)
    (i32.add (i32x4.extract_lane 1 (local.get 0)) (i32.load (local.get 1))))
  (func (export "vector") (param i32) (result i32)
    (call $lane (v128.load (local.get 0)) (local.get 0)))
  (func (export "many") (param i64 i64 i64 i64 i64 i64 i64 i64 i64 i64 i64 i32) (result i64)
    (i64.store offset=8 (local.get 11) (i64.add (local.get 0) (local.get 10)))
    (i64.add (i64.atomic.load offset=8 (local.get 11)) (i64.load32_u (local.get 11)))))`)
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println(pkg.Two(m, 16))
	fmt.Println(pkg.Vector(m, 16))
	fmt.Println(pkg.Many(m, 30, 0, 0, 0, 0, 0, 0, 0, 0, 0, 12, 16))
}
`
	requireOfEachLayout(t, bin, src, "8 4\n3\n43")
}

// A function that returns a reference stays Go, too, even if it has none in its
// body and nothing else supports the type of the reference.
func TestKeptBodyReturnsReference(t *testing.T) {
	bin := []byte("\x00asm\x01\x00\x00\x00" +
		"\x01\x05\x01\x60\x00\x01\x6e" + // type [] -> [anyref]
		"\x03\x02\x01\x00" +
		"\x07\x05\x01\x01f\x00\x00" +
		"\x0a\x05\x01\x03\x00\x00\x0b") // unreachable
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	defer func() { fmt.Println(recover()) }()
	pkg.F(pkg.New())
}
`
	requireOfEachLayout(t, bin, src, "wasm: unreachable")
}
