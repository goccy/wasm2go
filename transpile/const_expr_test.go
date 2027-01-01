package transpile_test

import (
	"encoding/hex"
	"testing"

	"github.com/goccy/wasm2go/transpile"
)

// The initial value of a global and the offset of a segment can be computed
// from imported globals, and from the globals that are defined with such a
// value.
func TestConstantExpressionsOnImportedGlobals(t *testing.T) {
	t.Parallel()
	// wat2wasm refuses the globals that read a defined one:
	//
	// (module
	//   (import "env" "base" (global $base i32))
	//   (import "env" "far" (global $far i64))
	//   (import "env" "table" (global $table i32))
	//   (global $data i32 (i32.add (global.get $base) (i32.const 8)))
	//   (global $same i32 (global.get $data))
	//   (global $known i32 (i32.mul (i32.const 2) (i32.add (i32.const 3) (i32.const 4))))
	//   (global $var (mut i32) (i32.sub (i32.const 3) (i32.sub (global.get $same) (global.get $known))))
	//   (global $long i64 (i64.mul (i64.sub (global.get $far) (i64.const -9223372036854775808)) (i64.const -3)))
	//   (global $wrap i32 (i32.add (global.get $base) (i32.add (i32.const 2147483647) (i32.const 1))))
	//   (memory 1)
	//   (table 6 funcref)
	//   (data (i32.add (global.get $base) (i32.const 4)) "abcdefgh")
	//   (data (global.get $data) "ij")
	//   (data (i32.const 2) "k")
	//   (elem (i32.sub (global.get $table) (i32.const -1)) func $one $one)
	//   (elem (i32.add (global.get $table) (global.get $table)) func $two)
	//   (func $one (result i32) (i32.const 1))
	//   (func $two (result i32) (i32.const 2))
	//   (func (export "globals") (result i32 i32 i32 i32 i64 i32)
	//     (global.get $data) (global.get $same) (global.get $known) (global.get $var) (global.get $long) (global.get $wrap))
	//   (func (export "load") (param i32) (result i64) (i64.load (local.get 0)))
	//   (func (export "call") (param i32) (result i32) (call_indirect (result i32) (local.get 0))))
	bin, err := hex.DecodeString("0061736d010000000118046000017f6000067f7f7f7f7e7f60017f017e60017f" +
		"017f02250303656e760462617365037f0003656e7603666172037e0003656e76" +
		"057461626c65037f00030605000001020304040170000605030100010647067f" +
		"00230041086a0b7f0023030b7f004102410341046a6c0b7f014103230423056b" +
		"6b0b7e002301428080808080808080807f7d427d7e0b7f00230041ffffffff07" +
		"41016a6a0b07190307676c6f62616c730002046c6f616400030463616c6c0004" +
		"091402002302417f6b0b02000000230223026a0b01010a2a05040041010b0400" +
		"41020b0e002303230423052306230723080b070020002903000b070020001100" +
		"000b0b1e0300230041046a0b0861626364656667680023030b02696a0041020b" +
		"016b")
	if err != nil {
		t.Fatal(err)
	}
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env struct {
	base  int32
	far   int64
	table int32
}

func (e env) Base(*base.Module) int32  { return e.base }
func (e env) Far(*base.Module) int64   { return e.far }
func (e env) Table(*base.Module) int32 { return e.table }

func call(m *base.Module, i int32) (out any) {
	defer func() {
		if recover() != nil {
			out = "trap"
		}
	}()
	return pkg.Call(m, i)
}

func show(e env) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Println(r)
		}
	}()
	m := pkg.New(e)
	fmt.Println(pkg.Globals(m))
	fmt.Printf("%x %x\n", pkg.Load(m, 0), pkg.Load(m, 8))
	fmt.Println(call(m, 0), call(m, 1), call(m, 2), call(m, 3), call(m, 4), call(m, 5))
}

func main() {
	show(env{table: 2})
	show(env{-4, 5, 0})
	show(env{far: -1 << 63, table: 3})
	show(env{base: -5})
	show(env{base: 65526})
}
`
	// The results are those of another WebAssembly runtime.
	const want = `8 8 14 9 -9223372036854775808 -2147483648
64636261006b0000 68676a69
trap trap trap 1 2 trap
4 4 14 13 9223372036854775793 2147483644
68676a69646b6261 0
2 1 1 trap trap trap
wasm: table access out of bounds
wasm: memory access out of bounds
wasm: memory access out of bounds`
	requireOfEachLayout(t, bin, src, want)
}

// The child of a fork has the globals of its parent, whatever the host gives
// for the imported ones that they were computed from.
func TestForkKeepsComputedGlobals(t *testing.T) {
	t.Parallel()
	// (module
	//   (import "env" "base" (global $base i32))
	//   (import "wasip1_posix_extension" "proc_fork" (func $fork (param i32) (result i32)))
	//   (import "wasip1_posix_extension" "proc_wait" (func $wait (param i32 i32 i32) (result i32)))
	//   (memory (export "memory") 1)
	//   (global $data i32 (i32.add (i32.const 8) (global.get $base)))
	//   (global $same i32 (global.get $data))
	//   ;; what the parent has, and the exit code of the child
	//   (func (export "run") (result i32 i32)
	//     (drop (call $fork (i32.const 8)))
	//     (drop (call $wait (i32.load (i32.const 8)) (i32.const 0) (i32.const 16)))
	//     (i32.add (global.get $data) (global.get $same))
	//     (i32.shr_u (i32.load (i32.const 16)) (i32.const 8)))
	//   (func (export "__wasip1_posix_extension_fork_child") (result i32)
	//     (i32.add (global.get $data) (global.get $same))))
	bin, err := hex.DecodeString("0061736d0100000001160460017f017f60037f7f7f017f6000027f7f6000017f" +
		"02530303656e760462617365037f00167761736970315f706f7369785f657874" +
		"656e73696f6e0970726f635f666f726b0000167761736970315f706f7369785f" +
		"657874656e73696f6e0970726f635f7761697400010303020203050301000106" +
		"0e027f00410823006a0b7f0023010b073603066d656d6f727902000372756e00" +
		"02235f5f7761736970315f706f7369785f657874656e73696f6e5f666f726b5f" +
		"6368696c6400030a2a022000410810001a41082802004100411010011a230123" +
		"026a41102802004108760b0700230123026a0b")
	if err != nil {
		t.Fatal(err)
	}
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

type env struct{ base int32 }

func (e *env) Base(*pkg.Module) int32 {
	e.base++
	return e.base
}

func main() {
	cfg := pkg.HostWASIConfig()
	cfg.Fork = pkg.CopyForker
	e := &env{}
	fmt.Println(pkg.NewWithWASI(pkg.NewWASI(cfg), e).Run())
	fmt.Println(e.base)
}
`
	got := runMem64(t, buildMem64Bin(t, bin, src, transpile.Options{}))
	if want := "18 18\n2"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
