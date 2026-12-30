package transpile_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/transpile"
)

// TestMem64LimitFromOptions pins the limit of a memory64 memory that
// declares no maximum when Memory64Max gives one: rounded up to whole
// pages, memory.grow reaches it and no further, the last byte below it is
// the guest's and the first byte at it traps. Both backends.
func TestMem64LimitFromOptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		opts transpile.Options
	}{
		{name: "asm", opts: transpile.Options{Memory64Max: 16<<16 - 100}},
		{name: "pure", opts: transpile.Options{Memory64Max: 16<<16 - 100, PureOnly: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runMem64(t, buildMem64With(t, "cg_mem64_fault.wat", `	m := pkg.New()
	run := func(label string, f func() any) {
		defer func() {
			if r := recover(); r != nil {
				fmt.Printf("%s: trap %v\n", label, r)
			}
		}()
		fmt.Printf("%s: %v\n", label, f())
	}
	run("grow 15", func() any { return m.Grow(15) })
	run("grow 1", func() any { return m.Grow(1) })
	run("size", func() any { return m.Size() })
	run("load8 limit-1", func() any { return m.Load8(16<<16 - 1) })
	run("load8 limit", func() any { return m.Load8(16 << 16) })
`, tc.opts))
			want := strings.Join([]string{
				"grow 15: 1",
				"grow 1: -1",
				"size: 16",
				"load8 limit-1: 0",
				"load8 limit: trap wasm: memory access out of bounds",
			}, "\n")
			if got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// TestMem64LimitRefused pins the memory64 modules wasm2go refuses: one
// whose declared minimum exceeds its limit (the 4 GiB default, or
// Memory64Max), one whose declared maximum, or whose Memory64Max, is more
// than a reservation of address space may hold.
func TestMem64LimitRefused(t *testing.T) {
	for _, tc := range []struct {
		name     string
		limits   []byte // the memory's limits: flags, min[, max] (LEB128)
		opts     transpile.Options
		wantText string
	}{
		{"minimum past the default", []byte{0x04, 0x81, 0x80, 0x04}, transpile.Options{}, "minimum of 65537 pages exceeds its limit of 4294967296 bytes"},
		{"minimum past Memory64Max", []byte{0x04, 0x11}, transpile.Options{Memory64Max: 1 << 20}, "minimum of 17 pages exceeds its limit of 1048576 bytes"},
		{"maximum past a reservation", []byte{0x05, 0x01, 0x80, 0x80, 0x80, 0x80, 0x10}, transpile.Options{}, "declares a maximum of 4294967296 pages"},
		{"Memory64Max past a reservation", []byte{0x04, 0x01}, transpile.Options{Memory64Max: 1 << 48}, "Memory64Max 281474976710656 is more than"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := append([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, 0x05, byte(1 + len(tc.limits)), 0x01}, tc.limits...)
			m, err := transpile.Parse(bytes.NewReader(bin))
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			tc.opts.Package, tc.opts.OutputImportPath = "pkg", "m64test/pkg"
			_, err = transpile.Translate(&buf, m, tc.opts)
			if err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("Translate: %v, want an error containing %q", err, tc.wantText)
			}
		})
	}
}
