package transpile_test

import (
	"io"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// A call goes through the table that it names, and an element segment fills
// the one it names.
func TestSeveralTables(t *testing.T) {
	const wat = `(module
  (type $f (func (param i32) (result i32)))
  (type $two (func (param i32) (result i32 i64)))
  (import "env" "unused" (table 1 funcref)) ;; counts in the indexes of the others
  (elem (table 0) (i32.const 0) func)
  (table $a 4 funcref)
  (table $b 3 funcref)
  (table $c 2 funcref)
  (func $add (type $f) (i32.add (local.get 0) (i32.const 10)))
  (func $mul (type $f) (i32.mul (local.get 0) (i32.const 10)))
  (func $neg (type $f) (i32.sub (i32.const 0) (local.get 0)))
  (func $low (type $two) (local.get 0) (i64.const 1))
  (func $high (type $two) (i32.const 2) (i64.extend_i32_s (local.get 0)))
  (elem (table $a) (i32.const 0) func $add $low)
  (elem (table $b) (i32.const 0) func $mul $high $down)
  (elem (table $c) (i32.const 0) func $down $neg)

  (func (export "a") (param i32 i32) (result i32) (call_indirect $a (type $f) (local.get 1) (local.get 0)))
  (func (export "b") (param i32 i32) (result i32) (call_indirect $b (type $f) (local.get 1) (local.get 0)))
  (func (export "c") (param i32 i32) (result i32) (call_indirect $c (type $f) (local.get 1) (local.get 0)))
  (func (export "pairs") (param i32) (result i32 i64 i32 i64)
    (call_indirect $a (type $two) (local.get 0) (i32.const 1))
    (call_indirect $b (type $two) (local.get 0) (i32.const 1)))
  (func (export "tail") (param i32) (result i32) (return_call_indirect $b (type $f) (local.get 0) (i32.const 0)))
  ;; Calls itself through $b and $c in turn, and at the end $neg, which only
  ;; $c has at 1.
  (func $down (type $f)
    (if (i32.eqz (local.get 0)) (then (return_call_indirect $c (type $f) (i32.const 7) (i32.const 1))))
    (if (i32.and (local.get 0) (i32.const 1))
      (then (return_call_indirect $b (type $f) (i32.sub (local.get 0) (i32.const 1)) (i32.const 2))))
    (return_call_indirect $c (type $f) (i32.sub (local.get 0) (i32.const 1)) (i32.const 0)))
  (func (export "down") (param i32) (result i32) (call $down (local.get 0))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

var m *base.Module = pkg.New(nil)

func call(f func(*base.Module, int32, int32) int32, i int32) (s string) {
	defer func() {
		if recover() != nil {
			s = "trap"
		}
	}()
	return fmt.Sprint(f(m, i, 5))
}

func main() {
	fmt.Println(call(pkg.A, 0), call(pkg.B, 0), call(pkg.C, 1))
	fmt.Println(call(pkg.A, 2), call(pkg.B, 3), call(pkg.C, 2), call(pkg.A, 1))
	fmt.Println(pkg.Pairs(m, 9))
	fmt.Println(pkg.Tail(m, 4))
	fmt.Println(pkg.Down(m, 1_000_000))
}
`
	const want = `15 50 -5
trap trap trap trap
9 1 2 9
40
-7`
	requireOfEachLayout(t, testfixture.WasmOf(t, wat), src, want)
}

// A table that the module does not define is refused.
func TestTableThatIsNotDefined(t *testing.T) {
	for name, c := range map[string]struct{ wat, want string }{
		"call": {`(module (import "m" "t" (table 1 funcref)) (table $u 1 funcref)
  (func (export "f") (call_indirect 0 (i32.const 0))))`, "call_indirect: table 0 is imported"},
		"segment": {`(module (import "m" "t" (table 1 funcref)) (table $u 1 funcref) (func $g) (elem (i32.const 0) $g))`,
			"element[0]: table 0 is imported"},
	} {
		t.Run(name, func(t *testing.T) {
			m, err := transpile.Parse(strings.NewReader(string(testfixture.WasmOf(t, c.wat))))
			if err != nil {
				t.Fatal(err)
			}
			_, err = transpile.Translate(io.Discard, m, transpile.Options{Package: "pkg", OutputImportPath: "x/pkg"})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}
