package codegen_test

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
)

// u32 packs a signed int32 into the low bits of a uint64 (wazero call ABI).
func u32(v int32) uint64 { return uint64(uint32(v)) }

type call struct {
	export string
	args   []uint64
	// Optional: which Go method receives this call. If empty, derived from
	// ExportMethodName(export). The Go method's args are the raw uint64 args
	// converted to int32/int64 based on argTypes.
	argTypes []wasm.ValType
	resType  wasm.ValType
}

type fixture struct {
	name  string
	calls []call
	// threads enables wazero's experimental threads feature for the
	// reference run (shared memories + atomics).
	threads bool
}

var fixtures = []fixture{
	{
		name: "memory.wasm",
		calls: []call{
			// data segment writes "hi\0" at offset 16.
			{export: "load_byte", args: []uint64{16}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32}, // 'h' = 104
			{export: "load_byte", args: []uint64{17}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32}, // 'i' = 105
			{export: "store_byte", args: []uint64{32, 0x42}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: 0},
			{export: "load_byte", args: []uint64{32}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "store_i32", args: []uint64{40, 0xdeadbeef}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: 0},
			{export: "load_i32", args: []uint64{40}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "sum_bytes", args: []uint64{16, 2}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32}, // 'h'+'i' = 209
			{export: "dispatch", args: []uint64{0, 7}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},   // double(7)=14
			{export: "dispatch", args: []uint64{1, 7}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},   // square(7)=49
			{export: "dispatch", args: []uint64{2, 7}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},   // triple(7)=21
		},
	},
	{
		name: "arith.wasm",
		calls: []call{
			{export: "add", args: []uint64{7, 35}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "add", args: []uint64{u32(-100), u32(50)}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "sub", args: []uint64{1000, 1}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "mul64", args: []uint64{12345, 67890}, argTypes: []wasm.ValType{wasm.ValI64, wasm.ValI64}, resType: wasm.ValI64},
			{export: "div_s", args: []uint64{100, 7}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "div_s", args: []uint64{u32(-100), 7}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "shifts", args: []uint64{0xff, 4}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "rotl", args: []uint64{0x80000001, 1}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "lt_s", args: []uint64{u32(-1), 1}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "lt_u", args: []uint64{u32(-1), 1}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
		},
	},
	{
		name: "control.wasm",
		calls: []call{
			{export: "fact", args: []uint64{0}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "fact", args: []uint64{1}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "fact", args: []uint64{5}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "fact", args: []uint64{10}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "gcd", args: []uint64{48, 18}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "gcd", args: []uint64{17, 13}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "max", args: []uint64{10, 20}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "max", args: []uint64{30, 7}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "max", args: []uint64{u32(-5), u32(-3)}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "switch3", args: []uint64{0}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "switch3", args: []uint64{1}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "switch3", args: []uint64{2}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "switch3", args: []uint64{3}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "switch3", args: []uint64{99}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
		},
	},
	{
		// Mirrors a C++ static-initializer pattern: recursive descent
		// through a tree where each record has {flag i8, ...,
		// child_count @20, children_ptr @24}. Verifies struct-field load
		// offsets, recursive call, looped children iteration, and
		// side-effect counter writes survive wasm2go's codegen + flush +
		// coalesce passes.
		name: "recursive_init.wasm",
		calls: []call{
			{export: "run", args: nil, argTypes: nil, resType: wasm.ValI32},
			{export: "flag_of", args: []uint64{32}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "flag_of", args: []uint64{64}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "flag_of", args: []uint64{96}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
		},
	},
	{
		// Mirrors C++ virtual-method dispatch via call_indirect through a
		// vtable stored in linear memory. Verifies that table population
		// from element segments + per-object vtable lookup + indirect call
		// all chain correctly.
		name: "vtable_dispatch.wasm",
		calls: []call{
			{export: "call_method", args: []uint64{32, 0}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "call_method", args: []uint64{32, 1}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "call_method", args: []uint64{48, 0}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "call_method", args: []uint64{48, 1}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
		},
	},
	{
		// Negative zero flowing through non-constant shapes (locals, block
		// results, phis, select, data segments, arithmetic).
		name: "cg_negzero_flows.wasm",
		calls: []call{
			{export: "via_local", resType: wasm.ValI64},
			{export: "via_block", resType: wasm.ValI64},
			{export: "via_phi", args: []uint64{1}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI64},
			{export: "via_select", args: []uint64{1}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI64},
			{export: "via_copysign_cc", resType: wasm.ValI64},
			{export: "via_copysign_cv", resType: wasm.ValI64},
			{export: "via_copysign_vc", resType: wasm.ValI64},
			{export: "via_neg_zero", resType: wasm.ValI64},
			{export: "via_load", resType: wasm.ValI64},
			{export: "via_add", resType: wasm.ValI64},
			{export: "via_mul_neg1", resType: wasm.ValI64},
		},
	},
	{
		// Passive data segments (the shape LLVM emits for every shared-memory
		// build): a start function memory.inits them, data.drop discards, a
		// dropped segment traps on re-init but tolerates n == 0.
		name:    "cg_passive_data.wasm",
		threads: true,
		calls: []call{
			{export: "read_at", args: []uint64{16}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "read_at", args: []uint64{21}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "read_at", args: []uint64{27}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "reinit_zero_len"},
		},
	},
	{
		// Threads-proposal atomics in a single agent: loads/stores, every
		// RMW family incl. subword lanes, cmpxchg, fence, wait/notify.
		name:    "cg_atomics.wasm",
		threads: true,
		calls: []call{
			{export: "rmw32", resType: wasm.ValI32},
			{export: "rmw64", resType: wasm.ValI64},
			{export: "xchg", resType: wasm.ValI32},
			{export: "cmpxchg", resType: wasm.ValI32},
			{export: "subword", resType: wasm.ValI32},
			{export: "subword_cmpxchg", resType: wasm.ValI32},
			{export: "wait_notify", resType: wasm.ValI32},
			{export: "fenced_load", resType: wasm.ValI32},
			{export: "store_neg", resType: wasm.ValI32},
		},
	},
	{
		// Every read-modify-write atomic family at every width and lane
		// position, emitted through the pointer helpers.
		name:    "cg_atomics_rmw.wasm",
		threads: true,
		calls: []call{
			{export: "add", args: []uint64{1}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "add", args: []uint64{0xffffffffffffffff}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "add", args: []uint64{0x8000000000000001}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "add", args: []uint64{0x123456789}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "sub", args: []uint64{1}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "sub", args: []uint64{0xffffffffffffffff}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "sub", args: []uint64{0x8000000000000001}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "sub", args: []uint64{0x123456789}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "and", args: []uint64{1}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "and", args: []uint64{0xffffffffffffffff}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "and", args: []uint64{0x8000000000000001}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "and", args: []uint64{0x123456789}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "or", args: []uint64{1}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "or", args: []uint64{0xffffffffffffffff}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "or", args: []uint64{0x8000000000000001}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "or", args: []uint64{0x123456789}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "xor", args: []uint64{1}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "xor", args: []uint64{0xffffffffffffffff}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "xor", args: []uint64{0x8000000000000001}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "xor", args: []uint64{0x123456789}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "xchg", args: []uint64{1}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "xchg", args: []uint64{0xffffffffffffffff}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "xchg", args: []uint64{0x8000000000000001}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "xchg", args: []uint64{0x123456789}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "cmpxchg", args: []uint64{1}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "cmpxchg", args: []uint64{0xffffffffffffffff}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "cmpxchg", args: []uint64{0x8000000000000001}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "cmpxchg", args: []uint64{0x123456789}, argTypes: []wasm.ValType{wasm.ValI64}, resType: wasm.ValI64},
			{export: "const_operands", resType: wasm.ValI64},
		},
	},
	{
		// br_table selecting on a comparison result (SSA type bool): must
		// verify and route 0/1 correctly. Mirrors SpiderMonkey's Intl build.
		name: "cg_brtable_bool.wasm",
		calls: []call{
			{export: "pick", args: []uint64{3}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "pick", args: []uint64{5}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "pick", args: []uint64{9}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
		},
	},
	{
		// Negative-zero float constants: Go has no -0.0 literal, so every
		// constant-emission path must go through math.Float*frombits for it.
		name: "cg_negzero.wasm",
		calls: []call{
			{export: "f64_negzero_bits", resType: wasm.ValI64},
			{export: "f32_negzero_bits", resType: wasm.ValI32},
			{export: "f64_negzero_call_bits", resType: wasm.ValI64},
			{export: "f32_negzero_call_bits", resType: wasm.ValI32},
			{export: "global_f64_negzero_bits", resType: wasm.ValI64},
			{export: "global_f32_negzero_bits", resType: wasm.ValI32},
			{export: "global_f64_zero_bits", resType: wasm.ValI64},
			{export: "global_f32_zero_bits", resType: wasm.ValI32},
			{export: "f64_negzero_mul1_bits", resType: wasm.ValI64},
			{export: "f64_min_negzero_bits", resType: wasm.ValI64},
			{export: "f64_nan_payload_bits", resType: wasm.ValI64},
			{export: "global_f64_signaling_bits", resType: wasm.ValI64},
			{export: "global_f32_signaling_bits", resType: wasm.ValI32},
			{export: "f64_copysign_bits", args: []uint64{0x7ff0000000123456, 1 << 63}, argTypes: []wasm.ValType{wasm.ValI64, wasm.ValI64}, resType: wasm.ValI64},
			{export: "f32_copysign_bits", args: []uint64{0x7f923456, 1 << 31}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "f32_copysign_bits", args: []uint64{0xbfc00000, 0x7f923456}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
		},
	},
	{
		// SIMD coverage: every export folds one v128 op family to a scalar
		// and is diffed against wazero (CoreFeaturesV2 includes SIMD).
		name: "cg_simd.wasm",
		calls: []call{
			{export: "sat8", args: []uint64{100, 100}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "sat8", args: []uint64{u32(-100), 60}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "sat16", args: []uint64{30000, 30000}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "sat16", args: []uint64{u32(-30000), u32(-30000)}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "cmpmask", args: []uint64{u32(-5), 3}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "cmpmask", args: []uint64{7, 7}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "intarith", args: []uint64{u32(-123456), 789}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "intarith", args: []uint64{0x80000000, 0xffffffff}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "widen", args: []uint64{u32(-32768), 32767}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "widen", args: []uint64{257, u32(-2)}, argTypes: []wasm.ValType{wasm.ValI32, wasm.ValI32}, resType: wasm.ValI32},
			{export: "i64ops", args: []uint64{uint64(0x8000000000000000), 999999999999}, argTypes: []wasm.ValType{wasm.ValI64, wasm.ValI64}, resType: wasm.ValI64},
			{export: "i64ops", args: []uint64{42, u32(-1)}, argTypes: []wasm.ValType{wasm.ValI64, wasm.ValI64}, resType: wasm.ValI64},
			{export: "f32ops", args: []uint64{0x40490fdb /* pi */, 0xc02df854 /* -e */}, argTypes: []wasm.ValType{wasm.ValF32, wasm.ValF32}, resType: wasm.ValI32},
			{export: "f32ops", args: []uint64{0x3f000000 /* 0.5 */, 0x80000000 /* -0 */}, argTypes: []wasm.ValType{wasm.ValF32, wasm.ValF32}, resType: wasm.ValI32},
			{export: "f64ops", args: []uint64{0x400921fb54442d18 /* pi */, 0xc005bf0a8b145769 /* -e */}, argTypes: []wasm.ValType{wasm.ValF64, wasm.ValF64}, resType: wasm.ValI64},
			{export: "fcmp", args: []uint64{0x7fc00000 /* NaN */, 0x3f800000 /* 1.0 */}, argTypes: []wasm.ValType{wasm.ValF32, wasm.ValF32}, resType: wasm.ValI32},
			{export: "fcmp", args: []uint64{0x80000000 /* -0 */, 0x00000000 /* +0 */}, argTypes: []wasm.ValType{wasm.ValF32, wasm.ValF32}, resType: wasm.ValI32},
			{export: "fcmp", args: []uint64{0x3f800000, 0x40000000}, argTypes: []wasm.ValType{wasm.ValF32, wasm.ValF32}, resType: wasm.ValI32},
			{export: "minmaxnan", args: []uint64{0x7ff8000000000000 /* NaN */, 0x7fc00000 /* NaN */}, argTypes: []wasm.ValType{wasm.ValF64, wasm.ValF32}, resType: wasm.ValI64},
			{export: "conv", args: []uint64{0x4f800000 /* 2^32 */}, argTypes: []wasm.ValType{wasm.ValF32}, resType: wasm.ValI32},
			{export: "conv", args: []uint64{0xcf000000 /* -2^31 */}, argTypes: []wasm.ValType{wasm.ValF32}, resType: wasm.ValI32},
			{export: "conv", args: []uint64{0x7fc00000 /* NaN */}, argTypes: []wasm.ValType{wasm.ValF32}, resType: wasm.ValI32},
			{export: "shuf", args: []uint64{0x55}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "shuf", args: []uint64{u32(-1)}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
			{export: "memv", args: []uint64{0}, argTypes: []wasm.ValType{wasm.ValI32}, resType: wasm.ValI32},
		},
	},
	{
		// Integer constants written without their conversion where the
		// position gives them their type, and unsigned conversions
		// without the ui32/ui64 helpers: edge values on both sides.
		name: "cg_untyped_consts.wasm",
		calls: func() []call {
			i32, i64 := wasm.ValI32, wasm.ValI64
			min64 := uint64(1) << 63
			var cs []call
			for _, a := range []uint64{0, 5, u32(-1), u32(-2), u32(-2147483648), 0x7fffffff} {
				for _, name := range []string{"ltu_m1", "leu_m2_left", "add_min32", "sub_neg", "and_neg", "lts_m1", "shl_33", "shl_m1", "shrs_31", "shru_const_left", "shl_const_left", "ret_m1", "globals"} {
					cs = append(cs, call{export: name, args: []uint64{a}, argTypes: []wasm.ValType{i32}, resType: i32})
				}
			}
			for _, a := range []uint64{0, 3, ^uint64(0), min64, min64 - 1, min64 + 1} {
				for _, name := range []string{"ltu64_min", "leu64_m1_left", "eq_min64"} {
					cs = append(cs, call{export: name, args: []uint64{a}, argTypes: []wasm.ValType{i64}, resType: i32})
				}
				for _, name := range []string{"mul_neg64", "add_min64", "shru64_65", "shru64_const_left", "call_consts"} {
					cs = append(cs, call{export: name, args: []uint64{a}, argTypes: []wasm.ValType{i64}, resType: i64})
				}
			}
			for i := range cs {
				if cs[i].export == "globals" {
					cs[i].resType = i64
				}
			}
			cs = append(cs,
				call{export: "ret_min64", resType: i64},
				call{export: "stores", args: []uint64{64}, argTypes: []wasm.ValType{i32}, resType: i64},
				call{export: "loop_sum", args: []uint64{u32(-5)}, argTypes: []wasm.ValType{i32}, resType: i64},
				call{export: "loop_sum", args: []uint64{4}, argTypes: []wasm.ValType{i32}, resType: i64},
			)
			return cs
		}(),
	},
}

func TestFixtures(t *testing.T) {
	for _, fx := range fixtures {
		fx := fx
		t.Run(fx.name, func(t *testing.T) {
			runFixture(t, fx)
		})
	}
}

func runFixture(t *testing.T, fx fixture) {
	t.Helper()
	bin := testfixture.Wasm(t, fx.name)

	// Reference: wazero.
	ctx := context.Background()
	cfg := wazero.NewRuntimeConfig()
	if fx.threads {
		cfg = cfg.WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesThreads)
	}
	r := wazero.NewRuntimeWithConfig(ctx, cfg)
	t.Cleanup(func() {
		if err := r.Close(ctx); err != nil {
			t.Errorf("wazero runtime close: %v", err)
		}
	})
	mod, err := r.Instantiate(ctx, bin)
	if err != nil {
		t.Fatalf("wazero instantiate: %v", err)
	}
	wantLines := make([]string, 0, len(fx.calls))
	for _, c := range fx.calls {
		fn := mod.ExportedFunction(c.export)
		if fn == nil {
			t.Fatalf("missing export %q", c.export)
		}
		out, err := fn.Call(ctx, c.args...)
		if err != nil {
			t.Fatalf("wazero %s%v: %v", c.export, c.args, err)
		}
		var line string
		if c.resType == 0 {
			line = fmt.Sprintf("%s -> (void)", c.export)
		} else {
			switch c.resType {
			case wasm.ValI32:
				line = fmt.Sprintf("%s -> %d", c.export, int32(out[0]))
			case wasm.ValI64:
				line = fmt.Sprintf("%s -> %d", c.export, int64(out[0]))
			default:
				line = fmt.Sprintf("%s -> %d", c.export, out[0])
			}
		}
		wantLines = append(wantLines, line)
	}
	want := strings.Join(wantLines, "\n") + "\n"

	// Translate to Go.
	parsed, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := codegen.Translate(&buf, parsed, codegen.Options{Package: "pkg", OutputImportPath: "gentest/pkg"})
	if err != nil {
		t.Fatalf("translate: %v\n", err)
	}

	// Translating the module again gives the same source.
	var again bytes.Buffer
	if _, err := codegen.Translate(&again, parsed, codegen.Options{
		Package: "pkg", OutputImportPath: "gentest/pkg",
	}); err != nil {
		t.Fatalf("translate (second pass): %v\n", err)
	}
	if again.String() != buf.String() {
		t.Errorf("two translations of %s differ", fx.name)
	}

	// Synthesize a main.go that calls each export and prints results.
	var mainSB strings.Builder
	mainSB.WriteString("package main\n\nimport (\n\t\"fmt\"\n\t\"math\"\n\t\"gentest/pkg\"\n)\n\nvar _ = math.Float32frombits\n\nfunc main() {\n")
	mainSB.WriteString("\tm := pkg.New()\n")
	for _, c := range fx.calls {
		methodName := codegen.ExportMethodName(c.export)
		var argList []string
		for i, a := range c.args {
			switch c.argTypes[i] {
			case wasm.ValI32:
				argList = append(argList, fmt.Sprintf("int32(%d)", int32(a)))
			case wasm.ValI64:
				argList = append(argList, fmt.Sprintf("int64(%d)", int64(a)))
			case wasm.ValF32:
				// Bit-exact: a decimal round-trip would corrupt NaNs and
				// is needless for everything else.
				argList = append(argList, fmt.Sprintf("math.Float32frombits(0x%x)", uint32(a)))
			case wasm.ValF64:
				argList = append(argList, fmt.Sprintf("math.Float64frombits(0x%x)", a))
			default:
				argList = append(argList, fmt.Sprintf("%d", a))
			}
		}
		if c.resType == 0 {
			fmt.Fprintf(&mainSB, "\tm.%s(%s)\n\tfmt.Printf(\"%s -> (void)\\n\")\n",
				methodName, strings.Join(argList, ", "), c.export)
		} else {
			fmt.Fprintf(&mainSB, "\tfmt.Printf(\"%s -> %%d\\n\", m.%s(%s))\n",
				c.export, methodName, strings.Join(argList, ", "))
		}
	}
	mainSB.WriteString("}\n")

	got := runGoSnippet(t, buf.String(), mainSB.String(), res.Sidecars, filesWithAux(res))
	if got != want {
		t.Errorf("output mismatch for %s\n--want--\n%s\n--got--\n%s\n--generated--\n%s", fx.name, want, got, buf.String())
	}
}

// silence unused import if api is dropped.
var _ = api.ValueTypeI32
