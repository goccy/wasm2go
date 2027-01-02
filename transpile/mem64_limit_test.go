package transpile_test

import (
	"bytes"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestMem64Limit pins the limit of a memory64 memory, its declared maximum:
// memory.grow reaches it and no further, the last byte below it is the
// guest's and the first byte at it traps. Both backends, and a shared memory.
func TestMem64Limit(t *testing.T) {
	t.Parallel()
	// The memory section: a maximum of 16 pages, and the flags before it.
	memory := func(flags byte) []byte { return []byte{0x05, 0x04, 0x01, flags, 0x01, 0x10} }
	fixture := testfixture.Wasm(t, "cg_mem64_limit.wat")
	if n := bytes.Count(fixture, memory(0x05)); n != 1 {
		t.Fatalf("the fixture has %d memory sections as expected here", n)
	}
	for _, tc := range []struct {
		name  string
		flags byte
		opts  transpile.Options
	}{
		{"asm", 0x05, transpile.Options{}},
		{"pure", 0x05, transpile.Options{PureOnly: true}},
		{"shared/asm", 0x07, transpile.Options{}},
		{"shared/pure", 0x07, transpile.Options{PureOnly: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := bytes.Replace(fixture, memory(0x05), memory(tc.flags), 1)
			got := runMem64(t, buildMem64Bin(t, bin, `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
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
}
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

// A maximum that no address space can hold is like none: the memory grows, but
// not past 4 GiB.
func TestMem64MaximumOutOfReach(t *testing.T) {
	for _, shared := range []string{"", " shared"} {
		t.Run("memory"+shared, func(t *testing.T) {
			t.Parallel()
			if shared != "" && strconv.IntSize == 32 {
				t.Skip("a shared memory is allocated at its limit")
			}
			bin := testfixture.WasmOf(t, `(module (memory i64 1 0x1000000000000`+shared+`)
				(func (export "grow") (param i64) (result i64) (memory.grow (local.get 0))))`)
			got := runMem64(t, buildMem64Bin(t, bin, `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println(m.Grow(65536), m.Grow(1), m.Grow(0))
}
`, transpile.Options{PureOnly: true}))
			if want := "-1 1 2"; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// TestMem64LimitRefused pins the memory64 modules wasm2go refuses: those whose
// declared minimum exceeds the limit of 4 GiB of a memory that declares no
// maximum, or one that no reservation of address space can hold.
func TestMem64LimitRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limits []byte // the memory's limits: flags, min[, max] (LEB128)
	}{
		{"no maximum", []byte{0x04, 0x81, 0x80, 0x04}},
		{"maximum past a reservation", []byte{0x05, 0x81, 0x80, 0x04, 0x80, 0x80, 0x80, 0x80, 0x10}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := append([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, 0x05, byte(1 + len(tc.limits)), 0x01}, tc.limits...)
			m, err := transpile.Parse(bytes.NewReader(bin))
			if err != nil {
				t.Fatal(err)
			}
			_, err = transpile.Translate(io.Discard, m, transpile.Options{Package: "pkg", OutputImportPath: "m64test/pkg"})
			if want := "minimum of 65537 pages exceeds its limit of 4294967296 bytes"; err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Translate: %v, want an error containing %q", err, want)
			}
		})
	}
}
