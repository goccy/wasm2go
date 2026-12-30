package transpile_test

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
	"github.com/goccy/wasm2go/transpile"
)

func TestTailCalls(t *testing.T) {
	const wat = `(module
  (type $binary (func (param i32 i32) (result i32)))
  (type $pair (func (param i32) (result i32 i64)))
  (import "env" "host" (func $host (param i32) (result i32)))
  (tag $e (param i32))
  (table funcref (elem $sub $throws $pair))
  (func $sub (type $binary) (i32.sub (local.get 0) (local.get 1)))
  (func $throws (type $binary) (throw $e (local.get 1)))
  (func $pair (type $pair) (local.get 0) (i64.const 9))

  ;; More calls than any stack holds, with the parameters exchanged, and a
  ;; local that is 0 in each of them.
  (func $sum (export "sum") (param $n i64) (param $a i64) (param $b i64) (result i64)
    (local $zero i64)
    (if (i64.eqz (local.get $n)) (then (return (i64.sub (local.get $a) (local.get $b)))))
    (local.set $zero (i64.add (local.get $zero) (i64.const 1)))
    (block (result i64)
      (loop (result i64)
        (return_call $sum
          (i64.sub (local.get $n) (local.get $zero))
          (local.get $b)
          (i64.add (local.get $a) (local.get $n))))))

  (func (export "call") (param i32) (result i32) (return_call $sub (i32.const 50) (local.get 0)))
  (func (export "import") (param i32) (result i32) (return_call $host (local.get 0)))
  (func (export "indirect") (param i32) (result i32)
    (return_call_indirect (type $binary) (i32.const 60) (local.get 0) (i32.const 0)))
  (func $twoResults (type $pair)
    (if (local.get 0) (then (return_call_indirect (type $pair) (local.get 0) (i32.const 2))))
    (return_call $pair (i32.const 70)))
  (func (export "twoResults") (param i32) (result i64)
    (local $second i64)
    (local.set $second (call $twoResults (local.get 0)))
    (i64.add (i64.extend_i32_s) (local.get $second)))

  ;; Functions that are inlined return to their caller, also when they call it.
  (func $half (param i32) (result i32)
    (if (i32.lt_s (local.get 0) (i32.const 4)) (then (return (local.get 0))))
    (return_call $count (i32.shr_u (local.get 0) (i32.const 1))))
  (func $count (export "count") (param i32) (result i32)
    (if (i32.gt_s (local.get 0) (i32.const 1000)) (then (return_call $count (i32.const 1000))))
    (i32.add (call $half (local.get 0)) (i32.const 1)))

  ;; An exception of a callee leaves the function, not only the try.
  (func $inTry (param i32) (result i32)
    (try (result i32)
      (do (return_call $throws (i32.const 0) (local.get 0)))
      (catch $e (i32.add (i32.const 1000)))))
  (func $inTryIndirect (param i32) (result i32)
    (try (result i32)
      (do (return_call_indirect (type $binary) (i32.const 0) (local.get 0) (i32.const 1)))
      (catch $e (i32.add (i32.const 1000)))))
  (func (export "caught") (param i32) (result i32)
    (i32.add
      (try (result i32) (do (call $inTry (local.get 0))) (catch $e))
      (try (result i32) (do (call $inTryIndirect (local.get 0))) (catch $e)))))`
	requireOfEachLayout(t, testfixture.WasmOf(t, wat), `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env struct{}

func (env) Host(_ *base.Module, n int32) int32 { return -n }

func main() {
	m := pkg.New(env{})
	fmt.Println(pkg.Sum(m, 30_000_001, 1, 2), pkg.Call(m, 8), pkg.Import(m, 5), pkg.Indirect(m, 9))
	fmt.Println(pkg.TwoResults(m, 0), pkg.TwoResults(m, 1), pkg.Count(m, 40), pkg.Count(m, 5000), pkg.Caught(m, 21))
}
`, `-15000000 42 -5 51
79 10 7 12 42`)
}

// A tail call of a function or a type that the module does not have is an
// error, as with the other calls.
func TestTailCallOfNothingIsAnError(t *testing.T) {
	t.Parallel()
	valid := testfixture.WasmOf(t, `(module
  (table funcref (elem $f))
  (func $f (return_call $f))
  (func (export "a") (return_call_indirect (i32.const 0))))`)
	// The error of a translation with number 100 in place of the 0 that
	// follows the bytes before.
	translate := func(before ...byte) error {
		at := bytes.Index(valid, append(before, 0))
		if at < 0 {
			t.Fatalf("no % x 0 in % x", before, valid)
		}
		bin := bytes.Clone(valid)
		bin[at+len(before)] = 100
		m, err := transpile.Parse(bytes.NewReader(bin))
		if err != nil {
			t.Fatal(err)
		}
		_, err = transpile.Translate(io.Discard, m, transpile.Options{Package: "pkg", OutputImportPath: "prog/pkg"})
		return err
	}
	if translate(wasm.OpReturnCall) == nil {
		t.Error("a tail call of function 100 is translated")
	}
	if translate(wasm.OpReturnCallIndirect) == nil {
		t.Error("a tail call of type 100 is translated")
	}
	// Function 100 in the table is no matter of the calls: the search for
	// cycles only has to get past it.
	t.Log("function 100 in the table:", translate(wasm.OpI32Const, 0, wasm.OpEnd, 1))
}

func TestCyclesOfTailCallsAreRefused(t *testing.T) {
	t.Parallel()
	for name, wat := range map[string]string{
		"two functions": `(module
  (func $a (export "a") (param i32) (return_call $b (local.get 0)))
  (func $b (param i32) (return_call $a (local.get 0))))`,
		"through a table": `(module
  (type $t (func))
  (table funcref (elem $a))
  (func $a (export "a") (type $t) (return_call_indirect (type $t) (i32.const 0))))`,
	} {
		m, err := transpile.Parse(bytes.NewReader(testfixture.WasmOf(t, wat)))
		if err != nil {
			t.Fatal(err)
		}
		_, err = transpile.Translate(io.Discard, m, transpile.Options{Package: "pkg", OutputImportPath: "prog/pkg"})
		if err == nil || !strings.Contains(err.Error(), "tail calls") {
			t.Errorf("%s: err = %v, want a refusal of the tail calls", name, err)
		}
	}
}
