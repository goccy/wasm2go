package pass

import (
	"testing"

	"github.com/goccy/wasm2go/internal/ssa"
)

// TestComputeMasks_InLoop: two masks of 64 bits that a loop of one block carries
// are computed between its phis and what uses them.
func TestComputeMasks_InLoop(t *testing.T) {
	b := ssa.NewFuncBuilder("masks", ssa.FuncSig{Params: []ssa.Type{ssa.TypeI32}, Results: []ssa.Type{ssa.TypeI64}})
	entry, loop, exit := b.NewBlock(ssa.BlockPlain), b.NewBlock(ssa.BlockIf), b.NewBlock(ssa.BlockRet)
	b.SetEntry(entry)
	b.SetCurrent(entry)
	cond, zero, ones := b.Param(0, ssa.TypeI32), b.Const64(0), b.Const64(-1)
	b.LinkPlain(loop)
	b.SetCurrent(loop)
	masks := []*ssa.Value{b.NewValue(ssa.OpPhi, ssa.TypeI64, zero, ones), b.NewValue(ssa.OpPhi, ssa.TypeI64, ones, zero)}
	both := b.NewValue(ssa.OpAnd64, ssa.TypeI64, masks...)
	b.LinkIf(cond, loop, exit)
	b.SetCurrent(exit)
	b.FinishRet(both)
	f := b.Func()
	if err := ssa.Verify(f); err != nil {
		t.Fatalf("verify before ComputeMasks: %v", err)
	}
	ComputeMasks(f)
	if err := ssa.Verify(f); err != nil {
		t.Fatalf("verify after ComputeMasks: %v", err)
	}
	for i, mask := range masks {
		if mask.Op != ssa.OpAdd64 || mask.Args[0] != loop.Values[i] || loop.Values[i].Type != ssa.TypeI64 {
			t.Fatalf("ComputeMasks made %v of the masks", loop.Values)
		}
		for k, arg := range loop.Values[i].Args {
			if c, ok := intConst(arg); !ok || c != int64(1-i^k) || arg.Type != ssa.TypeI64 {
				t.Errorf("value %d of mask %d is made of %v", k, i, arg)
			}
		}
	}
}

// TestComputeMasks: a choice between -1 and 0 becomes one between 0 and 1, which
// has its place among the phis, and a sum. Any other choice stays.
func TestComputeMasks(t *testing.T) {
	for _, tt := range []struct {
		then, other int32
		want        bool
	}{{-1, 0, true}, {0, -1, true}, {1, 0, false}, {0, 0, false}, {-1, -1, false}, {-2, 0, false}, {-1, 1, false}} {
		f, _, join, cond := buildMaskDiamond(t, tt.then, tt.other)
		mask := join.Values[0]
		after := join.NewValueBefore(f, 1, ssa.OpPhi, ssa.TypeI32, 0, nil, cond, mask.Args[1])
		ComputeMasks(f)
		if err := ssa.Verify(f); err != nil {
			t.Errorf("verify after ComputeMasks of %d and %d: %v", tt.then, tt.other, err)
		}
		if !tt.want {
			if mask.Op != ssa.OpPhi || join.Values[0] != mask {
				t.Errorf("ComputeMasks changed a choice of %d and %d to %v", tt.then, tt.other, mask)
			}
			continue
		}
		if mask.Op != ssa.OpAdd32 || join.Values[0] != mask.Args[0] || join.Values[1] != after || join.Control != mask {
			t.Fatalf("ComputeMasks made %v of %d and %d", join.Values, tt.then, tt.other)
		}
		then, _ := intConst(mask.Args[0].Args[0])
		other, _ := intConst(mask.Args[0].Args[1])
		add, _ := intConst(mask.Args[1])
		if then != int64(tt.then)+1 || other != int64(tt.other)+1 || add != -1 {
			t.Errorf("ComputeMasks made phi(%d, %d) + %d of %d and %d", then, other, add, tt.then, tt.other)
		}
	}
}
