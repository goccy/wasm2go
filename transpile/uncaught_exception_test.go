package transpile_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// An exception that no handler of the guest takes traps where the host called
// the guest, and a later call does not find it: in an export, an export of
// the bulk prefix, the start function and the child of a fork.
func TestUncaughtExceptionTraps(t *testing.T) {
	t.Parallel()
	const wat = `(module
  (import "wasi_snapshot_preview1" "args_sizes_get" (func $args_sizes_get (param i32 i32) (result i32)))
  (import "wasip1_posix_extension" "proc_fork" (func $fork (param i32) (result i32)))
  (import "wasip1_posix_extension" "proc_wait" (func $wait (param i32 i32 i32) (result i32)))
  (tag $e (param i32))
  (memory (export "memory") 1)
  (func $throws (param i32) (if (local.get 0) (then (throw $e (local.get 0)))))
  (func (export "none") (param i32) (call $throws (local.get 0)))
  (func $one (export "one") (param i32) (result i32) (call $throws (local.get 0)) (i32.const 5))
  (func (export "caught") (param i32) (result i32)
    (try (result i32) (do (call $one (local.get 0))) (catch $e)))
  (func (export "w_1_2") (param i32 i32) (result i64)
    (call $throws (local.get 0)) (i64.extend_i32_s (local.get 1)))
  (func $start
    (drop (call $args_sizes_get (i32.const 0) (i32.const 4)))
    (call $throws (i32.gt_u (i32.load (i32.const 0)) (i32.const 1))))
  (start $start)
  (func (export "forks") (result i32)
    (drop (call $fork (i32.const 8)))
    (drop (call $wait (i32.load (i32.const 8)) (i32.const 0) (i32.const 12)))
    (i32.load (i32.const 12)))
  (func (export "__wasip1_posix_extension_fork_child") (result i32) (call $one (i32.const 1))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

func run(f func() any) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Println("trap:", r)
		}
	}()
	fmt.Println(f())
}

func main() {
	m := pkg.NewWithWASI(base.NewWASI(base.WASIConfig{Args: []string{"p"}, Fork: base.CopyForker}))
	for _, n := range []int32{0, 1} {
		run(func() any { pkg.None(m, n); return "none" })
		run(func() any { return pkg.One(m, n) })
		run(func() any { return pkg.Caught(m, 2*n) })
		run(func() any { return fmt.Sprint(pkg.Inv_1_2(m, n, 7)) })
	}
	run(func() any { return pkg.Forks(m) })
	run(func() any { return pkg.NewWithWASI(base.NewWASI(base.WASIConfig{Args: []string{"p", "q"}})) })
}
`
	// 6 is the wait status of a child that SIGABRT ended.
	const want = `none
5
5
7 <nil>
trap: wasm: uncaught exception
trap: wasm: uncaught exception
2
0 wasm trap: wasm: uncaught exception
6
trap: wasm: uncaught exception`
	bin := testfixture.WasmOf(t, wat)
	forEachLayout(t, bin, src, func(t *testing.T, dir string) {
		if got := runMem64(t, dir); got != want {
			t.Errorf("got:\n%s\nwant:\n%s", got, want)
		}
	})
}

// An uncaught exception ends the process, as any trap of a thread does.
func TestUncaughtExceptionOfAThread(t *testing.T) {
	bin := testfixture.WasmOf(t, `(module
  (import "wasi" "thread-spawn" (func $spawn (param i32) (result i32)))
  (tag $e)
  (memory (export "memory") 1 1 shared)
  (func (export "wasi_thread_start") (param i32 i32) (throw $e))
  (func (export "run")
    (drop (call $spawn (i32.const 0)))
    (drop (memory.atomic.wait32 (i32.const 128) (i32.const 0) (i64.const -1)))))`)
	const src = `package main

import (
	"m64test/pkg"
	"m64test/pkg/base"
)

var m *base.Module = pkg.New()

func main() { pkg.Run(m) }
`
	forEachLayout(t, bin, src, func(t *testing.T, dir string) {
		cmd := exec.Command("go", "run", ".")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "trapped:\n   wasm: uncaught exception\n") {
			t.Errorf("%v\n%s", err, out)
		}
	})
}

// forEachLayout runs f with the directory of the program src and the module
// bin, translated into one package and into several. src calls the functions
// of the module as those of several packages.
func forEachLayout(t *testing.T, bin []byte, src string, f func(t *testing.T, dir string)) {
	t.Helper()
	for _, l := range layouts {
		t.Run(l.name, func(t *testing.T) {
			src := src
			if l.module == "pkg" { // the exports are methods
				src = strings.NewReplacer("\t\"m64test/pkg/base\"\n", "", "base.", "pkg.", "pkg.New", "pkg.New", "pkg.Inv_", "pkg.Inv_", "pkg.", "(*pkg.Module).").Replace(src)
			}
			t.Parallel()
			f(t, buildMem64Bin(t, bin, src, codegen.WithMultiPackageThreshold(transpile.Options{BulkExportPrefix: "w_"}, l.packageBytes)))
		})
	}
}
