package wasm_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/wasm"
)

const (
	i32, i64, f32, v128        = byte(wasm.ValI32), byte(wasm.ValI64), byte(wasm.ValF32), byte(wasm.ValV128)
	funcref, externref, exnref = byte(wasm.ValFuncref), byte(wasm.ValExternref), byte(wasm.ValExnref)
	empty                      = 0x40 // the type of a block that takes and gives nothing
)

var (
	memory32 = encodeSection(5, []byte{1, 0, 1})
	memory64 = encodeSection(5, []byte{1, 4, 1})
)

// parseBody parses a module with a function [i32] -> [i32] that has the given
// code and the locals 1 (i64), 2 and 3 (f32). It can refer to
//
//	types     0: [i32] -> [i32], 1: [] -> [], 2: [] -> [i64], 3: [i64] -> [i32], 4: [i64] -> []
//	functions 0: imported, of the type 1; 1: the function itself
//	tables    0: funcref, 1: externref, 2: funcref with i64 indexes
//	globals   0: i32, 1: mutable i64
//	tags      0: of the type 4
//	segments  0 of funcref elements, 0 of data
func parseBody(memory []byte, code ...byte) error {
	body := slices.Concat([]byte{2, 1, i64, 2, f32}, code)
	_, err := parseBytes(buildModule(
		encodeSection(1, []byte{5, 0x60, 1, i32, 1, i32, 0x60, 0, 0, 0x60, 0, 1, i64, 0x60, 1, i64, 1, i32, 0x60, 1, i64, 0}),
		encodeSection(2, []byte{1, 1, 'm', 1, 'f', 0, 1}),
		encodeSection(3, []byte{1, 0}),
		encodeSection(4, []byte{3, funcref, 0, 1, externref, 0, 1, funcref, 4, 1}),
		memory,
		encodeSection(13, []byte{1, 0, 4}),
		encodeSection(6, []byte{2, i32, 0, 0x41, 0, 0x0b, i64, 1, 0x42, 0, 0x0b}),
		encodeSection(9, []byte{1, 1, 0, 1, 0}),
		encodeSection(12, []byte{1}),
		encodeSection(10, slices.Concat([]byte{1}, encodeLEB128U32(uint32(len(body))), body)),
		encodeSection(11, []byte{1, 1, 0}),
	))
	return err
}

// The modules of the other tests have most of the instructions; these are rules
// that few modules make use of.
func TestParseValidBodies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		memory []byte
		code   []byte
	}{
		{"operands after a return", memory32, []byte{0x20, 0, 0x0f, 0x6a, 0x0b}},
		{"select after a return", memory32, []byte{0x20, 0, 0x0f, 0x1b, 0x0b}},
		{"block with a parameter", memory32, []byte{0x20, 0, 0x02, 0, 0x45, 0x0b, 0x0b}},
		{"branch to a loop with a parameter", memory32, []byte{0x20, 0, 0x03, 0, 0x20, 0, 0x0d, 0, 0x0b, 0x0b}},
		{"if without an else that gives what it takes", memory32, []byte{0x20, 0, 0x20, 0, 0x04, 0, 0x0b, 0x0b}},
		{"br_table with operands", memory32, []byte{0x02, i32, 0x20, 0, 0x20, 0, 0x0e, 1, 0, 1, 0x0b, 0x0b}},
		{"br_table after unreachable", memory32, []byte{0x02, i32, 0x00, 0x0e, 1, 0, 1, 0x0b, 0x0b}},
		{"try with catch and catch_all", memory32, []byte{0x06, i32, 0x41, 0, 0x07, 0, 0xa7, 0x19, 0x41, 1, 0x0b, 0x0b}},
		{"rethrow", memory32, []byte{0x06, i32, 0x41, 0, 0x19, 0x09, 0, 0x0b, 0x0b}},
		{"delegate to the function", memory32, []byte{0x06, i32, 0x41, 0, 0x18, 0, 0x0b}},
		{"try_table", memory32, []byte{0x02, i64, 0x1f, empty, 1, 0, 0, 0, 0x0b, 0x42, 0, 0x0b, 0xa7, 0x0b}},
		{"null of the type nofunc in a table", memory32, []byte{0x41, 0, 0xd0, 0x73, 0x26, 0, 0x20, 0, 0x0b}},
		{"null of the type noextern in a table", memory32, []byte{0x41, 0, 0xd0, 0x72, 0x26, 1, 0x20, 0, 0x0b}},
		{"null of the type noexn thrown", memory32, []byte{0xd0, 0x74, 0x0a, 0x0b}},
		{"null of a type of functions in a table", memory32, []byte{0x41, 0, 0xd0, 1, 0x26, 0, 0x20, 0, 0x0b}},
		{"null of the type any", memory32, []byte{0xd0, 0x6e, 0xd1, 0x0b}},
		{"null of the type none in a block of the type any", memory32, []byte{0x02, 0x6e, 0xd0, 0x71, 0x0b, 0xd1, 0x0b}},
		{"typed references", memory32, []byte{0x02, 0x64, 1, 0xd2, 1, 0x0b, 0xd1, 0xd0, 1, 0xd0, funcref, 0x41, 0, 0x1c, 1, 0x63, 1, 0xd1, 0x6a, 0x0b}},
		{"numbers and shuffled bytes", memory32, slices.Concat([]byte{0x43, 0, 0, 0, 0, 0x1a, 0x44, 0, 0, 0, 0, 0, 0, 0, 0, 0x1a, 0xfd, 0x0c},
			make([]byte, 16), []byte{0x20, 0, 0xfd, 0x0f, 0xfd, 0x0d}, make([]byte, 16), []byte{0xfd, 0x53, 0x0b})},
		{"table.copy between tables with i64 indexes", memory32, []byte{0x42, 0, 0x42, 0, 0x42, 0, 0xfc, 14, 2, 2, 0x20, 0, 0x0b}},
		{"table.size with i64 indexes", memory32, []byte{0xfc, 16, 2, 0xa7, 0x0b}},
		{"table.copy to i64 indexes", memory32, []byte{0x42, 0, 0x41, 0, 0x41, 0, 0xfc, 14, 2, 0, 0x20, 0, 0x0b}},
		{"i64.mul_wide_s", memory32, []byte{0x42, 1, 0x42, 2, 0xfc, 21, 0x7c, 0xa7, 0x0b}},
		{"return_call_indirect", memory32, []byte{0x42, 0, 0x41, 0, 0x13, 3, 0, 0x0b}},
		{"load from a 64-bit memory", memory64, []byte{0x42, 0, 0x28, 2, 0, 0x0b}},
		{"offset of 1<<33 in a 64-bit memory", memory64, []byte{0x42, 0, 0x28, 2, 0x80, 0x80, 0x80, 0x80, 0x20, 0x0b}},
		{"memory.fill in a 64-bit memory", memory64, []byte{0x42, 0, 0x41, 0, 0x42, 0, 0xfc, 11, 0, 0x41, 0, 0x0b}},
	} {
		if err := parseBody(tc.memory, tc.code...); err != nil {
			t.Errorf("%s: % x: %v", tc.name, tc.code, err)
		}
	}
}

func TestParseInvalidBodies(t *testing.T) {
	const (
		missing = "an operand is missing"
		not32   = "an operand of the type i64, not i32"
		not64   = "an operand of the type i32, not i64"
	)
	for _, tc := range []struct {
		name string
		want string // in the error
		code []byte
	}{
		{"no result", missing, []byte{0x0b}},
		{"i32.add with one operand", missing, []byte{0x20, 0, 0x6a, 0x0b}},
		{"operand of the outer block", missing, []byte{0x20, 0, 0x02, i32, 0x0b, 0x0b}},
		{"drop", missing, []byte{0x1a, 0x20, 0, 0x0b}},
		{"operands of a block after a return", missing, []byte{0x20, 0, 0x0f, 0x02, empty, 0x1a, 0x0b, 0x0b}},
		{"two results", "1 operands are left", []byte{0x20, 0, 0x20, 0, 0x0b}},
		{"operand left in a block", "1 operands are left", []byte{0x02, empty, 0x20, 0, 0x0b, 0x20, 0, 0x0b}},
		{"no end", "EOF", []byte{0x20, 0}},
		{"code after the end", "code after the end", []byte{0x20, 0, 0x0b, 0x01}},

		{"result", not32, []byte{0x20, 1, 0x0b}},
		{"i32.eqz", not32, []byte{0x20, 1, 0x45, 0x0b}},
		{"i32.eqz after a return", not32, []byte{0x20, 0, 0x0f, 0x20, 1, 0x45, 0x0b}},
		{"if", not32, []byte{0x20, 1, 0x04, empty, 0x0b, 0x20, 0, 0x0b}},
		{"else", not32, []byte{0x20, 0, 0x04, i32, 0x20, 0, 0x05, 0x20, 1, 0x0b, 0x0b}},
		{"br", not32, []byte{0x20, 1, 0x0c, 0, 0x0b}},
		{"br_if", not32, []byte{0x20, 1, 0x20, 0, 0x0d, 0, 0x0b}},
		{"condition of br_if", not32, []byte{0x20, 0, 0x20, 1, 0x0d, 0, 0x0b}},
		{"br_table", not32, []byte{0x02, i64, 0x20, 1, 0x20, 0, 0x0e, 1, 1, 0, 0x0b, 0xa7, 0x0b}},
		{"return", not32, []byte{0x20, 1, 0x0f, 0x0b}},
		{"call", not32, []byte{0x20, 1, 0x10, 1, 0x0b}},
		{"local.set", not32, []byte{0x20, 1, 0x21, 0, 0x20, 0, 0x0b}},
		{"local.tee", not32, []byte{0x20, 1, 0x22, 0, 0x0b}},
		{"typed select", not32, []byte{0x20, 1, 0x20, 0, 0x20, 0, 0x1c, 1, i32, 0x0b}},
		{"address of a load", not32, []byte{0x20, 1, 0x28, 2, 0, 0x0b}},
		{"value of an atomic addition", not32, []byte{0x20, 0, 0x20, 1, 0xfe, 0x1e, 2, 0, 0x0b}},
		{"i32x4.splat", not32, []byte{0x20, 1, 0xfd, 0x11, 0xfd, 0x1b, 0, 0x0b}},
		{"memory.grow", not32, []byte{0x20, 1, 0x40, 0, 0x0b}},
		{"memory.init", not32, []byte{0x20, 1, 0x20, 0, 0x20, 0, 0xfc, 8, 0, 0, 0x20, 0, 0x0b}},
		{"memory.copy", not32, []byte{0x20, 0, 0x20, 1, 0x20, 0, 0xfc, 10, 0, 0, 0x20, 0, 0x0b}},
		{"memory.fill", not32, []byte{0x20, 0, 0x20, 0, 0x20, 1, 0xfc, 11, 0, 0x20, 0, 0x0b}},
		{"table.get", not32, []byte{0x20, 1, 0x25, 0, 0xd1, 0x0b}},
		{"table.init", not32, []byte{0x20, 1, 0x20, 0, 0x20, 0, 0xfc, 12, 0, 0, 0x20, 0, 0x0b}},
		{"length of table.copy", not32, []byte{0x20, 1, 0x20, 0, 0x20, 1, 0xfc, 14, 2, 0, 0x20, 0, 0x0b}},
		{"result of a catch", not32, []byte{0x06, i32, 0x20, 0, 0x07, 0, 0x0b, 0x0b}},

		{"global.set", not64, []byte{0x20, 0, 0x24, 1, 0x20, 0, 0x0b}},
		{"throw", not64, []byte{0x20, 0, 0x08, 0, 0x0b}},
		{"call_indirect", not64, []byte{0x20, 0, 0x20, 0, 0x11, 3, 0, 0x0b}},
		{"index of a table with i64 indexes", not64, []byte{0x20, 0, 0x20, 0, 0x11, 0, 2, 0x0b}},
		{"i64.mul_wide_s", not64, []byte{0x20, 1, 0x20, 0, 0xfc, 21, 0x7c, 0xa7, 0x0b}},
		{"i64.add128", not64, []byte{0x20, 1, 0x20, 1, 0x20, 1, 0x20, 0, 0xfc, 19, 0x7c, 0xa7, 0x0b}},
		{"table.grow", not64, []byte{0xd0, funcref, 0x20, 0, 0xfc, 15, 2, 0xa7, 0x0b}},
		{"table.fill", not64, []byte{0x20, 0, 0xd0, funcref, 0x20, 1, 0xfc, 17, 2, 0x20, 0, 0x0b}},

		{"i32.trunc_sat_f32_s", "of the type i32, not f32", []byte{0x20, 0, 0xfc, 0, 0x0b}},
		{"i64.trunc_sat_f64_s", "of the type f32, not f64", []byte{0x20, 2, 0xfc, 6, 0xa7, 0x0b}},
		{"shuffle", "of the type i32, not v128", slices.Concat([]byte{0x20, 0, 0x20, 0, 0xfd, 0x0d}, make([]byte, 16), []byte{0xfd, 0x53, 0x0b})},
		{"table.set", "of the type externref, not funcref", []byte{0x20, 0, 0xd0, externref, 0x26, 0, 0x20, 0, 0x0b}},
		{"throw_ref", "of the type non-null funcref, not exnref", []byte{0xd2, 1, 0x0a, 0x0b}},
		{"ref.is_null", "of the type i32, not a reference", []byte{0x20, 0, 0xd1, 0x0b}},
		{"select of two types", "a selection from i32 and i64", []byte{0x20, 0, 0x20, 1, 0x20, 0, 0x1b, 0x0b}},
		{"select of references", "a selection from funcref and funcref", []byte{0xd0, funcref, 0xd0, funcref, 0x20, 0, 0x1b, 0xd1, 0x0b}},
		{"select of two values", "a selection of 2 values", []byte{0x20, 0, 0x20, 0, 0x20, 0, 0x1c, 2, i32, i32, 0x0b}},
		{"call_indirect through externref", "a call through a table of externref", []byte{0x20, 0, 0x20, 0, 0x11, 0, 1, 0x0b}},
		{"tail call with other results", "a tail call with the results", []byte{0x12, 0, 0x0b}},
		{"if without an else", "an if without an else", []byte{0x20, 0, 0x04, i32, 0x20, 0, 0x0b, 0x0b}},
		{"else in a block", "not in an if", []byte{0x02, empty, 0x05, 0x0b, 0x20, 0, 0x0b}},
		{"second else", "not in an if", []byte{0x20, 0, 0x04, empty, 0x05, 0x05, 0x0b, 0x20, 0, 0x0b}},
		{"catch in a block", "not in a try", []byte{0x02, empty, 0x19, 0x0b, 0x20, 0, 0x0b}},
		{"catch after catch_all", "not in a try", []byte{0x06, empty, 0x19, 0x07, 0, 0x1a, 0x0b, 0x20, 0, 0x0b}},
		{"delegate in a block", "not in a try", []byte{0x02, empty, 0x18, 0, 0x20, 0, 0x0b}},
		{"rethrow in a block", "the label is not of a catch", []byte{0x02, empty, 0x09, 0, 0x0b, 0x20, 0, 0x0b}},
		{"catch clause of a label with other types", "a catch clause gives [i64]", []byte{0x02, i32, 0x1f, empty, 1, 0, 0, 0, 0x0b, 0x41, 0, 0x0b, 0x0b}},
		{"catch clause with a reference", "a catch clause gives [i64 non-null exnref]", []byte{0x02, i64, 0x1f, empty, 1, 1, 0, 0, 0x0b, 0x42, 0, 0x0b, 0xa7, 0x0b}},
		{"labels with different numbers of operands", "its labels take 0 and 1 operands", []byte{0x02, empty, 0x20, 0, 0x20, 0, 0x0e, 1, 0, 1, 0x0b, 0x20, 0, 0x0b}},
		{"global that is not mutable", "not mutable", []byte{0x20, 0, 0x24, 0, 0x20, 0, 0x0b}},
		{"elements in a table of another type", "elements of the type funcref in a table of externref", []byte{0x20, 0, 0x20, 0, 0x20, 0, 0xfc, 12, 0, 1, 0x20, 0, 0x0b}},
		{"table.copy to another type", "a copy from a table of externref to one of funcref", []byte{0x20, 0, 0x20, 0, 0x20, 0, 0xfc, 14, 0, 1, 0x20, 0, 0x0b}},

		{"label", "no label 1", []byte{0x20, 0, 0x0c, 1, 0x0b}},
		{"type of a block", "no type 5", []byte{0x02, 5, 0x0b, 0x20, 0, 0x0b}},
		{"local", "no local 4", []byte{0x20, 4, 0x0b}},
		{"global", "no global 2", []byte{0x23, 2, 0x0b}},
		{"function", "no function 2", []byte{0x10, 2, 0x20, 0, 0x0b}},
		{"reference of a function", "no function 2", []byte{0xd2, 2, 0xd1, 0x0b}},
		{"table", "no table 3", []byte{0xfc, 16, 3, 0x0b}},
		{"tag", "no tag 1", []byte{0x08, 1, 0x0b}},
		{"memory", "no memory 1", []byte{0x3f, 1, 0x0b}},
		{"element segment", "no element segment 1", []byte{0xfc, 13, 1, 0x20, 0, 0x0b}},
		{"data segment", "no data segment 1", []byte{0xfc, 9, 1, 0x20, 0, 0x0b}},

		{"alignment of 8 bytes", "the alignment 1<<3 of an access to 4 bytes", []byte{0x20, 0, 0x28, 3, 0, 0x0b}},
		{"atomic without its alignment", "the alignment 1<<1 of an access to 4 bytes", []byte{0x20, 0, 0xfe, 0x10, 1, 0, 0x0b}},
		{"offset of 1<<32", "the offset 4294967296", []byte{0x20, 0, 0x28, 2, 0x80, 0x80, 0x80, 0x80, 0x10, 0x0b}},
		{"lane to extract", "lane 4 of 4", []byte{0x20, 0, 0xfd, 0x11, 0xfd, 0x1b, 4, 0x0b}},
		{"lane to shuffle", "lane 32 of 32", slices.Concat([]byte{0x20, 0, 0xfd, 0x0f, 0x20, 0, 0xfd, 0x0f, 0xfd, 0x0d, 32}, make([]byte, 15), []byte{0xfd, 0x53, 0x0b})},
		{"fence", "a fence of an unknown kind", []byte{0xfe, 0x03, 1, 0x20, 0, 0x0b}},
		{"instruction", "opcode 0x27 at byte 5: unknown instruction", []byte{0x27, 0x0b}},
		{"instruction with the prefix 0xfc", "unknown sub-opcode 0x12", []byte{0xfc, 18, 0x0b}},
		{"instruction with the prefix 0xfd", "unknown sub-opcode 0x114", []byte{0xfd, 0x94, 0x02, 0x0b}},
		{"instruction with the prefix 0xfd after a return", "unknown sub-opcode 0x9a", []byte{0x20, 0, 0x0f, 0xfd, 0x9a, 1, 0x0b}},
		{"instruction with the prefix 0xfe", "unknown sub-opcode 0x04", []byte{0xfe, 4, 0x0b}},
		{"type of a block of more than 33 bits", "overflow", []byte{0x02, 0x81, 0x80, 0x80, 0x80, 0x10, 0x0b, 0x20, 0, 0x0b}},
		{"type of a block without a type", "unknown block type -63", []byte{0x02, 0x41, 0x0b, 0x20, 0, 0x0b}},
		{"typed reference of a block", "no type 5", []byte{0x02, 0x64, 5, 0x00, 0x0b, 0xd1, 0x0b}},
		{"type of a null", "unknown heap type -1", []byte{0xd0, i32, 0xd1, 0x0b}},
		{"index of the type of a null", "no type 5", []byte{0xd0, 5, 0xd1, 0x0b}},
		{"type of a select", "unknown type 0x01", []byte{0x20, 0, 0x20, 0, 0x20, 0, 0x1c, 1, 1, 0x0b}},
		{"labels past the end", "EOF", []byte{0x20, 0, 0x0e, 0xff, 0xff, 0xff, 0xff, 0x0f, 0x0b}},
	} {
		if err := parseBody(memory32, tc.code...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: % x: %v, want %q", tc.name, tc.code, err, tc.want)
		}
	}
	for _, code := range [][]byte{
		{0x20, 0, 0x28, 2, 0, 0x0b},                             // i32.load
		{0x3f, 0, 0x0b},                                         // memory.size
		{0x20, 0, 0xfd, 0, 4, 0, 0x1a, 0x20, 0, 0x0b},           // v128.load
		{0x20, 0, 0x20, 0, 0x20, 0, 0xfc, 11, 0, 0x20, 0, 0x0b}, // memory.fill
	} {
		if err := parseBody(nil, code...); err == nil || !strings.Contains(err.Error(), "no memory") {
			t.Errorf("without a memory: % x: %v", code, err)
		}
	}
}

// A reference that cannot be null is one that can, but not the other way round.
// A local for one has no value before it is set, and after the block that sets
// it.
func TestParseNonNullReferences(t *testing.T) {
	const ref, null, missing = 0x64, 0x63, "is not set"
	// A module with the function [(ref extern) externref i32] -> [], which has the
	// given code and the locals 3, 4 (ref extern), 5 (ref func) and 6 (ref 0), and
	// a second one with a local 0 (ref extern). Both can call the function 2:
	// [(ref extern)] -> [(ref func)].
	parse := func(code, second []byte) (*wasm.Module, error) {
		body := slices.Concat([]byte{3, 2, ref, externref, 1, ref, funcref, 1, ref, 0}, code, []byte{0x0b})
		other := slices.Concat([]byte{1, 1, ref, externref}, second, []byte{0x0b})
		return parseBytes(buildModule(
			encodeSection(1, []byte{3, 0x60, 3, ref, externref, externref, i32, 0, 0x60, 0, 0, 0x60, 1, ref, externref, 1, ref, funcref}),
			encodeSection(3, []byte{3, 0, 1, 2}),
			encodeSection(4, []byte{1, funcref, 0, 0}),
			encodeSection(13, []byte{1, 0, 1}),
			encodeSection(10, slices.Concat([]byte{3, byte(len(body))}, body, []byte{byte(len(other))}, other,
				[]byte{4, 0, 0xd2, 0, 0x0b})),
		))
	}
	for _, tc := range []struct {
		name string
		want string // in the error, if there is one
		code []byte
	}{
		{"parameter", "", []byte{0x20, 0, 0x1a}},
		{"set", "", []byte{0x20, 0, 0x21, 3, 0x20, 3, 0x1a}},
		{"tee", "", []byte{0x20, 0, 0x22, 3, 0x21, 4, 0x20, 3, 0x1a}},
		{"set before a block", "", []byte{0x20, 0, 0x21, 3, 0x02, empty, 0x20, 3, 0x21, 3, 0x0b, 0x20, 3, 0x1a}},
		{"set in both branches", "", []byte{0x20, 2, 0x04, empty, 0x20, 0, 0x22, 3, 0x1a, 0x05, 0x20, 0, 0x21, 3, 0x20, 3, 0x1a, 0x0b}},
		{"reference to a type", "", []byte{0xd2, 0, 0x21, 6, 0x20, 6, 0x1a}},
		{"function", "", []byte{0xd2, 0, 0x21, 5, 0x20, 5, 0xd1, 0x1a}},
		{"result of a call", "", []byte{0x20, 0, 0x10, 2, 0x21, 5}},
		{"result of a block", "", []byte{0x02, ref, externref, 0x20, 0, 0x0b, 0x21, 3}},
		{"select", "", []byte{0x20, 0, 0x20, 0, 0x20, 2, 0x1c, 1, ref, externref, 0x21, 3}},
		{"select with one that can be null", "", []byte{0x20, 0, 0x20, 1, 0x20, 2, 0x1c, 1, null, externref, 0x21, 1}},
		{"where null is allowed", "", []byte{0x20, 0, 0x21, 1}},
		{"reference to an exception", "", []byte{0x02, ref, exnref, 0x1f, empty, 1, 3, 0, 0x0b, 0x00, 0x0b, 0x1a}},
		{"indirect call", "", []byte{0x20, 0, 0x20, 1, 0x20, 2, 0x20, 2, 0x11, 0, 0}},

		{"not set", "the local 3, which cannot be null, " + missing, []byte{0x20, 3, 0x1a}},
		{"other local set", "the local 4, which cannot be null, " + missing, []byte{0x20, 0, 0x21, 3, 0x20, 4, 0x1a}},
		{"reference to a type not set", missing, []byte{0x20, 6, 0x1a}},
		{"set in a block", missing, []byte{0x02, empty, 0x20, 0, 0x21, 3, 0x0b, 0x20, 3, 0x1a}},
		{"set in an inner block", missing, []byte{0x02, empty, 0x02, empty, 0x20, 0, 0x21, 3, 0x0b, 0x20, 3, 0x1a, 0x0b}},
		{"set in the other branch", missing, []byte{0x20, 2, 0x04, empty, 0x20, 0, 0x21, 3, 0x05, 0x20, 3, 0x1a, 0x0b}},
		{"set in both branches before", missing, []byte{0x20, 2, 0x04, empty, 0x20, 0, 0x21, 3, 0x05, 0x20, 0, 0x21, 3, 0x0b, 0x20, 3, 0x1a}},
		{"set in a try", missing, []byte{0x06, empty, 0x20, 0, 0x21, 3, 0x19, 0x20, 3, 0x1a, 0x0b}},
		{"after a branch", missing, []byte{0x0f, 0x20, 3, 0x1a}},
		{"local.set", "of the type externref, not non-null externref", []byte{0x20, 1, 0x21, 3}},
		{"local.tee", "of the type externref, not non-null externref", []byte{0xd0, externref, 0x22, 0, 0x1a}},
		{"call", "of the type externref, not non-null externref", []byte{0x20, 1, 0x10, 2, 0x1a}},
		{"end of a block", "of the type externref, not non-null externref", []byte{0x02, ref, externref, 0x20, 1, 0x0b, 0x1a}},
		{"operand of a select", "of the type externref, not non-null externref", []byte{0x20, 0, 0x20, 1, 0x20, 2, 0x1c, 1, ref, externref, 0x1a}},
		{"result of a select", "of the type externref, not non-null externref", []byte{0x20, 0, 0x20, 0, 0x20, 2, 0x1c, 1, null, externref, 0x21, 0}},
		{"function for a value of the host", "of the type non-null funcref, not non-null externref", []byte{0xd2, 0, 0x21, 3}},
		{"select without a type", "a selection from non-null externref", []byte{0x20, 0, 0x20, 0, 0x20, 2, 0x1b, 0x1a}},
	} {
		m, err := parse(tc.code, nil)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: % x: %v, want %q", tc.name, tc.code, err, tc.want)
		}
		if err == nil && !slices.Equal(m.Types[0].Params, []wasm.ValType{wasm.ValExternref, wasm.ValExternref, wasm.ValI32}) {
			t.Errorf("%s: the parameters are %v", tc.name, m.Types[0].Params)
		}
	}
	// What a function sets is not set in the next one.
	_, err := parse([]byte{0x20, 0, 0x22, 3, 0x1a}, []byte{0x20, 0, 0x1a})
	if err == nil || !strings.Contains(err.Error(), "function 1: opcode 0x20") {
		t.Errorf("local of the second function: %v", err)
	}
}

// A function type has at most 1000 parameters and as many results.
func TestParseLongFuncTypes(t *testing.T) {
	for _, n := range []int{1000, 1001} {
		types := slices.Concat(encodeLEB128U32(uint32(n)), slices.Repeat([]byte{i32}, n))
		for kind, funcType := range map[string][]byte{
			"params":  slices.Concat([]byte{1, 0x60}, types, []byte{0}),
			"results": slices.Concat([]byte{1, 0x60, 0}, types),
		} {
			_, err := parseBytes(buildModule(encodeSection(1, funcType)))
			if n == 1000 && err != nil || n > 1000 && (err == nil || !strings.Contains(err.Error(), kind+" count 1001 exceeds")) {
				t.Errorf("%d %s: %v", n, kind, err)
			}
		}
	}
}

func TestParseTooManyLocals(t *testing.T) {
	_, err := parseBytes(buildModule(
		encodeSection(1, []byte{1, 0x60, 1, v128, 0}),
		encodeSection(3, []byte{1, 0}),
		encodeSection(10, []byte{1, 9, 1, 0xff, 0xff, 0xff, 0xff, 0x0f, exnref, 0x0b, 0x0b}),
	))
	if err == nil || !strings.Contains(err.Error(), "more than 4294967295 locals") {
		t.Errorf("a parameter and 1<<32-1 locals: %v", err)
	}
}
