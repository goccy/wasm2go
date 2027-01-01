package transpile_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// runEHFixture translates fixture (which must export "run" () -> i32), builds
// the generated module with the default backend, executes it, and compares
// run()'s printed result. Shared by the C++-shaped EH pattern tests below.
func runEHFixture(t *testing.T, fixture, want string) {
	t.Helper()
	bin := testfixture.Wasm(t, fixture)
	m, err := transpile.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	var buf bytes.Buffer
	res, err := transpile.Translate(&buf, m, transpile.Options{
		Package:          "pkg",
		OutputImportPath: "ehtest/pkg",
	})
	if err != nil {
		t.Fatalf("Translate: %v", err)
	}

	dir := t.TempDir()
	writeFile := func(rel string, data []byte) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("go.mod", []byte("module ehtest\n\ngo 1.25.0\n"))
	writeFile("pkg/gen.go", buf.Bytes())
	for rel, data := range res.Files {
		writeFile("pkg/"+rel, data)
	}
	for name, data := range res.Sidecars {
		writeFile("pkg/"+name, data)
	}
	writeFile("main.go", []byte(`package main

import (
	"fmt"

	"ehtest/pkg"
)

func main() {
	fmt.Println(pkg.New().Run())
}
`))

	cmd := exec.Command("go", "run", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go run failed: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != want {
		t.Fatalf("run() printed %q, want %s\n%s", got, want, out)
	}
}

// TestTranspileEHMultiCatch: one try with catch $a / catch $b / catch_all —
// the clause dispatch must select by tag, in clause order, with catch_all as
// the final default.
func TestTranspileEHMultiCatch(t *testing.T) {
	runEHFixture(t, "eh_multi_catch", "132")
}

// TestTranspileEHMultiCatchTrampoline is the same dispatch through the
// recover-trampoline path (a return inside the try body forces it).
func TestTranspileEHMultiCatchTrampoline(t *testing.T) {
	runEHFixture(t, "eh_multi_catch_tramp", "139")
}

// TestTranspileEHCatchAllRethrow: catch_all + rethrow 0 — the C++ cleanup-
// during-unwind shape. The rethrown exception keeps tag and payload.
func TestTranspileEHCatchAllRethrow(t *testing.T) {
	runEHFixture(t, "eh_catch_all_rethrow", "42")
}

// TestTranspileEHDeadCatchNestedTry: a typed catch whose try body cannot
// raise, with a try + catch_all + rethrow in its handler. The dead clause
// must be dropped instead of left as blocks unreachable from the entry.
func TestTranspileEHDeadCatchNestedTry(t *testing.T) {
	runEHFixture(t, "eh_dead_catch_nested_try", "7")
}

// TestTranspileEHDelegateSkip: delegate 1 forwards past the middle try's
// catch_all straight to the outer catch $a. The middle handler must not run.
func TestTranspileEHDelegateSkip(t *testing.T) {
	runEHFixture(t, "eh_delegate_skip", "42")
}

// TestTranspileEHRethrowOuter: rethrow 1 inside an inner catch_all re-raises
// the OUTER catch's exception (42), not the inner one (99).
func TestTranspileEHRethrowOuter(t *testing.T) {
	runEHFixture(t, "eh_rethrow_outer", "42")
}

// TestTranspileEHTryWithoutCatch: an exception passes a try that has no catch
// clause, to the handler around it or out of the function.
func TestTranspileEHTryWithoutCatch(t *testing.T) {
	runEHFixture(t, "eh_try_without_catch", "12")
}

// TestTranspileEHDelegateToCaller: a delegate whose label is the function
// passes the exception to the caller, not to the try in between.
func TestTranspileEHDelegateToCaller(t *testing.T) {
	runEHFixture(t, "eh_delegate_to_caller", "7")
}

// TestTranspileEHEqualTypes: an exception that leaves an indirect call is
// caught when the call names another type than the callee, equal to its own.
func TestTranspileEHEqualTypes(t *testing.T) {
	runEHFixture(t, "eh_equal_types", "-42")
}

// TestTranspileEHOperandTypes: a handler gets the values of every number type
// that the exception was thrown with, constants and others.
func TestTranspileEHOperandTypes(t *testing.T) {
	const wat = `(module
  (tag $e (param i32 i64 f32 f64))
  (func $throw (param i32 i64 f32 f64)
    (if (i32.eqz (local.get 0))
      (then (throw $e (i32.const 1) (i64.const 0x10000000000) (f32.const 3.5) (f64.const 4.25))))
    (throw $e (local.get 0) (local.get 1) (local.get 2) (local.get 3)))
  ;; the first value and 10, 100 and 1000 times the others
  (func (export "caught") (param i32 i64 f32 f64) (result f64)
    (try
      (do (call $throw (local.get 0) (local.get 1) (local.get 2) (local.get 3)))
      (catch $e (local.set 3) (local.set 2) (local.set 1) (local.set 0)))
    (f64.add
      (f64.add (f64.convert_i32_s (local.get 0)) (f64.mul (f64.const 10) (f64.convert_i64_s (local.get 1))))
      (f64.add (f64.mul (f64.const 100) (f64.promote_f32 (local.get 2))) (f64.mul (f64.const 1000) (local.get 3))))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println(int64(pkg.Caught(m, 0, 0, 0, 0)), int64(pkg.Caught(m, -2, -1<<40, 0.5, -0.25)))
}
`
	requireOfEachLayout(t, testfixture.WasmOf(t, wat), src, "10995116282361 -10995116277962")
}

// TestTranspileEHTryExitFlag: a br out of a protected body must deactivate the
// try — a later throw outside it propagates to the caller instead of being
// caught by the exited try's handler.
func TestTranspileEHTryExitFlag(t *testing.T) {
	runEHFixture(t, "eh_try_exit_flag", "222")
}

// TestTranspileEHVectorOperands: the operands of an exception reach the catch
// as they were thrown when some are vectors, also after another exception was
// thrown and caught on the way.
func TestTranspileEHVectorOperands(t *testing.T) {
	t.Parallel()
	const wat = `(module
  (tag $one (param i32 v128 i64))
  (tag $two (param v128 f64 v128))
  (func $throw_one (param i32 v128 i64) (throw $one (local.get 0) (local.get 1) (local.get 2)))
  (func $throw_two (param v128 f64 v128) (throw $two (local.get 0) (local.get 1) (local.get 2)))
  (func (export "same_function") (param i32 v128 i64) (result i32 v128 i64)
    (try (result i32 v128 i64)
      (do (throw $one (local.get 0) (local.get 1) (local.get 2)))
      (catch $one)))
  (func (export "across_call") (param v128 f64 v128) (result v128 f64 v128)
    (try (result v128 f64 v128)
      (do (call $throw_two (local.get 0) (local.get 1) (local.get 2)) (unreachable))
      (catch $one (unreachable))
      (catch $two)))
  (func $rethrows (param i32 v128 i64)
    (try
      (do (call $throw_one (local.get 0) (local.get 1) (local.get 2)))
      (catch_all
        (try
          (do (call $throw_two (v128.const i64x2 91 92) (f64.const 93) (v128.const i64x2 94 95)))
          (catch $two (drop) (drop) (drop)))
        (rethrow 0))))
  (func (export "rethrown") (param i32 v128 i64) (result i32 v128 i64)
    (try (result i32 v128 i64)
      (do (call $rethrows (local.get 0) (local.get 1) (local.get 2)) (unreachable))
      (catch $one)))
  (func (export "delegated") (param v128 f64 v128) (result v128 f64 v128)
    (try (result v128 f64 v128)
      (do
        (try
          (do
            (try
              (do (call $throw_two (local.get 0) (local.get 1) (local.get 2)))
              (delegate 1)))
          (catch_all))
        (unreachable))
      (catch $two))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

func main() {
	var m *base.Module = pkg.New()
	v := [2]uint64{1<<63 + 2, 1<<62 + 3}
	w := [2]uint64{1<<63 + 4, 1<<62 + 5}
	fmt.Println(pkg.SameFunction(m, 1, v, 6))
	fmt.Println(pkg.AcrossCall(m, v, 1.5, w))
	fmt.Println(pkg.Rethrown(m, 1, v, 6))
	fmt.Println(pkg.Delegated(m, v, 1.5, w))
}
`
	const want = `1 [9223372036854775810 4611686018427387907] 6
[9223372036854775810 4611686018427387907] 1.5 [9223372036854775812 4611686018427387909]
1 [9223372036854775810 4611686018427387907] 6
[9223372036854775810 4611686018427387907] 1.5 [9223372036854775812 4611686018427387909]`
	requireOfEachLayout(t, testfixture.WasmOf(t, wat), src, want)
}
