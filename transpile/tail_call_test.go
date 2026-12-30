package transpile_test

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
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

func TestCyclesOfTailCalls(t *testing.T) {
	const wat = `(module
  (type $step (func (param i32 i64) (result i32)))
  (import "env" "host" (func $host (type $step)))
  (memory 1)
  (tag $e (param i32))
  (table 8 funcref)
  (elem (i32.const 0) $even $odd $outside $host $viaTable)

  (func $even (export "even") (type $step)
    (if (i32.eqz (local.get 0)) (then (return (i32.const 1))))
    (return_call $odd (i32.sub (local.get 0) (i32.const 1)) (local.get 1)))
  (func $odd (type $step)
    (if (i32.eqz (local.get 0)) (then (return (i32.const 0))))
    (return_call $even (i32.sub (local.get 0) (i32.const 1)) (local.get 1)))

  ;; Calls itself through the table, and at the end the function there that
  ;; the second operand names.
  (func $viaTable (export "viaTable") (type $step)
    (if (i32.eqz (local.get 0)) (then
      (return_call_indirect (type $step) (i32.const 6) (local.get 1) (i32.wrap_i64 (local.get 1)))))
    (return_call_indirect (type $step)
      (i32.sub (local.get 0) (i32.const 1)) (local.get 1) (i32.const 4)))
  ;; In no cycle: it is called through the table and in the ordinary way.
  (func $outside (export "outside") (type $step)
    (i32.add (call $even (local.get 0) (i64.const 0)) (i32.const 10)))

  ;; An operand of the recorded call runs a cycle too.
  (func $nested (export "nested") (type $step)
    (if (i32.eqz (local.get 0)) (then (return (i32.wrap_i64 (local.get 1)))))
    (return_call $nestedToo (i32.sub (local.get 0) (i32.const 1))
      (i64.add (i64.mul (local.get 1) (i64.const 2)) (i64.extend_i32_s (call $even (local.get 0) (i64.const 0))))))
  (func $nestedToo (type $step) (return_call $nested (local.get 0) (local.get 1)))

  ;; Operands of each type, and no result.
  (global $sum (mut f64) (f64.const 0))
  (func $mix (param $n i32) (param $i i64) (param $f f32) (param $d f64) (param $v v128)
    (if (i32.eqz (local.get $n)) (then
      (global.set $sum
        (f64.add (f64.convert_i64_s (local.get $i))
          (f64.add (f64.promote_f32 (local.get $f))
            (f64.add (local.get $d) (f64x2.extract_lane 1 (local.get $v))))))
      (return)))
    (return_call $mixed (local.get $v) (local.get $d) (local.get $f) (local.get $i) (i32.sub (local.get $n) (i32.const 1))))
  (func $mixed (param $v v128) (param $d f64) (param $f f32) (param $i i64) (param $n i32)
    (return_call $mix (local.get $n) (i64.sub (local.get $i) (i64.const 1)) (local.get $f) (local.get $d)
      (f64x2.add (local.get $v) (v128.const f64x2 0 0.5))))
  (func (export "mix") (param i32) (result f64)
    (call $mix (local.get 0) (i64.const -100) (f32.const 0.25) (f64.const 1000) (v128.const f64x2 1 2))
    (global.get $sum))

  (func $pair (param i32 i32) (result i32 i64)
    (if (i32.eqz (local.get 0)) (then (return (local.get 1) (i64.const 40))))
    (return_call $otherPair (local.get 0) (i32.add (local.get 1) (i32.const 1))))
  (func $otherPair (param i32 i32) (result i32 i64)
    (return_call $pair (i32.sub (local.get 0) (i32.const 1)) (local.get 1)))
  (func (export "pair") (param i32) (result i64)
    (local $second i64)
    (local.set $second (call $pair (local.get 0) (i32.const 0)))
    (i64.sub (i64.extend_i32_s) (local.get $second)))

  ;; The exception at the end of the cycle leaves all of it.
  (func $throws (param i32) (result i32)
    (if (i32.eqz (local.get 0)) (then (throw $e (i32.const 5))))
    (try (result i32)
      (do (return_call $throwsToo (local.get 0)))
      (catch_all (i32.const 1))))
  (func $throwsToo (param i32) (result i32)
    (return_call $throws (i32.sub (local.get 0) (i32.const 1))))
  (func (export "caught") (param i32) (result i32)
    (try (result i32)
      (do (call $throws (local.get 0)))
      (catch $e (i32.add (i32.const 100))))))`
	requireOfEachLayout(t, testfixture.WasmOf(t, wat), `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env struct{}

func (env) Host(m *base.Module, n int32, _ int64) int32 {
	return 100*n + 10*pkg.Even(m, 4, 0) + pkg.ViaTable(m, 2, 0)
}

func main() {
	m := pkg.New(env{})
	fmt.Println(pkg.Even(m, 30_000_001, 0), pkg.ViaTable(m, 30_000_001, 0), pkg.ViaTable(m, 3, 2), pkg.Outside(m, 3, 0), pkg.ViaTable(m, 3, 3))
	func() {
		defer func() { fmt.Println("trapped:", recover() != nil) }()
		pkg.ViaTable(m, 3, 7)
	}()
	fmt.Println(pkg.Even(m, 3, 0), pkg.Nested(m, 4, 1), pkg.Mix(m, 4), pkg.Pair(m, 7), pkg.Caught(m, 3))
}
`, `0 1 11 10 611
trapped: true
0 26 900.25 -33 105`)
}

// A cycle of tail calls runs the function's Go body in place of an assembly
// override, which does not tell the loop that no call follows.
func TestCycleOfTailCallsCallsNoAsmOverride(t *testing.T) {
	bin := testfixture.WasmOf(t, `(module
  (type $t (func (param i32) (result i32)))
  (memory 1)
  (table funcref (elem $down $last))
  (func $down (export "down") (type $t)
    (return_call_indirect (type $t) (i32.sub (local.get 0) (i32.const 1)) (i32.eqz (local.get 0))))
  (func $last (export "last") (type $t) (i32.mul (local.get 0) (i32.const 5))))`)
	dir := t.TempDir()
	for name, data := range map[string]string{
		"overrides.json": `{"version": 1, "memory64": false, "functions": [{
  "export": "last", "params": ["i32"], "result": "i32", "bodies": [
    {"arch": "arm64", "feature": "neon", "frame": 0, "file": "arm64.s"},
    {"arch": "amd64", "feature": "sse4", "frame": 0, "file": "amd64.s"}]}]}`,
		"arm64.s": "\tB\tovr_oob\n",
		"amd64.s": "\tJMP\tovr_oob\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prog := buildMem64Bin(t, bin, `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() { fmt.Println(pkg.New().Down(100)) }
`, transpile.Options{AsmOverrides: filepath.Join(dir, "overrides.json")})
	t.Parallel()
	if got := runMem64(t, prog); got != "-5" {
		t.Fatalf("got %s, want -5", got)
	}
}

// The calls of a cycle are steps, so that the limit and Interrupt end one that
// does not end by itself.
func TestTailCallsTakeSteps(t *testing.T) {
	const wat = `(module
  (type $t (func (param i32) (result i32)))
  (table funcref (elem $p $q))
  (func $a (export "direct") (type $t)
    (if (i32.eqz (local.get 0)) (then (return (i32.const 1))))
    (return_call $b (i32.add (local.get 0) (i32.const 2))))
  (func $b (type $t) (return_call $a (local.get 0)))
  (func $p (export "indirect") (type $t)
    (if (i32.eqz (local.get 0)) (then (return (i32.const 1))))
    (return_call_indirect (type $t) (i32.add (local.get 0) (i32.const 2)) (i32.const 1)))
  (func $q (type $t) (return_call_indirect (type $t) (local.get 0) (i32.const 0)))
  (func $s (export "self") (type $t)
    (if (i32.eqz (local.get 0)) (then (return (i32.const 1))))
    (return_call $s (i32.add (local.get 0) (i32.const 1)))))`
	const src = `package main

import (
	"errors"
	"fmt"
	"time"

	"m64test/pkg"
)

func stopped(f func(int32) int32) (err any) {
	defer func() { err = recover() }()
	f(1)
	return nil
}

func main() {
	m := pkg.New()
	for _, f := range []func(int32) int32{m.Direct, m.Indirect, m.Self} {
		before := m.Steps()
		f(-1000)
		short := m.Steps() - before
		f(-2000)
		fmt.Print(m.Steps()-before-2*short, " ")
		m.SetStepLimit(1000)
		err, _ := stopped(f).(error)
		fmt.Print(errors.Is(err, pkg.ErrStepLimit), " ")
		m.SetStepLimit(0)
		time.AfterFunc(time.Millisecond, m.Interrupt)
		err, _ = stopped(f).(error)
		fmt.Println(errors.Is(err, pkg.ErrInterrupted), f(0))
	}
}
`
	for name, opts := range map[string]transpile.Options{
		"pure": {PureOnly: true, StepBudget: true},
		"asm":  {StepBudget: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := buildMem64Bin(t, testfixture.WasmOf(t, wat), src, opts)
			t.Parallel()
			if got, want := runMem64(t, dir), "1000 true true 1\n1000 true true 1\n1000 true true 1"; got != want {
				t.Fatalf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}
