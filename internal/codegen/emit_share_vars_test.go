package codegen

import (
	"go/ast"
	"math/rand"
	"testing"
)

// TestPoints compares points with sets that hold each point.
func TestPoints(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	const last = 2000
	union, in := points{}, map[int]bool{}
	joins, meets := 0, 0
	for range 3000 {
		var spans []span
		for at := r.Intn(last); at < last && len(spans) < 1+r.Intn(4); {
			s := span{at, at + r.Intn(3)}
			spans = append(spans, s)
			at = s.to + 2 + r.Intn(last/4)
		}
		if spans == nil {
			continue
		}
		want := false
		for _, s := range spans {
			for at := s.from; at <= s.to; at++ {
				want = want || in[at]
			}
		}
		p := points{spans}
		if union.meet(p) != want || p.meet(union) != want {
			t.Fatalf("%v meets %v: want %v", p, union, want)
		}
		if want {
			meets++
			continue
		}
		joins++
		union = union.with(p)
		for _, s := range spans {
			for at := s.from; at <= s.to; at++ {
				in[at] = true
			}
		}
	}
	if joins < 100 || meets < 100 {
		t.Errorf("%d joins and %d meets test too little", joins, meets)
	}
}

// TestShareVars pins which variables get one name: those of a copy whose
// values are never needed at a time, on every path.
func TestShareVars(t *testing.T) {
	const declared = `
		func f(m *M, a int32) int32 {
			var v1 int32
			_ = v1
			var v2 int32
			_ = v2
			var v3 int32
			_ = v3
			var v4 int64
			_ = v4
			`
	for _, tc := range []struct{ name, in, want string }{
		{
			"the edges of a loop",
			declared + `
				v1 = a
			L1:
				if v1 > 9 {
					v2 = g(v1)
					v1 = v2
					goto L1
				}
				v3 = v1
				return v3
			}`,
			`func f(m *M, a int32) int32 {
				var v1 int32
				_ = v1
				var v4 int64
				_ = v4
				v1 = a
			L1:
				if v1 > 9 {
					v1 = g(v1)
					goto L1
				}
				return v1
			}`,
		},
		{
			"the variable with more uses is declared after a use of the other",
			`func f(m *M, a int32) int32 {
				var v1 int32
				_ = v1
				v1 = g(a)
				h(v1)
				var v2 int32
				_ = v2
				v1 = g(a)
				v2 = v1
				h(v2)
				h(a)
				v2 = g(a)
				h(v2)
				h(a)
				v2 = g(a)
				return v2
			}`,
			`func f(m *M, a int32) int32 {
				var v1 int32
				_ = v1
				v1 = g(a)
				h(v1)
				v1 = g(a)
				h(v1)
				h(a)
				v1 = g(a)
				h(v1)
				h(a)
				v1 = g(a)
				return v1
			}`,
		},
		{
			"both values are needed after the copy",
			declared + `
				v1 = g(a)
				v2 = v1
				v2++
				return v1 + v2
			}`,
			"",
		},
		{
			"the source is needed only on another path, around the loop",
			declared + `
				v1 = g(a)
			L1:
				v2 = v1
				v2 = g(v2)
				if v2 > 9 {
					goto L1
				}
				return v2
			}`,
			"",
		},
		{
			"a swap through a third variable",
			declared + `
				v1, v2 = g2(a)
			L1:
				v3 = v1
				v1 = v2
				v2 = v3
				if g(v1) > 9 {
					goto L1
				}
				return v2
			}`,
			"",
		},
		{
			"the declared zero is read",
			declared + `
				if a > 0 {
					v1 = g(a)
				}
				v2 = v1
				return v2
			}`,
			"",
		},
		{
			"another type",
			declared + `
				v1 = g(a)
				v4 = v1
				return h(v4)
			}`,
			"",
		},
		{
			"structured loops and switches",
			declared + `
				v1 = a
			L1:
				for {
					switch v1 {
					case 0:
						break L1
					case 1:
						v2 = g(v1)
						v1 = v2
						continue
					default:
						v3 = v1 - 1
					}
					v1 = v3
				}
				return v1
			}`,
			`func f(m *M, a int32) int32 {
				var v1 int32
				_ = v1
				var v4 int64
				_ = v4
				v1 = a
			L1:
				for {
					switch v1 {
					case 0:
						break L1
					case 1:
						v1 = g(v1)
						continue
					default:
						v1 = v1 - 1
					}
				}
				return v1
			}`,
		},
		{
			"a closure may read a variable at any time",
			declared + `
				v1 = g(a)
				h(func() int32 { return v1 })
				v2 = v1
				return v2
			}`,
			"",
		},
		{
			"an address may be read through at any time",
			declared + `
				v1 = g(a)
				h(&v1)
				v2 = v1
				return v2
			}`,
			"",
		},
		{
			"a nested variable of the same name",
			declared + `
				v1 = g(a)
				v2 = v1
				if a > 0 {
					var v2 int32
					v2 = g(a)
					h(v2)
				}
				return v2
			}`,
			"",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := tc.want
			if want == "" {
				want = tc.in
			}
			got := printedFunc(t, tc.in, func(fd *ast.FuncDecl) { shareVars(fd.Body) })
			if want := printedFunc(t, want, func(*ast.FuncDecl) {}); got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}
