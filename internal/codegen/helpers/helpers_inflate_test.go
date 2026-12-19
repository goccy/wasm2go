package helpers

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"strings"
	"testing"
)

// Coverage for the helpers that inflate the data segments of a module
// translated with CompressData. Codegen selects them by name, so only these
// tests reference them in this package.

// deflateForTest compresses b as codegen does for data.bin.flate.
func deflateForTest(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := flate.NewWriter(&buf, flate.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// dataRecord is one record of the active stream: offset, length, bytes.
func dataRecord(off uint64, data string) []byte {
	var hdr [16]byte
	binary.LittleEndian.PutUint64(hdr[:8], off)
	binary.LittleEndian.PutUint64(hdr[8:], uint64(len(data)))
	return append(hdr[:], data...)
}

func TestInflateData(t *testing.T) {
	var raw []byte
	raw = append(raw, dataRecord(2, "abc")...)
	raw = append(raw, dataRecord(10, "xyz")...)
	// A span past the end of memory is cut, as copy would cut it.
	raw = append(raw, dataRecord(14, "1234")...)
	memory := make([]byte, 16)
	inflateData(memory, deflateForTest(t, raw))
	if want := "\x00\x00abc\x00\x00\x00\x00\x00xyz\x0012"; string(memory) != want {
		t.Errorf("memory = %q, want %q", memory, want)
	}
}

func TestInflateDataPanicsOnACutStream(t *testing.T) {
	z := deflateForTest(t, dataRecord(0, "abcdef"))
	defer func() {
		r := recover()
		if s, ok := r.(string); !ok || !strings.HasPrefix(s, "wasm2go: inflate the embedded data segments") {
			t.Errorf("recover() = %v, want the panic of a broken stream", r)
		}
	}()
	inflateData(make([]byte, 8), z[:len(z)/2])
}

func TestInflatePassiveData(t *testing.T) {
	if got := inflatePassiveData(deflateForTest(t, []byte("Hello, world")), 12); string(got) != "Hello, world" {
		t.Errorf("inflatePassiveData = %q, want %q", got, "Hello, world")
	}
}
