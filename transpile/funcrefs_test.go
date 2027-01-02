package transpile_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// A funcref that leaves an instance stays a function of it: the host and
// another instance call it there. One that comes back is the instance's own
// again, and one of the host is a function that the instance can call.
func TestFuncrefsBetweenInstances(t *testing.T) {
	const wat = `(module
  (type $unary (func (param i32) (result i32)))
  (import "env" "pass" (func $pass (param funcref i32) (result funcref)))
  (import "env" "two" (func $two (param funcref) (result i32 funcref)))
  (import "env" "shared" (global $shared (mut funcref)))
  (import "env" "given" (global $given funcref))
  (table $t 5 funcref)
  (global $base (mut i32) (i32.const 0))
  (elem (table $t) (i32.const 4) func $two)
  (elem declare func $add)
  (func (export "init") (param i32) (global.set $base (local.get 0)))
  (func $add (type $unary) (i32.add (global.get $base) (local.get 0)))
  (func (export "get") (result funcref) (ref.func $add))
  (func (export "set") (param i32 funcref) (table.set $t (local.get 0) (local.get 1)))
  (func (export "at") (param i32) (result funcref) (table.get $t (local.get 0)))
  (func (export "call") (param i32 i32) (result i32)
    (call_indirect $t (type $unary) (local.get 1) (local.get 0)))
  ;; The first loop is the larger one, but not most of the function: without
  ;; the call by a reference it would be a function of its own.
  (func (export "sum") (param i32 i32) (result i32) (local i32 i32)
    (local.set 3 (local.get 1))
    (loop $l
      (local.set 2 (i32.add (i32.mul (local.get 2) (i32.const 10))
        (call_indirect $t (type $unary) (local.get 3) (local.get 0))))
      (br_if $l (local.tee 3 (i32.sub (local.get 3) (i32.const 1)))))
    (loop $l
      (local.set 2 (i32.add (local.get 2) (local.get 1)))
      (br_if $l (local.tee 1 (i32.sub (local.get 1) (i32.const 1)))))
    (local.get 2))
  (func (export "through") (param i32 i32)
    (table.set $t (local.get 0) (call $pass (table.get $t (local.get 0)) (local.get 1))))
  (func (export "both") (param i32) (result i32 funcref)
    (call $two (table.get $t (local.get 0))))
  (func (export "first") (param i32) (result i32)
    (call $two (table.get $t (local.get 0)))
    (drop))
  (func (export "call_import") (param i32) (result i32 funcref)
    (call_indirect $t (param funcref) (result i32 funcref) (table.get $t (local.get 0)) (i32.const 4)))
  (func (export "share") (param i32) (global.set $shared (table.get $t (local.get 0))))
  (func (export "unshare") (param i32) (table.set $t (local.get 0) (global.get $shared)))
  (func (export "take") (param i32) (table.set $t (local.get 0) (global.get $given))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

func negate(n int32) int32 { return -n }

type env struct{ shared *any }

// Pass returns f, a function of its own or null.
func (env) Pass(m *base.Module, f any, which int32) any {
	switch which {
	case 0:
		return f
	case 1:
		return negate
	}
	return nil
}

func (env) Two(m *base.Module, f any) (int32, any) { return call(f, 5), f }
func (e env) Shared(m *base.Module) *any          { return e.shared }
func (env) Given(m *base.Module) any              { return negate }

// call calls f, a funcref that an instance has given away.
func call(f any, n int32) int32 {
	return f.(interface{ Func() any }).Func().(func(int32) int32)(n)
}

func try(f func() int32) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Print("trap ")
		}
	}()
	fmt.Print(f(), " ")
}

func main() {
	e := env{new(any)}
	a, b := pkg.New(e), pkg.New(e)
	pkg.Init(a, 100)
	pkg.Init(b, 200)
	ofA := pkg.Get(a)
	fmt.Println(call(ofA, 1), call(pkg.Get(b), 1))

	pkg.Set(a, 0, ofA)
	pkg.Set(b, 0, ofA)
	pkg.Set(b, 1, negate)
	pkg.Set(b, 2, pkg.Get(b))
	for i := range int32(5) { // the function of a, of the host, of b, null, and one of another type
		try(func() int32 { return pkg.Call(b, i, 2) })
	}
	fmt.Println(pkg.Sum(b, 1, 3), pkg.Call(a, 0, 2), pkg.At(b, 0) == ofA, pkg.At(b, 1).(func(int32) int32)(3), call(pkg.At(b, 2), 3), pkg.At(b, 3))

	for which := range int32(3) {
		pkg.Through(b, 2, which)
		try(func() int32 { return pkg.Call(b, 2, 4) })
	}
	fmt.Println(pkg.At(b, 2))

	n, f := pkg.Both(b, 0)
	fmt.Println(n, f == ofA, pkg.First(b, 0))
	n, f = pkg.CallImport(a, 0)
	fmt.Println(n, call(f, 6))
	n, f = pkg.At(b, 4).(interface{ Func() any }).Func().(func(any) (int32, any))(ofA)
	fmt.Println(n, f == ofA)

	pkg.Share(a, 0)
	pkg.Unshare(b, 2)
	pkg.Unshare(a, 3)
	pkg.Take(b, 3)
	fmt.Println(call(*e.shared, 7), pkg.Call(b, 2, 7), pkg.Call(a, 3, 7), pkg.Call(b, 3, 7))
}
`
	requireOfEachLayout(t, testfixture.WasmOf(t, wat), src, `101 201
102 -2 202 trap trap -315 102 true -3 203 <nil>
204 -4 trap <nil>
105 true 105
105 106
105 true
107 107 107 -7`)
}

// A call by a funcref is one of the host: an exception that leaves the function
// and an access outside of the memory trap, and a tail call to a function of
// others does not end a series of tail calls of the instance.
func TestCallsByFuncrefsOfInstances(t *testing.T) {
	t.Parallel()
	const wat = `(module
  (type $step (func (param i32) (result i32)))
  (memory 1)
  (tag $e)
  (table 3 funcref)
  (elem (i32.const 0) $even $odd)
  (elem declare func $throw $load)
  (func (export "set") (param funcref) (table.set (i32.const 2) (local.get 0)))
  (func $throw (type $step) (throw $e))
  (func $load (type $step) (i32.load (local.get 0)))
  (func (export "get") (param i32) (result funcref)
    (if (result funcref) (local.get 0) (then (ref.func $throw)) (else (ref.func $load))))
  ;; calls the function in the last element with 0 or 1, what is left of the parameter
  (func $even (export "even") (type $step)
    (return_call_indirect (type $step)
      (i32.sub (local.get 0) (i32.gt_u (local.get 0) (i32.const 1)))
      (select (i32.const 1) (i32.const 2) (i32.gt_u (local.get 0) (i32.const 1)))))
  (func $odd (type $step)
    (return_call_indirect (type $step)
      (i32.sub (local.get 0) (i32.gt_u (local.get 0) (i32.const 1)))
      (select (i32.const 0) (i32.const 2) (i32.gt_u (local.get 0) (i32.const 1))))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m, other := pkg.New(), pkg.New()
	try := func(f any, n int32) {
		defer func() {
			if r := recover(); r != nil {
				fmt.Println(r)
			}
		}()
		fmt.Println(f.(interface{ Func() any }).Func().(func(int32) int32)(n))
	}
	for range 2 {
		try(pkg.Get(m, 1), 0)
		try(pkg.Get(m, 0), 0)
		try(pkg.Get(m, 0), 65536)
	}
	pkg.Set(m, func(n int32) int32 { return n + 10 })
	fmt.Println(pkg.Even(m, 100_001), pkg.Even(m, 0))
	pkg.Set(m, pkg.Get(other, 0))
	fmt.Println(pkg.Even(m, 100_001), pkg.Even(m, 0))
}
`
	requireOfEachLayout(t, testfixture.WasmOf(t, wat), src, `wasm: uncaught exception
0
wasm: memory access out of bounds
wasm: uncaught exception
0
wasm: memory access out of bounds
11 10
0 0`)
}

// The host can call the function in an exported global, and one that is a
// typed reference, which a function that it calls by a funcref returns.
func TestCallsOfReferencesFromInstances(t *testing.T) {
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

type function interface{ Func() any }

func main() {
	fmt.Println(%s)
}
`
	for name, c := range map[string]struct {
		bin        []byte
		opts       transpile.Options
		expr, want string
	}{
		"global": {
			bin:  testfixture.WasmOf(t, `(module (func $f (result i32) (i32.const 3)) (global (export "g") funcref (ref.func $f)))`),
			opts: transpile.Options{EntryExports: []string{"g"}},
			expr: "pkg.New().G().(function).Func().(func() int32)()",
			want: "3",
		},
		"typed reference": {
			bin: []byte("\x00asm\x01\x00\x00\x00" +
				"\x01\x0a\x02\x60\x00\x01\x63\x00\x60\x00\x01\x70" + // [] -> [(ref null 0)], [] -> [funcref]
				"\x03\x03\x02\x00\x01" +
				"\x07\x05\x01\x01f\x00\x01" +
				"\x09\x05\x01\x03\x00\x01\x00" + // (elem declare func 0)
				"\x0a\x0b\x02\x04\x00\xd2\x00\x0b\x04\x00\xd2\x00\x0b"), // both return (ref.func 0)
			expr: "pkg.New().F().(function).Func().(func() any)().(function).Func().(func() any)().(function) != nil",
			want: "true",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := runMem64(t, buildMem64Bin(t, c.bin, fmt.Sprintf(src, c.expr), c.opts)); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

// Only a module that others can give a funcref, or get one from, has the code
// that converts them, and only one whose tables can have functions of others
// has the slower calls through a table that find these.
func TestModulesThatExchangeFuncrefs(t *testing.T) {
	const common = `(module
  (import "env" "f" (func $f (param funcref)))
  (import "env" "h" (func $h (result funcref)))
  (import "env" "g" (global $g funcref))
  (table 1 funcref)
  (elem declare func $own)
  (func $own)
  (func (table.set (i32.const 0) (table.get (i32.const 0))))
`
	for _, c := range []struct {
		name, wat         string
		exchanges, others bool
	}{
		{"unused imports", `(func (export "run"))`, false, false},
		{"import of an unused function", `(func (export "run")) (func (call $f (global.get $g)))`, false, false},
		{"function that is no entry", `(func (export "run") (call $x (ref.null func))) (func $x (export "x") (param funcref))`, false, false},
		{"export of an import", `(export "run" (func $f))`, false, false},
		{"argument of an import", `(func (export "run") (call $f (ref.func $own)))`, true, false},
		{"import with a parameter in a table", `(elem (i32.const 0) $f) (func (export "run"))`, true, false},
		{"result", `(func (export "run") (result funcref) (ref.func $own))`, true, false},
		{"parameter of a function that leaves",
			`(elem declare func $x) (func $x (param funcref)) (func (export "run") (result funcref) (ref.func $x))`, true, true},
		{"parameter", `(func (export "run") (param funcref))`, true, true},
		{"imported global", `(func (export "run") (drop (global.get $g)))`, true, true},
		{"result of an import", `(func (export "run") (drop (call $h)))`, true, true},
		{"import in a table", `(elem (i32.const 0) $h) (func (export "run"))`, true, true},
		{"import in a global", `(global funcref (ref.func $h)) (func (export "run"))`, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			bin := testfixture.WasmOf(t, common+c.wat+")")
			if _, err := transpile.Transpile(bytes.NewReader(bin), &out, transpile.Options{
				Package: "pkg", OutputImportPath: "x/pkg", EntryExports: []string{"run"}, PureOnly: true,
			}); err != nil {
				t.Fatal(err)
			}
			for fn, want := range map[string]bool{"leaveRef": c.exchanges, "enterRef": c.exchanges, "callee": c.others} {
				if got := strings.Contains(out.String(), fn); got != want {
					t.Errorf("%s in the output: %v, want %v", fn, got, want)
				}
			}
		})
	}
}

// What is a function of an instance in its tables and in the variables it
// imports is a function of the child in a fork of it.
func TestFuncrefsOfAForkChild(t *testing.T) {
	t.Parallel()
	const wat = `(module
  (import "wasip1_posix_extension" "proc_fork" (func $fork (param i32) (result i32)))
  (import "wasip1_posix_extension" "proc_wait" (func $wait (param i32 i32 i32) (result i32)))
  (import "env" "pass" (func $pass (param funcref) (result funcref)))
  (import "env" "shared" (global $shared (mut funcref)))
  (memory (export "memory") 1)
  (type $number (func (result i32)))
  (table $f 1 funcref)
  (global $base (mut i32) (i32.const 1))
  (elem declare func $get)
  (func $get (type $number) (global.get $base))
  (func $call (result i32) (call_indirect $f (type $number) (i32.const 0)))
  ;; the exit code of the child and what the function returns after it
  (func (export "run") (result i32 i32)
    (global.set $shared (ref.func $get))
    (table.set $f (i32.const 0) (call $pass (ref.func $get)))
    (drop (call $fork (i32.const 8)))
    (drop (call $wait (i32.load (i32.const 8)) (i32.const 0) (i32.const 16)))
    (i32.shr_u (i32.load (i32.const 16)) (i32.const 8))
    (call $call))
  (func (export "__wasip1_posix_extension_fork_child") (result i32)
    (global.set $base (i32.const 2))
    (i32.mul (call $call) (i32.const 10))
    (table.set $f (i32.const 0) (global.get $shared))
    (i32.add (call $call))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

type env struct{ shared any }

func (*env) Pass(m *pkg.Module, f any) any { return f }
func (e *env) Shared(m *pkg.Module) *any  { return &e.shared }

func main() {
	cfg := pkg.HostWASIConfig()
	cfg.Fork = pkg.CopyForker
	fmt.Println(pkg.NewWithWASI(pkg.NewWASI(cfg), &env{}).Run())
}
`
	got := runMem64(t, buildMem64Bin(t, testfixture.WasmOf(t, wat), src, transpile.Options{}))
	if want := "22 1"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
