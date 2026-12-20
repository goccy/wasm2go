package codegen_test

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// TestSimdM64WordGatherHigh runs a fused word gather on a memory64 whose
// word load has a static offset above 4 GiB (see
// simd_m64_word_gather_high.wat): the fused call takes the offset from the
// table of large constants whole, and each lane is the f16 value its
// index names times the factor beside it.
func TestSimdM64WordGatherHigh(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("the memory, over 4 GiB, does not fit a 32-bit host")
	}
	bin := testfixture.Wasm(t, "simd_m64_word_gather_high.wasm")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := codegen.Translate(&buf, mod, codegen.Options{Package: "pkg", OutputImportPath: "gentest/pkg", F16Table: true})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	var all strings.Builder
	all.WriteString(buf.String())
	for _, data := range res.Files {
		all.Write(data)
	}
	if !regexp.MustCompile(`simd_p_fx\d+\(m, [^\n]*_consts\[`).MatchString(all.String()) {
		t.Fatal("no fused call takes the word's offset: the fixture no longer exercises the fused region")
	}
	if !strings.Contains(all.String(), "f16x4_cvt") {
		t.Fatal("the gather was not rewritten into the conversion: the fixture no longer exercises the f16 gather")
	}
	// The table holds the IEEE f16->f32 conversion, which the fusion's
	// f16 gather takes it to be.
	main := `package main

import (
	"fmt"
	"math"

	"gentest/pkg"
)

func f16(h uint16) float32 {
	s := uint32(h>>15) << 31
	e := uint32(h>>10) & 0x1f
	f := uint32(h) & 0x3ff
	switch {
	case e == 0x1f:
		return math.Float32frombits(s | 0x7f800000 | f<<13)
	case e == 0:
		v := float32(f) / 1024 / 16384
		if s != 0 {
			v = -v
		}
		return v
	}
	return math.Float32frombits(s | (e+112)<<23 | f<<13)
}

func main() {
	m := pkg.New()
	m.Init()
	for i := range 65536 {
		m.Settable(int64(i), f16(uint16(i)))
	}
	idx := [4]uint16{0x3c00, 0x4000, 0xc200, 0x3555}
	const src, dst = 0x40000, 0x50000
	m.Setword(src+0x100000008, int64(uint64(idx[0])|uint64(idx[1])<<16|uint64(idx[2])<<32|uint64(idx[3])<<48))
	for k := range 4 {
		m.Setf(dst+16+int64(4*k), float32(k+1))
	}
	m.Gather(src, dst)
	for k := range 4 {
		if got, want := m.Getf(dst+int64(4*k)), f16(idx[k])*float32(k+1); got != want {
			fmt.Printf("lane %d: %v, want %v\n", k, got, want)
		}
	}
	fmt.Println("done")
}
`
	got := runGoSnippetNoRace(t, buf.String(), main, res.Sidecars, filesWithAux(res))
	if got != "done\n" {
		t.Errorf("lanes differ:\n%s", got)
	}
}

// TestSimdM64WordGatherReadsTheTable runs the gather of
// simd_m64_word_gather_high.wat without the F16Table option, with a table
// that is no f16 conversion: each lane is the table entry its index names
// times the factor beside it, whatever the module's init loop wrote.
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
