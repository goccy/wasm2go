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

// TestNameLocalsOfBodyPackage pins the names in a function of a package of
// function bodies: the package's short names instead of the types, unsafe and
// the constant table, and locals that stay off them, also off the import of
// unsafe where the function does not use it.
func TestNameLocalsOfBodyPackage(t *testing.T) {
	tr := &translator{multiPackage: true}
	for _, tc := range []struct{ name, in, want string }{
		{
			name: "memory accesses and conversions",
			in: `
				func Fn1(m *base.Module, l0 int32) int64 {
					mBase := m.M
					v1 := int32(*(*uint8)(unsafe.Add(mBase, uint32(l0)+4)))
					*(*float64)(unsafe.Add(mBase, _consts[2])) = float64(v1)
					var v2 *int32
					return int64(v1) + int64(uint(l0)) + base.F(v2)
				}`,
			want: `
				func Fn1(m *base.Module, l0 int32) int64 {
					a := m.M
					b := i(*B(p.Add(a, u(l0)+4)))
					*D(p.Add(a, k[2])) = Z(d(b))
					var c *i
					return j(b) + j(uint(l0)) + base.F(c)
				}`,
		},
		{
			name: "the byte order of the memory",
			in: `
				func Fn3(m *base.Module, l0 int32, l1 int64, l2 float32) {
					v1 := *(*int32)(unsafe.Add(m.M, 4))
					v2 := int64(*(*uint32)(unsafe.Add(m.M, uint32(*(*int32)(unsafe.Add(m.M, 8))))))
					v3 := *(*int64)(unsafe.Add(m.M, 4))
					v4 := int32(*(*uint16)(unsafe.Add(m.M, 4))) + int32(*(*int16)(unsafe.Add(m.M, 4)))
					v5 := *(*float32)(unsafe.Add(m.M, 4))
					v6 := *(*float64)(unsafe.Add(m.M, 4))
					*(*int32)(unsafe.Add(m.M, uint32(*(*int32)(unsafe.Add(m.M, 8))))) = *(*int32)(unsafe.Add(m.M, 4))
					*(*int32)(unsafe.Add(m.M, 4)) = 0
					*(*int64)(unsafe.Add(m.M, 4)) = -1
					*(*uint8)(unsafe.Add(m.M, 4)) = uint8(l0)
					*(*uint16)(unsafe.Add(m.M, 4)) = uint16(l0)
					*(*uint32)(unsafe.Add(m.M, 4)) = uint32(l1)
					*(*float32)(unsafe.Add(m.M, 4)) = l2
					atomic.StoreUint32((*uint32)(unsafe.Add(m.M, 4)), uint32(v1))
					base.G(v1, v2, v3, v4, v5, v6)
				}`,
			want: `
				func Fn3(m *base.Module, l0 int32, l1 int64, l2 float32) {
					a := *L(p.Add(m.M, 4))
					c := j(*K(p.Add(m.M, u(*L(p.Add(m.M, 8))))))
					d := *N(p.Add(m.M, 4))
					e := i(*G(p.Add(m.M, 4))) + i(*E(p.Add(m.M, 4)))
					f := *P(p.Add(m.M, 4))
					g := *R(p.Add(m.M, 4))
					*I(p.Add(m.M, u(*L(p.Add(m.M, 8))))) = M(*L(p.Add(m.M, 4)))
					*I(p.Add(m.M, 4)) = 0
					*J(p.Add(m.M, 4)) = Y(-1)
					*B(p.Add(m.M, 4)) = b(l0)
					*H(p.Add(m.M, 4)) = W(l0)
					*U(p.Add(m.M, 4)) = X(l1)
					*F(p.Add(m.M, 4)) = Q(l2)
					atomic.StoreUint32(U(p.Add(m.M, 4)), u(a))
					base.G(a, c, d, e, f, g)
				}`,
		},
		{
			name: "locals stay off what the function uses, and off the import",
			in: `
				func Fn2(m *base.Module) {
					v1, v2, v3, v4, v5, v6, v7, v8, v9, v10, v11, v12, v13, v14, v15, v16 := base.F16()
					base.G(uint8(v1), float64(v2), _consts[0])
				}`,
			want: `
				func Fn2(m *base.Module) {
					a, c, e, f, g, h, i, j, l, n, o, q, r, s, t, u := base.F16()
					base.G(b(a), d(c), k[0])
				}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := printedFunc(t, tc.in, tr.nameLocals), printedFunc(t, tc.want, func(*ast.FuncDecl) {}); got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// TestNameInBodies pins the names in the bodies of a single-package output:
// those that save more than their declaration takes, so that the output never
// grows, and nothing outside of the bodies.
func TestNameInBodies(t *testing.T) {
	const (
		body  = "\t*(*int32)(unsafe.Add(a, uint32(l0))) = int32(*(*uint8)(unsafe.Add(a, 1)))\n"
		plain = "\t*(*int32)(unsafe.Add(a, uint32(l0))) = _M(int32(*(*uint8)(unsafe.Add(a, 1))))\n"
	)
	for _, tc := range []struct {
		accesses int
		line     string
		declared []string
	}{
		{3, plain, nil},
		{4, "\t*_I(unsafe.Add(a, uint32(l0))) = _M(int32(*_B(unsafe.Add(a, 1))))\n", []string{"_I = *int32", "_B = *uint8"}},
		{8, "\t*_I(_p.Add(a, _u(l0))) = _M(_i(*_B(_p.Add(a, 1))))\n", []string{"_I = *int32", "_i = int32", "_u = uint32", "_B = *uint8"}},
	} {
		source := func(line string) string {
			return "package p\n\nfunc fn0(m *Module, l0 int32) {\n\ta := m.M\n" + strings.Repeat(line, tc.accesses) + "}\n"
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "x.go", source(body), 0)
		if err != nil {
			t.Fatal(err)
		}
		declared := nameInBodies(f.Decls)
		var got bytes.Buffer
		if err := format.Node(&got, fset, f); err != nil {
			t.Fatal(err)
		}
		if want := source(tc.line); got.String() != want {
			t.Errorf("%d accesses: got:\n%s\nwant:\n%s", tc.accesses, got.String(), want)
		}
		var types bytes.Buffer
		for _, d := range declared {
			types.WriteString("\n")
			if err := format.Node(&types, fset, d); err != nil {
				t.Fatal(err)
			}
			types.WriteString("\n")
		}
		var want string
		for _, d := range tc.declared {
			want += "\ntype " + d + "\n"
		}
		if types.String() != want {
			t.Errorf("%d accesses: declared:\n%s\nwant:\n%s", tc.accesses, types.String(), want)
		}
		if n := got.Len() + types.Len(); n > len(source(plain)) {
			t.Errorf("%d accesses: the output grows from %d to %d bytes", tc.accesses, len(source(plain)), n)
		}
	}
}
