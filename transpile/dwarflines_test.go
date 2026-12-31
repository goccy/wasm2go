package transpile

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
)

// A statement is on its line of the source, and one that has none on its own
// line of the file, also after one that has.
func TestStatementsWithoutSourceLine(t *testing.T) {
	const src = `package p

func fn0() {
	a()
	b()

	c()
	d()
	e()
}

func fn1() {
	a()
	b()
}
`
	guest := func(line, col int) codegen.SourceLine {
		return codegen.SourceLine{File: "/src/guest.c", Line: line, Col: col}
	}
	lines := map[string][]codegen.SourceLine{
		"p1/fn0": {{}, guest(100, 7), {}, {}, guest(200, 0)},
		"p1/fn1": {{File: "/src/odd:7", Line: 300}, {}},
	}
	const own = "example.com/pkg/p1/p1.go"
	out, err := withSourceLines("p1/p1.go", "example.com/pkg", []byte(src), lines)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p1.go", out, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	directives := false // there are some before
	place := func(pos token.Pos) codegen.SourceLine {
		file := "p1.go"
		if directives {
			file = own
		}
		return codegen.SourceLine{File: file, Line: fset.PositionFor(pos, false).Line}
	}
	for _, d := range file.Decls {
		fn := d.(*ast.FuncDecl)
		if got, want := fset.Position(fn.Type.Pos()), place(fn.Type.Pos()); got.Filename != want.File || got.Line != want.Line {
			t.Errorf("%s is at %v, want %v", fn.Name.Name, got, want)
		}
		for i, s := range fn.Body.List {
			want := lines["p1/"+fn.Name.Name][i]
			if want == (codegen.SourceLine{}) {
				want = place(s.Pos())
			} else {
				directives = true
			}
			if got := fset.Position(s.Pos()); got.Filename != want.File || got.Line != want.Line {
				t.Errorf("statement %d of %s is at %v, want %v", i, fn.Name.Name, got, want)
			}
		}
	}
}
