package codegen_test

import (
	"bytes"
	"strconv"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// TestSimdM64WordGatherReadsTheTable runs the gather of
// simd_m64_word_gather_high.wat, with a table that is no f16 conversion:
// each lane is the table entry its index names times the factor beside it,
// whatever the module's init loop wrote.
func TestSimdM64WordGatherReadsTheTable(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("the memory, over 4 GiB, does not fit a 32-bit host")
	}
	bin := testfixture.Wasm(t, "simd_m64_word_gather_high.wasm")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := codegen.Translate(&buf, mod, codegen.Options{Package: "pkg", OutputImportPath: "gentest/pkg"})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	main := `package main

import (
	"fmt"

	"gentest/pkg"
)

func main() {
	m := pkg.New()
	m.Init()
	idx := [4]uint16{0x0010, 0x2345, 0xc200, 0xfffe}
	for k, i := range idx {
		m.Settable(int64(i), float32(10+k))
	}
	const src, dst = 0x40000, 0x50000
	m.Setword(src+0x100000008, int64(uint64(idx[0])|uint64(idx[1])<<16|uint64(idx[2])<<32|uint64(idx[3])<<48))
	for k := range 4 {
		m.Setf(dst+16+int64(4*k), float32(k+1))
	}
	m.Gather(src, dst)
	for k := range 4 {
		fmt.Println(m.Getf(dst + int64(4*k)))
	}
}
`
	got := runGoSnippetNoRace(t, buf.String(), main, res.Sidecars, filesWithAux(res))
	if want := "10\n22\n36\n52\n"; got != want {
		t.Errorf("lanes %q, want %q", got, want)
	}
}
