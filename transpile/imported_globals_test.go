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
	t.Parallel()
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

// A segment can begin at an imported global. It is there before the start
// function runs, whichever constructor makes the instance, and where segments
// overlap, the last one counts.
func TestSegmentsAtImportedGlobals(t *testing.T) {
	t.Parallel()
	const module = `(module
  (import "env" "data" (global $data ADDR))
  (import "env" "table" (global $table i32))
  (memory ADDR 1)
  (table 6 funcref)
  (data (ADDR.const 8) "11111111")
  (data (global.get $data) "2222")
  (data (ADDR.const 9) "3")
  (data $unused "4444")
  (elem (i32.const 0) func $one $one $one $one $one)
  (elem (global.get $table) func $two $two)
  (elem (i32.const 2) func $three)
  (global $begun (mut i64) (i64.const 0))
  (start $begin)
  (func $begin (global.set $begun (i64.load (ADDR.const 8))))
  (func $one (result i32) (i32.const 1))
  (func $two (result i32) (i32.const 2))
  (func $three (result i32) (i32.const 3))
  (func (export "begun") (result i64) (global.get $begun))
  (func (export "load") (result i64) (i64.load (ADDR.const 8)))
  (func (export "call") (param i32) (result i32) (call_indirect (result i32) (local.get 0)))
  (func (export "init") (param i32) (memory.init 1 (ADDR.const 0) (i32.const 0) (local.get 0)))
  (func (export "tableInit") (param i32) (table.init 1 (i32.const 0) (i32.const 0) (local.get 0))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env struct{ data, table int32 }

func (e env) Data(*base.Module) ADDR   { return ADDR(e.data) }
func (e env) Table(*base.Module) int32 { return e.table }

func try(f func()) {
	defer func() { fmt.Println(recover()) }()
	f()
}

func show(m *base.Module) {
	fmt.Printf("%x %x", pkg.Begun(m), pkg.Load(m))
	for i := range int32(5) {
		fmt.Print(" ", pkg.Call(m, i))
	}
	fmt.Println()
}

func main() {
	e := env{data: 8, table: 1}
	show(pkg.New(e))
	show(pkg.New(env{data: 14, table: 3}))
	mem := make([]byte, pkg.InitialMemoryBytes)
	pkg.InstallDataSegments(mem)
	m := pkg.NewWithMemory(e, mem, pkg.InitialMemoryBytes)
	show(m)
	mem = make([]byte, pkg.InitialMemoryBytes)
	copy(mem[8:], "snapshot")
	s := pkg.NewFromSnapshot(e, mem, pkg.InitialMemoryBytes, []uint64{uint64(pkg.Begun(m))})
	show(s)
	for _, m := range []*base.Module{m, s} {
		try(func() { pkg.Init(m, 0); pkg.TableInit(m, 0) })
		try(func() { pkg.Init(m, 1) })
		try(func() { pkg.TableInit(m, 1) })
	}
	try(func() { pkg.New(env{data: 65532, table: 4}) })
	try(func() { pkg.New(env{data: 65533}) })
	try(func() { pkg.New(env{data: -1}) })
	try(func() { pkg.New(env{table: 5}) })
	try(func() { pkg.New(env{table: -1}) })
}
`
	const dropped = `
<nil>
wasm: memory access out of bounds
wasm: table access out of bounds`
	const want = `3131313132323332 3131313132323332 1 2 3 1 1
3232313131313331 3232313131313331 1 1 3 2 2
3131313132323332 3131313132323332 1 2 3 1 1
3131313132323332 746f687370616e73 1 2 3 1 1` + dropped + dropped + `
<nil>
wasm: memory access out of bounds
wasm: memory access out of bounds
wasm: table access out of bounds
wasm: table access out of bounds`
	for _, addr := range []struct{ wasm, limits, golang string }{{"i32", "", "int32"}, {"i64", "i64", "int64"}} {
		t.Run(addr.wasm, func(t *testing.T) {
			wat := strings.ReplaceAll(strings.Replace(module, "(memory ADDR", "(memory "+addr.limits, 1), "ADDR", addr.wasm)
			requireOfEachLayout(t, testfixture.WasmOf(t, wat), strings.ReplaceAll(src, "ADDR", addr.golang), want)
		})
	}
}

// The reference in an imported global can be an element of a table, in a segment
// of any kind, and the initial value of another global. Each instance has the
// reference that its host gives, whichever constructor makes it.
func TestReferencesInImportedGlobals(t *testing.T) {
	t.Parallel()
	const wat = `(module
  (import "env" "given" (global funcref)) ;; 0: wat2wasm takes no name of a global in an element
  (import "env" "value" (global externref)) ;; 1
  (import "env" "at" (global $at i32))
  (import "env" "shared" (table $shared 2 funcref))
  (memory 1)
  (global funcref (global.get 0)) ;; 3
  (global $own (mut externref) (global.get 1))
  (table $funcs 4 funcref)
  (table $values 2 externref)
  (elem (table $funcs) (i32.const 0) funcref (global.get 0) (ref.func $one) (global.get 0))
  (elem (table $values) (i32.const 1) externref (global.get 1))
  (elem $passive funcref (ref.func $one) (global.get 0) (ref.null func))
  (elem (table $shared) (global.get $at) funcref (global.get 0))
  (global $id (mut i32) (i32.const 1))
  (func $one (result i32) (global.get $id))
  (func (export "call") (param i32) (result i32) (call_indirect $funcs (result i32) (local.get 0)))
  (func (export "values") (result externref externref externref)
    (table.get $values (i32.const 0)) (table.get $values (i32.const 1)) (global.get $own))
  (func (export "set") (param externref i32)
    (global.set $own (local.get 0)) (table.set $values (i32.const 0) (local.get 0)) (global.set $id (local.get 1)))
  (func (export "init") (table.init $funcs $passive (i32.const 0) (i32.const 0) (i32.const 3)))
  (func (export "get") (param i32) (result funcref) (table.get $funcs (local.get 0))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

type table = struct {
	Elems []any
	Max   uint32
}

type env struct {
	given  any
	value  string
	at     int32
	shared *table
}

func (e env) Given(*base.Module) any     { return e.given }
func (e env) Value(*base.Module) any     { return e.value }
func (e env) At(*base.Module) int32      { return e.at }
func (e env) Shared(*base.Module) *table { return e.shared }

func call(m *base.Module) {
	for i := range int32(4) {
		func() {
			defer func() {
				if recover() != nil {
					fmt.Print("trap ")
				}
			}()
			fmt.Print(pkg.Call(m, i), " ")
		}()
	}
}

func main() {
	e := env{given: func() int32 { return 5 }, value: "a", shared: &table{make([]any, 2), 2}}
	a := pkg.New(e)
	// A function of a in another instance.
	b := pkg.New(env{given: pkg.Get(a, 1), value: "b", at: 1, shared: e.shared})
	c := pkg.NewWithMemory(e, make([]byte, pkg.InitialMemoryBytes), pkg.InitialMemoryBytes)
	d := pkg.NewFromSnapshot(e, make([]byte, pkg.InitialMemoryBytes), pkg.InitialMemoryBytes, []uint64{1})
	for i, m := range []*base.Module{a, b, c, d} {
		call(m)
		pkg.Init(m)
		call(m)
		fmt.Println(pkg.Values(m))
		pkg.Set(m, i, int32(i)+10)
		fmt.Println(pkg.Values(m))
	}
	fmt.Println(e.shared.Elems[0].(func() int32)(), e.shared.Elems[1].(interface{ Func() any }).Func().(func() int32)())
}
`
	const want = `5 1 5 trap 1 5 trap trap <nil> a a
0 a 0
10 1 10 trap 1 10 trap trap <nil> b b
1 b 1
5 1 5 trap 1 5 trap trap <nil> a a
2 a 2
5 1 5 trap 1 5 trap trap <nil> a a
3 a 3
5 10`
	// The last element of $funcs gets the value of the global 3: wat2wasm lets an
	// element read no defined global.
	bin := testfixture.WasmOf(t, wat)
	active := []byte{0x23, 0, 0x0b, 0xd2, 0, 0x0b, 0x23, 0, 0x0b}
	at := bytes.Index(bin, active)
	if at < 0 {
		t.Fatal("the module has no such segment")
	}
	bin[at+7] = 3
	requireOfEachLayout(t, bin, src, want)
}

// The child of a fork has the references that the host gave its parent, also in
// a module that changes no table.
func TestForkWithReferencesInImportedGlobals(t *testing.T) {
	t.Parallel()
	const wat = `(module
  (import "env" "given" (global funcref)) ;; 0
  (import "wasip1_posix_extension" "proc_fork" (func $fork (param i32) (result i32)))
  (import "wasip1_posix_extension" "proc_wait" (func $wait (param i32 i32 i32) (result i32)))
  (memory (export "memory") 1)
  (table 1 funcref)
  (elem (i32.const 0) funcref (global.get 0))
  (func $call (result i32) (call_indirect (result i32) (i32.const 0)))
  ;; what the function returns, and the exit code of the child
  (func (export "run") (result i32 i32)
    (call $call)
    (drop (call $fork (i32.const 8)))
    (drop (call $wait (i32.load (i32.const 8)) (i32.const 0) (i32.const 16)))
    (i32.shr_u (i32.load (i32.const 16)) (i32.const 8)))
  (func (export "__wasip1_posix_extension_fork_child") (result i32) (call $call)))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

type env struct{ asked int32 }

func (e *env) Given(*pkg.Module) any {
	e.asked++
	n := e.asked
	return func() int32 { return n }
}

func main() {
	cfg := pkg.HostWASIConfig()
	cfg.Fork = pkg.CopyForker
	e := &env{}
	fmt.Println(pkg.NewWithWASI(pkg.NewWASI(cfg), e).Run())
	fmt.Println(e.asked)
}
`
	got := runMem64(t, buildMem64Bin(t, testfixture.WasmOf(t, wat), src, transpile.Options{}))
	if want := "1 1\n2"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// A host can give the child of a fork another global, at which its constructor
// must not place elements: the fork fails with ENOSYS.
func TestForkWithElementsAtImportedGlobal(t *testing.T) {
	t.Parallel()
	const wat = `(module
  (import "env" "table" (global $table i32))
  (import "wasip1_posix_extension" "proc_fork" (func $fork (param i32) (result i32)))
  (memory (export "memory") 1)
  (table 1 funcref)
  (elem (global.get $table) func $one)
  (func $one (result i32) (i32.const 1))
  (func (export "run") (result i32) (call $fork (i32.const 8)))
  (func (export "__wasip1_posix_extension_fork_child") (result i32)
    (call_indirect (result i32) (i32.const 0))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

type env struct{ next int32 }

func (e *env) Table(*pkg.Module) int32 {
	e.next++
	return e.next - 1
}

func main() {
	cfg := pkg.HostWASIConfig()
	cfg.Fork = pkg.CopyForker
	fmt.Println(pkg.NewWithWASI(pkg.NewWASI(cfg), &env{}).Run())
}
`
	if got := runMem64(t, buildMem64Bin(t, testfixture.WasmOf(t, wat), src, transpile.Options{})); got != "-52" {
		t.Errorf("got %s, want -52", got)
	}
}

// An imported global that the translated code cannot have is an error where
// the module uses it.
func TestImportedGlobalsThatAreRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, imports, use, want string }{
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
