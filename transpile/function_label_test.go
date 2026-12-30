package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// A branch to the label of the function itself is a return, with a result
// and without, also in an inlined function and in a try.
func TestBranchToFunctionLabelReturns(t *testing.T) {
	t.Parallel()
	const wat = `(module
  (tag $e)
  (global $at (mut i32) (i32.const 0))
  (func $br (param i32)
    (global.set $at (i32.const 1))
    (if (local.get 0) (then (br 1)))
    (global.set $at (i32.const 2)))
  (func $brIf (param i32) (result i32)
    (i32.const 10)
    (br_if 0 (local.get 0))
    (drop)
    (i32.const 11))
  (func $table (param i32)
    (block
      (loop
        (global.set $at (i32.const 3))
        (br_table 2 0 1 2 (local.tee 0 (i32.sub (local.get 0) (i32.const 1))))))
    (global.set $at (i32.const 4)))
  (func $tableOfValues (param i32) (result i32)
    (block (result i32)
      (i32.const 20)
      (br_table 1 0 1 (local.get 0)))
    (i32.add (i32.const 1)))
  (func $try (param i32) (result i32)
    (try
      (do
        (br_if 1 (i32.const 30) (i32.eqz (local.get 0)))
        (drop)
        (throw $e))
      (catch $e (br 1 (i32.const 31))))
    (i32.const 32))
  (func (export "br") (param i32) (result i32) (call $br (local.get 0)) (global.get $at))
  (func (export "brIf") (param i32) (result i32) (i32.add (call $brIf (local.get 0)) (i32.const 100)))
  (func (export "table") (param i32) (result i32) (call $table (local.get 0)) (global.get $at))
  (func (export "tableOfValues") (param i32) (result i32) (call $tableOfValues (local.get 0)))
  (func (export "try") (param i32) (result i32) (call $try (local.get 0))))`
	dir := buildMem64Bin(t, testfixture.WasmOf(t, wat), `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println(m.Br(0), m.Br(1), m.BrIf(0), m.BrIf(1))
	fmt.Println(m.Table(1), m.Table(2), m.Table(3), m.Table(4))
	fmt.Println(m.TableOfValues(0), m.TableOfValues(1), m.TableOfValues(2), m.Try(0), m.Try(1))
}
`, transpile.Options{})
	const want = `2 1 111 110
3 3 4 3
20 21 20 30 31`
	if got := runMem64(t, dir); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
