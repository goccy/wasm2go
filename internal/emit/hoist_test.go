package emit_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/emit"
	"github.com/goccy/wasm2go/internal/lower"
	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/ssa/pass"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// However many operations a module has one within the other, an expression of
// the output has a limited depth.
func TestComputeHoist_Depth(t *testing.T) {
	deep := func(x string) string { return strings.Repeat("(i32.clz ", 1000) + x + strings.Repeat(")", 1000) }
	for _, c := range []struct {
		name, body string
		hoisted    int
	}{
		{"in one block", deep("(local.get 0)"), 5},
		{"as the second operand", strings.Repeat("(i32.sub (local.get 0) ", 1000) + "(local.get 0)" + strings.Repeat(")", 1000), 5},
		{"in several blocks", "(local.set 0 " + deep("(local.get 0)") + ") (if (local.get 1) (then (return " + deep("(local.get 0)") + "))) (i32.const 1)", 10},
		{"around a loop", "(loop $l (local.set 1 (local.get 0)) (local.set 0 " + deep("(local.get 0)") + ") (br_if $l (local.get 1))) (i32.const 1)", 6}, // and the phi, which comes before its operand
	} {
		t.Run(c.name, func(t *testing.T) {
			mod, err := wasm.Parse(bytes.NewReader(testfixture.WasmOf(t, "(module (func (param i32 i32) (result i32) "+c.body+"))")))
			if err != nil {
				t.Fatal(err)
			}
			f, err := lower.LowerFunction(mod, 0, "f", nil)
			if err != nil {
				t.Fatal(err)
			}
			for pass.Simplify(f) || pass.DCE(f) { // drops the phis that no loop needs
			}
			hoist := emit.ComputeHoist(f, emit.ComputeValueUsage(f))
			var depth func(v *ssa.Value) int
			depth = func(v *ssa.Value) int {
				d := 0
				for _, a := range v.Args {
					if !hoist[a.ID] {
						d = max(d, depth(a))
					}
				}
				return d + 1
			}
			for _, blk := range f.Blocks {
				for _, v := range blk.Values {
					if d := depth(v); d > 200 {
						t.Errorf("an expression with a depth of %d", d)
					}
				}
			}
			if len(hoist) != c.hoisted {
				t.Errorf("%d values are hoisted, want %d", len(hoist), c.hoisted)
			}
		})
	}
}

// What takes more than one instruction is computed once: before the loop that
// uses it, and for all branches that have it in their condition. What nothing
// reads gets no local.
func TestComputeHoist_Repeated(t *testing.T) {
	const (
		two  = "(i32.xor (i32.mul (local.get 0) (local.get 1)) (i32.const 5))"
		set  = "(local.set $v " + two + ") "
		loop = "(loop $l (local.set $i (i32.add (local.get $i) (i32.const 1))) "
		next = "(br_if $l (i32.lt_u (local.get $i) (local.get 0)))) (local.get $i)"
		add  = "(local.set $i (i32.add (local.get $i) (local.get $v))) "
		wide = "(local.set 2 (i64.xor (i64.shl (local.get 2) (i64.const 1)) (local.get $x))) (br_if $l (i64.ne (local.get 2) (i64.const 0)))) (local.get $i)"
		less = "(local.set $v (i32.lt_s " + two + " (i32.const 7))) "
		call = "(if (local.get $v) (then (call $f))) "
	)
	for _, c := range []struct {
		name, body string
		op         ssa.Op
		want       bool
	}{
		{"used in a loop after it", set + loop + add + next, ssa.OpXor32, true},
		{"computed in the loop", loop + set + add + next, ssa.OpXor32, false},
		{"used after the loop that computes it", loop + set + "(br_if $l (i32.lt_u (local.get $i) (local.get 0)))) " + add + "(local.get $i)", ssa.OpXor32, false},
		{"used before the loop", set + add + loop + next, ssa.OpXor32, false},
		{"computed in a loop around that of the use", "(loop $o " + set + loop + add + "(br_if $l (i32.lt_u (local.get $i) (local.get 0)))) (br_if $o (local.get $i))) (local.get $i)", ssa.OpXor32, true},
		{"used in a loop around another one", set + "(loop $o " + add + loop + "(br_if $l (i32.lt_u (local.get $i) (local.get 0)))) (br_if $o (local.get $i))) (local.get $i)", ssa.OpXor32, false},
		{"computed in a loop before that of the use", loop + set + "(br_if $l (i32.lt_u (local.get $i) (local.get 0)))) " + loop + add + next, ssa.OpXor32, true},
		{"one instruction", "(local.set $v (i32.xor (local.get 0) (local.get 1))) " + loop + add + next, ssa.OpXor32, false},
		{"a conversion to 32 bits", "(local.set $v (i32.wrap_i64 (local.get 2))) " + loop + add + next, ssa.OpHelperCall, false},
		{"a signed conversion to 64 bits", "(local.set $x (i64.extend_i32_s (local.get 0))) " + loop + wide, ssa.OpHelperCall, false},
		{"an unsigned conversion to 64 bits", "(local.set $x (i64.extend_i32_u (local.get 0))) " + loop + wide, ssa.OpHelperCall, false},
		{"one instruction on a value with a local", "(local.set $w (i32.mul (local.get 0) (local.get 1))) (local.set $v (i32.xor (local.get $w) (local.get 0))) " + loop + add + "(local.set $i (i32.sub (local.get $i) (local.get $w))) " + next, ssa.OpXor32, false},
		{"vector operations", "(local.set $v (i32x4.extract_lane 1 (v128.not (local.get 4)))) " + loop + add + next, ssa.OpSimdCall, false},
		{"the first value of a variable of the loop", "(local.set $i " + two + ") " + loop + next, ssa.OpXor32, false},
		{"a condition that no branch writes again", "(local.set $v (f32.lt (local.get 3) (f32.const 7))) " + loop + call + next, ssa.OpHelperCall, true},
		{"an operand of the condition in a loop", less + loop + call + next, ssa.OpXor32, true},
		{"the condition in a loop", less + loop + call + next, ssa.OpLtS32, false},
		{"an operand of the condition of a branch", less + call + "(i32.const 1)", ssa.OpXor32, false},
		{"an operand of the condition of two branches", less + call + call + "(i32.const 1)", ssa.OpXor32, true},
		{"the condition of two branches", less + call + call + "(i32.const 1)", ssa.OpLtS32, false},
		{"an operand of a condition that is read, too", less + call + "(local.get $v)", ssa.OpXor32, true},
		{"a condition that is read, too", less + call + "(local.get $v)", ssa.OpLtS32, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			mod, err := wasm.Parse(bytes.NewReader(testfixture.WasmOf(t, `(module
  (import "env" "f" (func $f))
  (func (param i32 i32 i64 f32 v128) (result i32) (local $v i32) (local $w i32) (local $i i32) (local $x i64) `+c.body+`))`)))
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
					if v.Op == c.op {
						got = append(got, hoist[v.ID])
					}
				}
			}
			if len(got) == 0 || slices.Contains(got, !c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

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
