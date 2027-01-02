package wasm_test

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"testing"
)

// A module of which a declaration is not valid is refused, and one that has
// the same declaration right is read.
func TestParseInvalidDeclarations(t *testing.T) {
	const i32, i64, funcref, externref = 0x7f, 0x7e, 0x70, 0x6f
	// Of a module with a declaration of each kind, by the id of the section:
	// the types [] -> [] and [i32] -> [i32], an import of each kind but a
	// memory, and one definition of each kind.
	valid := map[byte][]byte{
		1: {2, 0x60, 0, 0, 0x60, 1, i32, 1, i32},
		2: {5,
			1, 'm', 1, 'f', 0, 1, // a function of the type 1
			1, 'm', 1, 't', 1, funcref, 0, 1,
			1, 'm', 1, 'g', 3, i32, 0,
			1, 'm', 1, 'h', 3, i32, 1,
			1, 'm', 1, 'e', 4, 0, 0},
		3:  {1, 0},
		4:  {2, funcref, 1, 1, 2, externref, 4, 1},
		5:  {1, 1, 1, 2},
		13: {1, 0, 0},
		6:  {2, i32, 0, 0x23, 0, 0x0b, funcref, 0, 0xd2, 1, 0x0b},
		7: {5,
			1, 'f', 0, 1,
			1, 't', 1, 2,
			1, 'm', 2, 0,
			1, 'g', 3, 3,
			1, 'e', 4, 1},
		8:  {1},
		9:  {2, 0, 0x41, 0, 0x0b, 1, 1, 6, 2, 0x42, 0, 0x0b, externref, 1, 0xd0, externref, 0x0b},
		10: {1, 2, 0, 0x0b},
		11: {2, 0, 0x41, 0, 0x0b, 1, 'a', 1, 1, 'b'},
	}
	parse := func(changed map[byte][]byte) error {
		sections := maps.Clone(valid)
		maps.Copy(sections, changed)
		var all [][]byte
		for _, id := range []byte{0, 1, 2, 3, 4, 5, 13, 6, 7, 8, 9, 12, 10, 11} {
			if sections[id] != nil {
				all = append(all, encodeSection(id, sections[id]))
			}
		}
		_, err := parseBytes(buildModule(all...))
		return err
	}
	if err := parse(nil); err != nil {
		t.Fatalf("the valid module is refused: %v", err)
	}
	const exnref, arrayref, structref, i31ref, eqref, anyref = 0x69, 0x6a, 0x6b, 0x6c, 0x6d, 0x6e
	const nullref, nullexternref, nullfuncref, nullexnref = 0x71, 0x72, 0x73, 0x74
	for global, nulls := range map[byte][]byte{ // the types of null that a global can have
		funcref:       {funcref, nullfuncref, 1},
		externref:     {externref, nullexternref},
		exnref:        {exnref, nullexnref},
		anyref:        {anyref, eqref, i31ref, structref, arrayref, nullref},
		eqref:         {eqref, i31ref, structref, arrayref, nullref},
		i31ref:        {i31ref, nullref},
		structref:     {structref, nullref},
		arrayref:      {arrayref, nullref},
		nullref:       {nullref},
		nullexternref: {nullexternref},
		nullfuncref:   {nullfuncref},
		nullexnref:    {nullexnref},
	} {
		for _, null := range []byte{0, 1, 2, i32, funcref, externref, exnref, arrayref, structref, i31ref, eqref, anyref,
			nullref, nullexternref, nullfuncref, nullexnref} {
			want := slices.Contains(nulls, null) || null == 0 && global == funcref // type 0, too
			err := parse(map[byte][]byte{6: {1, global, 0, 0xd0, null, 0x0b}, 7: nil})
			if (err == nil) != want {
				t.Errorf("a null of the type 0x%02x in a global of 0x%02x: %v", null, global, err)
			}
		}
	}
	importing := func(kind byte, desc ...byte) []byte { // one more import
		return slices.Concat([]byte{valid[2][0] + 1}, valid[2][1:], []byte{1, 'm', 1, 'x', kind}, desc)
	}
	// Typed references where nothing uses them: a type [(ref func)] -> [(ref null 0)],
	// one that refers to itself, by an index of two bytes, and an imported global.
	typed := slices.Concat([]byte{0x81, 1, 0x60, 0, 0, 0x60, 1, i32, 1, i32, 0x60, 1, 0x64, funcref, 1, 0x63, 0},
		bytes.Repeat([]byte{0x60, 0, 0}, 125), []byte{0x60, 0, 1, 0x63, 0x80, 1})
	if err := parse(map[byte][]byte{1: typed, 2: importing(3, 0x64, 2, 0), 6: nil, 7: nil}); err != nil {
		t.Errorf("typed references: %v", err)
	}
	if err := parse(map[byte][]byte{2: importing(3, anyref, 0), 6: {1, anyref, 0, 0x23, 2, 0x0b}, 7: nil}); err != nil {
		t.Errorf("a global of the type anyref with the value of an imported one: %v", err)
	}
	// A null of another type than the one of the segment.
	if err := parse(map[byte][]byte{9: {1, 4, 0x41, 0, 0x0b, 2, 0xd0, nullfuncref, 0x0b, 0xd2, 0, 0x0b}}); err != nil {
		t.Errorf("a null of the type nullfuncref in a segment: %v", err)
	}
	// Other ways to write funcref, (ref null func), and a global of the type
	// (ref func).
	if err := parse(map[byte][]byte{4: {2, 0x63, funcref, 1, 1, 2, externref, 4, 1}, 6: {2, i32, 0, 0x23, 0, 0x0b, 0x64, funcref, 0, 0xd2, 1, 0x0b}}); err != nil {
		t.Errorf("references to functions: %v", err)
	}
	for _, tc := range []struct {
		want     string // in the error
		sections map[byte][]byte
	}{
		{"no type 2", map[byte][]byte{2: importing(0, 2)}},
		{"no type 2", map[byte][]byte{2: importing(4, 0, 2)}},
		{"has results", map[byte][]byte{2: importing(4, 0, 1)}},
		{"above the maximum", map[byte][]byte{2: importing(1, funcref, 1, 2, 1)}},
		{"above 65536", map[byte][]byte{2: importing(2, 0, 0x81, 0x80, 0x04), 5: nil}},
		{"no type 2", map[byte][]byte{3: {1, 2}}},
		{"function 1 has no body", map[byte][]byte{10: nil}},
		{"elements of the type i32", map[byte][]byte{4: {2, funcref, 0, 1, i32, 0, 1}}},
		{"a table cannot be shared", map[byte][]byte{4: {2, funcref, 0, 1, externref, 3, 1, 1}}},
		{"an initial value of the elements is not supported", map[byte][]byte{4: {2, funcref, 0, 1, 0x40, 0, externref, 0, 1, 0xd0, externref, 0x0b}}},
		{"above the maximum", map[byte][]byte{4: {2, funcref, 0, 1, externref, 5, 2, 1}}},
		{"above 4294967295", map[byte][]byte{4: {2, funcref, 0, 1, externref, 0, 0x80, 0x80, 0x80, 0x80, 0x10}}},
		{"above the maximum", map[byte][]byte{5: {1, 1, 2, 1}}},
		{"above 65536", map[byte][]byte{5: {1, 1, 1, 0x81, 0x80, 0x04}}},
		{"above 281474976710656", map[byte][]byte{5: {1, 4, 0x81, 0x80, 0x80, 0x80, 0x80, 0x80, 0xc0, 0x00}, 11: nil}},
		{"without a maximum", map[byte][]byte{5: {1, 2, 1}}},
		{"without a maximum", map[byte][]byte{5: {1, 6, 1}}}, // with 64-bit addresses
		{"no type 2", map[byte][]byte{13: {1, 0, 2}}},
		{"has results", map[byte][]byte{13: {1, 0, 1}}},
		{"i64, not i32", map[byte][]byte{6: {2, i32, 0, 0x42, 0, 0x0b, i32, 0, 0x41, 0, 0x0b}}},
		{"i32, not i64", map[byte][]byte{6: {2, i64, 0, 0x23, 0, 0x0b, i32, 0, 0x41, 0, 0x0b}}},
		{"externref, not funcref", map[byte][]byte{6: {2, funcref, 0, 0xd0, externref, 0x0b, i32, 0, 0x41, 0, 0x0b}}},
		{"unknown heap type -1", map[byte][]byte{6: {2, i32, 0, 0xd0, i32, 0x0b, i32, 0, 0x41, 0, 0x0b}}},
		{"unknown heap type -1", map[byte][]byte{11: {1, 0, 0xd0, i32, 0x0b, 0}}},
		{"unknown heap type -144", map[byte][]byte{1: {3, 0x60, 0, 0, 0x60, 1, i32, 1, i32, 0x60, 0, 1, 0x63, 0xf0, 0x7e}}}, // -16 is func
		{"no type 3", map[byte][]byte{1: {4, 0x60, 0, 0, 0x60, 1, i32, 1, i32, 0x60, 0, 1, 0x63, 3, 0x60, 0, 0}}},
		{"no type 2", map[byte][]byte{2: importing(3, 0x63, 2, 0)}},
		{"type[1]: unknown type 0x50", map[byte][]byte{1: {2, 0x60, 0, 0, 0x60, 1, 0x50, 1, i32}}},
		{"type[1]: unknown type 0x40", map[byte][]byte{1: {2, 0x60, 0, 0, 0x60, 1, i32, 1, 0x40}}},
		{"unknown type 0x78", map[byte][]byte{2: importing(3, 0x78, 0)}},
		{"unknown type 0x00", map[byte][]byte{4: {2, funcref, 0, 1, 0, 0, 1}}},
		{"global[0]: a typed reference", map[byte][]byte{6: {1, 0x64, 0, 0, 0xd2, 0, 0x0b}}},
		{"elements of the type 0x63", map[byte][]byte{2: importing(1, 0x63, 0, 0, 1)}},
		{"elements of the type non-null funcref", map[byte][]byte{4: {2, funcref, 0, 1, 0x64, funcref, 0, 1}}},
		{"externref, not non-null externref", map[byte][]byte{6: {1, 0x64, externref, 0, 0xd0, externref, 0x0b}, 7: nil}},
		{"elements of the type 0x64", map[byte][]byte{4: {2, funcref, 0, 1, 0x64, 0, 0, 1}}},
		{"LEB128 integer overflow", map[byte][]byte{4: {2, funcref, 0, 1, 0x63, 0xf0, 0xff, 0xff, 0xff, 0xff, 0x7f, 0, 1}}}, // func, in a byte too many
		{"EOF", map[byte][]byte{2: importing(3, i32)}},
		{"truncated", map[byte][]byte{1: {3, 0x60, 0, 0, 0x60, 1, i32, 1, i32, 0x60, 0, 1, 0x63}}},
		{"opcode 0x7c at byte 4: an operand of the type i32, not i64", map[byte][]byte{6: {2, i64, 0, 0x23, 0, 0x41, 0, 0x7c, 0x0b, i32, 0, 0x41, 0, 0x0b}}},
		{"the global is mutable", map[byte][]byte{6: {2, i32, 0, 0x23, 1, 0x0b, i32, 0, 0x41, 0, 0x0b}}},
		{"no function 2", map[byte][]byte{6: {2, funcref, 0, 0xd2, 2, 0x0b, i32, 0, 0x41, 0, 0x0b}}},
		{"no function 2", map[byte][]byte{7: {1, 1, 'f', 0, 2}}},
		{"no table 3", map[byte][]byte{7: {1, 1, 't', 1, 3}}},
		{"no memory 1", map[byte][]byte{7: {1, 1, 'm', 2, 1}}},
		{"no global 4", map[byte][]byte{7: {1, 1, 'g', 3, 4}}},
		{"no tag 2", map[byte][]byte{7: {1, 1, 'e', 4, 2}}},
		{"unknown kind 0x05", map[byte][]byte{7: {1, 1, 'x', 5, 0}}},
		{`two exports have the name "f"`, map[byte][]byte{7: {2, 1, 'f', 0, 1, 1, 'f', 1, 0}}},
		{"no function 2", map[byte][]byte{8: {2}}},
		{"has parameters", map[byte][]byte{8: {0}}},
		{"no table 3", map[byte][]byte{9: {1, 2, 3, 0x41, 0, 0x0b, 0, 0}}},
		{"funcref in a table of externref", map[byte][]byte{9: {1, 2, 2, 0x42, 0, 0x0b, 0, 0}}},
		{"i64, not i32", map[byte][]byte{9: {1, 0, 0x42, 0, 0x0b, 0}}},
		{"externref, not funcref", map[byte][]byte{9: {1, 5, funcref, 1, 0xd0, externref, 0x0b}}},
		{"funcref, not externref", map[byte][]byte{9: {1, 5, externref, 1, 0xd2, 0, 0x0b}}},
		{"no type 2", map[byte][]byte{9: {1, 5, funcref, 1, 0xd0, 2, 0x0b}}},
		{"no function 2", map[byte][]byte{9: {1, 5, funcref, 1, 0xd2, 2, 0x0b}}},
		{"no memory 1", map[byte][]byte{11: {1, 2, 1, 0x41, 0, 0x0b, 0}}},
		{"i64, not i32", map[byte][]byte{11: {1, 0, 0x42, 0, 0x0b, 0}}},
		{"i32, not i64", map[byte][]byte{5: {1, 4, 1}}},
		{"unknown mutability 0x02", map[byte][]byte{2: importing(3, i32, 2)}},
		{"unknown mutability 0x02", map[byte][]byte{6: {1, i32, 2, 0x41, 0, 0x0b}}},
		{"is not UTF-8", map[byte][]byte{7: {1, 1, 0xff, 0, 0}}},
		{"is not UTF-8", map[byte][]byte{0: {1, 0xff}}},
		{"truncated", map[byte][]byte{0: {}}},
		{"EOF", map[byte][]byte{0: {5, 'n', 'a', 'm', 'e'}}},
		{"2 data segments, not 1", map[byte][]byte{12: {1}}},
		{"0 data segments, not 2", map[byte][]byte{11: nil, 12: {2}}},
		{"does not state how many data segments", map[byte][]byte{10: {1, 5, 0, 0xfc, 9, 0, 0x0b}}},
		{"1 bytes are left", map[byte][]byte{8: {1, 0}}},
		{"1 bytes are left", map[byte][]byte{10: {1, 2, 0, 0x0b, 0}}},
	} {
		if err := parse(tc.sections); err == nil || !strings.Contains(err.Error(), tc.want) {
			id := slices.Sorted(maps.Keys(tc.sections))[0]
			t.Errorf("with the section %d % x: %v, want %q", id, tc.sections[id], err, tc.want)
		}
	}

	// A vector of 2^28 elements that are not there is refused by its length: its
	// elements would take gigabytes.
	count := []byte{0x80, 0x80, 0x80, 0x80, 1}
	for _, section := range [][]byte{
		{1}, {2}, {3}, {4}, {5}, {13}, {6}, {7}, {9}, {11},
		{2, 1},             // the name of an import's module
		{9, 1, 1, 0},       // the functions of an element segment
		{9, 1, 5, funcref}, // the constant expressions of one
		{11, 1, 1},         // the bytes of a data segment
	} {
		id, vector := section[0], slices.Concat(section[1:], count)
		if err := parse(map[byte][]byte{id: vector}); err == nil || !strings.Contains(err.Error(), "a vector of 268435456 elements in 0 bytes") {
			t.Errorf("with the section %d % x: %v", id, vector, err)
		}
	}
}
