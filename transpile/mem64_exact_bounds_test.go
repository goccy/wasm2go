package transpile_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestMem64ExactBounds pins the bounds of cg_mem64_exact_bounds' accesses,
// whose comparisons with memory.size (where memory is no guarded
// reservation) an earlier comparison may cover: each access traps where
// its own bytes leave memory, and a store under a covering load lands.
// Both backends; the guarded form runs where the host reserves memory.
func TestMem64ExactBounds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		opts transpile.Options
	}{
		{name: "asm"},
		{name: "pure", opts: transpile.Options{PureOnly: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runMem64(t, buildMem64With(t, "cg_mem64_exact_bounds.wat", `	m := pkg.New()
	end := int64(65536)
	run := func(label string, f func() any) {
		defer func() {
			if r := recover(); r != nil {
				fmt.Printf("%s: trap %v\n", label, r)
			}
		}()
		fmt.Printf("%s: %v\n", label, f())
	}
	run("narrower end-8", func() any { return m.Narrower(end - 8) })
	run("narrower end-7", func() any { return m.Narrower(end - 7) })
	run("wider end-16", func() any { return m.Wider(end - 16) })
	run("wider end-15", func() any { return m.Wider(end - 15) })
	run("dominated end-8 store", func() any { return m.Dominated(end-8, 1) })
	run("narrower end-8 after the store", func() any { return m.Narrower(end - 8) })
	run("dominated end-7", func() any { return m.Dominated(end-7, 1) })
	run("dominated -1", func() any { return m.Dominated(-1, 0) })
	run("between end-24", func() any { return m.Between(end - 24) })
	run("between end-23", func() any { return m.Between(end - 23) })
	run("constant 5", func() any { return m.Constant(5) })
	run("narrower 8", func() any { return m.Narrower(8) })
	run("grow 1", func() any { return m.Grow(1) })
	run("wider end-15 after grow", func() any { return m.Wider(end - 15) })
`, tc.opts))
			const oob = "trap wasm: memory access out of bounds"
			want := strings.Join([]string{
				"narrower end-8: 0",
				"narrower end-7: " + oob,
				"wider end-16: 0",
				"wider end-15: " + oob,
				"dominated end-8 store: 0",
				"narrower end-8 after the store: 30064771079",
				"dominated end-7: " + oob,
				"dominated -1: " + oob,
				// The store's 7 at end-4 is the fifth byte of the
				// load at end-8.
				"between end-24: 30064771072",
				"between end-23: " + oob,
				"constant 5: 0",
				// constant's store at 8, read back as bytes 8 .. 16.
				"narrower 8: 5",
				"grow 1: 1",
				// The store put 7 at end-4, the fourth byte of the second load.
				"wider end-15 after grow: 117440512",
			}, "\n")
			if got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// TestMem64ExactBoundsPlacement pins how many comparisons with memory.size
// each function of cg_mem64_exact_bounds keeps: one per access whose bytes
// no earlier comparison on its address covers.
func TestMem64ExactBoundsPlacement(t *testing.T) {
	bin := testfixture.Wasm(t, "cg_mem64_exact_bounds.wat")
	m, err := transpile.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := transpile.Translate(&buf, m, transpile.Options{Package: "pkg", OutputImportPath: "m64test/pkg", PureOnly: true})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	src := buf.String()
	for _, set := range []map[string][]byte{res.Files, res.Sidecars, res.AuxFiles} {
		for _, data := range set {
			src += "\n" + string(data)
		}
	}
	for i, tc := range []struct {
		name string
		want int
	}{
		{"narrower", 1},
		{"wider", 2},
		{"dominated", 1},
		{"between", 2},
		{"constant", 1},
	} {
		head := fmt.Sprintf("\nfunc fn%d(", i)
		start := strings.Index(src, head)
		if start < 0 {
			t.Fatalf("%s: no %q in the output", tc.name, strings.TrimSpace(head))
		}
		body := src[start+1:]
		body = body[:strings.Index(body, "\n}\n")]
		if got := strings.Count(body, "m.memSize.Load()"); got != tc.want {
			t.Errorf("%s: %d comparisons with memory.size, want %d:\n%s", tc.name, got, tc.want, body)
		}
	}
}
