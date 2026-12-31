package codegen

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"testing"
)

// renamedFunc parses a function declaration, applies shortenNames and
// prints it.
func renamedFunc(t *testing.T, src string) string {
	t.Helper()
	return printedFunc(t, src, func(fd *ast.FuncDecl) { shortenNames(fd) })
}

// printedFunc parses a function declaration, applies edit to it and
// prints it.
func printedFunc(t *testing.T, src string, edit func(*ast.FuncDecl)) string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package p\n\n"+unindent(src)+"\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	fd := f.Decls[0].(*ast.FuncDecl)
	edit(fd)
	var buf bytes.Buffer
	if err := format.Node(&buf, token.NewFileSet(), fd); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// TestShortenNames pins the renaming of a function's top-level locals and
// labels: the most used get the shortest free names; parameters, results,
// names from outside the function, fields and the names whose identifiers
// may not all denote the local keep theirs.
func TestShortenNames(t *testing.T) {
	got := renamedFunc(t, `
		func f(m *M, a int64) (r int64) {
			steps := m.S
			var v10, v11 int64
			var v12 int32
			var c int64
			x := g(b)
			b := 1
			v10 = a + steps
			v11 = v10 + steps + int64(v12) + m.v10
			if v11 > 0 {
				c := v11
				goto L7
			}
			_ = T{v10: v10}
		L7:
			for i := 0; i < 2; i++ {
				goto L9
			}
		L9:
			return v10 + v11 + c + steps + x + int64(b)
		}`)
	// b is read before it is declared, c is declared again in the if, v10
	// keys a literal, and i is not a top-level local: they keep their
	// names. The rest, v11 (5 uses), steps (4), v12 and x (2 each), take
	// the first names that nothing in the function spells (a, b, c, f, g
	// and i are). The labels, used twice each, are renamed in order of
	// appearance.
	want := unindent(`
		func f(m *M, a int64) (r int64) {
			e := m.S
			var v10, d int64
			var h int32
			var c int64
			j := g(b)
			b := 1
			v10 = a + e
			d = v10 + e + int64(h) + m.v10
			if d > 0 {
				c := d
				goto a
			}
			_ = T{v10: v10}
		a:
			for i := 0; i < 2; i++ {
				goto b
			}
		b:
			return v10 + d + c + e + j + int64(b)
		}`)
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// TestShortenNamesKeepsOuterNames pins the names that a top-level
// declaration of the body spells but does not declare anew: a `:=` that
// reuses a result assigns to the result, and a bare return returns it; a
// local type names the field that embeds it.
func TestShortenNamesKeepsOuterNames(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{
			name: "result reused by :=",
			in: `
				func f(m *M, l0 int64) (r0 int64) {
					r0, x := g(l0)
					_ = x
					return
				}`,
			want: `
				func f(m *M, l0 int64) (r0 int64) {
					r0, a := g(l0)
					_ = a
					return
				}`,
		},
		{
			name: "parameter reused by :=",
			in: `
				func f(m *M, l0 int64) int64 {
					l0, x := g(l0)
					return l0 + x
				}`,
			want: `
				func f(m *M, l0 int64) int64 {
					l0, a := g(l0)
					return l0 + a
				}`,
		},
		{
			name: "embedded local type",
			in: `
				func f() int64 {
					type T struct{ v int64 }
					var s struct{ T }
					return s.T.v
				}`,
			want: `
				func f() int64 {
					type T struct{ v int64 }
					var a struct{ T }
					return a.T.v
				}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := renamedFunc(t, tc.in), printedFunc(t, tc.want, func(*ast.FuncDecl) {}); got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// TestShortName pins the order of the generated names.
func TestShortName(t *testing.T) {
	for k, want := range map[int]string{0: "a", 25: "z", 26: "A", 51: "Z", 52: "aa", 53: "ab", 52 + 61: "a9", 52 + 62: "ba", 52 + 52*62: "aaa"} {
		if got := shortName(k); got != want {
			t.Errorf("shortName(%d) = %q, want %q", k, got, want)
		}
	}
}
