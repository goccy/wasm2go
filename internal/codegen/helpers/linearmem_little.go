//go:build !(mips || mips64 || ppc64 || s390x)

package helpers

// How function bodies and helpers access the linear memory on a little-endian
// CPU: these names are conversions, but for the values of floating-point stores.
// The conversion of such a value is an operation: it rounds.

const _bigEndian = false

type _L = *int32

type _K = *uint32

type _N = *int64

type _G = *uint16

type _E = *int16

type _P = *float32

type _R = *float64

type _M = int32

type _X = uint32

type _Y = int64

type _A = uint64

type _W = uint16

func _Q(v float32) float32 { return v }

func _Z(v float64) float64 { return v }
