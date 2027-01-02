package transpile_test

import (
	"fmt"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/gcasm"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// scalarOps are the operations of wasm on integers and floats that do not trap
// for a value that an integer cannot hold, by the types of their operands.
var scalarOps = []struct{ operand, result, names string }{
	{"i32", "i32", "clz ctz popcnt eqz extend8_s extend16_s"},
	{"i64", "i64", "clz ctz popcnt extend8_s extend16_s extend32_s"},
	{"i64", "i32", "eqz"},
	{"i32,i32", "i32", "add sub mul div_s div_u rem_s rem_u and or xor shl shr_s shr_u rotl rotr eq ne lt_s lt_u gt_s gt_u le_s le_u ge_s ge_u"},
	{"i64,i64", "i64", "add sub mul div_s div_u rem_s rem_u and or xor shl shr_s shr_u rotl rotr"},
	{"i64,i64", "i32", "eq ne lt_s lt_u gt_s gt_u le_s le_u ge_s ge_u"},
	{"f32", "f32", "abs neg ceil floor trunc nearest sqrt"},
	{"f64", "f64", "abs neg ceil floor trunc nearest sqrt"},
	{"f32,f32", "f32", "add sub mul div min max copysign"},
	{"f64,f64", "f64", "add sub mul div min max copysign"},
	{"f32,f32", "i32", "eq ne lt gt le ge"},
	{"f64,f64", "i32", "eq ne lt gt le ge"},
	{"i64", "i32", "wrap_i64"},
	{"i32", "i64", "extend_i32_s extend_i32_u"},
	{"f32", "i32", "trunc_sat_f32_s trunc_sat_f32_u reinterpret_f32"},
	{"f64", "i32", "trunc_sat_f64_s trunc_sat_f64_u"},
	{"f32", "i64", "trunc_sat_f32_s trunc_sat_f32_u"},
	{"f64", "i64", "trunc_sat_f64_s trunc_sat_f64_u reinterpret_f64"},
	{"i32", "f32", "convert_i32_s convert_i32_u reinterpret_i32"},
	{"i64", "f32", "convert_i64_s convert_i64_u"},
	{"i32", "f64", "convert_i32_s convert_i32_u"},
	{"i64", "f64", "convert_i64_s convert_i64_u reinterpret_i64"},
	{"f64", "f32", "demote_f64"},
	{"f32", "f64", "promote_f32"},
}

// constants are those that the operations get as an operand.
var constants = map[string][]string{
	"i32": {"0", "1", "-1", "2", "31", "32", "33", "255", "4095", "4096", "4097", "-4095", "-4096", "-4097", "0xfff000", "-0xfff000", "0x1000000", "0xffff0000", "0x7fffffff", "0x80000000", "0x00ff00ff", "0xf000000f", "0x55555555", "0x66666666", "0x12345678"},
	"i64": {"0", "1", "-1", "2", "31", "63", "64", "65", "255", "4095", "4096", "4097", "-4095", "-4096", "-4097", "0xfff000", "-0xfff000", "0x1000000", "0xffffffff", "0xffffffff00000000", "0x7fffffffffffffff", "0x8000000000000000", "0xf00000000000000f", "0x00ff00ff00ff00ff", "0x6666666666666666", "0x123456789abcdef"},
	"f32": {"0", "-0", "1.5", "-inf", "nan"},
	"f64": {"0", "-0", "1.5", "-inf", "nan"},
}

// scalarModule returns a module with a function for each of scalarOps, which
// also computes with a vector, and their names. A function takes the bits of the
// operands, and mixes the results for these, and for one of them with constants.
func scalarModule() (wat string, names []string) {
	var b strings.Builder
	b.WriteString("(module (memory 1)\n")
	fromBits := map[string]string{
		"i32": "(i32.wrap_i64 (local.get %d))", "i64": "(local.get %d)",
		"f32": "(f32.reinterpret_i32 (i32.wrap_i64 (local.get %d)))", "f64": "(f64.reinterpret_i64 (local.get %d))",
	}
	// The sign and the payload of a NaN that an operation makes may be any.
	toBits := map[string]string{
		"i32": "(i64.extend_i32_u (local.get $i32))", "i64": "(local.get $i64)",
		"f32": "(if (result i64) (f32.ne (local.get $f32) (local.get $f32)) (then (i64.const -1)) (else (i64.extend_i32_u (i32.reinterpret_f32 (local.get $f32)))))",
		"f64": "(if (result i64) (f64.ne (local.get $f64) (local.get $f64)) (then (i64.const -1)) (else (i64.reinterpret_f64 (local.get $f64))))",
	}
	for _, ops := range scalarOps {
		types := strings.Split(ops.operand, ",")
		for name := range strings.FieldsSeq(ops.names) {
			op := ops.result + "." + name
			if ops.result == "i32" && len(types) == 2 || name == "eqz" {
				op = types[0] + "." + name // a comparison
			}
			fmt.Fprintf(&b, "(func (export \"f%d\") (param i64 i64) (result i64) (local $sum i64) (local $i32 i32) (local $i64 i64) (local $f32 f32) (local $f64 f64)\n", len(names))
			b.WriteString("  (v128.store (i32.const 0) (v128.not (v128.load (i32.const 0))))\n")
			names = append(names, op)
			mix := func(operands ...string) {
				expr := "(" + op + " " + strings.Join(operands, " ") + ")"
				fmt.Fprintf(&b, "  (local.set $%s %s)\n", ops.result, expr)
				fmt.Fprintf(&b, "  (local.set $sum (i64.add (i64.mul (local.get $sum) (i64.const 31)) %s))\n", toBits[ops.result])
				if ops.result == "i32" {
					fmt.Fprintf(&b, "  (if %s (then (local.set $sum (i64.add (local.get $sum) (i64.const 7)))))\n", expr)
				}
			}
			operands := []string{fmt.Sprintf(fromBits[types[0]], 0)}
			if len(types) == 1 {
				mix(operands...)
			} else {
				operands = append(operands, fmt.Sprintf(fromBits[types[1]], 1))
				mix(operands...)
				traps := strings.HasPrefix(name, "div") && types[0][0] == 'i' || strings.HasPrefix(name, "rem") // for a zero
				for _, c := range constants[types[0]] {
					isZero := c == "0"
					c = "(" + types[0] + ".const " + c + ")"
					if !traps || !isZero {
						mix(operands[0], c)
					}
					if !traps {
						mix(c, operands[1])
					}
				}
			}
			b.WriteString("  (local.get $sum))\n")
		}
	}
	b.WriteString(")")
	return b.String(), names
}

// combinedModule is like scalarModule for operations whose operands come from
// others, which one instruction can do with them, for conditions, and for what
// chooses a value by one.
func combinedModule() (wat string, names []string) {
	var b strings.Builder
	b.WriteString("(module (memory 1)\n")
	toBits := map[string]string{
		"i32": "(i64.extend_i32_u (local.get $i32))", "i64": "(local.get $i64)",
		"f32":  "(if (result i64) (f32.ne (local.get $f32) (local.get $f32)) (then (i64.const -1)) (else (i64.extend_i32_u (i32.reinterpret_f32 (local.get $f32)))))",
		"f64":  "(if (result i64) (f64.ne (local.get $f64) (local.get $f64)) (then (i64.const -1)) (else (i64.reinterpret_f64 (local.get $f64))))",
		"v128": "(i64.add (i64x2.extract_lane 0 (local.get $v128)) (i64.mul (i64x2.extract_lane 1 (local.get $v128)) (i64.const 7)))",
	}
	// Operands by their types: one that stays the same, and one that is another
	// one each time, as a value that is computed twice would be used twice.
	same := map[string]string{"i32": "(local.get $x)", "i64": "(local.get $p)", "f32": "(local.get $f)", "f64": "(local.get $d)", "v128": "(local.get $v)"}
	fresh := map[string]string{
		"i32": "(local.tee $y (i32.add (local.get $y) (i32.const 0x1e3779b9)))", "i64": "(local.tee $q (i64.add (local.get $q) (i64.const 0x1e3779b97f4a7c15)))",
		"f32": "(local.tee $g (f32.mul (local.get $g) (f32.const 0.75)))", "f64": "(local.tee $e (f64.mul (local.get $e) (f64.const 0.75)))",
		"v128": "(local.tee $w (i8x16.add (local.get $w) (local.get $v)))",
	}
	expand := func(expr string) string {
		for t := range same {
			expr = strings.NewReplacer("SAME."+t, same[t], "FRESH."+t, fresh[t]).Replace(expr)
		}
		return expr
	}
	mix := func(result, expr string) {
		fmt.Fprintf(&b, "  (local.set $%s %s)\n", result, expand(expr))
		fmt.Fprintf(&b, "  (local.set $sum (i64.add (i64.mul (local.get $sum) (i64.const 31)) %s))\n", toBits[result])
	}
	function := func(name string, body func()) {
		fmt.Fprintf(&b, `(func (export "f%d") (param $p i64) (param $q i64) (result i64) (local $x i32) (local $y i32) (local $f f32) (local $g f32) (local $d f64) (local $e f64)
  (local $v v128) (local $w v128) (local $sum i64) (local $i32 i32) (local $i64 i64) (local $f32 f32) (local $f64 f64) (local $v128 v128)
  (local.set $x (i32.wrap_i64 (local.get $p))) (local.set $y (i32.wrap_i64 (local.get $q)))
  (local.set $f (f32.reinterpret_i32 (local.get $x))) (local.set $g (f32.reinterpret_i32 (local.get $y)))
  (local.set $d (f64.reinterpret_i64 (local.get $p))) (local.set $e (f64.reinterpret_i64 (local.get $q)))
  (local.set $v (i64x2.splat (local.get $p))) (local.set $w (i32x4.splat (local.get $y)))
  (v128.store (i32.const 0) (v128.not (v128.load (i32.const 0))))
`, len(names))
		names = append(names, name)
		body()
		b.WriteString("  (local.get $sum))\n")
	}

	for _, t := range []string{"i32", "i64"} {
		for _, op := range []string{"add", "sub", "and", "or", "xor", "mul", "eq", "lt_u"} {
			function(t+"."+op+" of operations", func() {
				result := t
				if op == "eq" || op == "lt_u" {
					result = "i32"
				}
				for _, inner := range []string{
					"T.shl FRESH.T (T.const 5)", "T.shr_s FRESH.T (T.const 5)", "T.shr_u FRESH.T (T.const 69)", "T.shl FRESH.T SAME.T",
					"T.mul FRESH.T SAME.T", "T.mul FRESH.T (T.const 64)", "T.mul (T.const 9) FRESH.T",
					"T.xor FRESH.T (T.const -1)", "T.xor (T.const -1) FRESH.T", "T.xor FRESH.T SAME.T", "T.sub (T.const 0) FRESH.T",
				} {
					inner = strings.ReplaceAll(inner, "T", t)
					mix(result, fmt.Sprintf("(%s.%s SAME.%s (%s))", t, op, t, inner))
					mix(result, fmt.Sprintf("(%s.%s (%s) SAME.%s)", t, op, inner, t))
				}
			})
		}
		function(t+" fields of bits", func() {
			for _, from := range []int{0, 3, 24, 31, 37, 63} {
				for _, mask := range []string{"1", "31", "255", "0xffff", "0x7fffffff", "-1", "24"} {
					mix(t, fmt.Sprintf("(%s.and (%s.shr_u FRESH.%s (%s.const %d)) (%s.const %s))", t, t, t, t, from, t, mask))
				}
			}
		})
	}
	function("constants less leading zeros", func() {
		for _, t := range []string{"i32", "i64"} {
			for _, k := range []string{"0", "1", "31", "32", "33", "63", "64", "0x7fffffff", "0x80000000", "-1", "-0x80000000"} {
				mix(t, strings.ReplaceAll("(T.sub (T.const "+k+") (T.clz FRESH.T))", "T", t))
				// What is not that of the subtraction alone.
				mix(t, strings.ReplaceAll("(T.mul (local.tee $T (T.clz FRESH.T)) (T.sub (T.const "+k+") (local.get $T)))", "T", t))
			}
			mix(t, strings.ReplaceAll("(T.sub (T.clz FRESH.T) (T.const 32))", "T", t))
			mix(t, strings.ReplaceAll("(T.sub SAME.T (T.clz FRESH.T))", "T", t))
		}
		mix("i32", "(i32.sub (i32.const 64) (i32.wrap_i64 (i64.clz FRESH.i64)))")
		mix("i64", "(i64.sub (i64.const 32) (i64.extend_i32_u (i32.clz FRESH.i32)))")
	})
	// An instruction for 64 bits cannot do the work of one for 32, too, although
	// what extends the value is no instruction.
	function("extended operations of 32 bits", func() {
		for _, inner := range []string{
			"i32.shl FRESH.i32 (i32.const 5)", "i32.shr_s FRESH.i32 (i32.const 5)", "i32.shr_u FRESH.i32 (i32.const 37)", "i32.mul FRESH.i32 SAME.i32",
			"i32.xor FRESH.i32 (i32.const -1)", "i32.sub (i32.const 0) FRESH.i32", "i32.rotr FRESH.i32 (i32.const 5)",
		} {
			for _, op := range []string{"add", "sub", "and", "or", "xor"} {
				mix("i64", "(i64."+op+" SAME.i64 (i64.extend_i32_u ("+inner+")))")
			}
			mix("i32", "(i64.eq SAME.i64 (i64.extend_i32_u ("+inner+")))")
			mix("i64", "(i64.and (i64.extend_i32_u ("+inner+")) (i64.const 0x7ffffff))")
			mix("i64", "(i64.and (i64.extend_i32_u ("+inner+")) (i64.const -1))")
		}
	})
	function("lower halves", func() {
		const low = "(i32.wrap_i64 FRESH.i64)"
		for _, op := range []string{"add", "sub", "mul", "and", "or", "shl", "shr_s", "shr_u", "rotr", "lt_s", "ge_u"} {
			mix("i32", "(i32."+op+" "+low+" SAME.i32)")
			mix("i32", "(i32."+op+" SAME.i32 "+low+")")
			mix("i32", "(i32."+op+" "+low+" (i32.const 77))")
		}
		for _, op := range []string{"clz", "ctz", "popcnt", "eqz", "extend8_s"} {
			mix("i32", "(i32."+op+" "+low+")")
		}
		mix("i64", "(i64.extend_i32_s "+low+")")
		mix("i64", "(i64.extend_i32_u "+low+")")
		mix("i64", "(i64.and (i64.extend_i32_u "+low+") (i64.const 0xfff0000000ffff))")
		mix("i64", "(i64.and FRESH.i64 (i64.const 0xffffffff))")
		mix("f32", "(f32.convert_i32_s "+low+")")
		mix("f64", "(f64.convert_i32_u "+low+")")
		mix("v128", "(i32x4.splat "+low+")")
	})

	for _, cond := range []string{
		"FRESH.i32", "(i32.eqz FRESH.i32)", "(i32.eqz (i32.eqz FRESH.i32))", "(i64.eqz FRESH.i64)",
		"(i32.and FRESH.i32 (i32.const 16))", "(i32.and (i32.const 0x80000000) FRESH.i32)", "(i32.and FRESH.i32 (i32.const 0xff0))", "(i32.and FRESH.i32 SAME.i32)",
		"(i32.and FRESH.i32 (i32.const 0x90))", "(i32.eqz (i32.and FRESH.i32 (i32.const 4)))", "(i32.eq (i32.and FRESH.i32 (i32.const 6)) (i32.const 0))", "(i32.ne (i32.const 0) (i32.and FRESH.i32 (i32.const 2)))",
		"(i64.ne (i64.and FRESH.i64 (i64.const 0x10000000000)) (i64.const 0))", "(i64.eqz (i64.and FRESH.i64 SAME.i64))", "(i64.eqz (i64.and FRESH.i64 (i64.const 0x8000000000000000)))",
		"(i32.and (i32.wrap_i64 FRESH.i64) (i32.const 32))",
		"(i32.lt_s (i32.const 5) FRESH.i32)", "(i32.ge_s (i32.const -5) FRESH.i32)", "(i32.gt_u (i32.const 0xfffff000) FRESH.i32)", "(i32.le_u FRESH.i32 (i32.const 0x80000000))", "(i32.gt_s FRESH.i32 (i32.const 0x7fffffff))",
		"(i32.eq (i32.const -4096) FRESH.i32)", "(i64.lt_u (i64.const 4097) FRESH.i64)", "(i64.gt_s FRESH.i64 SAME.i64)",
		"(f32.lt FRESH.f32 SAME.f32)", "(i32.eqz (f32.lt FRESH.f32 SAME.f32))", "(f64.ge FRESH.f64 SAME.f64)", "(i32.eqz (f64.eq FRESH.f64 SAME.f64))", "(f32.ne FRESH.f32 SAME.f32)", "(i32.eqz (f64.gt SAME.f64 FRESH.f64))",
		"(i32.and (f32.le FRESH.f32 SAME.f32) (i32.lt_s FRESH.i32 SAME.i32))",
		"(v128.any_true FRESH.v128)", "(i32.eqz (i8x16.all_true FRESH.v128))", "(i32.const 1)",
	} {
		function("condition "+cond, func() {
			for _, values := range []struct{ kind, then, els string }{
				{"i32", "SAME.i32", "(i32.const 3)"}, {"i32", "(i32.const 3)", "SAME.i32"}, {"i32", "(i32.const 1)", "(i32.const 0)"}, {"i32", "(i32.const 0)", "(i32.const 1)"},
				{"i32", "(i32.const 0)", "SAME.i32"}, {"i32", "(local.get $y)", "(i32.const 0)"}, {"i32", "SAME.i32", "SAME.i32"}, {"i32", "(i32.const 0)", "(i32.const 0)"},
				{"i64", "SAME.i64", "(local.get $q)"}, {"i64", "(i64.const 1)", "(i64.const 0)"}, {"i64", "(i64.const 0)", "(i64.const 0x123456789abcdef)"},
				{"f32", "SAME.f32", "(local.get $g)"}, {"f32", "(f32.const 0)", "(f32.const -2.5)"}, {"f64", "(local.get $e)", "SAME.f64"}, {"f64", "(f64.const 1)", "(f64.const 0)"},
				{"v128", "SAME.v128", "(local.get $w)"}, {"v128", "SAME.v128", "SAME.v128"},
			} {
				mix(values.kind, "(select "+values.then+" "+values.els+" "+cond+")")
			}
			fmt.Fprintf(&b, "  (if %s (then (local.set $sum (i64.add (local.get $sum) (i64.const 7)))))\n", expand(cond))
			fmt.Fprintf(&b, "  (block (br_if 0 %s) (local.set $sum (i64.mul (local.get $sum) (i64.const 7))))\n", expand(cond))
			// A choice that depends on another one.
			mix("i32", "(select (select SAME.i32 (i32.const 9) "+cond+") (i32.const 255) (i32.lt_s (local.get $y) (local.get $i32)))")
		})
	}
	b.WriteString(")")
	return b.String(), names
}

// vectorOps are the operations of wasm on vectors, by the types of their
// operands. Those with a lane are in laneOps, and the shuffles in shuffles.
var vectorOps = []struct{ operand, result, names string }{
	{"v128", "v128", `v128.not i8x16.popcnt i8x16.abs i16x8.abs i32x4.abs i64x2.abs i8x16.neg i16x8.neg i32x4.neg i64x2.neg
		i16x8.extend_low_i8x16_s i16x8.extend_high_i8x16_s i16x8.extend_low_i8x16_u i16x8.extend_high_i8x16_u
		i32x4.extend_low_i16x8_s i32x4.extend_high_i16x8_s i32x4.extend_low_i16x8_u i32x4.extend_high_i16x8_u
		i64x2.extend_low_i32x4_s i64x2.extend_high_i32x4_s i64x2.extend_low_i32x4_u i64x2.extend_high_i32x4_u
		i16x8.extadd_pairwise_i8x16_s i16x8.extadd_pairwise_i8x16_u i32x4.extadd_pairwise_i16x8_s i32x4.extadd_pairwise_i16x8_u
		f32x4.abs f32x4.neg f32x4.sqrt f32x4.ceil f32x4.floor f32x4.trunc f32x4.nearest
		f64x2.abs f64x2.neg f64x2.sqrt f64x2.ceil f64x2.floor f64x2.trunc f64x2.nearest
		i32x4.trunc_sat_f32x4_s i32x4.trunc_sat_f32x4_u i32x4.trunc_sat_f64x2_s_zero i32x4.trunc_sat_f64x2_u_zero
		f32x4.convert_i32x4_s f32x4.convert_i32x4_u f64x2.convert_low_i32x4_s f64x2.convert_low_i32x4_u
		f32x4.demote_f64x2_zero f64x2.promote_low_f32x4`},
	{"v128,v128", "v128", `v128.and v128.andnot v128.or v128.xor i8x16.swizzle
		i8x16.add i16x8.add i32x4.add i64x2.add i8x16.sub i16x8.sub i32x4.sub i64x2.sub i16x8.mul i32x4.mul i64x2.mul
		i8x16.add_sat_s i8x16.add_sat_u i8x16.sub_sat_s i8x16.sub_sat_u i16x8.add_sat_s i16x8.add_sat_u i16x8.sub_sat_s i16x8.sub_sat_u
		i8x16.min_s i8x16.min_u i8x16.max_s i8x16.max_u i16x8.min_s i16x8.min_u i16x8.max_s i16x8.max_u i32x4.min_s i32x4.min_u i32x4.max_s i32x4.max_u
		i8x16.avgr_u i16x8.avgr_u i16x8.q15mulr_sat_s i32x4.dot_i16x8_s
		i8x16.narrow_i16x8_s i8x16.narrow_i16x8_u i16x8.narrow_i32x4_s i16x8.narrow_i32x4_u
		i16x8.extmul_low_i8x16_s i16x8.extmul_high_i8x16_s i16x8.extmul_low_i8x16_u i16x8.extmul_high_i8x16_u
		i32x4.extmul_low_i16x8_s i32x4.extmul_high_i16x8_s i32x4.extmul_low_i16x8_u i32x4.extmul_high_i16x8_u
		i64x2.extmul_low_i32x4_s i64x2.extmul_high_i32x4_s i64x2.extmul_low_i32x4_u i64x2.extmul_high_i32x4_u
		i8x16.eq i8x16.ne i8x16.lt_s i8x16.lt_u i8x16.gt_s i8x16.gt_u i8x16.le_s i8x16.le_u i8x16.ge_s i8x16.ge_u
		i16x8.eq i16x8.ne i16x8.lt_s i16x8.lt_u i16x8.gt_s i16x8.gt_u i16x8.le_s i16x8.le_u i16x8.ge_s i16x8.ge_u
		i32x4.eq i32x4.ne i32x4.lt_s i32x4.lt_u i32x4.gt_s i32x4.gt_u i32x4.le_s i32x4.le_u i32x4.ge_s i32x4.ge_u
		i64x2.eq i64x2.ne i64x2.lt_s i64x2.gt_s i64x2.le_s i64x2.ge_s
		f32x4.eq f32x4.ne f32x4.lt f32x4.gt f32x4.le f32x4.ge f64x2.eq f64x2.ne f64x2.lt f64x2.gt f64x2.le f64x2.ge
		f32x4.add f32x4.sub f32x4.mul f32x4.div f32x4.min f32x4.max f32x4.pmin f32x4.pmax
		f64x2.add f64x2.sub f64x2.mul f64x2.div f64x2.min f64x2.max f64x2.pmin f64x2.pmax`},
	{"v128,v128,v128", "v128", "v128.bitselect"},
	{"v128,i32", "v128", `i8x16.shl i8x16.shr_s i8x16.shr_u i16x8.shl i16x8.shr_s i16x8.shr_u
		i32x4.shl i32x4.shr_s i32x4.shr_u i64x2.shl i64x2.shr_s i64x2.shr_u`},
	{"v128", "i32", `v128.any_true i8x16.all_true i16x8.all_true i32x4.all_true i64x2.all_true
		i8x16.bitmask i16x8.bitmask i32x4.bitmask i64x2.bitmask`},
	{"i32", "v128", "i8x16.splat i16x8.splat i32x4.splat"}, {"i64", "v128", "i64x2.splat"},
	{"f32", "v128", "f32x4.splat"}, {"f64", "v128", "f64x2.splat"},
}

// laneOps are the operations on one lane, by their number of lanes.
var laneOps = []struct {
	operand, result, names string
	lanes                  int
}{
	{"v128", "i32", "i8x16.extract_lane_s i8x16.extract_lane_u", 16}, {"v128", "i32", "i16x8.extract_lane_s i16x8.extract_lane_u", 8},
	{"v128", "i32", "i32x4.extract_lane", 4}, {"v128", "i64", "i64x2.extract_lane", 2},
	{"v128", "f32", "f32x4.extract_lane", 4}, {"v128", "f64", "f64x2.extract_lane", 2},
	{"v128,i32", "v128", "i8x16.replace_lane", 16}, {"v128,i32", "v128", "i16x8.replace_lane", 8}, {"v128,i32", "v128", "i32x4.replace_lane", 4},
	{"v128,i64", "v128", "i64x2.replace_lane", 2}, {"v128,f32", "v128", "f32x4.replace_lane", 4}, {"v128,f64", "v128", "f64x2.replace_lane", 2},
}

// vectorSums are sums and differences of an operation's result, which a single
// instruction can make: with op as add, on either side, and as sub.
var vectorSums = []struct{ shape, names string }{
	{"i8x16", "i8x16.neg i8x16.shr_u"},
	{"i16x8", "i16x8.mul i16x8.extmul_low_i8x16_s i16x8.extmul_high_i8x16_u i16x8.extadd_pairwise_i8x16_s i16x8.extadd_pairwise_i8x16_u i16x8.extend_low_i8x16_u i16x8.extend_high_i8x16_s i16x8.shr_s i16x8.shr_u i32x4.mul"},
	{"i32x4", "i32x4.mul i32x4.extmul_low_i16x8_u i32x4.extmul_high_i16x8_s i32x4.extadd_pairwise_i16x8_s i32x4.extadd_pairwise_i16x8_u i32x4.extend_low_i16x8_s i32x4.extend_high_i16x8_u i32x4.shr_s i32x4.shr_u i16x8.mul f64x2.convert_low_i32x4_s i32x4.trunc_sat_f64x2_u_zero"},
	{"i64x2", "i64x2.mul i64x2.extmul_low_i32x4_s i64x2.extmul_high_i32x4_u i64x2.extend_low_i32x4_u i64x2.extend_high_i32x4_s i64x2.shr_s i64x2.shr_u f64x2.convert_low_i32x4_u"},
}

// shuffles returns patterns of a shuffle by the kind of the instruction that
// makes them. Those of the kind "table" need a table, which the others do not.
func shuffles() map[string][][16]int {
	all := map[string][][16]int{}
	// add adds the pattern that has the lane at(i), of size bytes, at i.
	add := func(kind string, size int, at func(i int) int) {
		var p [16]int
		for i := range p {
			p[i] = (at(i/size)*size + i%size) % 32
		}
		all[kind] = append(all[kind], p)
	}
	for _, size := range []int{1, 2, 4, 8} {
		n := 16 / size
		add("none", size, func(i int) int { return i })
		add("none", size, func(i int) int { return i + n })
		for high := range 2 {
			add("zip", size, func(i int) int { return i%2*n + high*n/2 + i/2 })
			add("unzip", size, func(i int) int { return i*2 + high })
			add("transpose", size, func(i int) int { return i%2*n + i/2*2 + high })
		}
		for k := range 2 * n {
			add("splat", size, func(int) int { return k })
			add("insert", size, func(i int) int {
				if i == k%n {
					return (k*5 + 3) % (2 * n)
				}
				return k/n*n + i
			})
		}
		for whole := 2; whole <= 8/size; whole *= 2 {
			add("reverse", size, func(i int) int { return i/whole*whole + whole - 1 - i%whole })
		}
	}
	for n := 1; n < 32; n++ {
		add("extract", 1, func(i int) int { return i + n })
	}
	add("table", 1, func(i int) int { return i * 7 })
	add("table", 1, func(i int) int { return 15 - i })
	add("table", 1, func(i int) int { return (i*i + 3) % 16 })
	add("table", 2, func(i int) int { return i*5 + 2 })
	return all
}

// vectorModule returns a module with a function for each of the operations
// above, and their names. A function takes the places of two vectors in memory,
// from which it has every operand, and mixes the results.
func vectorModule() (wat string, names []string) {
	var b strings.Builder
	b.WriteString("(module (memory 1)\n")
	operands := map[string][]string{
		"v128": {"(local.get $a)", "(local.get $b)", "(local.get $c)"},
		"i32":  {"(local.get $n)", "(local.get $n)"}, "i64": {"(i64x2.extract_lane 1 (local.get $b))"},
		"f32": {"(f32x4.extract_lane 0 (local.get $b))"}, "f64": {"(f64x2.extract_lane 1 (local.get $b))"},
	}
	// Those that are constant, for the operand that is not the first.
	consts := map[string][]string{
		"v128": {"(v128.const i64x2 0x0102030405060708 0xf1e2d3c4b5a69788)", "(local.get $a)", "(v128.const i32x4 0x10001 0x10001 0x10001 0x10001)"},
		"i32":  {"(i32.const 0)", "(i32.const 1)", "(i32.const 7)", "(i32.const 8)", "(i32.const 15)", "(i32.const 31)", "(i32.const 35)", "(i32.const -1)"},
	}
	toBits := map[string]string{
		"i32": "(i64.extend_i32_u (local.get $i32))", "i64": "(local.get $i64)",
		"f32":  "(if (result i64) (f32.ne (local.get $f32) (local.get $f32)) (then (i64.const -1)) (else (i64.extend_i32_u (i32.reinterpret_f32 (local.get $f32)))))",
		"f64":  "(if (result i64) (f64.ne (local.get $f64) (local.get $f64)) (then (i64.const -1)) (else (i64.reinterpret_f64 (local.get $f64))))",
		"v128": "(i64.add (i64x2.extract_lane 0 (local.get $v128)) (i64.mul (i64x2.extract_lane 1 (local.get $v128)) (i64.const 7)))",
	}
	function := func(name, result string, body func(mix func(op string, operands ...string))) {
		fmt.Fprintf(&b, `(func (export "f%d") (param $x i32) (param $y i32) (result i64) (local $a v128) (local $b v128) (local $c v128) (local $n i32)
  (local $sum i64) (local $i32 i32) (local $i64 i64) (local $f32 f32) (local $f64 f64) (local $v128 v128)
  (local.set $a (v128.load (local.get $x))) (local.set $b (v128.load (local.get $y))) (local.set $c (v128.load offset=16 (local.get $y)))
  (local.set $n (i32.load (local.get $y)))
`, len(names))
		names = append(names, name)
		body(func(op string, operands ...string) {
			expr := "(" + op + " " + strings.Join(operands, " ") + ")"
			fmt.Fprintf(&b, "  (local.set $%s %s)\n", result, expr)
			// The sign and the payload of a NaN that an operation makes may be any.
			if shape, _, _ := strings.Cut(op, "."); result == "v128" && strings.HasPrefix(shape, "f") {
				fmt.Fprintf(&b, "  (local.set $v128 (v128.or (local.get $v128) (%s.ne (local.get $v128) (local.get $v128))))\n", shape)
			}
			fmt.Fprintf(&b, "  (local.set $sum (i64.add (i64.mul (local.get $sum) (i64.const 31)) %s))\n", toBits[result])
			if result == "i32" {
				fmt.Fprintf(&b, "  (if %s (then (local.set $sum (i64.add (local.get $sum) (i64.const 7)))))\n", expr)
			}
		})
		b.WriteString("  (local.get $sum))\n")
	}
	for _, ops := range vectorOps {
		types := strings.Split(ops.operand, ",")
		for name := range strings.FieldsSeq(ops.names) {
			function(name, ops.result, func(mix func(op string, operands ...string)) {
				var args []string
				for i, t := range types {
					args = append(args, operands[t][i])
				}
				mix(name, args...)
				if len(types) == 1 {
					return
				}
				for _, c := range consts[types[1]] {
					args[1] = c
					mix(name, args...)
					if types[1] == "v128" {
						args[0], args[1] = args[1], args[0]
						mix(name, args...)
						args[0] = operands["v128"][0]
					}
				}
			})
		}
	}
	for _, ops := range laneOps {
		types := strings.Split(ops.operand, ",")
		for name := range strings.FieldsSeq(ops.names) {
			function(name, ops.result, func(mix func(op string, operands ...string)) {
				args := []string{"(local.get $a)"}
				if len(types) > 1 {
					args = append(args, operands[types[1]][0])
				}
				for i := range ops.lanes {
					mix(fmt.Sprintf("%s %d", name, i), args...)
				}
			})
		}
	}
	// A value that is computed twice would be used twice.
	const fresh = "(local.tee $b (i8x16.add (local.get $b) (local.get $a)))"
	for _, sums := range vectorSums {
		for name := range strings.FieldsSeq(sums.names) {
			function("sum of "+name, "v128", func(mix func(op string, operands ...string)) {
				second := ""
				for _, ops := range vectorOps {
					if types := strings.Split(ops.operand, ","); len(types) > 1 && slices.Contains(strings.Fields(ops.names), name) {
						second = operands[types[1]][1]
					}
				}
				for _, second := range []string{second, map[bool]string{true: "(i32.const 3)", false: second}[strings.Contains(name, "shr")]} {
					value := "(" + name + " " + fresh + " " + second + ")"
					mix(sums.shape+".add", "(local.get $a)", value)
					mix(sums.shape+".add", value, "(local.get $a)")
					mix(sums.shape+".sub", "(local.get $a)", value)
					mix(sums.shape+".sub", value, "(local.get $a)")
				}
				fmt.Fprintf(&b, "  (local.set $c (%s (local.get $b) %s))\n", name, second) // used twice
				mix(sums.shape+".add", "(local.get $a)", "(local.get $c)")
				mix(sums.shape+".sub", "(local.get $c)", "(local.get $b)")
			})
		}
	}
	function("sums of dot products", "v128", func(mix func(op string, operands ...string)) {
		const dot, twice = "(i32x4.dot_i16x8_s (local.get $a) " + fresh + ")", "(i32x4.add (local.tee $c (i32x4.dot_i16x8_s (local.get $a) " + fresh + ")) (local.get $c))"
		mix("i32x4.add", dot, dot)
		mix("i32x4.add", "(i32x4.add "+dot+" (local.get $a))", dot)
		mix("i32x4.add", "(i32x4.add (local.get $a) "+dot+")", "(i32x4.add "+dot+" (i32x4.add "+dot+" "+fresh+"))")
		mix("i32x4.add", "(i32x4.sub (local.get $a) "+dot+")", dot)
		mix("i32x4.add", dot, twice)
		mix("i32x4.add", dot, "(i16x8.add "+dot+" "+dot+")")
		mix("i16x8.add", dot, dot)
	})
	function("absolute differences", "v128", func(mix func(op string, operands ...string)) {
		// both has the operation x on a and b, and y on these, or on b and a.
		both := func(op, x, y string) {
			mix(op, "("+x+" (local.get $a) "+fresh+")", "("+y+" (local.get $a) (local.get $b))")
			mix(op, "("+x+" (local.get $a) "+fresh+")", "("+y+" (local.get $b) (local.get $a))")
		}
		for _, shape := range []string{"i8x16", "i16x8", "i32x4"} {
			for _, sign := range []string{"_s", "_u"} {
				both(shape+".sub", shape+".max"+sign, shape+".min"+sign)
				both(shape+".sub", shape+".min"+sign, shape+".max"+sign)
				if shape != "i32x4" {
					both("v128.or", shape+".sub_sat"+sign, shape+".sub_sat"+sign)
				}
			}
			both(shape+".sub", shape+".max_s", shape+".min_u")
			both("i8x16.sub", shape+".max_u", shape+".min_u")
		}
		both("v128.or", "i8x16.sub_sat_u", "i16x8.sub_sat_u")
		both("i8x16.add", "i8x16.sub_sat_u", "i8x16.sub_sat_u")
	})
	patterns := shuffles()
	// Instructions can share what is a part of the work of each.
	for _, shapes := range [][2]string{{"i16x8", "i8x16"}, {"i32x4", "i16x8"}, {"i64x2", "i32x4"}} {
		for _, sign := range []string{"s", "u"} {
			name := func(op, half string) string {
				return shapes[0] + "." + op + "_" + half + "_" + shapes[1] + "_" + sign
			}
			function(name("extend", "both")+" and products", "v128", func(mix func(op string, operands ...string)) {
				for _, half := range []string{"low", "high"} {
					widened, product := "("+name("extend", half)+" (local.get $b))", "("+name("extmul", half)+" (local.get $a) (local.get $b))"
					mix(shapes[0]+".sub", "("+name("extmul", half)+" (local.get $a) "+fresh+")", widened)
					mix(shapes[0]+".sub", "("+name("extend", half)+" "+fresh+")", product)
					mix(shapes[0]+".sub", product, "("+name("extmul", half)+" (local.get $b) (local.get $a))")
					mix(name("extend", half), "("+name("extend", half)+" "+fresh+")")
					// Before and after a call, and in another block.
					fmt.Fprintf(&b, "  (local.set $c %s)\n  (memory.fill (i32.const 4096) (local.get $n) (i32.const 8))\n", widened)
					mix(shapes[0]+".add", product, "(local.get $c)")
					fmt.Fprintf(&b, "  (if (local.get $n) (then (local.set $b (v128.xor (local.get $c) %s))))\n", product)
				}
				mix(shapes[0]+".sub", "("+name("extmul", "low")+" (local.get $a) "+fresh+")", "("+name("extmul", "high")+" (local.get $a) (local.get $b))")
			})
		}
	}
	// The upper lanes of these do not count if only lower ones are read.
	for _, op := range []string{"i8x16.narrow_i16x8_s", "i8x16.narrow_i16x8_u", "i16x8.narrow_i32x4_s", "i16x8.narrow_i32x4_u"} {
		narrow := func(x, y string) string { return "(" + op + " " + x + " " + y + ")" }
		once := narrow(fresh, "(local.get $a)")
		function("lanes of "+op, "i64", func(mix func(op string, operands ...string)) {
			for lane := range 2 {
				mix(fmt.Sprintf("i64x2.extract_lane %d", lane), once)
			}
			for lane := range 4 {
				mix(fmt.Sprintf("i64.extend_i32_u (i32x4.extract_lane %d", lane), once+")")
				mix(fmt.Sprintf("i64.extend_i32_s (i8x16.extract_lane_s %d", 5*lane), narrow("(i16x8.narrow_i32x4_s "+fresh+" (local.get $a))", "(local.get $a)")+")")
			}
			fmt.Fprintf(&b, "  (local.set $c %s)\n", once)
			mix("i64.add", "(i64x2.extract_lane 0 (local.get $c))", "(i64.extend_i32_u (i32x4.extract_lane 1 (local.get $c)))")
			fmt.Fprintf(&b, "  (local.set $c %s)\n", once)
			mix("i64.add", "(i64x2.extract_lane 0 (local.get $c))", "(i64x2.extract_lane 1 (v128.not (local.get $c)))")
			fmt.Fprintf(&b, "  (local.set $c %s)\n  (if (local.get $n) (then (local.set $n (i32x4.extract_lane 3 (local.get $c)))))\n", once)
			mix("i64.add", "(i64x2.extract_lane 0 (local.get $c))", "(i64.extend_i32_u (local.get $n))")
		})
		function("shuffled lanes of "+op, "v128", func(mix func(op string, operands ...string)) {
			for _, kind := range slices.Sorted(maps.Keys(patterns)) {
				for _, p := range patterns[kind] {
					mix("i8x16.shuffle "+strings.Trim(fmt.Sprint(p), "[]"), once, narrow("(local.get $a)", "(local.get $b)"))
				}
			}
		})
	}
	// One instruction can move the lanes of a vector and widen them.
	function("widened lanes of shuffles", "v128", func(mix func(op string, operands ...string)) {
		for _, kind := range slices.Sorted(maps.Keys(patterns)) {
			p := patterns[kind][len(patterns[kind])-1]
			shuffle := "(i8x16.shuffle " + strings.Trim(fmt.Sprint(p), "[]") + " "
			x := shuffle + fresh + " (local.get $b))" // of one vector, as $b is the same by then
			for _, op := range []string{"i16x8.extend_%s_i8x16_u", "i32x4.extend_%s_i16x8_u", "i64x2.extend_%s_i32x4_u"} {
				low, high := fmt.Sprintf(op, "low"), fmt.Sprintf(op, "high")
				mix(low, x)
				mix(high, x)
				mix(low, shuffle+fresh+" (local.get $a))")
				fmt.Fprintf(&b, "  (local.set $c %s)\n", x)
				mix("v128.xor", "(local.get $c)", "(i8x16.sub ("+low+" (local.get $c)) ("+high+" (local.get $c)))")
			}
			mix("i16x8.extmul_low_i8x16_u", x, "(local.get $b)")
			mix("i16x8.extmul_high_i8x16_u", "(local.get $b)", x)
		}
	})
	// What counts of one is what counts of the lanes that the next one reads of it.
	function("lanes of lanes", "i64", func(mix func(op string, operands ...string)) {
		ops := []string{"i8x16.narrow_i16x8_s", "i16x8.narrow_i32x4_s"}
		for depth := 2; depth <= 4; depth++ {
			for order := range 1 << (2 * depth) { // for each of them which operation it is, and which operand the one before
				x := fresh
				for i := range depth {
					x = []string{"(" + ops[order>>i&1] + " " + x + " (local.get $b))", "(" + ops[order>>i&1] + " (local.get $b) " + x + ")"}[order>>(depth+i)&1]
				}
				mix("i64.extend_i32_u (i8x16.extract_lane_u 0", x+")")
				if depth < 4 {
					mix("i64.extend_i32_u (i8x16.extract_lane_u 5", x+")")
					mix("i64.extend_i32_u (i8x16.extract_lane_u 11", x+")")
				}
			}
		}
	})
	// Another instruction can multiply lanes that are known to have a small value.
	function("products of small lanes", "v128", func(mix func(op string, operands ...string)) {
		factors := []string{
			"(i32x4.extend_low_i16x8_s " + fresh + ")", "(i32x4.extend_high_i16x8_u " + fresh + ")",
			"(i32x4.extend_high_i16x8_u (i16x8.extend_low_i8x16_u " + fresh + "))", "(i32x4.extend_low_i16x8_s (i16x8.extend_high_i8x16_s " + fresh + "))",
			"(i32x4.extend_low_i16x8_u (i16x8.extend_low_i8x16_s " + fresh + "))", "(i32x4.extend_low_i16x8_u (i16x8.shr_u " + fresh + " (i32.const 1)))",
			"(v128.and " + fresh + " (v128.const i32x4 32767 1 0 32767))", "(v128.and (v128.const i32x4 32767 1 32768 0) " + fresh + ")",
			"(v128.and " + fresh + " (v128.const i32x4 3 -1 3 3))", "(v128.const i32x4 -32768 32767 0 -1)", "(v128.const i32x4 0 1 2 -32769)",
			"(i32x4.shr_u " + fresh + " (i32.const 17))", "(i32x4.shr_u " + fresh + " (i32.const 16))", "(i32x4.shr_u " + fresh + " (i32.const 64))",
			"(i32x4.shr_u " + fresh + " (i32.const 49))", "(i16x8.shr_u " + fresh + " (i32.const 15))",
			"(v128.load16x4_s (local.get $x))", "(v128.load16x4_u (local.get $y))",
			"(i32x4.extend_low_i16x8_u (v128.load8x8_s (local.get $x)))", "(i32x4.extend_low_i16x8_u (v128.load8x8_u (local.get $y)))",
			"(i32x4.splat (i32.load8_s (local.get $x)))", "(i32x4.splat (i32.load8_u (local.get $y)))",
			"(i32x4.splat (i32.load16_s (local.get $y)))", "(i32x4.splat (i32.load16_u (local.get $x)))",
			"(i32x4.splat (i32.extend8_s (local.get $n)))", "(i32x4.splat (i32.extend16_s (local.get $n)))", "(i32x4.splat (local.get $n))",
			"(i32x4.splat (i16x8.extract_lane_s 3 " + fresh + "))", "(i32x4.splat (i16x8.extract_lane_u 3 " + fresh + "))",
			"(i32x4.splat (i8x16.extract_lane_s 3 " + fresh + "))", "(i32x4.splat (i8x16.extract_lane_u 3 " + fresh + "))",
			"(i32x4.splat (i32.const 32767))", "(i32x4.splat (i32.const 32768))", "(i32x4.splat (i32.const -32768))",
		}
		for i, x := range factors {
			for _, y := range factors[i:] {
				mix("i32x4.mul", x, y)
			}
		}
	})
	function("constants", "v128", func(mix func(op string, operands ...string)) {
		c := func(lo, hi uint64) {
			mix("v128.xor", "(local.get $a)", fmt.Sprintf("(v128.const i64x2 %#x %#x)", lo, hi))
		}
		for _, k := range []uint64{0, 1, 0x5a, 0x80, 0xff} {
			for shift := 0; shift < 32; shift += 8 {
				// One byte of each lane of 32 bits, with zeros or ones in the others, in one
				// half and in both, and what differs from it in one bit.
				for _, x := range []uint64{k << shift, ^(k << shift) & math.MaxUint32, k<<shift | (1<<shift - 1)} {
					x |= x << 32
					c(x, x)
					c(x, 0)
					c(0, x)
					c(x, x^1)
					c(x^1<<40, x^1<<40)
				}
			}
			for _, x := range []uint64{k<<8 | k, k, k << 8, ^k & 0xffff, 0x1200 | k} {
				x *= 0x0001000100010001
				c(x, x)
			}
		}
		c(0xff00ffff000000ff, 0xff00ffff000000ff)
		c(0xff00ffff000000fe, 0xff00ffff000000fe)
		for _, f := range []float64{0, 1, -1, 0.125, -31, 31, 32, 0.1, math.Inf(-1)} {
			bits32, bits64 := uint64(math.Float32bits(float32(f))), math.Float64bits(f)
			c(bits32<<32|bits32, bits32<<32|bits32)
			c(bits64, bits64)
			text := strings.ToLower(strconv.FormatFloat(f, 'g', -1, 64))
			mix("f32x4.add", "(local.get $a)", "(f32x4.splat (f32.add (f32x4.extract_lane 1 (local.get $a)) (f32.const "+text+")))")
			mix("f64x2.add", "(local.get $a)", "(f64x2.splat (f64.add (f64x2.extract_lane 1 (local.get $a)) (f64.const "+text+")))")
		}
	})
	for _, kind := range slices.Sorted(maps.Keys(patterns)) {
		function("shuffle "+kind, "v128", func(mix func(op string, operands ...string)) {
			for _, p := range patterns[kind] {
				op := "i8x16.shuffle " + strings.Trim(fmt.Sprint(p), "[]")
				mix(op, "(local.get $a)", "(local.get $b)")
				mix(op, "(local.get $a)", "(local.get $a)")
			}
		})
	}
	b.WriteString(`(func (export "set") (param i32 i64 i64) (i64.store (local.get 0) (local.get 1)) (i64.store offset=8 (local.get 0) (local.get 2))))`)
	return b.String(), names
}

// memoryModule returns a module with a function for each load and store of wasm
// for which there is assembly, and a far offset and a near one, whose number it
// returns, too. A function copies what is at an address. An address is an i32 or an
// i64.
func memoryModule(address string) (wat string, n int) {
	var b strings.Builder
	b.WriteString(`(module (memory ADDR 260 300)
  (func (export "sum") (result i64) (local $i ADDR) (local $sum i64)
    (loop $again
      (local.set $sum (i64.add (i64.mul (local.get $sum) (i64.const 31)) (i64.load (local.get $i))))
      (br_if $again (ADDR.lt_u (local.tee $i (ADDR.add (local.get $i) (ADDR.const 8))) (ADDR.const 17039360))))
    (local.get $sum))
  (data (ADDR.const 32) "\80\81\82\83\84\85\86\87\88\89\8a\8b\8c\8d\8e\8f\f0\f1\f2\f3\f4\f5\f6\f7\f8\f9\fa\fb\fc\fd\fe\ff")
  (data (ADDR.const 16777249) "\90\91\92\93\94\95\96\97\98\99\9a\9b\9c\9d\9e\9f\f0\f1\f2\f3\f4\f5\f6\f7\f8\f9\fa\fb\fc\fd\fe\ff")
`)
	// add adds the functions for a load, with the lane that follows the offset and
	// another operand, and for a store.
	add := func(load, lane, operand, store, storeLane string) {
		for _, off := range []string{"", "offset=3", "offset=48", "offset=4096", "offset=1052720", "offset=16777217", "offset=4294967295"} {
			fmt.Fprintf(&b, "  (func (export \"f%d\") (param ADDR ADDR) (v128.store (ADDR.const 64) (v128.not (v128.const i64x2 1 2)))\n", n)
			fmt.Fprintf(&b, "    (%s %s (local.get 1) (%s %s %s (local.get 0) %s))\n", store, storeLane, load, off, lane, operand)
			fmt.Fprintf(&b, "    (%s %s %s (local.get 1) (%s %s (local.get 0) %s)))\n", store, off, storeLane, load, lane, operand)
			n++
		}
	}
	// What is stored is zero, or only a part of it is.
	for _, store := range []string{
		"i32.store8 X (i32.const 0)", "i32.store16 X (i32.const 0)", "i32.store X (i32.const 0)", "i64.store X (i64.const 0)", "i64.store8 X (i64.const 256)",
		"f32.store X (f32.const 0)", "f64.store X (f64.const 0)", "f32.store X (f32.const -0)", "f64.store X (f64.const -0)", "v128.store X (v128.const i64x2 0 0)",
		"i32.store8 X (i32.wrap_i64 (i64.load (ADDR.const 64)))", "i32.store X (i32.wrap_i64 (i64.load (ADDR.const 64)))",
	} {
		fmt.Fprintf(&b, "  (func (export \"f%d\") (param ADDR ADDR) (v128.store (ADDR.const 64) (v128.not (v128.const i64x2 1 2)))\n", n)
		for _, off := range []string{"", "offset=32", "offset=8195"} {
			fmt.Fprintf(&b, "    (%s)\n", strings.Replace(store, "X", off+" (local.get 1)", 1))
		}
		fmt.Fprintf(&b, "    (%s))\n", strings.Replace(store, "X", "offset=16777216 (ADDR.const 48)", 1))
		n++
	}
	// The lowest lanes, of a vector that has nothing but zeros there, and of one that
	// is narrowed for them.
	fmt.Fprintf(&b, "  (func (export \"f%d\") (param ADDR ADDR) (v128.store (ADDR.const 64) (v128.not (v128.const i64x2 1 2)))\n", n)
	for i, size := range []string{"8", "16", "32", "64"} {
		for j, what := range []string{"(v128.const i64x2 0 5)", "(i8x16.narrow_i16x8_u (i16x8.narrow_i32x4_s (v128.load offset=5 (local.get 0)) (v128.load (local.get 0))) (v128.load (local.get 0)))"} {
			fmt.Fprintf(&b, "    (v128.store%s_lane offset=%d 0 (local.get 1) %s)\n", size, 64*i+32*j, what)
			fmt.Fprintf(&b, "    (v128.store%s_lane offset=%d 0 (ADDR.const 48) %s)\n", size, 16777216+64*i+32*j, what)
		}
	}
	b.WriteString("  )\n")
	n++
	// What nothing reads the lanes of is loaded all the same, as that can trap.
	b.WriteString("  (global $lane (mut i64) (i64.const 7))\n")
	for _, unread := range []string{
		"(i32x4.splat (i32.load (local.get 0)))", "(i64x2.splat (i64.load offset=16777216 (local.get 0)))", "(f32x4.splat (f32.load offset=3 (local.get 0)))",
		"(i16x8.replace_lane 3 (i64x2.splat (global.get $lane)) (i32.load8_u (local.get 0)))", "(v128.load8x8_s (local.get 0))",
	} {
		for _, op := range []string{"i8x16.narrow_i16x8_s", "i8x16.shuffle 9 8 7 6 5 4 3 2 1 0 1 2 3 4 5 6"} {
			fmt.Fprintf(&b, "  (func (export \"f%d\") (param ADDR ADDR) (global.set $lane (i64x2.extract_lane 0 (%s (i64x2.splat (global.get $lane)) %s))))\n", n, op, unread)
			n++
		}
	}
	// Places near each other, before and after a call, and constant ones.
	b.WriteString(`  (func $touch (param $depth i32) (v128.store offset=80 (ADDR.const 0) (v128.const i64x2 5 6)) (if (local.get $depth) (then (call $touch (i32.sub (local.get $depth) (i32.const 1))))))` + "\n")
	fmt.Fprintf(&b, `  (func (export "f%d") (param $from ADDR) (param $to ADDR) (local $v v128)
    (local.set $v (i8x16.add (v128.load offset=1052688 (local.get $from)) (v128.load offset=1052704 (local.get $from))))
    (i32.store offset=70000 (local.get $to) (i32.load offset=70004 (local.get $from)))
    (i64.store offset=70008 (local.get $to) (i64.load offset=16777249 (ADDR.const 0)))
    (call $touch (i32.const 2))
    (local.set $v (i8x16.add (local.get $v) (v128.load offset=1052720 (local.get $from))))
    (v128.store offset=16777300 (ADDR.const 7) (v128.load8_splat offset=70001 (local.get $to)))
    (v128.store offset=70016 (local.get $to) (i8x16.add (local.get $v) (v128.load32_splat offset=40 (ADDR.const 65536)))))
`, n)
	n++
	// Constants that are added to an address, and small ones to one near the last.
	fmt.Fprintf(&b, `  (func (export "f%d") (param $from ADDR) (param $to ADDR) (local $v v128)
    (local.set $v (v128.load offset=8 (ADDR.add (ADDR.add (local.get $from) (ADDR.const 24)) (ADDR.const 16))))
    (local.set $v (i8x16.add (local.get $v) (v128.load8_splat offset=3 (ADDR.add (local.get $from) (ADDR.const 5)))))
    (local.set $v (i8x16.add (local.get $v) (v128.load32_zero (ADDR.add (local.get $from) (ADDR.const -12)))))
    (i64.store16 (ADDR.add (local.get $to) (ADDR.const 4098)) (i64.load (ADDR.add (ADDR.const 1048576) (local.get $from))))
    (v128.store (ADDR.add (local.get $to) (ADDR.const 1000000)) (local.get $v)))
`, n)
	n++
	for load, store := range map[string]string{
		"i32.load8_s": "i32.store", "i32.load8_u": "i32.store8", "i32.load16_s": "i32.store", "i32.load16_u": "i32.store16", "i32.load": "i32.store",
		"i64.load8_s": "i64.store", "i64.load8_u": "i64.store8", "i64.load16_s": "i64.store", "i64.load16_u": "i64.store16",
		"i64.load32_s": "i64.store", "i64.load32_u": "i64.store32", "i64.load": "i64.store", "f32.load": "f32.store", "f64.load": "f64.store", "v128.load": "v128.store",
		"v128.load8x8_s": "v128.store", "v128.load8x8_u": "v128.store", "v128.load16x4_s": "v128.store", "v128.load16x4_u": "v128.store",
		"v128.load32x2_s": "v128.store", "v128.load32x2_u": "v128.store", "v128.load32_zero": "v128.store", "v128.load64_zero": "v128.store",
		"v128.load8_splat": "v128.store", "v128.load16_splat": "v128.store", "v128.load32_splat": "v128.store", "v128.load64_splat": "v128.store",
	} {
		add(load, "", "", store, "")
	}
	for _, size := range []int{8, 16, 32, 64} {
		for _, lane := range slices.Compact([]int{0, 1, 128/size - 1}) {
			i := strconv.Itoa(lane)
			add(fmt.Sprintf("v128.load%d_lane", size), i, "(v128.load (ADDR.const 64))", "v128.store", "")
			add("v128.load", "", "", fmt.Sprintf("v128.store%d_lane", size), i)
		}
	}
	b.WriteString(")")
	return strings.ReplaceAll(b.String(), "ADDR", address), n
}

// manyLocals is a function with so many values on the stack that an instruction
// does not reach all from the stack pointer. Those of a loop begin as constants.
func manyLocals() string {
	var locals, start, loop, sum strings.Builder
	sum.WriteString("(i64.const 0)")
	add := func(name, typ, first, value string) {
		fmt.Fprintf(&locals, "(local %s %s)", name, typ)
		fmt.Fprintf(&start, "(local.set %s %s)\n", name, first)
		fmt.Fprintf(&sum, "(i64.add (i64.mul (i64.const 31)) (%s (local.get %s)))\n", value, name)
	}
	for i := range 2200 {
		add(fmt.Sprintf("$v%d", i), "i64", fmt.Sprintf("(i64.load offset=%d (i32.const 0))", 8*i), "i64.popcnt")
	}
	for i := range 40 {
		name := fmt.Sprintf("$i%d", i)
		add(name, "i32", fmt.Sprintf("(i32.const %d)", i+2), "i64.extend_i32_u")
		fmt.Fprintf(&loop, "(local.set %s (i32.mul (local.get %s) (local.get $n)))\n", name, name)
		name = fmt.Sprintf("$l%d", i)
		add(name, "i64", fmt.Sprintf("(i64.const %d)", 3*i), "i64.popcnt")
		fmt.Fprintf(&loop, "(local.set %s (i64.sub (i64.extend_i32_u (local.get $n)) (local.get %s)))\n", name, name)
	}
	return fmt.Sprintf(`(func (export "manyLocals") (param $n i32) (result i64) %s
    %s
    (loop $again
      %s
      (br_if $again (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (v128.store (i32.const 0) (v128.not (v128.load (i32.const 0))))
    %s)`, &locals, &start, &loop, &sum)
}

// farVectors returns functions with vectors among the parameters, the results and
// the globals that are far from the start of these, and of which some are no
// multiple of 16 bytes from it.
func farVectors() string {
	return fmt.Sprintf(`%s
  (global $farA (mut v128) (v128.const i64x2 1 2))
  (global i64 (i64.const 0))
  (global $farB (mut v128) (v128.const i64x2 3 4))
  (func $far (param $n i64) (param %s) (param $v v128) (result v128)
    (global.set $farA (i64x2.add (global.get $farA) (local.get $v)))
    (global.set $farB (i64x2.sub (global.get $farB) (local.get $v)))
    (v128.store (i32.const 0) (local.get $v))
    (if (result v128) (i64.eqz (local.get $n))
      (then (local.get $v))
      (else (i64x2.add (local.get $v)
        (call $far (i64.sub (local.get $n) (i64.const 1)) %s (v128.not (local.get $v)))))))
  (func (export "farVectors") (param $n i64) (result i64) (local $v v128)
    (local.set $v (call $far (local.get $n) %s (i64x2.splat (local.get $n))))
    (local.set $v (v128.xor (local.get $v) (i64x2.add (global.get $farA) (i64x2.shl (global.get $farB) (i32.const 20)))))
    (v128.store (i32.const 16) (local.get $v))
    (i64.sub (i64x2.extract_lane 0 (local.get $v)) (i64x2.extract_lane 1 (local.get $v))))`,
		strings.Repeat("(global i64 (i64.const 0))", 600), strings.Repeat("i64 ", 36),
		strings.Repeat("(local.get $n)", 36), strings.Repeat("(local.get $n)", 36))
}

// controlWat has functions whose control flow, calls and globals have all that
// assembly of their own can have, and two that have none.
var controlWat = `(module
  (import "env" "shared" (global $shared (mut i64)))
  (import "env" "fixed" (global $fixed f64))
  (memory 1)
  (global $i32 (mut i32) (i32.const 5))
  (global $i64 (mut i64) (i64.const 6))
  (global $f32 (mut f32) (f32.const 7.5))
  (global $f64 (mut f64) (f64.const 8.5))
  (global $v128 (mut v128) (v128.const i64x2 9 10))

  ;; The assembly of the last two comes from their Go bodies: one has a reference,
  ;; the other only moves a vector.
  (func $several (export "several") (param $x i32) (result i32 i32)
    (v128.store (i32.const 0) (v128.not (v128.load (i32.const 0))))
    (local.get $x) (i32.load (i32.const 0)))
  (func $callSeveral (param $x i32) (result i32)
    (i32.sub (call $several (local.get $x))))
  (func (export "difference") (param $x i32) (result i32)
    (v128.store (i32.const 0) (v128.not (v128.load (i32.const 0))))
    (call $callSeveral (local.get $x)))
  (func (export "isNull") (param $x externref) (result i32)
    (v128.store (i32.const 0) (v128.not (v128.load (i32.const 0))))
    (ref.is_null (local.get $x)))
  (func (export "copy") (param $x i32)
    (v128.store (local.get $x) (v128.load (i32.const 0))))

  ;; Two loops in each other, with values that change places, and more of them
  ;; than there are registers.
  (func (export "loops") (param $n i32) (param $x i64) (result i64)
    (local $i i32) (local $j i32) (local $a v128) (local $b v128) (local $t v128)
    (local $v0 i64) (local $v1 i64) (local $v2 i64) (local $v3 i64) (local $v4 i64) (local $v5 i64) (local $v6 i64) (local $v7 i64)
    (local $v8 i64) (local $v9 i64) (local $v10 i64) (local $v11 i64) (local $v12 i64) (local $v13 i64) (local $v14 i64) (local $v15 i64)
    (local $v16 i64) (local $v17 i64) (local $v18 i64) (local $v19 i64) (local $v20 i64) (local $v21 i64) (local $v22 i64) (local $v23 i64)
    (local $v24 i64) (local $v25 i64) (local $v26 i64) (local $v27 i64)
    (local.set $a (v128.const i64x2 0x0123456789abcdef 0xfedcba9876543210))
    (local.set $b (v128.const i64x2 0x5555555555555555 0x3333333333333333))
    (local.set $v0 (local.get $x))
    (local.set $v1 (i64.const 1)) (local.set $v9 (i64.const 9)) (local.set $v20 (i64.const 20))
    (loop $outer
      (local.set $j (i32.const 0))
      (loop $inner
        (local.set $t (v128.xor (local.get $a) (local.get $b)))
        (local.set $a (local.get $b)) (local.set $b (local.get $t))
        (local.set $x (local.get $v0))
        (local.set $v0 (i64.add (local.get $v1) (i64.extend_i32_u (local.get $j)))) (local.set $v1 (local.get $v2)) (local.set $v2 (local.get $v3))
        (local.set $v3 (local.get $v4)) (local.set $v4 (local.get $v5)) (local.set $v5 (local.get $v6)) (local.set $v6 (local.get $v7))
        (local.set $v7 (local.get $v8)) (local.set $v8 (local.get $v9)) (local.set $v9 (local.get $v10)) (local.set $v10 (local.get $v11))
        (local.set $v11 (local.get $v12)) (local.set $v12 (local.get $v13)) (local.set $v13 (local.get $v14)) (local.set $v14 (local.get $v15))
        (local.set $v15 (local.get $v16)) (local.set $v16 (local.get $v17)) (local.set $v17 (local.get $v18)) (local.set $v18 (local.get $v19))
        (local.set $v19 (local.get $v20)) (local.set $v20 (local.get $v21)) (local.set $v21 (local.get $v22)) (local.set $v22 (local.get $v23))
        (local.set $v23 (local.get $v24)) (local.set $v24 (local.get $v25)) (local.set $v25 (local.get $v26)) (local.set $v26 (local.get $v27))
        (local.set $v27 (i64.xor (local.get $x) (i64.mul (local.get $v13) (i64.const 3))))
        (br_if $inner (i32.lt_u (local.tee $j (i32.add (local.get $j) (i32.const 1))) (i32.const 37))))
      (if (i32.and (local.get $i) (i32.const 1)) (then (local.set $v5 (i64.rotl (local.get $v5) (i64.const 5)))) (else (local.set $v6 (local.get $v5))))
      (br_if $outer (i32.lt_u (local.tee $i (i32.add (local.get $i) (i32.const 1))) (local.get $n))))
    (v128.store (i32.const 16) (v128.or (v128.and (local.get $a) (local.get $b)) (v128.andnot (local.get $b) (local.get $a))))
    (v128.store (i32.const 32) (v128.bitselect (local.get $a) (local.get $b) (v128.const i64x2 0xff00ff00ff00ff00 0xffff)))
    (i64.add (i64.add (i64.add (i64.load (i32.const 16)) (i64.load (i32.const 24))) (i64.add (i64.load (i32.const 32)) (i64.load (i32.const 40))))
      (i64.add (i64.add (local.get $v0) (i64.mul (local.get $v7) (local.get $v9))) (i64.add (local.get $v21) (local.get $v27)))))

  ;; A call of every kind of argument, with values that live on. The body of a
  ;; callee replaces the call, but the calls in that body stay.
  (func $callMixed (param i32 v128 f32 i64 f64 i32) (result v128)
    (v128.not (call $mixed (local.get 0) (local.get 1) (local.get 2) (local.get 3) (local.get 4) (local.get 5))))
  (func $callLess (param f32 f64) (result f32) (call $less (local.get 0) (local.get 1)))
  (func $callNothing (call $nothing))
  (func $callGrow (param i32) (result i32) (call $grow (local.get 0)))
  (func $mixed (export "mixed") (param $a i32) (param $b v128) (param $c f32) (param $d i64) (param $e f64) (param $f i32) (result v128)
    (v128.store (i32.const 48) (local.get $b))
    (i64.store (i32.const 48) (i64.add (local.get $d) (i64.load (i32.const 48))))
    (f64.store (i32.const 56) (f64.add (local.get $e) (f64.promote_f32 (local.get $c))))
    (i32.store8 (i32.const 50) (i32.sub (local.get $a) (local.get $f)))
    (v128.xor (v128.load (i32.const 48)) (local.get $b)))
  (func $less (param $a f32) (param $b f64) (result f32) (f32.sub (local.get $a) (f32.demote_f64 (local.get $b))))
  (func $nothing (v128.store (i32.const 0) (v128.not (v128.const i64x2 0 2))))
  (func (export "calls") (param $x i32) (param $y f64) (result i64) (local $v v128) (local $f f32)
    (local.set $v (v128.load (i32.const 64)))
    (local.set $f (f32.convert_i32_s (local.get $x)))
    (local.set $v (v128.xor (local.get $v) (call $callMixed (local.get $x) (local.get $v) (local.get $f) (i64.const 77) (local.get $y) (i32.const 9))))
    (call $callNothing)
    (drop (call $callLess (local.get $f) (local.get $y)))
    (local.set $f (f32.add (local.get $f) (call $callLess (local.get $f) (local.get $y))))
    (v128.store (i32.const 64) (call $callMixed (i32.const 1) (local.get $v) (local.get $f) (i64.const 78) (local.get $y) (local.get $x)))
    (i64.add (i64.load (i32.const 64)) (i64.load (i32.const 72))))

  ;; Calls that need a larger stack now and then, which loses the registers.
  (func $deep (export "deep") (param $n i32) (param $a i64) (param $b f32) (param $c f64) (param $v v128) (result i64)
    (v128.store (i32.const 64) (i32x4.add (local.get $v) (i32x4.splat (local.get $n))))
    (i64.add
      (i64.mul (local.get $a) (i64.extend_i32_u (local.get $n)))
      (if (result i64) (local.get $n)
        (then (call $deep (i32.sub (local.get $n) (i32.const 1)) (i64.add (local.get $a) (i64.load (i32.const 72)))
          (f32.add (local.get $b) (f32.const 1)) (f64.sub (local.get $c) (f64.const 0.5)) (v128.load (i32.const 64))))
        (else (i64.add (i64.trunc_sat_f32_s (local.get $b)) (i64.trunc_sat_f64_s (local.get $c)))))))

  (func (export "globals") (param $x i32) (result i64)
    (global.set $i32 (i32.add (global.get $i32) (local.get $x)))
    (global.set $i64 (i64.add (global.get $i64) (i64.extend_i32_s (global.get $i32))))
    (global.set $f32 (f32.add (global.get $f32) (f32.convert_i32_s (local.get $x))))
    (global.set $f64 (f64.add (f64.add (global.get $f64) (global.get $fixed)) (f64.promote_f32 (global.get $f32))))
    (v128.store (i32.const 80) (global.get $v128))
    (global.set $v128 (v128.not (v128.load (i32.const 72))))
    (global.set $shared (i64.add (global.get $shared) (i64.load (i32.const 80))))
    (i64.add (global.get $shared) (i64.add (i64.reinterpret_f64 (global.get $f64)) (i64.add (i64.load (i32.const 88)) (global.get $i64)))))

  ;; The memory moves while it grows, and what is copied may overlap.
  (func $grow (param i32) (result i32) (memory.grow (local.get 0)))
  (func (export "bulk") (param $to i32) (param $from i32) (param $n i32) (result i64) (local $v v128)
    (local.set $v (v128.load (i32.const 64)))
    (memory.fill (local.get $to) (local.get $n) (i32.const 21))
    (memory.copy (local.get $to) (local.get $from) (local.get $n))
    (drop (call $callGrow (i32.const 1)))
    (v128.store (i32.const 96) (v128.xor (local.get $v) (v128.load (local.get $to))))
    (i64.add (i64.load (i32.const 96)) (i64.load (i32.const 104))))

  ;; Conditions as arguments: each is an i32 there.
  (type $ofConditions (func (param i32 i32 i32) (result i32)))
  (table funcref (elem $digits))
  (func $digits (type $ofConditions)
    (i32.add (i32.mul (local.get 0) (i32.const 100)) (i32.add (i32.mul (local.get 1) (i32.const 10)) (local.get 2))))
  (func (export "conditions") (param $x i32) (result i32)
    (v128.store (i32.const 0) (v128.not (v128.load (i32.const 0))))
    (memory.fill (i32.const 112) (i32.eqz (local.get $x)) (i32.const 2))
    (i32.add (i32.mul (i32.load (i32.const 112)) (i32.const 1000))
      (call_indirect (type $ofConditions) (i32.lt_s (local.get $x) (i32.const 3)) (i32.eq (local.get $x) (i32.const 2)) (i32.const 7) (i32.const 0))))

  (func (export "trap") (param $x i32) (param $y i64) (result i64)
    (v128.store (i32.const 0) (v128.not (v128.const i64x2 5 6)))
    (if (i32.eq (local.get $x) (i32.const 3)) (then (unreachable)))
    (if (i32.eqz (local.get $x)) (then (return (i64.div_s (i64.const 0x8000000000000000) (local.get $y)))))
    (i64.rem_s (i64.load (i32.const 8)) (local.get $y)))

  ;; Loops without an instruction, and one that only an edge leads to.
  (func (export "empty") (param $x i32) (result i32)
    (v128.store (i32.const 0) (v128.not (v128.const i64x2 7 8)))
    (if (i32.gt_s (local.get $x) (i32.const 1000)) (then (loop $forever (br $forever))))
    (block $a (block $b (br_if $a (local.get $x)) (br $b)) (local.set $x (i32.const 12)))
    (local.get $x))

  ;; Tables whose cases all lead to the same block, of a few cases, and of more
  ;; than an immediate counts, of which some lead to the start of the loop and some
  ;; to where the others do.
  (func (export "sameTarget") (param $x i32) (result i32)
    (block $a (br_table $a $a $a (local.get $x)))
    (block $a (br_table $a (local.get $x)))
    (v128.store (i32.const 0) (v128.not (v128.load (i32.const 16))))
    (i32.load (i32.const 0)))
  ;; Values that are chosen by a condition, where the control flow also comes from
  ;; elsewhere, and at the end of a loop, where two values change places.
  (func (export "choices") (param $x i32) (result i32) (local $v i32) (local $u i32) (local $t i32) (local $w v128)
    (local.set $w (v128.not (v128.load (i32.const 0))))
    (block $out
      (local.set $v (i32.const 10))
      (br_if $out (i32.eq (local.get $x) (i32.const 1)))
      (v128.store (i32.const 0) (local.get $w))
      (local.set $v (i32.const 20))
      (br_if $out (i32.eq (local.get $x) (i32.const 2)))
      (v128.store (i32.const 16) (local.get $w))
      (if (i32.and (local.get $x) (i32.const 4)) (then (local.set $v (local.get $x)))))
    (local.set $u (i32.const 3))
    (block $done
      (loop $again
        (br_if $done (i32.eqz (local.get $x)))
        (local.set $x (i32.shr_u (local.get $x) (i32.const 1)))
        (local.set $w (i8x16.add (local.get $w) (local.get $w)))
        (if (i32.and (local.get $x) (i32.const 1)) (then
          (local.set $t (local.get $u))
          (local.set $u (local.get $v))
          (local.set $v (local.get $t))))
        (br $again)))
    (i32.add (i32.sub (i32.mul (local.get $v) (i32.const 100)) (local.get $u)) (i32.add (i32x4.extract_lane 0 (local.get $w)) (i32.load (i32.const 0)))))
  (func (export "table") (param $x i32) (result i32) (local $v v128)
    (local.set $v (v128.not (v128.load (i32.const 0))))
    (block $d (block $c (block $b (block $a
      (br_table $a $b $c $d (local.get $x)))
      (return (i32.const 1)))
      (v128.store (i32.const 0) (local.get $v))
      (return (i32.load (i32.const 0))))
      (local.set $x (i32.const 3)))
    (i32.add (local.get $x) (i32.const 100)))
  (func (export "cases") (param $x i32) (result i32) (local $sum i32) (local $v v128)
    (local.set $v (v128.load (i32.const 0)))
    (block $out
      (loop $again
        (local.set $v (i32x4.add (i32x4.mul (local.get $v) (v128.const i32x4 3 5 7 9)) (i32x4.splat (local.get $x))))
        (block $e (block $d (block $c (block $b (block $a
          (br_table $a $b $c $again $d $e $a $c $b $again $out
            (local.tee $x (i32.sub (local.get $x) (i32.const 1)))))
          (local.set $sum (i32.add (local.get $sum) (i32.const 1))) (br $again))
          (local.set $sum (i32.mul (local.get $sum) (i32.const 3))) (br $again))
          (local.set $sum (i32.xor (local.get $sum) (i32.const 0x55))) (br $again))
          (local.set $sum (i32.shl (local.get $sum) (i32.const 2))) (br $again))
        (local.set $sum (i32.sub (local.get $sum) (i32.const 7)))
        (br $again)))
    (i32.add (local.get $sum) (i32x4.extract_lane 0 (local.get $v))))
  (func (export "wideTable") (param $x i32) (result i64) (local $v v128) (local $sum i64)
    (loop $again
      (local.set $v (v128.not (local.get $v)))
      (block $d (block $b (block $a
        (br_table ` + strings.Repeat("$a $b $d $again ", 1250) + `$d (local.tee $x (i32.add (local.get $x) (i32.const 833)))))
        (local.set $sum (i64.add (local.get $sum) (i64.const 1)))
        (br $again))
        (local.set $sum (i64.mul (local.get $sum) (i64.const 3))))
      (br_if $again (i32.lt_u (local.get $x) (i32.const 6000))))
    (v128.store (i32.const 0) (local.get $v))
    (i64.xor (local.get $sum) (i64.load (i32.const 0))))

  ` + manyLocals() + `)`

// requireVectorAsm requires that the assembly has want functions that compute
// with vectors and are not made from their Go bodies. An output has the assembly
// for the architecture of the test only (TestMain).
func requireVectorAsm(t *testing.T, want int, outputs ...map[string]string) {
	t.Helper()
	requireVectorAsmOf(t, map[string]int{"amd64": want, "arm64": want}, outputs...)
}

// ownAssembly returns the names of the functions in asm that compute with vectors
// and are not made from their Go bodies, as far as they read the memory.
func ownAssembly(asm string) (names []string) {
	for f := range strings.SplitSeq(asm, "TEXT ") {
		if strings.Contains(f, "const_wasm2goAtM(") {
			name, _, _ := strings.Cut(f, "(")
			names = append(names, name)
		}
	}
	return names
}

// requireVectorAsmOf is requireVectorAsm with a number for each architecture.
func requireVectorAsmOf(t *testing.T, wanted map[string]int, outputs ...map[string]string) {
	t.Helper()
	for _, asm := range outputs {
		for arch, want := range wanted {
			file := arch + ".s"
			if asm[file] == "" && arch != runtime.GOARCH {
				continue
			}
			if got := ownAssembly(asm[file]); len(got) != want {
				t.Errorf("%s: %d functions have assembly of their own, not %d: %s", file, len(got), want, got)
			}
		}
	}
}

// TestVectorAsmVet builds the assembly for both architectures, whichever the
// host has, and requires that the names, offsets and sizes of the arguments in it
// are those of the Go declarations.
func TestVectorAsmVet(t *testing.T) {
	type program struct {
		name, dir string
		asm       map[string]string
		asmflags  string // for amd64
	}
	var programs []program
	func() {
		defer gcasm.SetArchs("amd64", "arm64")()
		operations, operationNames := vectorModule()
		scalars, scalarNames := scalarModule()
		for _, module := range []struct {
			name, wat string
			vectorAsm int // functions
			asmflags  string
		}{
			// As for a plugin, in which an access to what is global changes R15.
			{"control", strings.TrimSuffix(controlWat, ")") + farVectors() + ")", 23, "-dynlink"},
			{"operations", operations, len(operationNames), ""},
			{"scalars", scalars, len(scalarNames), ""},
		} {
			dir, asm := writeProgram(t, testfixture.WasmOf(t, module.wat), transpile.Options{}, false, "package main\n\nfunc main() {}\n")
			if asm["amd64.s"] == "" || asm["arm64.s"] == "" {
				t.Fatalf("%s: there is no assembly for one of the architectures", module.name)
			}
			requireVectorAsm(t, module.vectorAsm, asm)
			programs = append(programs, program{module.name, dir, asm, module.asmflags})
		}
	}()
	t.Parallel()
	for _, p := range programs {
		t.Run(p.name, func(t *testing.T) {
			t.Parallel()
			requireVettedAsm(t, filepath.Join(p.dir, "pkg"), "amd64", p.asm["amd64.s"], p.asmflags)
			requireVettedAsm(t, filepath.Join(p.dir, "pkg"), "arm64", p.asm["arm64.s"], "")
		})
	}
}

// requireVettedAsm requires that the assembly asm of the package in dir builds
// with these flags, and that go vet finds nothing in it. go vet looks neither into
// macros nor past the first instruction of a line, so the assembly is spelled out
// for it.
func requireVettedAsm(t *testing.T, dir, arch, asm, asmflags string) {
	t.Helper()
	text := "//go:build " + arch + "\n\n#include \"textflag.h\"\n#include \"funcdata.h\"\n#include \"go_asm.h\"\n" + strings.ReplaceAll(asm, ";", "\n")
	if err := os.WriteFile(filepath.Join(dir, arch+".s"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "GOARCH="+arch)
	cmd := exec.Command("go", "vet", "-asmdecl", ".")
	cmd.Dir, cmd.Env = dir, env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%s: %v\n%s", arch, err, out)
	}

	cmd = exec.Command("go", "build", "-asmflags=-S "+asmflags, ".")
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", arch, err, out)
	}
	if arch != "arm64" {
		return // no other assembler makes pools
	}
	// In a large function, the assembler could put a pool of constants between the
	// jumps of a table. In others it is at the end: words after the last
	// instruction.
	name, last := "", map[string]string{}
	for line := range strings.SplitSeq(string(out), "\n") {
		if f, _, ok := strings.Cut(line, " STEXT "); ok {
			name = f
		} else if _, in, ok := strings.Cut(line, "arm64.s:"); ok {
			last[name] = in
		}
	}
	for name, in := range last {
		if strings.Contains(in, "WORD") {
			t.Errorf("%s has a pool of constants", name)
		}
	}
	if want := strings.Count(text, "TEXT ·"); len(last) != want {
		t.Errorf("the listing has %d functions, not %d", len(last), want)
	}
}

// TestVectorAsmScalarOperations runs each operation on integers and floats in a
// function that computes with vectors, too.
func TestVectorAsmScalarOperations(t *testing.T) {
	wat, names := scalarModule()
	requireSameScalars(t, wat, names)
}

// TestVectorAsmCombinedOperations runs operations that one instruction can do
// together, and what depends on conditions.
func TestVectorAsmCombinedOperations(t *testing.T) {
	wat, names := combinedModule()
	requireSameScalars(t, wat, names)
}

// requireSameScalars requires that the functions of a module, which take two
// integers, have assembly of their own and the same results with and without it.
func requireSameScalars(t *testing.T, wat string, names []string) {
	t.Helper()
	var calls strings.Builder
	for i, name := range names {
		fmt.Fprintf(&calls, "\trun(%q, func(x, y int64) int64 { return $CALL{F%d}(x, y) })\n", name, i)
	}
	asm := requireSameAsPureInOnePackage(t, testfixture.WasmOf(t, wat), transpile.Options{}, `package main

import (
	"fmt"
	"math"

	"prog/pkg"
)

var values = []int64{0, 1, 2, -1, 31, 32, 33, 63, 64, 255, 4096, math.MaxInt32, math.MinInt32, math.MaxUint32, 1 << 32, math.MaxInt64, math.MinInt64, 0x123456789abcdef,
	// Floats of 32 bits: 1.5, -2.5, both infinities, a NaN, -0, 2^31, 2^63, the smallest one and two between integers.
	0x3fc00000, 0xc0200000, 0x7f800000, 0xff800000, 0x7fc00000, 0x80000000, 0x4f000000, 0x5f000000, 0x3f000000, 0xbf7fffff}

func main() {
	m := pkg.New()
	for _, x := range []float64{1.5, -2.5, 0.5, -0.9999, math.Inf(1), math.Inf(-1), math.NaN(), 1 << 31, 1 << 32, 1 << 63, -1 << 63, 1 << 64, math.SmallestNonzeroFloat64, math.MaxFloat64, 1e-40} {
		values = append(values, int64(math.Float64bits(x)))
	}
`+calls.String()+`}

func run(name string, f func(x, y int64) int64) {
	sum := int64(0)
	for _, x := range values {
		for _, y := range values {
			sum = sum*31 + result(f, x, y)
		}
	}
	fmt.Println(name, sum)
}

func result(f func(x, y int64) int64, x, y int64) (sum int64) {
	defer addTrap(&sum)
	return f(x, y)
}

func addTrap(sum *int64) {
	if r := recover(); r != nil {
		for _, c := range fmt.Sprint(r) {
			*sum = *sum*31 + int64(c)
		}
	}
}
`)
	requireVectorAsm(t, len(names), asm)
}

// TestVectorAsmOperations runs each operation on vectors.
func TestVectorAsmOperations(t *testing.T) {
	wat, names := vectorModule()
	var calls strings.Builder
	for i, name := range names {
		fmt.Fprintf(&calls, "\trun(%q, func(x, y int32) int64 { return $CALL{F%d}(x, y) })\n", name, i)
	}
	asm := requireSameAsPureInOnePackage(t, testfixture.WasmOf(t, wat), transpile.Options{}, `package main

import (
	"fmt"
	"math"

	"prog/pkg"
)

var (
	f32 = math.Float32bits
	f64 = math.Float64bits
	inf = math.Inf(1)
	nan = math.NaN()

	vectors = [][2]uint64{
		{0, 0}, {math.MaxUint64, math.MaxUint64}, {0, 1}, {1 << 63, 0}, {0x8000800080008000, 0x8000800080008000}, {0x8000000080000000, 0x7fffffff7fffffff},
		{0x0001020304050607, 0x08090a0b0c0d0e0f}, {0x7f80ff0001fe8081, 0x1011121314f0e0d0}, {0x7fff8000ffff0001, 0x00ff00fffeff01ff}, {0x123456789abcdef0, 0x0fedcba987654321},
		{1<<63 - 1, 1 << 63}, {0xffffffff00000000, 0x00000000ffffffff},
		floats(1.5, -2.5, 0.5, -0.49999997), floats(float32(inf), float32(-inf), float32(nan), 0), floats(1<<31, -1<<31, 1<<32, 4294967040), floats(float32(math.Copysign(0, -1)), 1e-45, 3.4e38, -7.99),
		{f64(1.5), f64(-2.5)}, {f64(inf), f64(-inf)}, {f64(nan), f64(0)}, {f64(1 << 31), f64(-1<<31 - 1)}, {f64(1<<32 - 0.5), f64(-0.75)}, {f64(1e300), f64(5e-324)}, {f64(3.4028235677973366e38), f64(math.Copysign(0, -1))},
	}
)

func floats(a, b, c, d float32) [2]uint64 {
	return [2]uint64{uint64(f32(b))<<32 | uint64(f32(a)), uint64(f32(d))<<32 | uint64(f32(c))}
}

func main() {
	m := pkg.New()
	for i, v := range append(vectors, vectors[0]) {
		$CALL{Set}(int32(16*i), int64(v[0]), int64(v[1]))
	}
`+calls.String()+`}

func run(name string, f func(x, y int32) int64) {
	for x := range int32(len(vectors)) {
		sum := int64(0)
		for y := range int32(len(vectors)) {
			sum = sum*31 + f(16*x, 16*y)
		}
		fmt.Println(name, vectors[x], sum)
	}
}
`)
	requireVectorAsm(t, len(names), asm)
	// A shuffle looks up its bytes in a table only if no instruction makes them.
	arch, ok := map[string]struct{ symbol, direct string }{
		"amd64": {"TEXT ·fn%davx(", "none zip extract"},
		"arm64": {"TEXT ·fn%d(", "none zip unzip transpose splat insert reverse extract"},
	}[runtime.GOARCH]
	if !ok {
		return
	}
	for i, name := range names {
		kind, isShuffle := strings.CutPrefix(name, "shuffle ")
		if !isShuffle || kind != "table" && !slices.Contains(strings.Fields(arch.direct), kind) {
			continue
		}
		_, body, _ := strings.Cut(asm[runtime.GOARCH+".s"], fmt.Sprintf(arch.symbol, i))
		body, _, ok := strings.Cut(body, "TEXT ")
		if !ok {
			t.Fatalf("no assembly for %s", name)
		}
		tables := strings.Contains(body, "VPSHUFB")
		for inst := range strings.FieldsFuncSeq(body, func(r rune) bool { return r == ';' || r == '\n' }) {
			if hex, ok := strings.CutPrefix(strings.TrimSpace(inst), "WORD $0x"); ok {
				op, err := strconv.ParseUint(hex, 16, 32)
				if err != nil {
					t.Fatal(err)
				}
				tables = tables || op&0xffe0dc00 == 0x4e000000 // TBL with one register or two
			}
		}
		if want := kind == "table"; tables != want {
			t.Errorf("%s: looks up bytes in a table: %v, not %v", name, tables, want)
		}
	}
}

// TestVectorAsmMemory runs the loads and stores, also where they are out of
// bounds.
func TestVectorAsmMemory(t *testing.T) {
	requireMemoryModule(t, "i32", "int32", "")
}

// TestVectorAsmMemory64 is TestVectorAsmMemory with addresses of 64 bits, also such
// that no memory of the module reaches.
func TestVectorAsmMemory64(t *testing.T) {
	requireMemoryModule(t, "i64", "int64", ", 300*65536 - 1, 300 * 65536, 1<<33, -1<<40")
}

func requireMemoryModule(t *testing.T, address, goType, far string) {
	t.Helper()
	wat, n := memoryModule(address)
	var calls strings.Builder
	for i := range n {
		fmt.Fprintf(&calls, "\t\tfunc(from, to address) { $CALL{F%d}(from, to) },\n", i)
	}
	asm := requireSameAsPureInOnePackage(t, testfixture.WasmOf(t, wat), transpile.Options{}, `package main

import (
	"fmt"

	"prog/pkg"
)

type address = `+goType+`

func main() {
	m := pkg.New()
	for i, f := range []func(from, to address) {
`+calls.String()+`	} {
		for _, from := range []address{32, 33, 38, 1, 260*65536 - 16, 260*65536 - 4, 260*65536 - 1, -2, -16777216`+far+`} {
			for _, to := range []address{1000, 1003, 260*65536 - 20, 260*65536 - 3, -1`+far+`} {
				fmt.Println(i, from, to, trap(f, from, to))
			}
		}
	}
	fmt.Println($CALL{Sum}())
}

func trap(f func(from, to address), from, to address) (trapped bool) {
	defer setTrap(&trapped)
	f(from, to)
	return false
}

func setTrap(trapped *bool) { *trapped = recover() != nil }
`)
	requireVectorAsm(t, n, asm)
}

// TestVectorAsmControl runs functions with all kinds of control flow, calls and
// globals.
func TestVectorAsmControl(t *testing.T) {
	single, multi := requireSameAsPure(t, testfixture.WasmOf(t, controlWat), transpile.Options{}, `package main

import (
	"fmt"

	"prog/pkg"
)

type host[M any] struct{ shared int64 }

func (h *host[M]) Shared(M) *int64 { return &h.shared }
func (h *host[M]) Fixed(M) float64 { return 0.25 }

// newHost infers the type of the module, whose package depends on the output.
func newHost[I, M any](func(I) M) *host[M] { return &host[M]{shared: 40} }

func main() {
	h := newHost(pkg.New)
	m := pkg.New(h)
	for x := range int32(5) {
		fmt.Println("others", x, $CALL{Difference}(x), $CALL{IsNull}(nil), $CALL{IsNull}(x))
		fmt.Println($CALL{Several}(x))
		$CALL{Copy}(x + 40)
	}
	for n := range int32(5) {
		fmt.Println("loops", n, $CALL{Loops}(n, int64(n)*12345))
	}
	for x := range int32(5) {
		v := $CALL{Mixed}(x, [2]uint64{1, 2}, 1.5, 3, 4.5, 6)
		fmt.Println("calls", v, $CALL{Calls}(x-2, float64(x)+0.75), $CALL{Globals}(x), h.shared)
	}
	fmt.Println("deep", $CALL{Deep}(10000, 7, 1.5, 2.5, [2]uint64{3, 4}))
	fmt.Println("bulk", $CALL{Bulk}(200, 190, 33), $CALL{Bulk}(190, 200, 33))
	for x := range int32(5) {
		for y := range int64(3) {
			run(func() int64 { return $CALL{Trap}(x, y-1) })
		}
		fmt.Println("empty", $CALL{Empty}(x), "table", $CALL{Table}(x-1), $CALL{SameTarget}(x), "choices", $CALL{Choices}(x), "many locals", $CALL{ManyLocals}(x+1))
		fmt.Println("conditions", $CALL{Conditions}(x))
	}
	for x := range int32(13) {
		fmt.Println("cases", $CALL{Cases}(x))
	}
	for x := range int32(9) {
		fmt.Println("wide table", $CALL{WideTable}(x-833), $CALL{WideTable}(x+4163-833), $CALL{WideTable}(4990+2*x-833), $CALL{WideTable}(-x-833))
	}
	run(func() int64 { return $CALL{Bulk}(65536*4, 0, 1<<20) })
}

func run(f func() int64) {
	defer printTrap()
	fmt.Println(f())
}

func printTrap() {
	if r := recover(); r != nil {
		fmt.Println(r)
	}
}
`)
	// $several, difference, loops, $callMixed, $callNothing, $mixed, $nothing, calls,
	// $deep, globals, bulk, conditions, trap, empty, sameTarget, choices, table,
	// cases, wideTable and manyLocals, and $callSeveral, in which the body of
	// $several replaces the call.
	requireVectorAsm(t, 21, single, multi)
}

// TestVectorAsmFarVectors runs functions whose vectors are far from what their
// places are relative to.
func TestVectorAsmFarVectors(t *testing.T) {
	single, multi := requireSameAsPure(t, testfixture.WasmOf(t, "(module (memory 1)"+farVectors()+")"), transpile.Options{}, `package main

import (
	"fmt"

	"prog/pkg"
)

func main() {
	m := pkg.New()
	for n := range int64(5) {
		fmt.Println($CALL{FarVectors}(n))
	}
}
`)
	requireVectorAsm(t, 2, single, multi)
}

// TestVectorAsmAmongGoBodies has functions whose assembly comes from Go's compiler
// call functions with vectors and the other way round. On amd64 the code of the
// compiler expects g and zero in registers that the other assembly uses for its
// values, as do the Go functions that it calls through a table.
func TestVectorAsmAmongGoBodies(t *testing.T) {
	// $busy has more values in a loop than there are registers.
	var locals, start, loop, sum strings.Builder
	for i := range 15 {
		fmt.Fprintf(&locals, "(local $v%d i32)", i)
		fmt.Fprintf(&start, "(local.set $v%d (i32.load8_u offset=%d (i32.const 0)))\n", i, i)
		fmt.Fprintf(&loop, "(local.set $v%d (i32.add (i32.mul (local.get $v%d) (i32.const 5)) (local.get $v%d)))\n", i, i, (i+1)%15)
		fmt.Fprintf(&sum, "(i32.xor (local.get $v%d))\n", i)
	}
	single, multi := requireSameAsPure(t, testfixture.WasmOf(t, `(module
  (type $binary (func (param i32 i32) (result i32)))
  (memory 1)
  (table funcref (elem $divide $clear))
  (data (i32.const 0) "fifteen numbers")
  (func $divide (type $binary) (i32.div_u (local.get 0) (local.get 1)))
  (func $clear (param $p i32)
    (i64.store (local.get $p) (i64.const 0))
    (i64.store offset=8 (local.get $p) (i64.const 0)))
  (func $clearIndirect (param i32) (call_indirect (param i32) (local.get 0) (i32.const 1)))

  ;; The functions named call... stand between the two kinds: a function takes the
  ;; place of its call if it is small.
  (func $busy (param $n i32) (result i32) `+locals.String()+`
    (v128.store (i32.const 64) (i32x4.add (v128.load (i32.const 64)) (i32x4.splat (local.get $n))))
    `+start.String()+`
    (loop $again
      `+loop.String()+`
      (br_if $again (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
    (i32.const 0) `+sum.String()+`)
  (func $callBusy (param i32) (result i32) (call $busy (local.get 0)))
  (func $least (param $p i32)
    (v128.store (local.get $p) (f32x4.min (v128.load (local.get $p)) (f32x4.splat (f32.const -3)))))
  (func $callLeast (param i32) (call $least (local.get 0)))
  (func $callClearIndirect (param i32) (call $clearIndirect (local.get 0)))

  (func (export "quotient") (param i32) (result i32)
    (i32.add (call $callBusy (i32.const 3))
      (call_indirect (type $binary) (i32.const 1000) (local.get 0) (i32.const 0))))
  (func (export "zeros") (param $p i32) (result i64)
    (call $callLeast (i32.const 128))
    (i64.store (local.get $p) (i64.const 0))
    (i64.store offset=8 (local.get $p) (i64.const 0))
    (i64.or (i64.load (i32.const 256)) (i64.load (i32.const 264))))
  (func (export "zerosOfCallee") (param $p i32) (result i64)
    (v128.store (i32.const 128) (f32x4.min (v128.load (i32.const 128)) (f32x4.splat (f32.const -3))))
    (call $callClearIndirect (local.get $p))
    (i64.or (i64.load (i32.const 272)) (i64.load (i32.const 280)))))`), transpile.Options{}, `package main

import (
	"fmt"

	"prog/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println($CALL{Quotient}(7), $CALL{Zeros}(256), $CALL{ZerosOfCallee}(272))
	run(func() int32 { return $CALL{Quotient}(0) })
}

func run(f func() int32) {
	defer printTrap()
	fmt.Println(f())
}

func printTrap() {
	if r := recover(); r != nil {
		fmt.Println(r)
	}
}
`)
	// $busy, $callBusy, $least, $callLeast and zerosOfCallee.
	requireVectorAsm(t, 5, single, multi)
}

// TestVectorAsmManyParameters calls a function with a vector and many other
// parameters, directly, through a table and from Go. Its body for a CPU without
// AVX is Go code, for which the compiler has wrappers with all the parameters in
// their frames, and the linker limits what these take together.
func TestVectorAsmManyParameters(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]map[string]int{
		37: {"amd64": 2, "arm64": 2},
		80: {"amd64": 1, "arm64": 2}, // on amd64 the caller alone has assembly
	} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			bin, mainSrc := manyParameters(t, n)
			single, multi := requireSameAsPure(t, bin, transpile.Options{}, mainSrc)
			requireVectorAsmOf(t, want, single, multi)
		})
	}
	// With these, assembly cannot call Go code at all, which the output in several
	// packages does for every function that has a Go body.
	t.Run("100", func(t *testing.T) {
		t.Parallel()
		bin, mainSrc := manyParameters(t, 100)
		dir, asm := writeProgram(t, bin, transpile.Options{}, false, mainSrc)
		requireOutput(t, dir, pureOutput(t, bin, transpile.Options{}, mainSrc))
		requireVectorAsm(t, 0, asm)
	})
}

// manyParameters returns a module with a function that has n parameters and two
// more, and a program that calls it.
func manyParameters(t *testing.T, n int) (bin []byte, mainSrc string) {
	t.Helper()
	args := strings.Repeat("(local.get $n)", n)
	bin = testfixture.WasmOf(t, fmt.Sprintf(`(module (memory 1) (table funcref (elem $many))
  (type $many (func (param i64) (param %[1]s) (param v128) (result v128)))
  (func $many (export "many") (param $n i64) (param %[1]s) (param $v v128) (result v128)
    (if (result v128) (i64.eqz (local.get $n))
      (then (v128.load (i32.const 0)))
      (else (i64x2.add (local.get $v) (call $many (i64.sub (local.get $n) (i64.const 1)) %[2]s (v128.not (local.get $v)))))))
  (func (export "calls") (param $n i64) (param $v v128) (result v128)
    (v128.store (i32.const 0) (local.get $v))
    (call $many (local.get $n) %[2]s (v128.not (local.get $v))))
  (func (export "indirect") (param $n i64) (param $v v128) (result v128)
    (call_indirect (type $many) (local.get $n) %[2]s (local.get $v) (i32.const 0))))`,
		strings.Repeat("i64 ", n), args))
	return bin, `package main

import (
	"fmt"

	"prog/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println($CALL{Calls}(5, [2]uint64{6, 7}))
	fmt.Println($CALL{Indirect}(4, [2]uint64{8, 9}))
	fmt.Println($CALL{Many}(5, ` + strings.Repeat("5, ", n) + `[2]uint64{6, 7}))
}
`
}
