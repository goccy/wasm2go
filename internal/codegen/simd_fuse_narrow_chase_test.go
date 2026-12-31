package codegen

import (
	"go/ast"
	"go/parser"
	"go/token"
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

// parseStmts parses a function body into its statement list.
func parseStmts(t *testing.T, body string) []ast.Stmt {
	t.Helper()
	src := "package p\nfunc f() {\n" + body + "\n}\n"
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "x.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return file.Decls[0].(*ast.FuncDecl).Body.List
}

// narrowFB builds a builder with one intervener definition: a 64-bit
// linear-memory load of the pointer local p, in a memory64 module.
func narrowFB(t *testing.T) *fusedTreeBuilder {
	t.Helper()
	def := parseStmts(t, "v = *(*int64)(unsafe.Add(mBase, uint64(p)))")[0].(*ast.AssignStmt)
	return &fusedTreeBuilder{
		sc:        &simdScalarizer{em: &ssaEmitter{mem64: true}},
		wideChase: true,
		interDef:  map[string]*ast.AssignStmt{"v": def},
	}
}

func loadNodeOf(t *testing.T, fb *fusedTreeBuilder, arg simdfuse.Arg) simdfuse.Node {
	t.Helper()
	if arg.Kind != simdfuse.ArgNode {
		t.Fatalf("want node arg, got kind=%d", arg.Kind)
	}
	n := fb.nodes[arg.Index]
	if n.Op != "scalar_i32_load16_u" {
		t.Fatalf("want scalar_i32_load16_u, got %s", n.Op)
	}
	return n
}

func TestChaseNarrowExtract16LowHalfword(t *testing.T) {
	fb := narrowFB(t)
	arg, ok := fb.chaseNarrowExtract16(parseExprT(t, "v & 65535").(*ast.BinaryExpr))
	if !ok {
		t.Fatal("low-halfword extract not narrowed")
	}
	n := loadNodeOf(t, fb, arg)
	if a := n.Args[0]; a.Kind != simdfuse.ArgScalar || a.Const != 0 {
		t.Fatalf("addr arg: %+v", a)
	}
	if fb.chaseUses["v"] != 1 {
		t.Fatalf("intervener consumption not recorded: %v", fb.chaseUses)
	}
}

func TestChaseNarrowExtract16ShiftedLanes(t *testing.T) {
	for _, tc := range []struct {
		src string
		off int32
	}{
		{"(v >> 16) & 65535", 2},
		{"(v >> 32) & 65535", 4},
		{"(v >> 48) & 65535", 6},
		// The pointer-width conversion wrapper around the mask and the
		// swapped operand order both appear in emitted code.
		{"(v >> 16) & int64(65535)", 2},
		{"int64(65535) & (v >> 16)", 2},
	} {
		fb := narrowFB(t)
		arg, ok := fb.chaseNarrowExtract16(parseExprT(t, tc.src).(*ast.BinaryExpr))
		if !ok {
			t.Fatalf("%s: not narrowed", tc.src)
		}
		n := loadNodeOf(t, fb, arg)
		if a := n.Args[0]; a.Kind != simdfuse.ArgSum || a.Const != tc.off {
			t.Fatalf("%s: addr arg %+v, want sum +%d", tc.src, a, tc.off)
		}
	}
}

// The offset of a wasm32 load, to which the bytes a narrowed one skips belong,
// is no part of its address, which wraps at 2^32.
func TestChaseLoadOffset(t *testing.T) {
	address := simdfuse.Arg{Kind: simdfuse.ArgScalar, Index: 0}
	param := simdfuse.Arg{Kind: simdfuse.ArgScalar, Index: 1}
	konst := func(c int32) simdfuse.Arg { return simdfuse.Arg{Kind: simdfuse.ArgConst, Const: c} }
	for _, tc := range []struct {
		ptr      string
		load     []simdfuse.Arg
		narrowed []simdfuse.Arg // to the bits from 32 on
	}{
		{"unsafe.Add(mBase, uint32(p))", []simdfuse.Arg{address}, []simdfuse.Arg{address, konst(4)}},
		{"unsafe.Add(unsafe.Add(mBase, uint32(p)), 8)", []simdfuse.Arg{address, konst(8)}, []simdfuse.Arg{address, konst(12)}},
		{"unsafe.Add(unsafe.Add(mBase, uint32(p)), _consts[3])", []simdfuse.Arg{address, param}, []simdfuse.Arg{address, param, konst(4)}},
	} {
		def := parseStmts(t, "v = *(*int64)("+tc.ptr+")")[0].(*ast.AssignStmt)
		newFB := func() *fusedTreeBuilder {
			return &fusedTreeBuilder{
				sc:        &simdScalarizer{em: &ssaEmitter{}},
				wideChase: true,
				interDef:  map[string]*ast.AssignStmt{"v": def},
			}
		}
		fb := newFB()
		if i, ok := fb.chaseF32(parseExprT(t, "*(*float32)("+tc.ptr+")")); !ok || !slices.Equal(fb.nodes[i].Args, tc.load) {
			t.Errorf("%s: f32 load %v, want the arguments %v", tc.ptr, fb.nodes, tc.load)
		}
		fb = newFB()
		if arg, ok := fb.chaseLoad16Deref(parseExprT(t, "*(*uint16)("+tc.ptr+")").(*ast.StarExpr)); !ok || !slices.Equal(loadNodeOf(t, fb, arg).Args, tc.load) {
			t.Errorf("%s: u16 load %v, want the arguments %v", tc.ptr, fb.nodes, tc.load)
		}
		fb = newFB()
		if arg, ok := fb.chaseNarrowExtract16(parseExprT(t, "(v >> 32) & 65535").(*ast.BinaryExpr)); !ok || !slices.Equal(loadNodeOf(t, fb, arg).Args, tc.narrowed) {
			t.Errorf("%s: narrowed load %v, want the arguments %v", tc.ptr, fb.nodes, tc.narrowed)
		}
	}
}

func TestChaseNarrowExtract16Rejections(t *testing.T) {
	for _, src := range []string{
		"v & 255",           // mask narrower than a halfword
		"v & 131071",        // mask wider than a halfword
		"(v >> 15) & 65535", // not byte-aligned
		"(v >> 56) & 65535", // extract crosses the load's top
		"w & 65535",         // base is not a chaseable definition
		"(v >> s) & 65535",  // variable shift amount
	} {
		fb := narrowFB(t)
		if _, ok := fb.chaseNarrowExtract16(parseExprT(t, src).(*ast.BinaryExpr)); ok {
			t.Fatalf("%s: unexpectedly narrowed", src)
		}
		if len(fb.chaseUses) != 0 {
			t.Fatalf("%s: rejection leaked consumption: %v", src, fb.chaseUses)
		}
	}
}

func TestIdentWritesSeesNestedAssignments(t *testing.T) {
	w := identWrites(parseStmts(t, `
	a = 1
	if cond {
		b = 2
		if deeper {
			c = 3
		}
	} else {
		d = 4
	}
	for {
		e = 5
	}`))
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		if !w[name] {
			t.Fatalf("write to %s not seen: %v", name, w)
		}
	}
	if w["cond"] || w["deeper"] {
		t.Fatalf("reads misclassified as writes: %v", w)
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
		fb := &fusedTreeBuilder{sc: &simdScalarizer{em: &ssaEmitter{mem64: c.mem64}}, addr64: c.mem64}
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
