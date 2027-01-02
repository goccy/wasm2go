package helpers

import (
	"encoding/binary"
	"math"
	"testing"
	"unsafe"
)

// TestLittleEndianAccesses requires the little-endian order, whatever that of
// the CPU is, from each way in which function bodies access the memory.
func TestLittleEndianAccesses(t *testing.T) {
	p := unsafe.Pointer(new(uint64)) // aligned
	b := unsafe.Slice((*byte)(p), 8)
	const word = 0xf1e2d3c4b5a69788
	binary.LittleEndian.PutUint64(b, word)
	low16, low32 := uint16(word&0xffff), uint32(word&0xffffffff)
	for name, right := range map[string]bool{
		"int32":   *_L(p) == int32(low32),
		"uint32":  *_K(p) == low32,
		"int64":   *_N(p) == int64(binary.LittleEndian.Uint64(b)),
		"uint16":  *_G(p) == low16,
		"int16":   *_E(p) == int16(low16),
		"float32": math.Float32bits(*_P(p)) == low32,
		"float64": math.Float64bits(*_R(p)) == word,
	} {
		if !right {
			t.Errorf("the load of an %s from % x has another value", name, b)
		}
	}
	for name, store := range map[string]struct {
		write func()
		want  uint64
	}{
		"int32":                {func() { *(*int32)(p) = _M(int32(low32)) }, uint64(low32)},
		"int64":                {func() { *(*int64)(p) = _Y(int64(low32) << 24) }, uint64(low32) << 24},
		"uint32":               {func() { *(*uint32)(p) = _X(low32) }, uint64(low32)},
		"uint64":               {func() { *(*uint64)(p) = _A(word) }, word},
		"uint32 from an int64": {func() { *(*uint32)(p) = _X(int64(low32) | 1<<40) }, uint64(low32)},
		"uint16 from an int32": {func() { *(*uint16)(p) = _W(int32(low16) | 1<<20) }, uint64(low16)},
		"uint16 from an int64": {func() { *(*uint16)(p) = _W(int64(low16) | 1<<40) }, uint64(low16)},
		"float32":              {func() { *(*float32)(p) = _Q(1.1) }, uint64(math.Float32bits(1.1))},
		"float64":              {func() { *(*float64)(p) = _Z(1.1) }, math.Float64bits(1.1)},
	} {
		clear(b)
		store.write()
		if got := binary.LittleEndian.Uint64(b); got != store.want {
			t.Errorf("the store of an %s writes % x, not %#x", name, b, store.want)
		}
	}
}
