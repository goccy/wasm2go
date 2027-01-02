package wasm_test

import (
	"errors"
	"io"
	"runtime"
	"slices"
	"testing"
)

// The size that a section states takes no memory: only its bytes do.
func TestParseSectionSizeTakesNoMemory(t *testing.T) {
	bin := slices.Concat(wasmHeader, []byte{0x01, 0x80, 0x80, 0x80, 0x80, 0x01}, make([]byte, 10)) // 256 MiB
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := parseBytes(bin)
	runtime.ReadMemStats(&after)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("%v, want io.ErrUnexpectedEOF", err)
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > 1<<20 {
		t.Errorf("10 of 256 MiB took %d bytes of memory", n)
	}
}
