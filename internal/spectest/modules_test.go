package spectest

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/goccy/wasm2go/transpile"
)

// TestModules translates every binary module of the scripts. The translator must
// refuse those that a script says are malformed or invalid, and no other: a
// module of which only a custom section is invalid is valid.
func TestModules(t *testing.T) {
	known := knownModules.byScript()
	for _, s := range loadSuite(t) {
		lines := known[s.name]
		delete(known, s.name)
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			for _, c := range s.Commands {
				name := c.wasmFile()
				if name == "" {
					continue
				}
				wasm, err := os.ReadFile(filepath.Join(s.dir, name))
				if err != nil {
					t.Fatal(err)
				}
				_, err = transpile.Transpile(bytes.NewReader(wasm), io.Discard, transpile.Options{Package: "p", PureOnly: true})
				valid := c.Type != "assert_malformed" && c.Type != "assert_invalid"
				switch wrong := valid != (err == nil); {
				case wrong == lines[c.Line]:
				case !wrong:
					t.Errorf("line %d: the outcome is right now: take the line out of knownModules", c.Line)
				case valid:
					t.Errorf("line %d: a valid module is refused: %v", c.Line, err)
				default:
					t.Errorf("line %d: %s: the module is translated: %s", c.Line, c.Type, c.Text)
				}
				delete(lines, c.Line)
			}
			if len(lines) > 0 {
				t.Errorf("knownModules has lines without a module: %v", lines)
			}
		})
	}
	if len(known) > 0 {
		t.Errorf("knownModules has scripts that the suite does not: %v", known)
	}
}

// outcomes are commands with a wrong outcome, by what is behind it: for each
// script the lines of the commands.
type outcomes []struct {
	reason string
	lines  map[string][]int
}

// byScript returns the lines by the names of the scripts.
func (o outcomes) byScript() map[string]map[int]bool {
	scripts := map[string]map[int]bool{}
	for _, k := range o {
		for script, lines := range k.lines {
			if scripts[script] == nil {
				scripts[script] = map[int]bool{}
			}
			for _, line := range lines {
				scripts[script][line] = true
			}
		}
	}
	return scripts
}

// knownModules are the modules with the wrong outcome, valid ones that are
// refused and others that are translated.
var knownModules = outcomes{
	{
		reason: "refused: more than one memory",
		lines: map[string][]int{
			"core/address0": {3}, "core/address1": {3}, "core/align0": {3}, "core/binary0": {2, 8, 16, 26, 36},
			"core/data0": {5, 43}, "core/data1": {4, 14, 24, 33, 42, 61, 72, 89, 99, 109, 118, 128, 137},
			"core/data_drop0": {2}, "core/exports0": {5, 6, 32, 40}, "core/float_exprs0": {1},
			"core/float_exprs1": {4}, "core/float_memory0": {5, 35}, "core/imports0": {1}, "core/imports1": {1},
			"core/imports2": {1, 9, 33, 39}, "core/imports3": {1, 20, 27, 34, 41, 48, 55, 63, 70},
			"core/imports4": {1, 8, 19, 28, 39}, "core/instance": {15, 62, 128}, "core/linking0": {17, 31},
			"core/linking1": {1, 14}, "core/linking2": {1}, "core/linking3": {1}, "core/load0": {3},
			"core/load1": {10}, "core/load2": {1}, "core/memory-multi": {5, 26}, "core/memory_copy0": {2},
			"core/memory_copy1": {2}, "core/memory_copy_mixed": {5}, "core/memory_fill0": {2},
			"core/memory_grow": {1, 7, 81}, "core/memory_init0": {2}, "core/memory_size0": {1},
			"core/memory_size1": {1}, "core/memory_size2": {1}, "core/memory_size_import": {1, 7},
			"core/memory_trap0": {1}, "core/memory_trap1": {1}, "core/simd_memory-multi": {5}, "core/start0": {1},
			"core/store0": {3}, "core/store1": {30}, "core/store2": {6}, "core/traps0": {1},
		},
	},
	{
		reason: "refused: garbage collection, which is the types other than functions, subtypes, recursive groups " +
			"and the references to them",
		lines: map[string][]int{
			"core/array": {3, 37, 60, 106, 151, 219, 340}, "core/array_copy": {54, 143}, "core/array_fill": {38},
			"core/array_init_data": {31, 113, 216}, "core/array_init_elem": {44, 117, 160},
			"core/array_new_data": {1, 23, 89, 105, 120, 137}, "core/array_new_elem": {3, 29, 51, 77, 106},
			"core/br_on_cast": {3, 104, 211, 254}, "core/br_on_cast_fail": {3, 104, 226, 269}, "core/cast": {1},
			"core/extern": {1, 62}, "core/i31": {1, 61, 128, 140, 150, 168}, "core/ref_cast": {3, 99, 191, 241},
			"core/ref_eq": {1}, "core/ref_test": {3, 182, 335, 404}, "core/struct": {3, 25, 48, 70, 153, 168},
			"core/table_init": {2272}, "core/table_init64": {2457}, "core/tag": {30, 40, 49, 67, 76, 84, 93},
			"core/type-canon":       {1, 9},
			"core/type-equivalence": {30, 49, 136, 161, 233, 238, 246, 257, 268, 279, 290, 308},
			"core/type-rec":         {3, 39, 45, 71, 78, 137, 143, 149, 157, 167, 176, 185, 197},
		},
	},
	{
		reason: "refused: typed references, which are their instructions, and such a reference in a table, a " +
			"global, an element, a parameter or the operand of a tag",
		lines: map[string][]int{
			"core/br_on_non_null": {1, 57, 65}, "core/br_on_null": {1, 38, 46}, "core/br_table": {3},
			"core/call_ref": {1, 129, 138, 151}, "core/elem": {336},
			"core/linking": {96, 443, 451, 468, 472, 632, 642, 656, 679}, "core/local_init": {3, 66},
			"core/ref_as_non_null": {1, 41}, "core/ref_is_null": {1}, "core/ref_null": {1, 23},
			"core/return_call_indirect": {3}, "core/return_call_ref": {3, 213, 299, 308, 321},
			"core/table": {14, 86}, "core/table-sub": {1}, "core/try_table": {511},
			"core/type-equivalence": {107, 195, 208}, "core/unreached-valid": {1, 96},
		},
	},
	{
		reason: "refused: a table with an initial value of its elements",
		lines: map[string][]int{
			"core/elem":   {87, 469, 474, 486, 491, 503, 508, 520, 525, 560, 565, 577, 582, 594, 599},
			"core/global": {634}, "core/instance": {3, 109}, "core/table": {19, 20, 21, 93},
		},
	},
	{
		reason: "refused: relaxed SIMD",
		lines: map[string][]int{
			"core/i16x8_relaxed_q15mulr_s": {3}, "core/i32x4_relaxed_trunc": {3}, "core/i8x16_relaxed_swizzle": {3},
			"core/relaxed_dot_product": {3}, "core/relaxed_laneselect": {3}, "core/relaxed_madd_nmadd": {3, 214},
			"core/relaxed_min_max": {3},
		},
	},
	{
		reason: "refused: an element that is the reference in an imported global",
		lines:  map[string][]int{"core/elem": {1083}},
	},
	{
		reason: "refused: a memory of 2^48 pages, a table of 2^64-1 elements, which no host has room for",
		lines:  map[string][]int{"core/memory64": {8}, "core/table64": {9}},
	},
	{
		reason: "translated: the legacy exception instructions together with the standard ones or their types, " +
			"or with the wide arithmetic",
		lines: map[string][]int{
			"wide-arithmetic-legacy/no_wide_arithmetic": {
				287, 303, 319, 335, 354, 371, 387, 406, 419, 435, 452, 469, 488, 501, 514,
			},
			"legacy/no_standard_eh": {
				111, 123, 135, 143, 151, 165, 178, 192, 204, 219, 233, 245, 257, 272, 287, 303, 315, 327, 335, 343,
				351, 367, 375, 383, 391, 418, 426, 434, 442, 450, 461, 469, 477, 485, 493, 501, 528, 535, 542, 553,
				560, 567, 579, 593, 610, 622, 634, 647, 738, 746, 754, 762, 770,
			},
		},
	},
	{
		reason: "translated: the script is for an engine that allows one table only",
		lines:  map[string][]int{"threads/imports": {310, 314, 318}},
	},
	{
		reason: "translated: a funcref where a typed reference is expected, and a local that cannot be null and " +
			"is read before it is set",
		lines: map[string][]int{
			"core/br_if": {668}, "core/func": {677}, "core/local_init": {26, 30, 53}, "core/local_tee": {613},
			"core/return_call": {175}, "core/return_call_indirect": {460},
		},
	},
	{
		reason: "translated: ref.func of a function that no declaration of the module refers to",
		lines:  map[string][]int{"core/ref_func": {109, 113, 117}},
	},
}
