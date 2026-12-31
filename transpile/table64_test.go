package transpile_test

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/goccy/wasm2go/transpile"
)

// The modules of these tests are binaries because older versions of wat2wasm
// do not know 64-bit tables. The results are those of another WebAssembly
// runtime.

func fromHex(t *testing.T, s string) []byte {
	t.Helper()
	bin, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestInstructionsOn64BitTable(t *testing.T) {
	// (module
	//   (type $number (func (result i32)))
	//   (import "env" "unused" (table 1 funcref)) ;; counts in the indexes of the others
	//   (table $t i64 3 8 funcref)
	//   (table $u 2 funcref)
	//   (elem (table $t) (i64.const 0) func $one)
	//   (elem $both func $one $two)
	//   (func $one (type $number) (i32.const 1))
	//   (func $two (type $number) (i32.const 2))
	//   (func (export "call") (param i64) (result i32) (call_indirect $t (type $number) (local.get 0)))
	//   (func (export "tail") (param i64) (result i32) (return_call_indirect $t (type $number) (local.get 0)))
	//   (func (export "null") (param i64) (result i32) (ref.is_null (table.get $t (local.get 0))))
	//   (func (export "set") (param i64) (table.set $t (local.get 0) (ref.func $two)))
	//   (func (export "size") (result i64) (table.size $t))
	//   (func (export "grow") (param i64) (result i64) (table.grow $t (ref.func $two) (local.get 0)))
	//   (func (export "fill") (param i64 i64) (table.fill $t (local.get 0) (ref.func $one) (local.get 1)))
	//   (func (export "init") (param i64 i32 i32) (table.init $t $both (local.get 0) (local.get 1) (local.get 2)))
	//   (func (export "move") (param i64 i64 i64) (table.copy $t $t (local.get 0) (local.get 1) (local.get 2)))
	//   (func (export "narrow") (param i32 i64 i32) (table.copy $u $t (local.get 0) (local.get 1) (local.get 2)))
	//   (func (export "widen") (param i64 i32 i32) (table.copy $t $u (local.get 0) (local.get 1) (local.get 2))))
	const module = "0061736d01000000012e096000017f60017e017f60017e006000017e6001" +
		"7e017e60027e7e0060037e7f7f0060037e7e7e0060037f7e7f0002100103" +
		"656e7606756e7573656401700001030e0d00000101010203040506070806" +
		"0408027005030870000207500b0463616c6c0002047461696c0003046e75" +
		"6c6c00040373657400050473697a6500060467726f7700070466696c6c00" +
		"0804696e69740009046d6f7665000a066e6172726f77000b05776964656e" +
		"000c090e02020142000b00010001000200010a7c0d040041010b04004102" +
		"0b070020001100010b070020001300010b070020002501d10b08002000d2" +
		"0126010b0500fc10010b0900d2012000fc0f010b0b002000d2002001fc11" +
		"010b0c00200020012002fc0c01010b0c00200020012002fc0e01010b0c00" +
		"200020012002fc0e02010b0c00200020012002fc0e01020b"
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

const far = 1 << 32 // past 32 bits

var (
	m    = pkg.New(nil)
	line []any
)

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

func call(i int64) { try(func() any { return pkg.Call(m, i) }) }
func tail(i int64) { try(func() any { return pkg.Tail(m, i) }) }
func null(i int64) { try(func() any { return pkg.Null(m, i) }) }
func set(i int64)  { try(func() any { pkg.Set(m, i); return "ok" }) }
func size()        { try(func() any { return pkg.Size(m) }) }
func grow(n int64) { try(func() any { return pkg.Grow(m, n) }) }

func fill(i, n int64)              { try(func() any { pkg.Fill(m, i, n); return "ok" }) }
func start(d int64, s, n int32)    { try(func() any { pkg.Init(m, d, s, n); return "ok" }) }
func move(d, s, n int64)           { try(func() any { pkg.Move(m, d, s, n); return "ok" }) }
func narrow(d int32, s int64, n int32) { try(func() any { pkg.Narrow(m, d, s, n); return "ok" }) }
func widen(d int64, s, n int32)    { try(func() any { pkg.Widen(m, d, s, n); return "ok" }) }

func main() {
	call(0)
	tail(0)
	call(1)
	call(far)
	tail(far)
	call(-1)
	null(1)
	null(far)
	null(-1)
	end()

	set(1)
	call(1)
	set(far)
	set(-1)
	size()
	end()

	grow(2)
	size()
	call(4)
	grow(far)
	grow(-1)
	grow(4)
	grow(3)
	grow(0)
	size()
	end()

	fill(6, 2)
	call(7)
	fill(8, 0)
	fill(9, 0)
	fill(far, 0)
	fill(0, far)
	fill(-1, 2)
	end()

	start(2, 0, 2)
	call(2)
	call(3)
	start(7, 0, 2)
	start(far, 0, 0)
	start(0, 1, 2)
	end()

	move(1, 2, 2)
	call(1)
	call(2)
	move(far, 0, 0)
	move(0, far, 0)
	move(0, 0, far)
	end()

	narrow(0, 2, 2)
	widen(0, 0, 1)
	call(0)
	narrow(0, far, 0)
	widen(far, 0, 0)
	narrow(1, 0, 2)
	widen(7, 0, 2)
	end()
}
`
	requireOfEachLayout(t, fromHex(t, module), src, `1 1 trap trap trap trap 1 trap trap
ok 2 trap trap 3
3 5 2 -1 -1 -1 5 8 8
ok 1 ok trap trap trap trap
ok 1 2 trap trap trap
ok 1 2 trap trap trap
ok ok 2 trap trap trap trap`)
}

// The elements of a 64-bit table can be where an imported global says, and
// after such ones.
func TestElementsOf64BitTableAtImportedGlobal(t *testing.T) {
	// (module
	//   (import "env" "at" (global $at i64))
	//   (import "env" "unused" (table 1 funcref))
	//   (table $t i64 4 funcref)
	//   (elem (table $t) (global.get $at) func $one)
	//   (elem (table $t) (i64.const 1) func $one $one)
	//   (func $one (result i32) (i32.const 1))
	//   (func (export "call") (param i64) (result i32) (call_indirect $t (result i32) (local.get 0))))
	const module = "0061736d01000000010a026000017f60017e017f021a0203656e76026174" +
		"037e0003656e7606756e7573656401700001030302000104040170040407" +
		"08010463616c6c0001091202020123000b000100020142010b000200000a" +
		"0e02040041010b070020001100010b"
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env int64

func (e env) At(m *base.Module) int64 { return int64(e) }

func call(m *base.Module, i int64) (result any) {
	defer func() {
		if recover() != nil {
			result = "trap"
		}
	}()
	return pkg.Call(m, i)
}

func run(at env) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Println(r)
		}
	}()
	m := pkg.New(at)
	fmt.Println(call(m, 0), call(m, 1), call(m, 2), call(m, 3))
}

func main() {
	run(0)
	run(3)
	run(4)
	run(1 << 32)
	run(-1)
}
`
	requireOfEachLayout(t, fromHex(t, module), src, `1 1 1 trap
trap 1 1 1
wasm: table access out of bounds
wasm: table access out of bounds
wasm: table access out of bounds`)
}

// A 64-bit table is an error if no index of 32 bits is past its end.
func TestLargest64BitTable(t *testing.T) {
	t.Parallel()
	// (module (import "env" "x" (table 1 funcref)) (table i64 <elems> funcref))
	const module = "0061736d01000000" + "020b0103656e760178" + "01700001" + "0408017004"
	for elems, want := range map[string]string{
		"feffffff0f": "", // 4294967294
		"ffffffff0f": "wasm2go: table 1: a minimum of 4294967295 elements is not supported",
	} {
		got := ""
		bin := fromHex(t, module+elems)
		if _, err := transpile.Transpile(bytes.NewReader(bin), &bytes.Buffer{}, transpile.Options{Package: "pkg", OutputImportPath: "x/pkg", PureOnly: true}); err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("error %q, want %q", got, want)
		}
	}
}
