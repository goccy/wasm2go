package transpile_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// Two instances and the host have tables together: the first instance has one
// of the host, and the second one that the first exports. The results are those
// of another WebAssembly runtime.
func TestSharedTables(t *testing.T) {
	const wat = `(module
  (type $unary (func (param i32) (result i32)))
  (import "env" "given" (table $given 2 9 funcref))
  (import "env" "values" (table $values 1 externref))
  (import "env" "unused" (table 3 funcref))
  (table $own (export "own") 3 6 funcref)
  (table $inner 2 funcref)
  (global $base (mut i32) (i32.const 0))
  (elem (table $own) (i32.const 1) func $add)
  (elem (table $given) (i32.const 1) func $add)
  (elem $both func $add $twice)
  (func (export "init") (param i32) (global.set $base (local.get 0)))
  (func $add (type $unary) (i32.add (global.get $base) (local.get 0)))
  (func $twice (type $unary) (i32.mul (local.get 0) (i32.const 2)))
  (func (export "callGiven") (param i32 i32) (result i32)
    (call_indirect $given (type $unary) (local.get 1) (local.get 0)))
  (func (export "callOwn") (param i32 i32) (result i32)
    (call_indirect $own (type $unary) (local.get 1) (local.get 0)))
  (func (export "callInner") (param i32 i32) (result i32)
    (call_indirect $inner (type $unary) (local.get 1) (local.get 0)))
  (func (export "get") (param i32) (result funcref) (table.get $given (local.get 0)))
  (func (export "set") (param i32 funcref) (table.set $given (local.get 0) (local.get 1)))
  (func (export "setOwn") (param i32) (table.set $own (local.get 0) (ref.func $twice)))
  (func (export "size") (result i32 i32) (table.size $given) (table.size $own))
  (func (export "grow") (param i32) (result i32) (table.grow $given (ref.func $twice) (local.get 0)))
  (func (export "growOwn") (param i32) (result i32) (table.grow $own (ref.func $add) (local.get 0)))
  (func (export "fill") (param i32 i32) (table.fill $given (local.get 0) (ref.func $add) (local.get 1)))
  (func (export "place") (param i32) (table.init $given $both (local.get 0) (i32.const 0) (i32.const 2)))
  (func (export "take") (param i32) (table.copy $inner $given (i32.const 0) (local.get 0) (i32.const 2)))
  (func (export "put") (param i32) (table.copy $given $inner (local.get 0) (i32.const 0) (i32.const 2)))
  (func (export "move") (table.copy $given $own (i32.const 0) (i32.const 0) (i32.const 2)))
  (func (export "value") (param externref) (result externref)
    (table.get $values (i32.const 0))
    (table.set $values (i32.const 0) (local.get 0))))`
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

type env struct{ given, values *table }

func (e env) Given(m *base.Module) *table  { return e.given }
func (e env) Values(m *base.Module) *table { return e.values }

func negate(n int32) int32 { return -n }

var row []any

func add(vals ...any) { row = append(row, vals...) }

func end() {
	fmt.Println(row...)
	row = nil
}

func try(f func()) {
	defer func() {
		if recover() != nil {
			add("trap")
		}
	}()
	f()
}

func call(f func(*base.Module, int32, int32) int32, m *base.Module, i, n int32) {
	try(func() { add(f(m, i, n)) })
}

func size(m *base.Module) {
	given, own := pkg.Size(m)
	add(given, own)
}

func main() {
	host, values := &table{Elems: []any{negate, nil}, Max: 9}, &table{Elems: []any{nil}, Max: 1}
	a := pkg.New(env{host, values})
	b := pkg.New(env{pkg.Own(a), values})
	pkg.Init(a, 100)
	pkg.Init(b, 200)

	call(pkg.CallGiven, a, 0, 5)
	call(pkg.CallGiven, a, 1, 5)
	call(pkg.CallOwn, a, 1, 5)
	call(pkg.CallGiven, b, 1, 5)
	call(pkg.CallOwn, b, 1, 5)
	call(pkg.CallOwn, a, 0, 5)
	end()

	add(pkg.Grow(b, 2))
	size(a)
	size(b)
	add(pkg.Grow(b, 2))
	call(pkg.CallOwn, a, 4, 5)
	end()

	pkg.Fill(b, 0, 2)
	pkg.Move(a)
	call(pkg.CallGiven, a, 0, 5)
	call(pkg.CallGiven, a, 1, 5)
	end()

	pkg.Place(a, 0)
	pkg.Take(a, 0)
	pkg.Take(b, 0)
	call(pkg.CallGiven, a, 0, 5)
	call(pkg.CallGiven, a, 1, 5)
	call(pkg.CallInner, a, 0, 5)
	call(pkg.CallInner, b, 0, 5)
	end()

	add(pkg.GrowOwn(a, 1), pkg.GrowOwn(a, 1))
	size(b)
	call(pkg.CallGiven, b, 5, 1)
	end()

	pkg.Take(b, 4)
	pkg.Put(b, 0)
	call(pkg.CallInner, b, 0, 7)
	call(pkg.CallInner, b, 1, 7)
	call(pkg.CallOwn, a, 0, 7)
	call(pkg.CallOwn, a, 1, 7)
	end()

	pkg.Set(b, 2, pkg.Get(a, 0))
	pkg.SetOwn(a, 3)
	call(pkg.CallOwn, a, 2, 1)
	call(pkg.CallGiven, b, 3, 4)
	add(host.Elems[1].(interface{ Func() any }).Func().(func(int32) int32)(5))
	end()

	call(pkg.CallGiven, a, 2, 1)
	try(func() { pkg.Place(a, 1) })
	try(func() { pkg.Take(a, 1) })
	try(func() { pkg.Fill(a, 1, 2) })
	call(pkg.CallGiven, a, 1, 5)
	end()

	fmt.Println(pkg.Value(a, "x"), pkg.Value(b, "y"), values.Elems[0])
}
`
	requireOfEachLayout(t, testfixture.WasmOf(t, wat), src, `-5 105 205 205 205 trap
3 2 5 5 3 -1 10
205 205
105 10 105 205
5 -1 6 3 101
14 107 14 107
101 8 10
trap trap trap trap 10
<nil> x y`, "own", "init", "callGiven", "callOwn", "callInner", "get", "set", "setOwn", "size", "grow", "growOwn",
		"fill", "place", "take", "put", "move", "value")
}

// The functions of an instance in a table that it shares are its own again where
// it calls them: they throw what it catches, and a cycle of tail calls among
// them needs no stack. The module has no instruction that changes a table.
func TestOwnFunctionsInSharedTables(t *testing.T) {
	const wat = `(module
  (type $f (func (param i32) (result i32)))
  (import "env" "table" (table $table 0 funcref))
  (tag $odd (param i32))
  (elem (table $table) (i32.const 1) func $throw $down)
  (func $throw (type $f) (throw $odd (local.get 0)))
  (func (export "catch") (param i32) (result i32)
    (try (result i32)
      (do (call_indirect $table (type $f) (local.get 0) (i32.const 1)))
      (catch $odd (i32.add (i32.const 1)))))
  (func $down (export "down") (type $f)
    (if (i32.eqz (local.get 0)) (then (return (i32.const 7))))
    (return_call_indirect $table (type $f) (i32.sub (local.get 0) (i32.const 1)) (i32.const 2))))`
	const src = `package main

import (
	"fmt"
	"runtime/debug"

	"m64test/pkg"
	"m64test/pkg/base"
)

type table = struct {
	Elems []any
	Max   uint32
}

type env struct{ *table }

func (e env) Table(m *base.Module) *table { return e.table }

func main() {
	debug.SetMaxStack(16 << 20) // too little for a frame per call of the cycle
	m := pkg.New(env{&table{Elems: make([]any, 3), Max: 3}})
	fmt.Println(pkg.Catch(m, 40), pkg.Down(m, 1000000))
}
`
	requireOfEachLayout(t, testfixture.WasmOf(t, wat), src, "41 7")
}

// The table that the host gives is within the limits that the module declares,
// and the elements that the module puts into it are within the table.
func TestLimitsOfAnImportedTable(t *testing.T) {
	const wat = `(module
  (import "env" "table" (table $table 2 4 funcref))
  (memory 1)
  (elem (table $table) (i32.const 1) func $f $f)
  (func $f)
  (func (export "size") (result i32) (table.size $table)))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

type table = struct {
	Elems []any
	Max   uint32
}

type env struct{ *table }

func (e env) Table(m *pkg.Module) *table { return e.table }

func try(size int, limit uint32) {
	t := &table{Elems: make([]any, size), Max: limit}
	defer func() { fmt.Println(recover(), t.Elems[size-1] != nil) }()
	fmt.Print(pkg.New(env{t}).Size(), " ")
}

func main() {
	try(1, 4)
	try(2, 4)
	try(3, 5)
	try(3, 4)

	t := &table{Elems: make([]any, 3), Max: 3}
	pkg.NewFromSnapshot(env{t}, make([]byte, 65536), 65536, nil)
	fmt.Println(t.Elems[0] != nil, t.Elems[1] != nil, t.Elems[2] != nil)
}
`
	const limits = `wasm2go: import "env" "table": the table is not within the limits that the module declares`
	got := runMem64(t, buildMem64Bin(t, testfixture.WasmOf(t, wat), src, transpile.Options{PureOnly: true}))
	if want := limits + " false\nwasm: table access out of bounds false\n" + limits + " false\n3 <nil> true\nfalse true true"; got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// A module can have no function, and no type of one, only a table for others.
func TestTableOfAModuleWithoutFunctions(t *testing.T) {
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	t := pkg.New().Own()
	fmt.Println(len(t.Elems), t.Max)
}
`
	bin := testfixture.WasmOf(t, `(module (table (export "own") 2 5 funcref))`)
	if got := runMem64(t, buildMem64Bin(t, bin, src, transpile.Options{EntryExports: []string{"own"}})); got != "2 5" {
		t.Errorf("got %s, want 2 5", got)
	}
}

// The child of a fork has copies of the tables that others have, in which the
// functions of its parent are its own.
func TestSharedTablesOfAForkChild(t *testing.T) {
	t.Parallel()
	const wat = `(module
  (import "wasip1_posix_extension" "proc_fork" (func $fork (param i32) (result i32)))
  (import "wasip1_posix_extension" "proc_wait" (func $wait (param i32 i32 i32) (result i32)))
  (import "env" "table" (table $given 2 funcref))
  (memory (export "memory") 1)
  (type $number (func (result i32)))
  (table $own (export "own") 1 funcref)
  (elem (table $own) (i32.const 0) func $get)
  (global $base (mut i32) (i32.const 1))
  (func $get (type $number) (global.get $base))
  (func $sum (result i32)
    (i32.add
      (i32.mul (call_indirect $given (type $number) (i32.const 0)) (i32.const 10))
      (call_indirect $own (type $number) (i32.const 0))))
  ;; the exit code of the child and what the function returns after it
  (func (export "run") (result i32 i32)
    (table.set $given (i32.const 0) (ref.func $get))
    (drop (call $fork (i32.const 8)))
    (drop (call $wait (i32.load (i32.const 8)) (i32.const 0) (i32.const 16)))
    (i32.shr_u (i32.load (i32.const 16)) (i32.const 8))
    (call $sum))
  ;; 22 of its own functions, and 5 of the host's
  (func (export "__wasip1_posix_extension_fork_child") (result i32)
    (global.set $base (i32.const 2))
    (call $sum)
    (i32.add (call_indirect $given (type $number) (i32.const 1)))
    (table.fill $given (i32.const 0) (ref.null func) (i32.const 2))
    (table.fill $own (i32.const 0) (ref.null func) (i32.const 1))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

type table = struct {
	Elems []any
	Max   uint32
}

type env struct{ *table }

func (e env) Table(m *pkg.Module) *table { return e.table }

func main() {
	cfg := pkg.HostWASIConfig()
	cfg.Fork = pkg.CopyForker
	five := func() int32 { return 5 }
	m := pkg.NewWithWASI(pkg.NewWASI(cfg), env{&table{Elems: []any{nil, five}, Max: 2}})
	fmt.Println(m.Run())
	fmt.Println(m.Own().Elems[0].(interface{ Func() any }).Func().(func() int32)())
}
`
	got := runMem64(t, buildMem64Bin(t, testfixture.WasmOf(t, wat), src, transpile.Options{EntryExports: []string{"run", "own"}}))
	if want := "27 11\n1"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// An imported table that the translated code cannot have is an error where the
// module uses it.
func TestImportedTablesThatAreRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, module, use, want string }{
		{"wasi", `(import "wasi_snapshot_preview1" "x" (table $t 1 funcref))`, `(drop (table.size $t))`,
			"import wasi_snapshot_preview1.x: the wasi runtime has no tables"},
		{"threads", `(import "wasi" "thread-spawn" (func (param i32) (result i32)))
			(import "env" "memory" (memory 1 1 shared))
			(import "env" "t" (table $t 1 funcref))
			(func (export "wasi_thread_start") (param i32 i32))`, `(drop (table.size $t))`,
			`import "env" "t": an imported table is not supported in a module that starts threads`},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, use := range []string{c.use, ""} {
				bin := testfixture.WasmOf(t, `(module `+c.module+` (func (export "run") `+use+`))`)
				_, err := transpile.Transpile(bytes.NewReader(bin), &bytes.Buffer{}, transpile.Options{Package: "pkg", OutputImportPath: "x/pkg"})
				switch {
				case use == "" && err != nil:
					t.Errorf("without a use: %v", err)
				case use != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
					t.Errorf("got %v, want an error with %q", err, c.want)
				}
			}
		})
	}
}
