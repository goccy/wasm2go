package codegen

import (
	"go/ast"
	"go/parser"
	"slices"
	"testing"

	"github.com/goccy/wasm2go/internal/simdfuse"
)

// parseExprT parses a single Go expression.
func parseExprT(t *testing.T, src string) ast.Expr {
	t.Helper()
	e, err := parser.ParseExpr(src)
	if err != nil {
		t.Fatalf("parse %q: %v", src, err)
	}
	return e
}

// The offset of a wasm32 load is no part of its address, which wraps at 2^32.
func TestChaseLoadOffset(t *testing.T) {
	address := simdfuse.Arg{Kind: simdfuse.ArgScalar, Index: 0}
	for _, tc := range []struct {
		ptr   string
		mem64 bool
		want  []simdfuse.Arg
	}{
		{"unsafe.Add(mBase, uint32(p))", false, []simdfuse.Arg{address}},
		{"unsafe.Add(unsafe.Add(mBase, uint32(p)), 8)", false, []simdfuse.Arg{address, {Kind: simdfuse.ArgConst, Const: 8}}},
		{"unsafe.Add(unsafe.Add(mBase, uint32(p)), _consts[3])", false, []simdfuse.Arg{address, {Kind: simdfuse.ArgScalar, Index: 1}}},
		// A memory64 module has the offset in the address.
		{"unsafe.Add(mBase, uint64(p+int64(8)))", true, []simdfuse.Arg{{Kind: simdfuse.ArgSum, Index: 0, Const: 8}}},
	} {
		newFB := func() *fusedTreeBuilder {
			return &fusedTreeBuilder{sc: &simdScalarizer{em: &ssaEmitter{mem64: tc.mem64}}}
		}
		fb := newFB()
		if i, ok := fb.chaseF32(parseExprT(t, "*(*float32)("+tc.ptr+")")); !ok || !slices.Equal(fb.nodes[i].Args, tc.want) {
			t.Errorf("%s: f32 load %v, want the arguments %v", tc.ptr, fb.nodes, tc.want)
		}
		fb = newFB()
		if a, ok := fb.chaseLoad16Deref(parseExprT(t, "*(*uint16)("+tc.ptr+")").(*ast.StarExpr)); !ok || !slices.Equal(fb.nodes[a.Index].Args, tc.want) {
			t.Errorf("%s: u16 load %v, want the arguments %v", tc.ptr, fb.nodes, tc.want)
		}
	}
}

// A chased read of the table of large constants passes whole: as an int64
// in a memory64 module, whose table holds u64 addresses and offsets (an
// offset of 2 GiB or more does not fit an int32), and as an int32 in a
// wasm32 module.
func TestChaseConstTableRead(t *testing.T) {
	for _, c := range []struct {
		mem64 bool
		addr  string
		conv  string
	}{
		{true, "uint64(v)+uint64(_consts[3])", "int64"},
		{false, "uint32(v)+_consts[3]", "int32"},
	} {
		fb := &fusedTreeBuilder{sc: &simdScalarizer{em: &ssaEmitter{mem64: c.mem64}}}
		if _, ok := fb.chaseAddr(parseExprT(t, c.addr)); !ok {
			t.Fatalf("%s: not chased", c.addr)
		}
		var conv string
		for _, s := range fb.scalars {
			call, ok := s.(*ast.CallExpr)
			if !ok {
				continue
			}
			if idx, ok := call.Args[0].(*ast.IndexExpr); ok && idx.X.(*ast.Ident).Name == "_consts" {
				conv = call.Fun.(*ast.Ident).Name
			}
		}
		if conv != c.conv {
			t.Errorf("%s: the table read passes as %q, want %q", c.addr, conv, c.conv)
		}
	}
}

// A large constant address is a parameter, spelled or read from the table:
// the regions that differ in it only have the same key, and so share one
// function. A small one is part of the tree.
func TestChaseConstantAddress(t *testing.T) {
	keys := map[string]bool{}
	for _, tc := range []struct {
		addr  string
		mem64 bool
		param string // empty if the address is part of the tree
	}{
		{addr: "4095"},
		{addr: "4096", param: "int32(4096)"},
		{addr: "70000", param: "int32(70000)"},
		{addr: "70000", mem64: true, param: "int64(70000)"},
		{addr: "_consts[3]", param: "int32(_consts[3])"},
	} {
		fb := &fusedTreeBuilder{sc: &simdScalarizer{em: &ssaEmitter{mem64: tc.mem64}}}
		if _, ok := fb.chaseF32(parseExprT(t, "*(*float32)(unsafe.Add(mBase, "+tc.addr+"))")); !ok {
			t.Fatalf("%s: not chased", tc.addr)
		}
		if tc.param == "" {
			if a := fb.nodes[0].Args[0]; a.Kind != simdfuse.ArgConst || len(fb.scalars) != 0 {
				t.Errorf("%s: address %+v and %d parameters, want a constant", tc.addr, a, len(fb.scalars))
			}
			continue
		}
		if len(fb.scalars) != 1 || exprKeyString(fb.scalars[0]) != tc.param {
			t.Errorf("%s: parameters %v, want %s", tc.addr, fb.scalars, tc.param)
		}
		keys[fb.key.String()] = true
	}
	if len(keys) != 1 {
		t.Errorf("the regions have the keys %v, want one", keys)
	}
}
