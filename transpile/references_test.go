package transpile_test

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

func TestReferences(t *testing.T) {
	const src = `package main

import (
	"fmt"
	"runtime"
	"weak"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env struct{}

// Pick has the same choice as the select of the module.
func (env) Pick(m *base.Module, a, b any, first int32) any {
	if first != 0 {
		return a
	}
	return b
}

func main() {
	m := pkg.New(env{})
	fmt.Println(pkg.Swap(m), pkg.Swap(m), pkg.Later(m), pkg.Swap(m))
	x, y := &struct{ n int }{1}, "y"
	fmt.Println(pkg.Keep(m, x) == nil, pkg.Keep(m, y) == any(x), pkg.Keep(m, nil), pkg.Keep(m, 1) == nil)
	fmt.Println(pkg.Select(m, x, y, 1) == any(x), pkg.Select(m, x, y, 0), pkg.Select(m, nil, y, 5) == nil)
	fmt.Println(pkg.Import(m, x, y, 1), pkg.Import(m, x, y, 0) == any(x))
	fmt.Println(pkg.First(m, x, y) == any(x), pkg.First(m, nil, y), pkg.First(m, nil, nil) == nil)
	fmt.Println(pkg.Alternate(m, "a", "b", 0) == nil, pkg.Alternate(m, "a", "b", 1), pkg.Alternate(m, "a", "b", 2), pkg.Alternate(m, "a", "b", 3))
	fmt.Println(pkg.Cycle(m, "a", 1_000_000, "b"), pkg.Cycle(m, "a", 999_999, "b"), pkg.Ignore(m, 14))
	fmt.Println(pkg.Caught(m, x, y) == any(x), pkg.Caught(m, nil, y))
	passed := pass(m)
	runtime.GC()
	fmt.Println(passed.Value() == nil)
	runtime.KeepAlive(m)
}

// pass returns a weak pointer to a value that only the cycle has had.
//
//go:noinline
func pass(m *base.Module) weak.Pointer[[64]byte] {
	p := new([64]byte)
	pkg.Cycle(m, p, 3, p)
	return weak.Make(p)
}
`
	const want = `2 1 0 2
true true y true
true y true
y true
true y true
true a b a
a b 42
true y
true`
	requireOfEachLayout(t, testfixture.Wasm(t, "cg_references"), src, want)
}

// A series of tail calls through a table can call an import that takes a
// funcref, and the host can start another one by it.
func TestFuncrefForAnImportInATable(t *testing.T) {
	const wat = `(module
  (type $takes (func (param funcref i32) (result i32)))
  (import "env" "f" (func $f (type $takes)))
  (table 2 funcref)
  (elem (i32.const 0) $f $count)
  ;; counts the second parameter down to 0, or calls the import at 100
  (func $count (type $takes)
    (if (i32.eqz (local.get 1)) (then (return (i32.add (i32.const 5) (ref.is_null (local.get 0))))))
    (return_call_indirect (type $takes)
      (local.get 0)
      (i32.sub (local.get 1) (i32.const 1))
      (i32.ne (local.get 1) (i32.const 100))))
  (func (export "call") (param i32) (result i32)
    (call $count (ref.func $count) (local.get 0))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env struct{}

func (env) F(m *base.Module, f any, n int32) int32 {
	return n + f.(interface{ Func() any }).Func().(func(any, int32) int32)(nil, 40)
}

func main() {
	m := pkg.New(env{})
	fmt.Println(pkg.Call(m, 50), pkg.Call(m, 100), pkg.Call(m, 50))
}
`
	requireOfEachLayout(t, testfixture.WasmOf(t, wat), src, "5 105 5")
}

// The function types of a module may have typed references, of which wat2wasm
// writes none, and anyref. A function can return them. A typed one may not reach
// the host, and no function with one can be called through a table.
func TestTypedReferencesInFunctionTypes(t *testing.T) {
	module := func(exported byte, body string) []byte {
		return []byte("\x00asm\x01\x00\x00\x00" +
			"\x01\x14\x04\x60\x00\x01\x63\x00" + // [] -> [(ref null 0)]
			"\x60\x01\x64\x00\x01\x7f\x60\x00\x01\x7f" + // [(ref 0)] -> [i32], [] -> [i32]
			"\x60\x00\x01\x6e" + // [] -> [anyref]
			"\x03\x04\x03\x00\x02\x03" +
			"\x04\x04\x01\x70\x00\x02" + // (table 2 funcref)
			"\x07\x05\x01\x01f\x00" + string(rune(exported)) +
			"\x09\x08\x01\x00\x41\x00\x0b\x02\x00\x02" + // (elem (i32.const 0) func 0 2)
			"\x0a" + string(rune(len(body)+11)) + "\x03\x03\x00\x00\x0b" + // (unreachable)
			string(rune(len(body)+1)) + "\x00" + body +
			"\x03\x00\x00\x0b") // (unreachable)
	}
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	fmt.Println(pkg.F(pkg.New()))
}
`
	requireOfEachLayout(t, module(1, "\x41\x07\x0b"), src, "7")

	for want, bin := range map[string][]byte{
		`export "f": a typed reference as parameter or result is not supported`: module(0, "\x41\x07\x0b"),
		// (call_indirect (type 1) (ref.func 0) (i32.const 0))
		"call_indirect of a type with a typed reference": module(1, "\xd2\x00\x41\x00\x11\x01\x00\x0b"),
		`import "env" "f": a typed reference as parameter or result is not supported`: []byte("\x00asm\x01\x00\x00\x00" +
			"\x01\x09\x02\x60\x00\x00\x60\x01\x63\x00\x00" + // [] -> [], [(ref null 0)] -> []
			"\x02\x09\x01\x03env\x01f\x00\x01" +
			"\x04\x04\x01\x70\x00\x01" + // (table 1 funcref)
			"\x09\x07\x01\x00\x41\x00\x0b\x01\x00"), // (elem (i32.const 0) func 0)
		`import "env" "g": a global with a typed reference is not supported`: []byte("\x00asm\x01\x00\x00\x00" +
			"\x01\x04\x01\x60\x00\x00" +
			"\x02\x0b\x01\x03env\x01g\x03\x63\x00\x01" + // (global (mut (ref null 0)))
			"\x03\x02\x01\x00" +
			"\x07\x05\x01\x01f\x00\x00" +
			"\x0a\x08\x01\x06\x00\xd0\x00\x24\x00\x0b"), // (global.set 0 (ref.null 0))
	} {
		_, err := transpile.Transpile(bytes.NewReader(bin), io.Discard, transpile.Options{Package: "pkg", OutputImportPath: "x/pkg"})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
}

// What is not supported of references is refused, and not translated to
// something else.
func TestReferencesThatAreRefused(t *testing.T) {
	for name, c := range map[string]struct{ wat, want string }{
		"imported global": {wat: `(module (import "env" "g" (global $g externref)) (global $h externref (global.get $g))
  (func (export "f") (result externref) (global.get $h)))`,
			want: "global[0] init: a reference of an imported global is not supported"},
		"operand of an exception": {wat: `(module (tag $t (param externref)) (func (export "f") (throw $t (ref.null extern))))`,
			want: "tag 0 operand 0 has unsupported type externref"},
	} {
		t.Run(name, func(t *testing.T) {
			m, err := transpile.Parse(bytes.NewReader(testfixture.WasmOf(t, c.wat)))
			if err == nil {
				_, err = transpile.Translate(io.Discard, m, transpile.Options{Package: "pkg", OutputImportPath: "x/pkg"})
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}
