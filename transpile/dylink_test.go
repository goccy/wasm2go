package transpile_test

import (
	"bytes"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// The constants of a module for dynamic linking tell the host where it can place
// each of two instances in the memory and the table of another module.
func TestDynamicLinking(t *testing.T) {
	t.Parallel()
	pkg := testfixture.WasmOf(t, `(module
  (type $call (func (param i32) (result i32)))
  (memory (export "memory") 1)
  (data (i32.const 0) "the module's own")
  (table (export "table") 3 funcref)
  (elem (i32.const 2) $own)
  (func $own (param i32) (result i32) (local.get 0))
  (func (export "call") (param i32 i32) (result i32) (call_indirect (type $call) (local.get 1) (local.get 0)))
  (func (export "load") (param i32) (result i32) (i32.load8_u (local.get 0))))`)
	other := testfixture.WasmOf(t, `(module
  (import "env" "memory" (memory 1))
  (import "env" "table" (table 2 funcref))
  (import "env" "memoryBase" (global $memory i32))
  (import "env" "tableBase" (global $table i32))
  (data (global.get $memory) "side")
  (elem (global.get $table) func $letter $count)
  (func $letter (param i32) (result i32) (i32.load8_u (i32.add (global.get $memory) (local.get 0))))
  (func $count (param i32) (result i32)
    (i32.store offset=4 (global.get $memory) (i32.add (i32.load offset=4 (global.get $memory)) (local.get 0)))
    (i32.load offset=4 (global.get $memory)))
  (func (export "first") (result i32) (global.get $table))
  ;; a function that has the name of a constant where neither is a method
  (func (export "dylinkTableSize")))`)
	other = append(other, 0, 20, 8)
	other = append(other, "dylink.0"...)
	other = append(other,
		2, 3, 1, 1, 'x', // the modules that it needs: x
		1, 4, 10, 3, 2, 2) // 10 bytes at a multiple of 1<<3, and 2 elements at one of 1<<2
	const src = `package main

import (
	"fmt"

	"m64test/other"
	otherbase "m64test/other/base"
	"m64test/pkg"
	pkgbase "m64test/pkg/base"
)

type table = struct {
	Elems []any
	Max   uint32
}

type env struct {
	main          *pkgbase.Module
	memory, table int32
}

func (e env) Table(*otherbase.Module) *table     { return pkg.Table(e.main) }
func (e env) MemoryBase(*otherbase.Module) int32 { return e.memory }
func (e env) TableBase(*otherbase.Module) int32  { return e.table }

// place returns the first multiple of align from end on.
func place(end, align int) int { return (end + align - 1) / align * align }

func main() {
	m := pkg.New()
	elems := &pkg.Table(m).Elems
	var sides []*otherbase.Module
	end := len("the module's own!")
	for range 2 {
		memory, table := place(end, other.DylinkMemoryAlign), place(len(*elems), other.DylinkTableAlign)
		end = memory + other.DylinkMemorySize
		*elems = append(*elems, make([]any, table+other.DylinkTableSize-len(*elems))...)
		fmt.Println("place", memory, table, len(*elems))
		sides = append(sides, other.NewWithLinkedMemory(env{m, int32(memory), int32(table)}, pkg.LinkedMemory(m)))
	}
	for i, side := range sides {
		at := other.First(side)
		fmt.Println(pkg.Call(m, at, 2), pkg.Call(m, at+1, int32(i+5)), pkg.Call(m, at+1, 1), pkg.Call(m, 2, 9))
	}
	fmt.Println(pkg.Load(m, 24), pkg.Load(m, 28), pkg.Load(m, 40), pkg.Load(m, 44), pkg.Load(m, 15))
}
`
	requireOfLinkedModules(t, pkg, other, src, `place 24 4 6
place 40 8 10
100 5 6 9
100 6 7 9
115 6 115 7 110`, transpile.Options{})

	// The package of a module without the section has no such constants.
	var out bytes.Buffer
	opts := transpile.Options{Package: "pkg", PureOnly: true}
	if _, err := transpile.Transpile(bytes.NewReader(pkg), &out, opts); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out.Bytes(), []byte("Dylink")) {
		t.Error("constants for a module that is not one for dynamic linking")
	}
}
