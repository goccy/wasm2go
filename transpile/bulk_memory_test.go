package transpile_test

import (
	"fmt"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// memory.fill, memory.copy and memory.init reach the end of the memory, also
// of one of 4 GiB, and trap past it, also with a length of 0.
func TestBulkMemoryBounds(t *testing.T) {
	const wat = `(module (memory %[1]s) (data $d "abcd")
  (func (export "fill") (param %[2]s %[2]s) (memory.fill (local.get 0) (i32.const 7) (local.get 1)))
  (func (export "copy") (param %[2]s %[2]s %[2]s) (memory.copy (local.get 0) (local.get 1) (local.get 2)))
  (func (export "init") (param %[2]s i32 i32) (memory.init $d (local.get 0) (local.get 1) (local.get 2)))
  (func (export "drop") (data.drop $d))
  (func (export "load") (param %[2]s) (result i32) (i32.load (local.get 0))))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func try(name string, f func()) {
	defer func() {
		if recover() != nil {
			fmt.Println(name, "traps")
		}
	}()
	f()
	fmt.Println(name)
}

func main() {
	m := pkg.New()
	end := pkg.InitialMemoryBytes
	at := func(address int) %[1]s { return %[1]s(address) }
	try("fill", func() { m.Fill(at(end-4), 4) })
	try("copy", func() { m.Copy(at(end-6), at(end-4), 4); m.Copy(at(end-4), at(end-6), 4) })
	fmt.Printf("%%x\n", m.Load(at(end-4)))
	try("init", func() { m.Init(at(end-4), 0, 4) })
	fmt.Printf("%%x\n", m.Load(at(end-4)))
	try("fill past", func() { m.Fill(at(end-4), 5) })
	try("copy to past", func() { m.Copy(at(end-4), 0, 5) })
	try("copy from past", func() { m.Copy(0, at(end-4), 5) })
	try("init past", func() { m.Init(at(end-3), 0, 4) })
	try("init from past", func() { m.Init(0, 1, 4) })
	try("fill 0", func() { m.Fill(at(end), 0) })
	try("copy 0", func() { m.Copy(at(end), at(end), 0) })
	try("init 0", func() { m.Init(at(end), 4, 0) })
	try("init 0 from past", func() { m.Init(0, 5, 0) })
	m.Drop()
	try("init 0 of a dropped segment", func() { m.Init(0, 0, 0) })
	try("init 0 from 1 of it", func() { m.Init(0, 1, 0) })
	try("init of it", func() { m.Init(0, 0, 1) })
	// The address after the end is 1 in a memory of 4 GiB.
	try("fill 0 past", func() { m.Fill(at(end+1), 0) })
	try("copy 0 to past", func() { m.Copy(at(end+1), 0, 0) })
	try("copy 0 from past", func() { m.Copy(0, at(end+1), 0) })
	try("init 0 past", func() { m.Init(at(end+1), 0, 0) })
}
`
	const want = `fill
copy
7070707
init
64636261
fill past traps
copy to past traps
copy from past traps
init past traps
init from past traps
fill 0
copy 0
init 0
init 0 from past traps
init 0 of a dropped segment
init 0 from 1 of it traps
init of it traps
fill 0 past%[1]s
copy 0 to past%[1]s
copy 0 from past%[1]s
init 0 past%[1]s`
	for name, tc := range map[string]struct{ limits, index, goType, past string }{
		"one page":         {"1", "i32", "int32", " traps"},
		"4 GiB":            {"65536", "i32", "int32", ""},
		"64-bit addresses": {"i64 1", "i64", "int64", " traps"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bin := testfixture.WasmOf(t, fmt.Sprintf(wat, tc.limits, tc.index))
			dir := buildMem64Bin(t, bin, fmt.Sprintf(src, tc.goType), transpile.Options{PureOnly: true})
			if got, want := runMem64(t, dir), fmt.Sprintf(want, tc.past); got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}
