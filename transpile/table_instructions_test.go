package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

func TestTableInstructions(t *testing.T) {
	const src = `package main

import (
	"fmt"
	"runtime/debug"

	"m64test/pkg"
	"m64test/pkg/base"
)

var (
	m    = pkg.New()
	line []any
)

// end prints the line and begins the next one.
func end() {
	fmt.Println(line...)
	line = nil
}

// try adds what f returns to the line, or that it traps.
func try(f func() any) {
	defer func() {
		if recover() != nil {
			line = append(line, "trap")
		}
	}()
	line = append(line, f())
}

// of adds the result of f for each argument.
func of(f func(*base.Module, int32) int32, args ...int32) {
	for _, arg := range args {
		try(func() any { return f(m, arg) })
	}
}

// do adds whether f, which has no result, returns.
func do(f func()) { try(func() any { f(); return "ok" }) }

func main() {
	of(pkg.Call, 0, 1, 2)
	pkg.SetLater(m, 0)
	pkg.SetGlobal(m, 1)
	of(pkg.Call, 0, 1)
	pkg.SetNull(m, 1)
	of(pkg.Call, 1)
	of(pkg.IsNull, 0, 1, 2)
	do(func() { pkg.SetLater(m, 2) })
	pkg.Swap(m, 0, 1)
	of(pkg.IsNull, 0)
	of(pkg.Call, 1)

	end()
	of(pkg.Grow, 0, 3)
	of(pkg.Call, 4)
	of(pkg.Grow, 4, -1, 3, 1)
	try(func() any { return pkg.Size(m) })

	end()
	do(func() { pkg.Fill(m, 6, 2) })
	of(pkg.Call, 5, 6, 7)
	do(func() { pkg.Fill(m, 7, 2) })
	do(func() { pkg.Fill(m, 8, 0) })
	do(func() { pkg.Fill(m, 9, 0) })
	do(func() { pkg.Fill(m, 1, -1) })

	end()
	pkg.Fill(m, 0, 8)
	pkg.SetLater(m, 0)
	pkg.SetNull(m, 1)
	do(func() { pkg.Copy(m, 1, 0, 3) })
	of(pkg.Call, 0, 1, 2, 3)
	do(func() { pkg.Copy(m, 0, 1, 3) })
	of(pkg.Call, 0, 1, 2, 3)
	do(func() { pkg.Copy(m, 6, 0, 3) })
	do(func() { pkg.Copy(m, 0, 6, 3) })
	do(func() { pkg.Copy(m, 0, 8, 0) })
	do(func() { pkg.Copy(m, 9, 0, 0) })
	do(func() { pkg.CopyOther(m, 0, 0, 3) })
	of(pkg.CallOther, 0, 1, 2)
	do(func() { pkg.CopyOther(m, 1, 0, 3) })

	end()
	do(func() { pkg.GetOut(m) })
	do(func() { pkg.SetOut(m) })
	try(func() any { return pkg.CallOut(m) })
	do(func() { pkg.GetUnused(m, 7) })
	do(func() { pkg.GetUnused(m, 8) })

	end()
	pkg.Put(m, 0, "a")
	try(func() any { return pkg.GrowValues(m, "b", 2) })
	pkg.Put(m, 1, nil)
	for i := range int32(4) {
		try(func() any { return pkg.Take(m, i) })
	}

	end()
	debug.SetMaxStack(16 << 20) // too little for a frame per call of the cycle
	try(func() any { return pkg.Caught(m) })
	of(pkg.Cycle, 1_000_000, 1_000_001)
	of(pkg.CallOther, 0)
	end()
}
`
	const want = `1 2 trap 3 4 trap 0 1 trap trap 1 3
20202 20205 3 49905 49905 50508 79908 8
ok 3 4 4 trap ok trap trap
ok 3 3 trap 4 ok 3 trap 4 4 trap trap ok trap ok 3 trap 4 trap
trap trap trap ok trap
1 a <nil> b trap
5 1500000 1500001 trap`
	requireOfEachLayout(t, testfixture.Wasm(t, "cg_tables"), src, want)
}

// A thread has tables of its own, copies of those of the thread that starts
// it, also of those that the host can have.
func TestTablesOfAThread(t *testing.T) {
	t.Parallel()
	const wat = `(module
  (import "wasi" "thread-spawn" (func $spawn (param i32) (result i32)))
  (memory (export "memory") 1 2 shared)
  (type $number (func (result i32)))
  (table $f (export "table") 2 funcref)
  (elem declare func $one $two)
  (func $one (type $number) (i32.const 1))
  (func $two (type $number) (i32.const 2))
  (func $call (export "call") (result i32) (call_indirect $f (type $number) (i32.const 0)))
  ;; calls what the thread that started it had put into the table, and changes
  ;; it; the parameter is where the result goes
  (func (export "wasi_thread_start") (param i32 i32)
    (i32.atomic.store (local.get 1) (call $call))
    (table.set $f (i32.const 0) (ref.func $two))
    (i32.atomic.store (i32.const 68) (i32.const 1))
    (drop (memory.atomic.notify (i32.const 68) (i32.const 1))))
  ;; the thread's result, once it has changed the table
  (func (export "start") (result i32)
    (table.set $f (i32.const 0) (ref.func $one))
    (drop (call $spawn (i32.const 64)))
    (drop (memory.atomic.wait32 (i32.const 68) (i32.const 0) (i64.const -1)))
    (i32.atomic.load (i32.const 64))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println(pkg.Start(m), pkg.Call(m))
}
`
	bin := testfixture.WasmOf(t, wat)
	requireOfEachLayout(t, bin, src, "1 1")
	t.Run("shared", func(t *testing.T) {
		requireOfEachLayout(t, bin, src, "1 1", "wasi_thread_start", "start", "call", "table")
	})
}

// The child of a fork has the tables as its parent left them, and changes its
// own.
func TestTablesOfAForkChild(t *testing.T) {
	t.Parallel()
	const wat = `(module
  (import "wasip1_posix_extension" "proc_fork" (func $fork (param i32) (result i32)))
  (import "wasip1_posix_extension" "proc_wait" (func $wait (param i32 i32 i32) (result i32)))
  (memory (export "memory") 1)
  (type $number (func (result i32)))
  (table $f 1 funcref)
  (elem declare func $one $two)
  (func $one (type $number) (i32.const 1))
  (func $two (type $number) (i32.const 2))
  (func $call (result i32) (call_indirect $f (type $number) (i32.const 0)))
  ;; the exit code of the child and what the table has after it
  (func (export "run") (result i32 i32)
    (table.set $f (i32.const 0) (ref.func $one))
    (drop (call $fork (i32.const 8)))
    (drop (call $wait (i32.load (i32.const 8)) (i32.const 0) (i32.const 16)))
    (i32.shr_u (i32.load (i32.const 16)) (i32.const 8))
    (call $call))
  (func (export "__wasip1_posix_extension_fork_child") (result i32)
    (call $call)
    (table.set $f (i32.const 0) (ref.func $two))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	cfg := pkg.HostWASIConfig()
	cfg.Fork = pkg.CopyForker
	fmt.Println(pkg.NewWithWASI(pkg.NewWASI(cfg)).Run())
}
`
	got := runMem64(t, buildMem64Bin(t, testfixture.WasmOf(t, wat), src, transpile.Options{}))
	if want := "1 1"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
