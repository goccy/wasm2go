package transpile_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// The host gives the globals that the module imports and uses: the value of a
// constant, the address of a variable, which the guest, the host and another
// instance read and write.
func TestImportedGlobals(t *testing.T) {
	const wat = `(module
  (import "env" "start" (global $start i32))
  (import "env" "unused" (global i32))
  (import "env" "count" (global $count (mut i64)))
  (import "env" "count" (func $changes (param i64) (result i64)))
  (import "env" "count" (global $again (mut i64)))
  (import "env" "half" (global $half f32))
  (import "env" "sum" (global $sum (mut f64)))
  (import "env" "vec" (global $vec (mut v128)))
  (import "env" "ref" (global $ref (mut externref)))
  (import "lib" "base" (global $base i64))
  (memory 1)
  (global $copy i32 (global.get $start))
  (global $own (mut i64) (global.get $base))
  (global $begun (mut i32) (i32.const 0))
  (start $begin)
  (func $begin (global.set $begun (i32.mul (global.get $start) (i32.const 2))))
  ;; what the host and the other name of $count make of it
  (func (export "add") (param i64) (result i64 i64 i64)
    (global.set $count (i64.add (global.get $count) (local.get 0)))
    (global.get $count)
    (call $changes (global.get $again))
    (global.get $again))
  (func (export "constants") (result i32 i64 i32 f32)
    (global.set $own (i64.add (global.get $own) (i64.const 1)))
    (i32.div_s (i32.const 100) (global.get $copy)) (global.get $own) (global.get $begun) (global.get $half))
  (func (export "divide") (param f64) (result f64)
    (global.set $sum (f64.div (local.get 0) (global.get $sum)))
    (global.get $sum))
  (func (export "swap") (param v128 externref) (result i64 externref)
    (i64x2.extract_lane 1 (global.get $vec)) (global.get $ref)
    (global.set $vec (local.get 0)) (global.set $ref (local.get 1))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env struct {
	count int64
	sum   float64
	vec   [2]uint64
	ref   any
	asked int // for count
}

func (e *env) Start(*base.Module) int32          { return 7 }
func (e *env) Count(*base.Module) *int64         { e.asked++; return &e.count }
func (e *env) Half(*base.Module) float32         { return 0.5 }
func (e *env) Sum(*base.Module) *float64         { return &e.sum }
func (e *env) Vec(*base.Module) *[2]uint64       { return &e.vec }
func (e *env) Ref(*base.Module) *any             { return &e.ref }
func (e *env) Count_2(_ *base.Module, x int64) int64 {
	e.count *= 10
	return -x
}

type lib struct{}

func (lib) Base(*base.Module) int64 { return 1 << 40 }

func main() {
	e := &env{count: 1, sum: 4, vec: [2]uint64{5, 6}, ref: "host"}
	a, b := pkg.New(e, lib{}), pkg.New(e, lib{})
	fmt.Println(pkg.Add(a, 2))
	fmt.Println(pkg.Add(b, 3))
	e.count = 50
	fmt.Println(pkg.Add(a, 1))
	fmt.Println(pkg.Constants(a))
	fmt.Println(pkg.Constants(a))
	fmt.Println(pkg.Constants(b))
	fmt.Println(pkg.Divide(a, 2), pkg.Divide(b, 2), e.sum)
	fmt.Println(pkg.Swap(a, [2]uint64{7, 8}, "guest"))
	fmt.Println(pkg.Swap(b, [2]uint64{9, 10}, nil))
	fmt.Println(e.vec, e.ref, e.asked)
}
`
	const want = `3 -3 30
33 -33 330
51 -51 510
14 1099511627777 14 0.5
14 1099511627778 14 0.5
14 1099511627777 14 0.5
0.5 4 4
6 host
8 guest
[9 10] <nil> 2`
	requireOfEachLayout(t, testfixture.WasmOf(t, wat), src, want)
}

// An export of the bulk prefix that ends with a trap leaves an imported
// variable, like one of the module, as it was before the call.
func TestTrapSetsImportedVariablesBack(t *testing.T) {
	const wat = `(module
  (import "env" "__stack_pointer" (global $sp (mut i32)))
  (global $own (mut i32) (i32.const 100))
  (func (export "w_0_0") (param i32 i32) (result i64)
    (global.set $sp (i32.sub (global.get $sp) (local.get 0)))
    (global.set $own (i32.sub (global.get $own) (local.get 0)))
    (if (local.get 1) (then (unreachable)))
    (i64.extend_i32_s (i32.add (global.get $sp) (i32.mul (global.get $own) (i32.const 1000))))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env struct{ sp int32 }

func (e *env) X__stack_pointer(*base.Module) *int32 { return &e.sp }

func main() {
	e := &env{sp: 80}
	m := pkg.New(e)
	fmt.Println(pkg.Inv_0_0(m, 16, 1))
	fmt.Println(e.sp)
	fmt.Println(pkg.Inv_0_0(m, 16, 0))
	fmt.Println(e.sp)
}
`
	const want = `0 wasm trap: wasm: unreachable
80
84064 <nil>
64`
	forEachLayout(t, testfixture.WasmOf(t, wat), src, func(t *testing.T, dir string) {
		if got := runMem64(t, dir); got != want {
			t.Errorf("got:\n%s\nwant:\n%s", got, want)
		}
	})
}

// The place of a segment cannot depend on an imported global, which is an error
// of the translation, for the output in one package and in several.
func TestSegmentsAtImportedGlobalsAreRefused(t *testing.T) {
	for kind, segment := range map[string]string{
		"element": `(elem (global.get 0) func $f)`,
		"data":    `(data (global.get 0) "x")`,
	} {
		bin := testfixture.WasmOf(t, `(module (import "env" "base" (global i32)) (memory 1) (table 2 funcref)
			(func $f (export "f")) `+segment+`)`)
		want := kind + " segment 0: an offset that is the value of an imported global is not supported"
		for _, packageBytes := range []int{1 << 30, 0} {
			restore := transpile.SetMultiPackageThreshold(packageBytes)
			_, err := transpile.Transpile(bytes.NewReader(bin), &bytes.Buffer{}, transpile.Options{Package: "pkg", OutputImportPath: "x/pkg"})
			restore()
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("above %d bytes in several packages: %v, want %q", packageBytes, err, want)
			}
		}
	}
}

// An imported global that the translated code cannot have is an error where
// the module uses it.
func TestImportedGlobalsThatAreRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, imports, use, want string }{
		{"funcref", `(import "env" "f" (global $g funcref))`, `(drop (global.get $g))`,
			`import "env" "f": a global with a funcref is not supported`},
		{"wasi", `(import "wasi_snapshot_preview1" "x" (global $g i32))`, `(drop (global.get $g))`,
			"import wasi_snapshot_preview1.x: the wasi runtime has no globals"},
		{"threads", `(import "wasi" "thread-spawn" (func (param i32) (result i32)))
			(import "env" "memory" (memory 1 1 shared))
			(import "env" "sp" (global $g (mut i32)))
			(func (export "wasi_thread_start") (param i32 i32))`, `(drop (global.get $g))`,
			`import "env" "sp": an imported variable is not supported in a module that starts threads`},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, use := range []string{c.use, ""} {
				bin := testfixture.WasmOf(t, `(module `+c.imports+` (func (export "run") `+use+`))`)
				_, err := transpile.Transpile(bytes.NewReader(bin), &bytes.Buffer{}, transpile.Options{Package: "pkg", OutputImportPath: "x/pkg"})
				switch {
				case use == "" && err != nil:
					t.Errorf("not used: %v", err)
				case use != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
					t.Errorf("error %v, want %q", err, c.want)
				}
			}
		})
	}
}
