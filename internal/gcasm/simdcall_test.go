package gcasm

import (
	"reflect"
	"slices"
	"testing"
)

// TestAssignSimdCall pins where both ABIs put the arguments and results of a
// helper that needs more integer registers than there are: the tenth integer
// goes to ABIInternal's stack sequence, the results on the stack follow the
// arguments there, pointer-aligned, and floats have registers of their own.
func TestAssignSimdCall(t *testing.T) {
	params := []ArgKind{ArgPtr, ArgI32, ArgI32, ArgI32, ArgI32, ArgI32, ArgI32, ArgI32, ArgI32, ArgI64, ArgF32, ArgI32}
	results := append(slices.Repeat([]ArgKind{ArgI64}, 10), ArgI32, ArgF32, ArgI64)
	args, res, size, err := assignSimdCall(params, results)
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := []RegAssignment{
		{Kind: ArgPtr, Reg: "AX", StackOf: 0},
		{Kind: ArgI32, Reg: "BX", StackOf: 8},
		{Kind: ArgI32, Reg: "CX", StackOf: 12},
		{Kind: ArgI32, Reg: "DI", StackOf: 16},
		{Kind: ArgI32, Reg: "SI", StackOf: 20},
		{Kind: ArgI32, Reg: "R8", StackOf: 24},
		{Kind: ArgI32, Reg: "R9", StackOf: 28},
		{Kind: ArgI32, Reg: "R10", StackOf: 32},
		{Kind: ArgI32, Reg: "R11", StackOf: 36},
		{Kind: ArgI64, StackOf: 40, SeqOf: 0},
		{Kind: ArgF32, Reg: "X0", StackOf: 48},
		{Kind: ArgI32, StackOf: 52, SeqOf: 8},
	}
	if !reflect.DeepEqual(args, wantArgs) {
		t.Errorf("arguments:\n%+v\nwant\n%+v", args, wantArgs)
	}
	var wantRes []RegAssignment
	for i, reg := range amd64IntArgRegs {
		wantRes = append(wantRes, RegAssignment{Kind: ArgI64, Reg: reg, StackOf: 56 + 8*i})
	}
	wantRes = append(wantRes,
		RegAssignment{Kind: ArgI64, StackOf: 128, SeqOf: 16},
		RegAssignment{Kind: ArgI32, StackOf: 136, SeqOf: 24},
		RegAssignment{Kind: ArgF32, Reg: "X0", StackOf: 140},
		RegAssignment{Kind: ArgI64, StackOf: 144, SeqOf: 32})
	if !reflect.DeepEqual(res, wantRes) {
		t.Errorf("results:\n%+v\nwant\n%+v", res, wantRes)
	}
	if size != 152 {
		t.Errorf("the ABI0 area is %d bytes, want 152", size)
	}
}
