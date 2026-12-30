package codegen

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"testing"
)

// A statement that is for no instruction has the line of one that has always
// run before it. In the body here, a call f(n) is for the instruction on line
// n, and what is for none says the line it is to have, 0 for none. What is no
// call here comes after that on line 4.
func TestLinesOfOtherStatements(t *testing.T) {
	const src = `package p

func body() {
	other(0)
	f(1)
	other(1)
	if f(2) {
		other(2)
		f(3)
		other(3)
	} else {
		other(2)
	}
	other(2)
	switch f(4) {
	case 1:
		f(5)
	case 2:
		other(4)
	}
	other(4)
	for {
		other(4)
		f(6)
		other(6)
	}
	other(4)
label:
	other(0)
	f(8)
	other(8)
}`
	file, err := parser.ParseFile(token.NewFileSet(), "body.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	fd := file.Decls[0].(*ast.FuncDecl)
	tr := &translator{stmtOffsets: map[ast.Stmt]uint32{}, lines: map[string][]SourceLine{}}
	for n := range 10 {
		tr.lineTable = append(tr.lineTable, lineRow{offset: uint64(n + 1), line: SourceLine{File: "guest.c", Line: n + 1}})
	}
	var want []int
	PositionedStmts(fd.Body, func(s ast.Stmt) {
		var call ast.Expr
		switch s := s.(type) {
		case *ast.ExprStmt:
			call = s.X
		case *ast.IfStmt:
			call = s.Cond
		case *ast.SwitchStmt:
			call = s.Tag
		default: // the cases, the loop and the label
			want = append(want, 4)
			return
		}
		c := call.(*ast.CallExpr)
		n, ok := intConstValue(c.Args[0])
		if !ok {
			t.Fatal("a call without its line")
		}
		if c.Fun.(*ast.Ident).Name == "f" {
			tr.stmtOffsets[s] = uint32(n)
		}
		want = append(want, int(n))
	})
	tr.recordFuncLines(fd)
	var got []int
	for _, line := range tr.lines["body"] {
		got = append(got, line.Line)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the statements are on lines\n%v, want\n%v", got, want)
	}
}
