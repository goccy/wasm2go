package codegen

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// rewrittenBody parses a function body, applies rewrite and prints it.
func rewrittenBody(t *testing.T, body string, rewrite func(*ast.BlockStmt)) string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", "package p\n\nfunc f() int64 {\n"+body+"\n}\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	fn := f.Decls[0].(*ast.FuncDecl)
	rewrite(fn.Body)
	var buf bytes.Buffer
	// A fresh file set: the rewritten statements keep no positions.
	if err := format.Node(&buf, token.NewFileSet(), fn.Body); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// unindent drops the common leading tabs of the lines of a raw string.
func unindent(s string) string {
	lines := strings.Split(strings.Trim(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimPrefix(l, "\t\t")
	}
	return strings.Join(lines, "\n")
}

// TestCompactVarDecls pins the rewrite of the emitters' declarations: one
// declaration per type for each run, and a blank use only of the variables
// that nothing reads; a blank use out of a run goes when its variable is
// read (s), and stays when it is not (mBase).
func TestCompactVarDecls(t *testing.T) {
	got := rewrittenBody(t, unindent(`
		mBase := m.M
		_ = mBase
		var v1 int64
		_ = v1
		var v2 int32
		_ = v2
		var v3 int64
		_ = v3
		var v4 int64
		_ = v4
		var v5 [2]uint64
		_ = v5
		var v6 int64 = 7
		s := m.S
		_ = s
		v1 = 1
		v3 = v1 + m.v4 + s
		v2++
		v4 += 2
		v5 = [2]uint64{}
	L1:
		;
		var v7 int64
		_ = v7
		goto L1
		return v3 + v7
	`), compactVarDecls)
	want := unindent(`
		{
			mBase := m.M
			_ = mBase
			var v1, v3, v4 int64
			var v2 int32
			var v5 [2]uint64
			_, _, _ = v4, v2, v5
			var v6 int64 = 7
			s := m.S
			v1 = 1
			v3 = v1 + m.v4 + s
			v2++
			v4 += 2
			v5 = [2]uint64{}
		L1:
			;
			var v7 int64
			goto L1
			return v3 + v7
		}`)
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// TestFlattenElse pins which else arms move out of their statement: those
// after an arm that always leaves, unless they declare a name or hold a
// label.
func TestFlattenElse(t *testing.T) {
	got := rewrittenBody(t, unindent(`
		if a {
			x = 1
			goto L1
		} else {
			x = 2
			goto L2
		}
	L1:
		for {
			if b {
				continue
			} else {
				if c {
					return 1
				} else {
					break
				}
			}
		}
		if d {
			x = 3
		} else {
			x = 4
		}
		if e {
			goto L2
		} else {
			y := x
			_ = y
		}
		if g {
			goto L2
		} else if h {
			x = 5
		}
	L2:
		return x
	`), flattenElse)
	want := unindent(`
		{
			if a {
				x = 1
				goto L1
			}
			x = 2
			goto L2
		L1:
			for {
				if b {
					continue
				}
				if c {
					return 1
				}
				break
			}
			if d {
				x = 3
			} else {
				x = 4
			}
			if e {
				goto L2
			} else {
				y := x
				_ = y
			}
			if g {
				goto L2
			} else if h {
				x = 5
			}
		L2:
			return x
		}`)
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
