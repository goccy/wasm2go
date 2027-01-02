//go:build mips || mips64 || ppc64 || s390x

package helpers

import (
	"math"
	"math/bits"
	"unsafe"
)

// How function bodies and helpers access the linear memory on a big-endian CPU,
// which are those that the constraint names: the functions are called as the
// names of linearmem_little.go convert, *_L(p) and *(*int32)(p) = _M(v).

const _bigEndian = true

func _L(p unsafe.Pointer) *int32 {
	v := int32(bits.ReverseBytes32(*(*uint32)(p)))
	return &v
}

func _K(p unsafe.Pointer) *uint32 {
	v := bits.ReverseBytes32(*(*uint32)(p))
	return &v
}

func _N(p unsafe.Pointer) *int64 {
	v := int64(bits.ReverseBytes64(*(*uint64)(p)))
	return &v
}

func _G(p unsafe.Pointer) *uint16 {
	v := bits.ReverseBytes16(*(*uint16)(p))
	return &v
}

func _E(p unsafe.Pointer) *int16 {
	v := int16(bits.ReverseBytes16(*(*uint16)(p)))
	return &v
}

func _P(p unsafe.Pointer) *float32 {
	v := math.Float32frombits(bits.ReverseBytes32(*(*uint32)(p)))
	return &v
}

func _R(p unsafe.Pointer) *float64 {
	v := math.Float64frombits(bits.ReverseBytes64(*(*uint64)(p)))
	return &v
}

func _M(v int32) int32 { return int32(bits.ReverseBytes32(uint32(v))) }

func _X[T int64 | uint32](v T) uint32 { return bits.ReverseBytes32(uint32(v)) }

func _Y(v int64) int64 { return int64(bits.ReverseBytes64(uint64(v))) }

func _A(v uint64) uint64 { return bits.ReverseBytes64(v) }

func _W[T int32 | int64](v T) uint16 { return bits.ReverseBytes16(uint16(v)) }

func _Q(v float32) float32 { return math.Float32frombits(bits.ReverseBytes32(math.Float32bits(v))) }

func _Z(v float64) float64 { return math.Float64frombits(bits.ReverseBytes64(math.Float64bits(v))) }
