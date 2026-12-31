package emit_test

import (
	"bytes"
	"testing"

	"github.com/goccy/wasm2go/internal/emit"
	"github.com/goccy/wasm2go/internal/lower"
	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/ssa/pass"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// The memory's size is read into a local only if the memory may grow between
// the place of the read and that of its use.
func TestComputeHoist_MemorySize(t *testing.T) {
	const size, grow = "(local.set $size (memory.size)) ", "(drop (call $f (i32.const 1))) "
	for _, c := range []struct {
		name, body string
		want       bool
	}{
		{"used after a growth", size + grow + "(local.get $size)", true},
		{"used before a growth", size + "(i32.store (i32.const 0) (i32.shl (local.get $size) (i32.const 16))) " + grow + "(i32.const 0)", false},
		{"an operand of what grows", "(call $f (i32.shl (memory.size) (i32.const 16)))", false},
		{"read after a growth", grow + "(memory.size)", false},
		{"a growth in the other branch",
			size + "(if (result i32) (local.get 0) (then (i32.mul (local.get $size) (i32.load (i32.const 4)))) (else (call $f (i32.const 1))))", false},
		{"a growth before the branches",
			size + grow + "(if (result i32) (local.get 0) (then (i32.mul (local.get $size) (i32.load (i32.const 4)))) (else (i32.const 1)))", true},
		{"a growth in one of two ways to the use",
			size + "(if (local.get 0) (then " + grow + ")) (local.get $size)", true},
		{"a growth after the use, in a loop around it",
			size + "(loop $l (i32.store (i32.const 0) (local.get $size)) (br_if $l (call $f (i32.const 1)))) (i32.const 0)", true},
		{"a growth after the use, in a loop around both",
			"(loop $l " + size + "(i32.store (i32.const 0) (local.get $size)) (br_if $l (call $f (i32.const 1)))) (i32.const 0)", false},
		{"compared before a growth, and the result used after it",
			"(local.set $size (i32.eq (memory.size) (local.get 0))) " + grow + "(i32.add (local.get $size) (local.get $size))", false},
		{"compared before a growth, for a branch after it",
			"(local.set $size (i32.eq (memory.size) (local.get 0))) " + grow + "(if (local.get $size) (then (i32.store (i32.const 0) (i32.const 7)))) (local.get $size)", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			mod, err := wasm.Parse(bytes.NewReader(testfixture.WasmOf(t, `(module
  (import "env" "f" (func $f (param i32) (result i32)))
  (memory 1 9)
  (func (param i32) (result i32) (local $size i32) `+c.body+`))`)))
			if err != nil {
				t.Fatal(err)
			}
			f, err := lower.LowerFunction(mod, 1, "f", nil)
			if err != nil {
				t.Fatal(err)
			}
			for pass.Simplify(f) || pass.DCE(f) { // drops the phis that no loop needs
			}
			hoist := emit.ComputeHoist(f, emit.ComputeValueUsage(f))
			var got []bool
			for _, blk := range f.Blocks {
				for _, v := range blk.Values {
					if v.Op == ssa.OpMemSize {
						got = append(got, hoist[v.ID])
					}
				}
			}
			if len(got) != 1 || got[0] != c.want {
				t.Errorf("got %v, want [%v]", got, c.want)
			}
		})
	}
}
