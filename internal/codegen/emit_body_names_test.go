package codegen

import (
	"go/ast"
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
					*D(p.Add(a, k[2])) = d(b)
					var c *i
					return j(b) + j(uint(l0)) + base.F(c)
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
