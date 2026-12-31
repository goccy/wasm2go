package wasm

import (
	"bytes"
	"encoding/binary"
	"math"
	"slices"
	"testing"
)

// TestInstrReaderPosAndSrc verifies the cursor-state accessors stay
// consistent as reads advance the reader. We don't assert on
// internal field layout — only on the publicly observed `Pos()` /
// `Src()` return values matching what we set up.
func TestInstrReaderPosAndSrc(t *testing.T) {
	src := []byte{0x05, 0xe5, 0x8e, 0x26}
	r := NewInstrReader(src)
	if got := r.Pos(); got != 0 {
		t.Errorf("initial Pos()=%d, want 0", got)
	}
	if got := r.Src(); &got[0] != &src[0] || len(got) != len(src) {
		t.Errorf("Src() did not return the underlying slice (len=%d, want %d)", len(got), len(src))
	}
	// Advance one byte and re-check.
	if _, err := r.ReadByte(); err != nil {
		t.Fatalf("ReadByte: %v", err)
	}
	if got := r.Pos(); got != 1 {
		t.Errorf("Pos() after one ReadByte=%d, want 1", got)
	}
	// Skip the rest via the LEB reader (3 bytes for 624485).
	if v, err := r.ReadU32(); err != nil || v != 624485 {
		t.Fatalf("ReadU32: got %d, err=%v", v, err)
	}
	if got := r.Pos(); got != len(src) {
		t.Errorf("Pos() after full read=%d, want %d", got, len(src))
	}
}

// The clauses of a try_table are read by their kind, and skipped with it.
func TestInstrReaderCatches(t *testing.T) {
	clauses := []byte{4, 0x00, 5, 1, 0x01, 6, 0x80, 0x01, 0x02, 3, 0x03, 0}
	r := NewInstrReader(clauses)
	got, err := r.ReadCatches()
	want := []Catch{{Tag: 5, Label: 1}, {Ref: true, Tag: 6, Label: 128}, {All: true, Label: 3}, {All: true, Ref: true}}
	if err != nil || !slices.Equal(got, want) || !r.EOF() {
		t.Errorf("got %v, %v with %d bytes read; want %v", got, err, r.Pos(), want)
	}
	r = NewInstrReader(append([]byte{0x40}, clauses...))
	if err := r.SkipImmediates(OpTryTable); err != nil || !r.EOF() {
		t.Errorf("skipped to byte %d: %v", r.Pos(), err)
	}
	for n := range clauses {
		if got, err := NewInstrReader(clauses[:n]).ReadCatches(); err == nil {
			t.Errorf("%v from the first %d bytes", got, n)
		}
	}
	if got, err := NewInstrReader([]byte{1, 4, 0}).ReadCatches(); err == nil {
		t.Errorf("%v from a clause of an unknown kind", got)
	}
}

// The integers of code and of the sections: the limits of each size, with as many
// bytes as it can have, and what is past them.
func TestReadLEB128(t *testing.T) {
	u32 := func(r *InstrReader) (any, error) { return r.ReadU32() }
	u64 := func(r *InstrReader) (any, error) { return r.ReadU64() }
	s32 := func(r *InstrReader) (any, error) { return r.ReadS32() }
	s33 := func(r *InstrReader) (any, error) { return r.ReadS33() }
	s64 := func(r *InstrReader) (any, error) { return r.ReadS64() }
	// n bytes that say that another one follows, and the last one.
	long := func(b byte, n int, last byte) []byte { return append(bytes.Repeat([]byte{b}, n), last) }
	for _, tc := range []struct {
		name string
		read func(*InstrReader) (any, error)
		code []byte
		want any // nil for an error
	}{
		{"u32", u32, []byte{0xe5, 0x8e, 0x26}, uint32(624485)},
		{"u32, 0 in 5 bytes", u32, long(0x80, 4, 0), uint32(0)},
		{"u32, the largest", u32, long(0xff, 4, 0x0f), uint32(math.MaxUint32)},
		{"u32, 1<<32", u32, long(0x80, 4, 0x10), nil},
		{"u32, 1<<34", u32, long(0x80, 4, 0x40), nil},
		{"u32, 0 in 6 bytes", u32, long(0x80, 5, 0), nil},
		{"u32, cut off", u32, []byte{0x80}, nil},
		{"u64, 0 in 10 bytes", u64, long(0x80, 9, 0), uint64(0)},
		{"u64, the largest", u64, long(0xff, 9, 1), uint64(math.MaxUint64)},
		{"u64, 1<<64", u64, long(0x80, 9, 2), nil},
		{"u64, 0 in 11 bytes", u64, long(0x80, 10, 0), nil},
		{"s32", s32, []byte{2}, int32(2)},
		{"s32, -1 in 5 bytes", s32, long(0xff, 4, 0x7f), int32(-1)},
		{"s32, the smallest", s32, long(0x80, 4, 0x78), int32(math.MinInt32)},
		{"s32, the largest", s32, long(0xff, 4, 0x07), int32(math.MaxInt32)},
		{"s32, 1<<31", s32, long(0x80, 4, 0x08), nil},
		{"s32, 1<<32", s32, long(0x80, 4, 0x10), nil},
		{"s32, -1<<31-1", s32, long(0xff, 4, 0x77), nil},
		{"s32, 0 in 6 bytes", s32, long(0x80, 5, 0), nil},
		{"s32, -1 in 6 bytes", s32, long(0xff, 5, 0x7f), nil},
		{"s33, the largest", s33, long(0xff, 4, 0x0f), int64(math.MaxUint32)},
		{"s33, 1<<32", s33, long(0x80, 4, 0x10), nil},
		{"s33, 0 in 6 bytes", s33, long(0x80, 5, 0), nil},
		{"s64", s64, []byte{0xc0, 0xbb, 0x78}, int64(-123456)},
		{"s64, -1", s64, []byte{0x7f}, int64(-1)},
		{"s64, the smallest", s64, long(0x80, 9, 0x7f), int64(math.MinInt64)},
		{"s64, the largest", s64, long(0xff, 9, 0), int64(math.MaxInt64)},
		{"s64, 1<<63", s64, long(0x80, 9, 1), nil},
		{"s64, 0 in 11 bytes", s64, long(0x80, 10, 0), nil},
		{"s64, cut off", s64, long(0x80, 8, 0x80), nil},
	} {
		r := NewInstrReader(tc.code)
		got, err := tc.read(r)
		if err != nil {
			got = nil
		}
		if got != tc.want || err == nil && !r.EOF() {
			t.Errorf("%s: got %v, %v with %d bytes read; want %v", tc.name, got, err, r.Pos(), tc.want)
		}
	}
}

// TestInstrReaderFloats covers the fixed-width f32/f64 readers,
// including the truncated-input error paths.
func TestInstrReaderFloats(t *testing.T) {
	var f32 [4]byte
	binary.LittleEndian.PutUint32(f32[:], math.Float32bits(3.5))
	r := NewInstrReader(f32[:])
	if v, err := r.ReadF32(); err != nil || v != 3.5 {
		t.Errorf("ReadF32=%v,%v want 3.5", v, err)
	}
	var f64 [8]byte
	binary.LittleEndian.PutUint64(f64[:], math.Float64bits(2.71828))
	r2 := NewInstrReader(f64[:])
	if v, err := r2.ReadF64(); err != nil || v != 2.71828 {
		t.Errorf("ReadF64=%v,%v want 2.71828", v, err)
	}
	if _, err := NewInstrReader([]byte{0, 0}).ReadF32(); err == nil {
		t.Error("ReadF32 on truncated input should error")
	}
	if _, err := NewInstrReader([]byte{0, 0, 0, 0}).ReadF64(); err == nil {
		t.Error("ReadF64 on truncated input should error")
	}
}

// TestInstrReaderMemArgAndVec covers ReadMemArg and ReadVecU32.
func TestInstrReaderMemArgAndVec(t *testing.T) {
	// memarg: align=2, offset=16.
	r := NewInstrReader([]byte{0x02, 0x10})
	align, offset, err := r.ReadMemArg()
	if err != nil || align != 2 || offset != 16 {
		t.Errorf("ReadMemArg=(%d,%d,%v) want (2,16,nil)", align, offset, err)
	}
	// The same with the index of the memory, 0 and 1.
	align, offset, err = NewInstrReader([]byte{0x42, 0x00, 0x10}).ReadMemArg()
	if err != nil || align != 2 || offset != 16 {
		t.Errorf("with the memory 0, ReadMemArg=(%d,%d,%v) want (2,16,nil)", align, offset, err)
	}
	if _, _, err = NewInstrReader([]byte{0x42, 0x01, 0x10}).ReadMemArg(); err == nil {
		t.Error("ReadMemArg takes an access to the memory 1")
	}
	for _, code := range [][]byte{
		{0x28, 0x42, 0x00, 0x10},             // i32.load
		{0xfe, 0x10, 0x42, 0x00, 0x10},       // i32.atomic.load
		{0xfd, 0x00, 0x44, 0x00, 0x10},       // v128.load
		{0xfd, 0x56, 0x42, 0x00, 0x10, 0x01}, // v128.load32_lane
		{0xfd, 0x5c, 0x42, 0x00, 0x10},       // v128.load32_zero
		{0xd0, 0x70},                         // ref.null func
		{0xd0, 0xc0, 0x00},                   // ref.null 64
	} {
		r := NewInstrReader(code[1:])
		if err := r.SkipImmediates(code[0]); err != nil || !r.EOF() {
			t.Errorf("SkipImmediates of % x stops at %d: %v", code, r.Pos()+1, err)
		}
	}
	// vec of u32: count=3, then 10,20,30.
	rv := NewInstrReader([]byte{0x03, 0x0a, 0x14, 0x1e})
	vec, err := rv.ReadVecU32()
	if err != nil || len(vec) != 3 || vec[0] != 10 || vec[2] != 30 {
		t.Errorf("ReadVecU32=%v,%v want [10 20 30]", vec, err)
	}
}
