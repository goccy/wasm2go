package transpile_test

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestMem64LoopEntryBounds pins the bounds of memory64 accesses in loops,
// stores whose loop's entry edges check their first address and leave the
// later ones to the reservation's guard pages, and accesses, every load
// among them, that keep a check of their own (see "Loop entry checks" in
// internal/codegen/emit_memloop.go): a loop traps at the first access
// that leaves memory, past memory.size and past the reservation's limit
// alike; a first address far outside the reservation (2^40, 2^63, one
// that wraps a u64) traps at the loop's entry; a loop that never reaches
// its access does not trap; a store before a trapping access in the
// first iteration has happened, and one after it has not; memory.grow
// inside the loop opens pages to the loop's accesses; and a stride past
// the guard pages, a downward address, and an access that does not run
// every iteration trap as their own checks make them. Both backends, as
// TestMem64OutOfBoundsTraps runs them.
func TestMem64LoopEntryBounds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		opts transpile.Options
	}{
		{name: "asm"},
		{name: "pure", opts: transpile.Options{PureOnly: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runMem64(t, buildMem64With(t, "cg_mem64_loop_bounds.wat", mem64LoopBoundsMain, tc.opts))
			want := strings.TrimSpace(mem64LoopBoundsWant)
			gl, wl := strings.Split(got, "\n"), strings.Split(want, "\n")
			for i := 0; i < len(gl) || i < len(wl); i++ {
				var g, w string
				if i < len(gl) {
					g = gl[i]
				}
				if i < len(wl) {
					w = wl[i]
				}
				if g != w {
					t.Errorf("line %d:\ngot:  %s\nwant: %s", i+1, g, w)
				}
			}
		})
	}
}

// mem64LoopBoundsMain drives cg_mem64_loop_bounds. Addresses are printed
// relative to memory.size ("end").
const mem64LoopBoundsMain = `	m := pkg.New()
	end := uint64(m.Size()) * 65536
	run := func(label string, f func() any) {
		defer func() {
			if r := recover(); r != nil {
				fmt.Printf("%s: trap %v\n", label, r)
			}
		}()
		fmt.Printf("%s: %v\n", label, f())
	}
	at := func(a uint64) int64 { return int64(a) }
	run("fill end-64 65", func() any { m.Fill(at(end-64), 65); return "ok" })
	run("sum8 end-64 64", func() any { return m.Sum8(at(end-64), 64) })
	run("sum8 end-16 17", func() any { return m.Sum8(at(end-16), 17) })
	run("sum8 0 1", func() any { return m.Sum8(0, 1) })
	run("sum8 2^40 1", func() any { return m.Sum8(at(1<<40), 1) })
	run("sum8 2^63 1", func() any { return m.Sum8(at(1<<63), 1) })
	run("sum8 2^64-4 8", func() any { return m.Sum8(-4, 8) })
	run("sum64 end-64 8", func() any { return m.Sum64(at(end-64), 8) })
	run("sum64 end-64 9", func() any { return m.Sum64(at(end-64), 9) })
	run("sum64 end-56 8", func() any { return m.Sum64(at(end-56), 8) })
	run("pages 8 2", func() any { return m.Pages(8, 2) })
	run("pages 8 3", func() any { return m.Pages(8, 3) })
	run("pages 0 1", func() any { return m.Pages(0, 1) })
	run("pages 2^40 1", func() any { return m.Pages(at(1<<40), 1) })
	run("storefirst 2^40 q=0 1", func() any { return m.Storefirst(at(1<<40), 0, 1) })
	run("q=0", func() any { return m.Load8(0) })
	run("storefirst 0 q=2^40 1", func() any { return m.Storefirst(0, at(1<<40), 1) })
	run("loadfirst 2^40 q=8 1", func() any { return m.Loadfirst(at(1<<40), 8, 1) })
	run("q=8", func() any { return m.Load8(8) })
	run("loadfirst end-2 q=16 5", func() any { return m.Loadfirst(at(end-2), 16, 5) })
	run("q=16", func() any { return m.Load8(16) })
	run("sum8while 2^40 0", func() any { return m.Sum8while(at(1<<40), 0) })
	run("sum8while 2^40 1", func() any { return m.Sum8while(at(1<<40), 1) })
	run("sum8while end-2 2", func() any { return m.Sum8while(at(end-2), 2) })
	run("sum8while end-2 3", func() any { return m.Sum8while(at(end-2), 3) })
	run("farstride 0 1", func() any { return m.Farstride(0, 1) })
	run("farstride 0 2", func() any { return m.Farstride(0, 2) })
	run("down 2 3", func() any { return m.Down(2, 3) })
	run("down 2 4", func() any { return m.Down(2, 4) })
	run("sometimes 0 k=0 8193", func() any { return m.Sometimes(0, 0, 8193) })
	run("sometimes 0 k=8192 8193", func() any { return m.Sometimes(0, 8192, 8193) })
	run("branchy end-4 4", func() any { return m.Branchy(at(end-4), 4) })
	run("branchy end-4 5", func() any { return m.Branchy(at(end-4), 5) })
	run("rows end-48 16 3", func() any { return m.Rows(at(end-48), 16, 3) })
	run("rows end-48 16 4", func() any { return m.Rows(at(end-48), 16, 4) })
	run("rows 2^40 16 0", func() any { return m.Rows(at(1<<40), 16, 0) })
	run("rows 2^40 16 1", func() any { return m.Rows(at(1<<40), 16, 1) })
	run("growing end-1 3", func() any { return m.Growing(at(end-1), 3) })
	run("size", func() any { return m.Size() })
	// Grow to the declared maximum: memory.size is then the reservation's
	// limit, and what lies past it is the guard pages.
	run("grow 5", func() any { return m.Grow(5) })
	end = uint64(m.Size()) * 65536
	run("fill end-4 8", func() any { m.Fill(at(end-4), 8); return "ok" })
	run("sum8 end-4 4", func() any { return m.Sum8(at(end-4), 4) })
	run("sum8 end-4 5", func() any { return m.Sum8(at(end-4), 5) })
	run("pages end-65536 2", func() any { return m.Pages(at(end-65536), 2) })
`

// loopOOB is how mem64LoopBoundsMain prints the out-of-bounds trap.
const loopOOB = "trap wasm: memory access out of bounds"

// mem64LoopBoundsWant is what mem64LoopBoundsMain prints. The last 64
// bytes of the first two pages hold 1..64 once fill has run, and byte 0
// holds 1 once storefirst has run. pages reads at its address less 8 plus
// a static offset of 8: from 0, that address wraps a u64, and the
// effective address, 2^64, is out of bounds.
const mem64LoopBoundsWant = `
fill end-64 65: ` + loopOOB + `
sum8 end-64 64: 2080
sum8 end-16 17: ` + loopOOB + `
sum8 0 1: 0
sum8 2^40 1: ` + loopOOB + `
sum8 2^63 1: ` + loopOOB + `
sum8 2^64-4 8: ` + loopOOB + `
sum64 end-64 8: 2384956208038080744
sum64 end-64 9: ` + loopOOB + `
sum64 end-56 8: ` + loopOOB + `
pages 8 2: 0
pages 8 3: ` + loopOOB + `
pages 0 1: ` + loopOOB + `
pages 2^40 1: ` + loopOOB + `
storefirst 2^40 q=0 1: ` + loopOOB + `
q=0: 1
storefirst 0 q=2^40 1: ` + loopOOB + `
loadfirst 2^40 q=8 1: ` + loopOOB + `
q=8: 0
loadfirst end-2 q=16 5: ` + loopOOB + `
q=16: 2
sum8while 2^40 0: 0
sum8while 2^40 1: ` + loopOOB + `
sum8while end-2 2: 127
sum8while end-2 3: ` + loopOOB + `
farstride 0 1: 1
farstride 0 2: ` + loopOOB + `
down 2 3: 1
down 2 4: ` + loopOOB + `
sometimes 0 k=0 8193: 1
sometimes 0 k=8192 8193: ` + loopOOB + `
branchy end-4 4: 274
branchy end-4 5: ` + loopOOB + `
rows end-48 16 3: 1944
rows end-48 16 4: ` + loopOOB + `
rows 2^40 16 0: 0
rows 2^40 16 1: ` + loopOOB + `
growing end-1 3: 64
size: 3
grow 5: 3
fill end-4 8: ` + loopOOB + `
sum8 end-4 4: 10
sum8 end-4 5: ` + loopOOB + `
pages end-65536 2: ` + loopOOB + `
`

// TestMem64LoopEntryBoundsPlacement pins where the checks of
// cg_mem64_loop_bounds' loops go: the functions whose accesses the
// loop's entry edges check compare nothing with the reservation's limit
// inside their innermost loop, and the others still do.
func TestMem64LoopEntryBoundsPlacement(t *testing.T) {
	bin := testfixture.Wasm(t, "cg_mem64_loop_bounds.wat")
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
	loopStart := regexp.MustCompile(`(?m)^\s*(for \{|\w+:$)`)
	for i, tc := range []struct {
		name  string
		entry bool // the loop's entry edges check the accesses
	}{
		{"fill", true},
		// Loads keep their checks: gc need not make a load it finds no
		// use for (TestMem64LoopDeadLoad).
		{"sum8", false},
		{"sum64", false},
		{"pages", false},
		{"storefirst", false},
		{"loadfirst", false},
		{"sum8while", false},
		{"farstride", false},
		{"down", false},
		{"sometimes", false},
		{"growing", false},
		{"branchy", false},
		{"rows", false},
	} {
		head := fmt.Sprintf("\nfunc fn%d(", i)
		start := strings.Index(src, head)
		if start < 0 {
			t.Fatalf("%s: no %q in the output", tc.name, strings.TrimSpace(head))
		}
		body := src[start+1:]
		body = body[:strings.Index(body, "\n}\n")]
		var starts [][]int
		for _, s := range loopStart.FindAllStringSubmatchIndex(body, -1) {
			// A label, not a switch's default clause.
			if body[s[2]:s[3]] != "default:" {
				starts = append(starts, s)
			}
		}
		if len(starts) == 0 {
			t.Fatalf("%s: no loop in fn%d", tc.name, i)
		}
		// The reservation check compares with the limit, the module's
		// declared maximum of 8 pages.
		inner := strings.Count(body[starts[len(starts)-1][0]:], ">= 524288")
		before := strings.Count(body[:starts[len(starts)-1][0]], ">= 524288")
		switch {
		case tc.entry && (inner != 0 || before == 0):
			t.Errorf("%s: %d reservation checks in the innermost loop and %d before it, want none in it and one before", tc.name, inner, before)
		case !tc.entry && inner == 0:
			t.Errorf("%s: no reservation check in the innermost loop", tc.name)
		}
	}
}
