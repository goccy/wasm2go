package transpile_test

import (
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

func TestElementSegments(t *testing.T) {
	const src = `package main

import (
	"fmt"
	"runtime/debug"

	"m64test/pkg"
	"m64test/pkg/base"
)

var (
	m, other = pkg.New(), pkg.New()
	line     []any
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

// calls adds the results of f for the indexes below n.
func calls(m *base.Module, f func(*base.Module, int32) int32, n int32) {
	for i := range n {
		try(func() any { return f(m, i) })
	}
}

// do adds whether f, which has no result, returns.
func do(f func()) { try(func() any { f(); return "ok" }) }

func main() {
	calls(m, pkg.Call, 5)
	calls(m, pkg.CallOther, 4)

	end()
	do(func() { pkg.InitFuncs(m, 4, 0, 3) })
	do(func() { pkg.InitFuncs(m, 6, 1, 2) })
	do(func() { pkg.InitFuncs(m, 0, 2, 2) })
	do(func() { pkg.InitFuncs(m, 7, 0, 2) })
	do(func() { pkg.InitFuncs(m, 0, 3, 0) })
	do(func() { pkg.InitFuncs(m, 8, 0, 0) })
	do(func() { pkg.InitFuncs(m, 0, 4, 0) })
	do(func() { pkg.InitFuncs(m, 0, 1, -1) })
	calls(m, pkg.Call, 9)

	end()
	do(func() { pkg.InitExprs(m, 0, 0, 3) })
	calls(m, pkg.CallOther, 5)

	end()
	pkg.DropFuncs(m)
	pkg.DropFuncs(m)
	do(func() { pkg.InitFuncs(m, 0, 0, 1) })
	do(func() { pkg.InitFuncs(m, 0, 0, 0) })
	do(func() { pkg.InitFuncs(m, 0, 1, 0) })
	do(func() { pkg.InitFuncs(other, 0, 2, 1) })
	calls(m, pkg.Call, 2)
	calls(other, pkg.Call, 2)

	end()
	for n := range int32(2) {
		do(func() { pkg.InitActive(m, n) })
		do(func() { pkg.InitDeclared(m, n) })
		do(func() { pkg.InitDeclaredExprs(m, n) })
		do(func() { pkg.InitEmpty(m, n) })
	}
	do(func() { pkg.DropOthers(m) })

	end()
	debug.SetMaxStack(16 << 20) // too little for a frame per call of the cycle
	try(func() any { return pkg.Caught(m) })
	try(func() any { return pkg.Cycle(m, 1_000_000) })
	try(func() any { return pkg.Cycle(m, 1_000_001) })
	end()
}
`
	// The values of Node.js.
	const want = `2 1 trap 4 trap trap 3 4 5
ok ok trap trap ok ok trap trap 2 1 trap 4 1 2 2 3 trap
ok 4 trap 5 5 trap
trap ok trap ok 2 1 3 1
ok ok ok ok trap trap trap trap ok
6 1500000 1500001`
	requireOfEachLayout(t, testfixture.Wasm(t, "cg_elements"), src, want)
}

// An active element segment that does not fit its table traps, also if it is
// empty.
func TestElementSegmentOutOfBounds(t *testing.T) {
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	defer func() { fmt.Print(recover()) }()
	fmt.Print(pkg.F(pkg.New()), " ")
}
`
	const trap = "wasm: table access out of bounds"
	module := func(segments string) []byte {
		return testfixture.WasmOf(t, `(module (table 10 funcref) (func $f (export "f") (result i32) (call_indirect (result i32) (i32.const 9)))
  (func $one (result i32) (i32.const 1)) (func $two (result i32) (i32.const 2)) `+segments+")")
	}
	requireOfEachLayout(t, module(`(elem (i32.const 9) $one) (elem (i32.const -5) $two)`), src, trap)
	for name, tc := range map[string]struct{ segments, want string }{
		"fits":             {`(elem (i32.const 8) $two $one)`, "1 <nil>"},
		"past the end":     {`(elem (i32.const 8) $one $one $one)`, trap},
		"empty at the end": {`(elem (i32.const 9) $two) (elem (i32.const 10))`, "2 <nil>"},
		"empty past it":    {`(elem (i32.const 11)) (elem (i32.const 9) $two)`, trap},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := buildMem64Bin(t, module(tc.segments), strings.ReplaceAll(src, "pkg.F(", "(*pkg.Module).F("), transpile.Options{PureOnly: true})
			if got := runMem64(t, dir); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// The child of a fork has the element segments that its parent has left.
func TestElementSegmentsOfAForkChild(t *testing.T) {
	t.Parallel()
	const wat = `(module
  (import "wasip1_posix_extension" "proc_fork" (func $fork (param i32) (result i32)))
  (import "wasip1_posix_extension" "proc_wait" (func $wait (param i32 i32 i32) (result i32)))
  (memory (export "memory") 1)
  (type $number (func (result i32)))
  (table $f 2 funcref)
  (elem $dropped func $one)
  (elem $kept func $two)
  (func $one (type $number) (i32.const 1))
  (func $two (type $number) (i32.const 2))
  (func (export "drop")
    (table.init $f $dropped (i32.const 0) (i32.const 0) (i32.const 1))
    (elem.drop $dropped))
  ;; the exit code of a child that copies the given number of elements of $dropped
  (func (export "run") (param i32) (result i32)
    (i32.store (i32.const 0) (local.get 0))
    (drop (call $fork (i32.const 8)))
    (drop (call $wait (i32.load (i32.const 8)) (i32.const 0) (i32.const 16)))
    (i32.shr_u (i32.load (i32.const 16)) (i32.const 8)))
  ;; 1 from the element of the parent, 2 from the segment that it has kept
  (func (export "__wasip1_posix_extension_fork_child") (result i32)
    (table.init $f $kept (i32.const 1) (i32.const 0) (i32.const 1))
    (table.init $f $dropped (i32.const 0) (i32.const 0) (i32.load (i32.const 0)))
    (i32.add
      (i32.mul (call_indirect $f (type $number) (i32.const 0)) (i32.const 10))
      (call_indirect $f (type $number) (i32.const 1)))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	cfg := pkg.HostWASIConfig()
	cfg.Fork = pkg.CopyForker
	m := pkg.NewWithWASI(pkg.NewWASI(cfg))
	m.Drop()
	fmt.Println(m.Run(0), m.Run(1) == 12)
}
`
	got := runMem64(t, buildMem64Bin(t, testfixture.WasmOf(t, wat), src, transpile.Options{}))
	if want := "12 false"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
