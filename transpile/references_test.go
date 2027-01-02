package transpile_test

import (
	"bytes"
	"fmt"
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

// A reference that cannot be null, of which wat2wasm writes none, is for the
// host and in the instance what one is that can.
func TestNonNullReferences(t *testing.T) {
	const value, function, number = "\x64\x6f", "\x64\x70", "\x7f" // (ref extern), (ref func), i32
	bin := "\x00asm\x01\x00\x00\x00" +
		"\x01" + sized(listOf(
		"\x60"+listOf(value, number)+listOf(value),
		"\x60"+listOf(value)+listOf(value),
		"\x60"+listOf()+listOf(function),
		"\x60"+listOf(function)+listOf(number),
		"\x60"+listOf()+listOf(number),
	)) +
		"\x02" + sized(listOf(
		sized("env")+sized("pass")+"\x00\x01",           // function 0
		sized("env")+sized("value")+"\x03"+value+"\x00", // global 0
	)) +
		"\x03" + sized(listOf("\x00", "\x01", "\x02", "\x03", "\x04")) +
		"\x04" + sized(listOf("\x70\x00\x01")) + // (table 1 funcref)
		"\x06" + sized(listOf(function+"\x00\xd2\x05\x0b")) + // global 1: (ref.func 5)
		"\x07" + sized(listOf(sized("f")+"\x00\x01", sized("g")+"\x00\x03", sized("c")+"\x00\x04")) +
		"\x0a" + sized(listOf(
		// f sets a local to what pass returns, and gives that or the global 0
		sized(listOf("\x01"+value)+"\x20\x00\x10\x00\x21\x02"+
			"\x02"+value+"\x20\x02\x23\x00\x20\x01\x1c"+listOf(value)+"\x0b\x10\x02\x0b"),
		sized(listOf("\x01"+value)+"\x20\x00\x22\x01\x1a\x20\x01\x0b"),     // by way of another local
		sized(listOf("\x01"+function)+"\x23\x01\x21\x00\x20\x00\x0b"),      // g gives the global 1
		sized(listOf()+"\x41\x00\x20\x00\x26\x00\x41\x00\x11\x04\x00\x0b"), // c calls its parameter
		sized(listOf()+"\x41\x07\x0b"),
	))
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env struct{}

func (env) Pass(_ *base.Module, x any) any { return x.(string) + "!" }
func (env) Value(*base.Module) any         { return "global" }

func main() {
	m := pkg.New(env{})
	fmt.Println(pkg.F(m, "a", 1), pkg.F(m, "a", 0), pkg.C(m, pkg.G(m)), pkg.C(m, func() int32 { return 3 }))
}
`
	requireOfEachLayout(t, []byte(bin), src, "a! global 7 3")
}

// sized and listOf return the encoding of short sections, names and lists.
func sized(s string) string         { return string(rune(len(s))) + s }
func listOf(items ...string) string { return string(rune(len(items))) + strings.Join(items, "") }

// Go has one type for two functions of which one has a (ref func) where the other
// has a funcref, so an indirect call of one as the other would not trap. It is
// refused where the module has such a function, and only there.
func TestFunctionTypesThatDifferInNull(t *testing.T) {
	// The function 1 is the export g, and 2, which has the given code, is f. The
	// table has the functions 1, 3, 4, 5 and 6. None has the type 7.
	module := func(code string) []byte {
		return []byte("\x00asm\x01\x00\x00\x00" +
			"\x01" + sized(listOf(
			"\x60"+listOf("\x70")+listOf("\x7f"),                     // 0: [funcref] -> [i32]
			"\x60"+listOf("\x64\x70")+listOf("\x7f"),                 // 1: [(ref func)] -> [i32]
			"\x60"+listOf()+listOf("\x7f"),                           // 2: [] -> [i32]
			"\x60"+listOf()+listOf("\x70"),                           // 3: [] -> [funcref]
			"\x60"+listOf()+listOf("\x64\x70"),                       // 4: [] -> [(ref func)]
			"\x60"+listOf("\x70", "\x70", "\x7f")+listOf("\x7f"),     // 5: [funcref funcref i32] -> [i32]
			"\x60"+listOf()+listOf("\x7f"),                           // 6, the same as 2
			"\x60"+listOf("\x70", "\x64\x70", "\x7f")+listOf("\x7f"), // 7: [funcref (ref func) i32] -> [i32]
		)) +
			"\x03" + sized(listOf("\x00", "\x01", "\x02", "\x03", "\x04", "\x05", "\x06")) +
			"\x04" + sized(listOf("\x70\x00\x05")) + // (table 5 funcref)
			"\x07" + sized(listOf(sized("f")+"\x00\x02", sized("g")+"\x00\x01")) +
			"\x09" + sized(listOf("\x00\x41\x00\x0b"+listOf("\x01", "\x03", "\x04", "\x05", "\x06"))) +
			"\x0a" + sized(listOf(
			sized(listOf()+"\x41\x07\x0b"),
			sized(listOf()+"\x41\x08\x0b"),
			sized(listOf()+code+"\x0b"),
			sized(listOf()+"\xd2\x01\x0b"),
			sized(listOf()+"\xd2\x01\x0b"),
			sized(listOf()+"\x20\x02\x0b"), // local.get 2
			sized(listOf()+"\x41\x09\x0b"),
		)))
	}
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() { fmt.Println(pkg.F(pkg.New())) }
`
	requireOfEachLayout(t, module(
		"\x10\x03\x10\x00\x10\x04\x10\x01\x6a"+ // (i32.add (call 0 (call 3)) (call 1 (call 4)))
			"\xd0\x70\xd0\x70\x41\x14\x41\x03\x11\x05\x00\x6a"+ // + (call_indirect (type 5) (ref.null func) (ref.null func) (i32.const 20) (i32.const 3))
			"\x41\x04\x11\x02\x00\x6a"), // + (call_indirect (type 2) (i32.const 4))
		src, "44")
	for _, tc := range []struct {
		typ  int
		code string
	}{
		{0, "\xd0\x70\x41\x00\x11\x00\x00"},                 // (call_indirect (type 0) (ref.null func) (i32.const 0))
		{0, "\xd0\x70\x41\x00\x13\x00\x00"},                 // (return_call_indirect (type 0) (ref.null func) (i32.const 0))
		{1, "\x10\x04\x41\x00\x11\x01\x00"},                 // (call_indirect (type 1) (call 4) (i32.const 0))
		{3, "\x41\x01\x11\x03\x00\xd1"},                     // (ref.is_null (call_indirect (type 3) (i32.const 1)))
		{4, "\x41\x01\x11\x04\x00\xd1"},                     // (ref.is_null (call_indirect (type 4) (i32.const 1)))
		{7, "\xd0\x70\x10\x04\x41\x14\x41\x03\x11\x07\x00"}, // (call_indirect (type 7) (ref.null func) (call 4) (i32.const 20) (i32.const 3))
	} {
		_, err := transpile.Parse(bytes.NewReader(module(tc.code)))
		if want := fmt.Sprintf("an indirect call of type %d is not supported", tc.typ); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
}

// What is not supported of references is refused, and not translated to
// something else.
func TestReferencesThatAreRefused(t *testing.T) {
	for name, c := range map[string]struct{ wat, want string }{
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
