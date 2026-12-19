package codegen_test

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// TestDataSegmentCoalescing verifies that adjacent data segments with a
// small inter-segment gap are merged into a single copy() (the gap
// zero-filled in the blob), while a segment separated by a large gap
// stays its own copy.
//
// datacoalesce.wasm has three segments: "AAAA"@0, "BBBB"@8 (gap 4 — must
// coalesce) and "CC"@100000 (gap ~100k — must stay separate).
func TestDataSegmentCoalescing(t *testing.T) {
	bin := testfixture.Wasm(t, "datacoalesce")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	res, err := codegen.Translate(&buf, mod, codegen.Options{
		Package: "pkg", OutputImportPath: "gentest/pkg",
	})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	out := buf.String()

	// Two data copies: the coalesced AAAA+gap+BBBB span and CC.
	n := strings.Count(out, "copy(m.memory[")
	if n != 2 {
		t.Errorf("data copy count = %d, want 2 (one coalesced span + one far segment)\n%s", n, out)
	}

	// data.bin: span1 = AAAA(4) + 4 zero gap + BBBB(4) = 12, span2 = CC(2).
	blob := res.Sidecars["data.bin"]
	if len(blob) != 14 {
		t.Fatalf("data.bin length = %d, want 14", len(blob))
	}
	want := []byte("AAAA\x00\x00\x00\x00BBBBCC")
	if !bytes.Equal(blob, want) {
		t.Errorf("data.bin = %q, want %q", blob, want)
	}
}

// TestDataSegmentCoalescingCompressed verifies that CompressData writes the
// same coalesced spans as records in data.bin.flate, and one call that
// inflates them in place of the copies.
func TestDataSegmentCoalescingCompressed(t *testing.T) {
	bin := testfixture.Wasm(t, "datacoalesce")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	res, err := codegen.Translate(&buf, mod, codegen.Options{
		Package: "pkg", OutputImportPath: "gentest/pkg", CompressData: true,
	})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	out := buf.String()
	if n := strings.Count(out, "copy(m.memory["); n != 0 {
		t.Errorf("data copy count = %d, want 0\n%s", n, out)
	}
	if _, ok := res.Sidecars["data.bin"]; ok {
		t.Error("data.bin written with CompressData")
	}
	z, ok := res.Sidecars["data.bin.flate"]
	if !ok {
		t.Fatal("no data.bin.flate")
	}
	// New and InstallDataSegments each inflate the whole stream once.
	call := "inflateData(m.memory, wasm2goData_data_bin_flate[:" + strconv.Itoa(len(z)) + "])"
	if n := strings.Count(out, call); n != 2 {
		t.Errorf("%s appears %d times, want 2\n%s", call, n, out)
	}

	raw, err := io.ReadAll(flate.NewReader(bytes.NewReader(z)))
	if err != nil {
		t.Fatalf("inflate data.bin.flate: %v", err)
	}
	record := func(off uint64, data string) []byte {
		var hdr [16]byte
		binary.LittleEndian.PutUint64(hdr[:8], off)
		binary.LittleEndian.PutUint64(hdr[8:], uint64(len(data)))
		return append(hdr[:], data...)
	}
	want := append(record(0, "AAAA\x00\x00\x00\x00BBBB"), record(100000, "CC")...)
	if !bytes.Equal(raw, want) {
		t.Errorf("inflated data.bin.flate = %q, want %q", raw, want)
	}
}
